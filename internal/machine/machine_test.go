package machine

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"cccp/internal/config"
	"cccp/internal/core"
	"cccp/internal/model"
)

var t0 = time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

// scene describes one Claude session in pane %1 (window @1), with the user
// looking at pane %9 (window @9) unless visible.
type scene struct {
	activity  model.Activity
	since     int // seconds
	turnEnded int // seconds; 0 = never
	question  string
	message   string
	visible   bool
	tmuxDown  bool
	ended     bool
	battery   bool
	lastResp  int  // transcript: last response, seconds (cache)
	auto      bool // transcript: the last turn was started by a background report
	prompt    string
	shell     bool // registry: idle with a background shell running
	prompts   int  // transcript: this many recent prompts, at seconds 1..n
	alias     string
}

func (sc scene) obs() core.Observation {
	st := model.HookState{Version: 1, Agent: model.Claude, SessionID: "s1", PID: 42, PIDStart: 1, Pane: "%1",
		Activity: sc.activity, ActivityAt: at(sc.since), Question: sc.question, LastMessage: sc.message,
		StartedAt: at(1), LastEventAt: at(sc.since), Cwd: "/w/proj"}
	if sc.turnEnded > 0 {
		st.TurnEndedAt = at(sc.turnEnded)
	}
	if sc.ended {
		st.Activity, st.EndedAt = model.Ended, at(sc.since)
	}
	focus := "%9"
	if sc.visible {
		focus = "%1"
	}
	o := core.Observation{
		Hooks:     []core.HookRecord{{Path: "/state/s1.json", State: st, ProcAlive: !sc.ended}},
		OnBattery: sc.battery,
		Profiles:  testProfiles,
		Tmux: core.TmuxView{OK: !sc.tmuxDown,
			Panes: []model.TmuxPane{
				{ID: "%1", Session: "s", WindowID: "@1", WindowIndex: 1, WindowPanes: 1},
				{ID: "%9", Session: "s", WindowID: "@9", WindowIndex: 9, WindowPanes: 1},
			},
			Clients: []model.TmuxClient{{Name: "c", Pane: focus, Focused: true, Created: t0, FocusSince: t0}}},
	}
	st.LastPrompt = sc.prompt
	o.Hooks[0].State = st
	if sc.shell {
		o.Registry = []core.RegistryRecord{{Path: "/reg/42.json", ConfigDir: "/h/.claude", Alive: true, Entry: model.RegistryEntry{
			PID: 42, SessionID: "s1", Kind: "interactive", Entrypoint: "cli", Status: "shell", Cwd: "/w/proj",
			StatusUpdatedMs: at(sc.since).Add(time.Second).UnixMilli()}}}
	}
	if sc.lastResp > 0 || sc.auto || sc.prompts > 0 {
		meta := model.ClaudeMeta{LastAssistantAt: at(sc.lastResp), TTL: model.TTL5m, LastTurnAuto: sc.auto, AITitle: "Project onboarding"}
		for i := 1; i <= sc.prompts; i++ {
			meta.RecentPrompts = model.AddPrompt(meta.RecentPrompts, fmt.Sprintf("prompt %d", i), at(i))
		}
		o.ClaudeTranscripts = map[string]core.ClaudeTranscript{"s1": {Path: "/t", Meta: meta}}
	}
	return o
}

var testProfiles = []model.Profile{
	{Name: "personal", Dir: "/h/.claude", Default: true},
	{Name: "work", Dir: "/h/.claude-work"},
}

func testConfig() config.Config {
	c := config.Default()
	c.NotifyCommand = []string{"notify", "--app"}
	c.Summaries = "off"
	return c
}

func newMachine(c config.Config) *Machine {
	mem := core.NewMemory()
	mem.Initialized = true
	return New(c, mem, t0)
}

func of[T Effect](effs []Effect) []T {
	var out []T
	for _, e := range effs {
		if x, ok := e.(T); ok {
			out = append(out, x)
		}
	}
	return out
}

func published(t *testing.T, effs []Effect) core.Snapshot {
	t.Helper()
	p := of[Publish](effs)
	if len(p) != 1 {
		t.Fatalf("want one Publish, got %d in %v", len(p), effs)
	}
	return p[0].Snapshot
}

func session(t *testing.T, snap core.Snapshot) core.Session {
	t.Helper()
	for _, s := range snap.Sessions {
		if s.Key == "claude:s1" {
			return s
		}
	}
	t.Fatalf("no claude:s1 in %+v", snap)
	return core.Session{}
}

// --- notifications -------------------------------------------------------------

func TestExistingStatesNeverNotify(t *testing.T) {
	m := newMachine(testConfig())
	effs := m.Step(Observed{Obs: scene{activity: model.NeedsApproval, since: 5, question: "Allow Bash: make"}.obs(), At: at(10)})
	if n := of[Notify](effs); len(n) != 0 {
		t.Fatalf("a state present at start notified: %v", n)
	}
	// Nor on any later observation of the same state.
	again := m.Step(Observed{Obs: scene{activity: model.NeedsApproval, since: 5, question: "Allow Bash: make"}.obs(), At: at(11)})
	if n := of[Notify](again); len(n) != 0 {
		t.Fatalf("a state present at start notified later: %v", n)
	}
	if !published(t, effs).FromDaemon {
		t.Fatal("snapshot not marked as from the daemon")
	}
}

func TestNewAttentionNotifiesOnceWhileHidden(t *testing.T) {
	m := newMachine(testConfig())
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	wait := scene{activity: model.NeedsApproval, since: 8, question: "Allow Bash: make install"}
	effs := m.Step(Observed{Obs: wait.obs(), At: at(9)})
	n := of[Notify](effs)
	if len(n) != 1 {
		t.Fatalf("want one notification, got %v", effs)
	}
	argv := n[0].Argv
	if !reflect.DeepEqual(argv[:2], []string{"notify", "--app"}) ||
		!strings.Contains(argv[2], "NEEDS YOU") || !strings.Contains(argv[3], "Allow Bash: make install") ||
		!strings.HasPrefix(argv[3], "s:1") || n[0].Key != "claude:s1" {
		t.Fatalf("argv %q", argv)
	}
	if len(of[Log](effs)) == 0 {
		t.Fatal("notifications must be logged")
	}
	// The same state again: no repeat.
	if n := of[Notify](m.Step(Observed{Obs: wait.obs(), At: at(12)})); len(n) != 0 {
		t.Fatalf("repeated: %v", n)
	}
	// Back to work, then a new wait: notifies again.
	m.Step(Observed{Obs: scene{activity: model.Working, since: 20}.obs(), At: at(21)})
	wait.since = 25
	if n := of[Notify](m.Step(Observed{Obs: wait.obs(), At: at(26)})); len(n) != 1 {
		t.Fatalf("new wait did not notify: %v", n)
	}
}

func TestFinishedTurnNotifiesYourTurn(t *testing.T) {
	m := newMachine(testConfig())
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	effs := m.Step(Observed{Obs: scene{activity: model.Idle, since: 9, turnEnded: 9, message: "Done. Ship it?"}.obs(), At: at(10)})
	n := of[Notify](effs)
	if len(n) != 1 || !strings.Contains(n[0].Argv[2], "YOUR TURN") || !strings.Contains(n[0].Argv[3], "Ship it?") {
		t.Fatalf("%v", effs)
	}
}

func TestNoNotificationWhenVisibleOrDisabled(t *testing.T) {
	m := newMachine(testConfig())
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5, visible: true}.obs(), At: at(6)})
	effs := m.Step(Observed{Obs: scene{activity: model.NeedsApproval, since: 8, visible: true}.obs(), At: at(9)})
	if n := of[Notify](effs); len(n) != 0 {
		t.Fatalf("visible session notified: %v", n)
	}
	// Logged once, so the log accounts for every attention state.
	if l := fmt.Sprint(of[Log](effs)); !strings.Contains(l, "not notifying (pane visible) claude:s1 (NEEDS YOU") {
		t.Fatalf("not logged: %s", l)
	}
	if l := of[Log](m.Step(Observed{Obs: scene{activity: model.NeedsApproval, since: 8, visible: true}.obs(), At: at(10)})); len(l) != 0 {
		t.Fatalf("logged again: %v", l)
	}

	c := testConfig()
	c.Notify = false
	m = newMachine(c)
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	if n := of[Notify](m.Step(Observed{Obs: scene{activity: model.NeedsApproval, since: 8}.obs(), At: at(9)})); len(n) != 0 {
		t.Fatalf("notify=false notified: %v", n)
	}
}

// --- tmux decoration -------------------------------------------------------------

func TestDecorationOnlyOnChange(t *testing.T) {
	m := newMachine(testConfig())
	effs := m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	st := of[SetStatus](effs)
	gl := of[SetGlyph](effs)
	if len(st) != 1 || !strings.Contains(st[0].Value, "●1") || len(gl) != 1 || gl[0].Window != "@1" || !strings.Contains(gl[0].Value, "●") {
		t.Fatalf("status %v glyphs %v", st, gl)
	}
	// Unchanged: nothing re-sent.
	effs = m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(7)})
	if len(of[SetStatus](effs))+len(of[SetGlyph](effs)) != 0 {
		t.Fatalf("unchanged decoration re-sent: %v", effs)
	}
	// Session ends: the status empties and the glyph is cleared.
	effs = m.Step(Observed{Obs: scene{activity: model.Working, since: 8, ended: true}.obs(), At: at(9)})
	if st := of[SetStatus](effs); len(st) != 1 || st[0].Value != "" {
		t.Fatalf("status %v", st)
	}
	if gl := of[SetGlyph](effs); len(gl) != 1 || gl[0] != (SetGlyph{Window: "@1", Value: ""}) {
		t.Fatalf("glyphs %v", gl)
	}
}

func TestDecorationResentAfterTmuxRestartOrFailure(t *testing.T) {
	m := newMachine(testConfig())
	work := scene{activity: model.Working, since: 5}
	m.Step(Observed{Obs: work.obs(), At: at(6)})
	down := work
	down.tmuxDown = true
	if effs := m.Step(Observed{Obs: down.obs(), At: at(7)}); len(of[SetStatus](effs))+len(of[SetGlyph](effs)) != 0 {
		t.Fatalf("decorated a down server: %v", effs)
	}
	effs := m.Step(Observed{Obs: work.obs(), At: at(8)})
	if len(of[SetStatus](effs)) != 1 || len(of[SetGlyph](effs)) != 1 {
		t.Fatalf("restarted server not re-decorated: %v", effs)
	}
	if effs := m.Step(TmuxFailed{}); len(effs) != 0 {
		t.Fatalf("TmuxFailed has no effects of its own: %v", effs)
	}
	effs = m.Step(Observed{Obs: work.obs(), At: at(9)})
	if len(of[SetStatus](effs)) != 1 || len(of[SetGlyph](effs)) != 1 {
		t.Fatalf("not re-sent after a failure: %v", effs)
	}
}

// --- memory: seen, alias, save debounce --------------------------------------------

func TestMarkSeenClearsYourTurn(t *testing.T) {
	m := newMachine(testConfig())
	done := scene{activity: model.Idle, since: 9, turnEnded: 9}
	if s := session(t, published(t, m.Step(Observed{Obs: done.obs(), At: at(10)}))); s.Group != core.GroupYourTurn {
		t.Fatalf("%s", s.Group)
	}
	if s := session(t, published(t, m.Step(MarkSeen{Key: "claude:s1", At: at(11)}))); s.Group == core.GroupYourTurn || s.Unseen {
		t.Fatalf("still your turn after MarkSeen: %+v", s)
	}
}

func TestAliasAndSaveDebounce(t *testing.T) {
	m := newMachine(testConfig())
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	// The first observation wrote seen marks; saving waits SaveDelay.
	effs := m.Step(SetAlias{Key: "claude:s1", Value: "  build box ", At: at(7)})
	if s := session(t, published(t, effs)); s.Alias != "build box" || s.DisplayTitle() != "build box" {
		t.Fatalf("alias %q", s.Alias)
	}
	if len(of[SaveMemory](effs)) != 0 {
		t.Fatal("saved before the delay")
	}
	// The timer fires at the save deadline.
	effs = m.Step(TimerFired{At: at(6).Add(SaveDelay)})
	sv := of[SaveMemory](effs)
	if len(sv) != 1 || sv[0].Memory.Aliases["claude:s1"] != "build box" {
		t.Fatalf("save %v", effs)
	}
	// Nothing changed since: no second save.
	if sv := of[SaveMemory](m.Step(TimerFired{At: at(30)})); len(sv) != 0 {
		t.Fatalf("saved again without changes: %v", sv)
	}
	// Clearing the alias.
	if s := session(t, published(t, m.Step(SetAlias{Key: "claude:s1", Value: "", At: at(31)}))); s.Alias != "" {
		t.Fatal("alias not cleared")
	}
}

func TestTimerArmedForSaveThenCacheExpiry(t *testing.T) {
	m := newMachine(testConfig())
	idle := scene{activity: model.Idle, since: 5, lastResp: 5}
	effs := m.Step(Observed{Obs: idle.obs(), At: at(6)})
	arm := of[ArmTimer](effs)
	if len(arm) != 1 || !arm[0].At.Equal(at(6).Add(SaveDelay)) {
		t.Fatalf("want the save deadline first: %v", arm)
	}
	effs = m.Step(TimerFired{At: at(6).Add(SaveDelay)})
	arm = of[ArmTimer](effs)
	if len(arm) != 1 || !arm[0].At.Equal(at(5).Add(5*time.Minute)) {
		t.Fatalf("want the cache expiry next: %v", arm)
	}
	// Same deadline: not re-armed.
	if arm := of[ArmTimer](m.Step(TimerFired{At: at(60)})); len(arm) != 0 {
		t.Fatalf("re-armed unchanged deadline: %v", arm)
	}
	// After expiry the session is cold and no deadline remains.
	effs = m.Step(TimerFired{At: at(5).Add(5 * time.Minute).Add(time.Second)})
	if s := session(t, published(t, effs)); s.Group != core.GroupCold {
		t.Fatalf("%s", s.Group)
	}
	if arm := of[ArmTimer](effs); len(arm) != 1 || !arm[0].At.IsZero() {
		t.Fatalf("want the timer disarmed: %v", arm)
	}
}

// --- summaries ---------------------------------------------------------------------

func summaryConfig(policy string) config.Config {
	c := testConfig()
	c.Summaries = policy
	return c
}

var needsYou = scene{activity: model.NeedsApproval, since: 8, question: "Allow Bash: make install", message: "Ready to install."}

func TestSummaryPolicy(t *testing.T) {
	cases := []struct {
		policy  string
		battery bool
		want    int
	}{
		{"off", false, 0}, {"ac", true, 0}, {"ac", false, 1}, {"always", true, 1},
	}
	for _, c := range cases {
		m := newMachine(summaryConfig(c.policy))
		sc := needsYou
		sc.battery = c.battery
		if got := len(of[StartSummary](m.Step(Observed{Obs: sc.obs(), At: at(9)}))); got != c.want {
			t.Errorf("%s battery=%v: %d summaries, want %d", c.policy, c.battery, got, c.want)
		}
	}
}

func TestSummaryLifecycle(t *testing.T) {
	m := newMachine(summaryConfig("always"))
	ss := of[StartSummary](m.Step(Observed{Obs: needsYou.obs(), At: at(9)}))
	if len(ss) != 1 || ss[0].Key != "claude:s1" || ss[0].Model != "haiku" || !strings.Contains(ss[0].Input, "Allow Bash: make install") {
		t.Fatalf("%+v", ss)
	}
	// While it runs, more observations do not start another.
	if ss := of[StartSummary](m.Step(Observed{Obs: needsYou.obs(), At: at(10)})); len(ss) != 0 {
		t.Fatalf("second job while one runs: %v", ss)
	}
	effs := m.Step(SummaryDone{Key: ss[0].Key, Hash: ss[0].Hash, Text: "\"Approve make install\"\nextra", At: at(12)})
	if s := session(t, published(t, effs)); s.Summary != "Approve make install" {
		t.Fatalf("summary %q", s.Summary)
	}
	// Stored with its input hash: not regenerated for the same input.
	if ss := of[StartSummary](m.Step(Observed{Obs: needsYou.obs(), At: at(13)})); len(ss) != 0 {
		t.Fatalf("regenerated: %v", ss)
	}
}

func TestFailedSummaryIsNotRespawned(t *testing.T) {
	m := newMachine(summaryConfig("always"))
	ss := of[StartSummary](m.Step(Observed{Obs: needsYou.obs(), At: at(9)}))
	effs := m.Step(SummaryDone{Key: ss[0].Key, Hash: ss[0].Hash, Err: errors.New("usage limit"), At: at(10)})
	if len(of[StartSummary](effs)) != 0 {
		t.Fatalf("respawned immediately: %v", effs)
	}
	for i := 11; i < 40; i++ {
		if ss := of[StartSummary](m.Step(Observed{Obs: needsYou.obs(), At: at(i)})); len(ss) != 0 {
			t.Fatalf("respawned at %ds: %v", i, ss)
		}
	}
	if ss := of[StartSummary](m.Step(Observed{Obs: needsYou.obs(), At: at(10).Add(backoffBase + time.Second)})); len(ss) != 1 {
		t.Fatal("not retried after the backoff")
	}
}

// withSecond adds a second session, s2 in pane %2, in the same state.
func withSecond(o core.Observation) core.Observation {
	h := o.Hooks[0]
	h.Path, h.State.SessionID, h.State.PID, h.State.Pane = "/state/s2.json", "s2", 43, "%2"
	o.Hooks = append(o.Hooks, h)
	o.Tmux.Panes = append(o.Tmux.Panes, model.TmuxPane{ID: "%2", Session: "s", WindowID: "@2", WindowIndex: 2, WindowPanes: 1})
	return o
}

func TestQueuedSummaryForVanishedSessionIsDropped(t *testing.T) {
	m := newMachine(summaryConfig("always"))
	both := withSecond(needsYou.obs())
	ss := of[StartSummary](m.Step(Observed{Obs: both, At: at(9)}))
	if len(ss) != 1 {
		t.Fatalf("%v", ss)
	}
	first := ss[0].Key
	// The other session (queued behind the running job) goes away.
	only := withSecond(needsYou.obs())
	if first == "claude:s1" {
		only.Hooks = only.Hooks[:1] // keep s1, drop the queued s2
	} else {
		only.Hooks = only.Hooks[1:] // keep s2, drop the queued s1
	}
	m.Step(Observed{Obs: only, At: at(10)})
	effs := m.Step(SummaryDone{Key: first, Hash: ss[0].Hash, Text: "x", At: at(11)})
	for _, s := range of[StartSummary](effs) {
		if s.Key != first {
			t.Fatalf("started a summary for a session that no longer exists: %+v", s)
		}
	}
}

func TestCleanSummary(t *testing.T) {
	for in, want := range map[string]string{
		"  \"Approve the deploy\"  ": "Approve the deploy",
		"line one\nline two":         "line one",
		strings.Repeat("x", 200):     strings.Repeat("x", 119) + "…",
		"":                           "",
	} {
		if got := cleanSummary(in); got != want {
			t.Errorf("%q → %q", in, got)
		}
	}
}

func TestSplitVerdict(t *testing.T) {
	for in, want := range map[string][2]string{
		"Pick the minimal or full test set [act]": {core.VerdictAct, "Pick the minimal or full test set"},
		"Agents still running [WAIT] ":            {core.VerdictWait, "Agents still running"},
		"Review the diff":                         {"", "Review the diff"},
		"[act]":                                   {"", "[act]"},
		"act: an old-style verdict":               {"", "act: an old-style verdict"},
	} {
		if v, s := splitVerdict(in); v != want[0] || s != want[1] {
			t.Errorf("%q → %q %q", in, v, s)
		}
	}
}

// A reply that reasons before its status line: the line with the verdict
// is the summary.
func TestSummaryLine(t *testing.T) {
	for in, want := range map[string][2]string{
		"Sweep running; nothing yet [wait]\n": {core.VerdictWait, "Sweep running; nothing yet"},
		"The assistant's last message says it is waiting, so it is progress only.\n\nWaiting on the 3D windows [wait]": {
			core.VerdictWait, "Waiting on the 3D windows"},
		"Pick a package to start with\n[act]":           {core.VerdictAct, "Pick a package to start with"},
		"Review the diff [act]\nSomething after it":     {core.VerdictAct, "Review the diff"},
		"The assistant's message reports progress.\nOK": {"", "The assistant's message reports progress."},
		"[wait]":                              {"", "[wait]"},
		"A closed conversation's description": {"", "A closed conversation's description"},
	} {
		if v, s := summaryLine(in); v != want[0] || s != want[1] {
			t.Errorf("%q → %q %q", in, v, s)
		}
	}
}

// done is a turn that ended at 9 s; auto: started by a background report.
func done(auto bool, msg string) scene {
	return scene{activity: model.Idle, since: 9, turnEnded: 9, message: msg, auto: auto, prompt: "dispatch the agents"}
}

// An automatic turn's notification waits for its summary, and goes out
// only if the summary says there is something to do.
func TestAutomaticTurnNotifiesOnlyWhenSummaryAsks(t *testing.T) {
	for _, c := range []struct {
		reply  string
		notify bool
	}{
		{"Two agents still running; nothing to do yet [wait]", false},
		{"Choose between the minimal and full test sets [act]", true},
		// The tag survives a line cut to fit: it is read before cutting.
		{strings.Repeat("long ", 40) + "Choose between the minimal and full test sets [wait]", false},
		{"Choose between the minimal and full test sets", true}, // no verdict: notify
	} {
		m := newMachine(summaryConfig("always"))
		m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
		effs := m.Step(Observed{Obs: done(true, "The agent is waiting on its sub-agent.").obs(), At: at(10)})
		ss := of[StartSummary](effs)
		if len(of[Notify](effs)) != 0 || len(ss) != 1 {
			t.Fatalf("%q: notified before the summary, or no summary started: %v", c.reply, effs)
		}
		// It answers the report, not the user's (older) prompt.
		if !strings.Contains(ss[0].Input, "not started by the user") || strings.Contains(ss[0].Input, "dispatch the agents") {
			t.Fatalf("summary input:\n%s", ss[0].Input)
		}
		effs = m.Step(SummaryDone{Key: ss[0].Key, Hash: ss[0].Hash, Text: c.reply, At: at(12)})
		n := of[Notify](effs)
		if (len(n) == 1) != c.notify || (c.notify && !strings.Contains(n[0].Argv[3], "Choose between")) {
			t.Fatalf("%q: %v", c.reply, effs)
		}
		if !c.notify && !strings.Contains(fmt.Sprint(of[Log](effs)), "not notifying (background work") {
			t.Fatalf("a held-back notification is logged: %v", effs)
		}
		// Decided once: the same state does not notify later.
		if n := of[Notify](m.Step(Observed{Obs: done(true, "The agent is waiting on its sub-agent.").obs(), At: at(13)})); len(n) != 0 {
			t.Fatalf("%q: repeated %v", c.reply, n)
		}
	}
}

// A turn the user started notifies at once, and never with the summary of
// an earlier turn.
func TestUsersTurnNotifiesAtOnceWithoutAStaleSummary(t *testing.T) {
	m := newMachine(summaryConfig("always"))
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	effs := m.Step(Observed{Obs: done(false, "First answer.").obs(), At: at(10)})
	ss := of[StartSummary](effs)
	if len(of[Notify](effs)) != 1 || len(ss) != 1 {
		t.Fatalf("%v", effs)
	}
	m.Step(SummaryDone{Key: ss[0].Key, Hash: ss[0].Hash, Text: "Review the first answer [act]", At: at(11)})
	m.Step(Observed{Obs: scene{activity: model.Working, since: 20}.obs(), At: at(21)})
	next := done(false, "Second answer. Merge it?")
	next.since, next.turnEnded = 30, 30
	effs = m.Step(Observed{Obs: next.obs(), At: at(31)})
	n := of[Notify](effs)
	if len(n) != 1 || strings.Contains(n[0].Argv[3], "first answer") || !strings.Contains(n[0].Argv[3], "Merge it?") {
		t.Fatalf("stale summary in the notification: %v", n)
	}
	if s := session(t, published(t, effs)); s.Summary != "" {
		t.Fatalf("the earlier turn's summary is shown: %q", s.Summary)
	}
}

// On battery under "ac", only the summaries a notification waits on are
// made: an automatic turn's, not a turn the user started.
func TestOnBatteryOnlyTheVerdictANotificationWaitsOnIsMade(t *testing.T) {
	m := newMachine(summaryConfig("ac"))
	working := scene{activity: model.Working, since: 5, battery: true}
	m.Step(Observed{Obs: working.obs(), At: at(6)})
	auto := done(true, "Benchmarks running; I will report when done.")
	auto.battery = true
	effs := m.Step(Observed{Obs: auto.obs(), At: at(10)})
	ss := of[StartSummary](effs)
	if len(of[Notify](effs)) != 0 || len(ss) != 1 {
		t.Fatalf("automatic turn on battery: %v", effs)
	}
	effs = m.Step(SummaryDone{Key: ss[0].Key, Hash: ss[0].Hash, Text: "Benchmarks running [wait]", At: at(12)})
	if len(of[Notify](effs)) != 0 {
		t.Fatalf("a progress report notified: %v", effs)
	}

	m = newMachine(summaryConfig("ac"))
	m.Step(Observed{Obs: working.obs(), At: at(6)})
	users := done(false, "Done. Merge it?")
	users.battery = true
	effs = m.Step(Observed{Obs: users.obs(), At: at(10)})
	if len(of[Notify](effs)) != 1 || len(of[StartSummary](effs)) != 0 {
		t.Fatalf("the user's turn on battery: notifies at once, no summary: %v", effs)
	}

	m = newMachine(summaryConfig("off"))
	m.Step(Observed{Obs: working.obs(), At: at(6)})
	effs = m.Step(Observed{Obs: auto.obs(), At: at(10)})
	if len(of[Notify](effs)) != 1 || len(of[StartSummary](effs)) != 0 {
		t.Fatalf("summaries off: %v", effs)
	}
}

// When no summary will come, an automatic turn notifies as any other.
func TestAutomaticTurnFallsBackWhenNoSummaryComes(t *testing.T) {
	auto := done(true, "Status update.")
	// Summaries off.
	m := newMachine(testConfig())
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	if n := of[Notify](m.Step(Observed{Obs: auto.obs(), At: at(10)})); len(n) != 1 {
		t.Fatalf("summaries off: %v", n)
	}
	// The summary fails.
	m = newMachine(summaryConfig("always"))
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	ss := of[StartSummary](m.Step(Observed{Obs: auto.obs(), At: at(10)}))
	if n := of[Notify](m.Step(SummaryDone{Key: ss[0].Key, Hash: ss[0].Hash, Err: errors.New("usage limit"), At: at(11)})); len(n) != 1 {
		t.Fatalf("failed summary: %v", n)
	}
	// No answer within HoldForSummary: the timer is set for it, and fires.
	m = newMachine(summaryConfig("always"))
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	m.Step(Observed{Obs: auto.obs(), At: at(10)})
	// The pending save is due first; once it is done, the timer is set
	// for the end of the wait.
	if a := of[ArmTimer](m.Step(TimerFired{At: at(10).Add(SaveDelay)})); len(a) != 1 || !a[0].At.Equal(at(10).Add(HoldForSummary)) {
		t.Fatalf("timer %v, want %v", a, at(10).Add(HoldForSummary))
	}
	if n := of[Notify](m.Step(TimerFired{At: at(10).Add(HoldForSummary - time.Second)})); len(n) != 0 {
		t.Fatalf("early: %v", n)
	}
	if n := of[Notify](m.Step(TimerFired{At: at(10).Add(HoldForSummary)})); len(n) != 1 {
		t.Fatalf("no notification after waiting %v: %v", HoldForSummary, n)
	}
	// No message to summarise: nothing will come, so at once.
	m = newMachine(summaryConfig("always"))
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	if n := of[Notify](m.Step(Observed{Obs: done(true, "").obs(), At: at(10)})); len(n) != 1 {
		t.Fatalf("no message: %v", n)
	}
	// Summaries paused (after repeated failures): at once.
	m = newMachine(summaryConfig("always"))
	m.sum.pausedUntil = at(10).Add(pauseFor)
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	if n := of[Notify](m.Step(Observed{Obs: auto.obs(), At: at(10)})); len(n) != 1 {
		t.Fatalf("paused: %v", n)
	}
	// A question in an automatic turn needs the user: at once.
	m = newMachine(summaryConfig("always"))
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	ask := scene{activity: model.NeedsApproval, since: 9, question: "Allow Bash: rm -rf build", message: "x", auto: true}
	if n := of[Notify](m.Step(Observed{Obs: ask.obs(), At: at(10)})); len(n) != 1 {
		t.Fatalf("needs you in an automatic turn: %v", n)
	}
	// A newer automatic turn waits its own full time.
	m = newMachine(summaryConfig("always"))
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	m.Step(Observed{Obs: auto.obs(), At: at(10)})
	later := auto
	later.since, later.turnEnded, later.message = 60, 60, "Another update."
	m.Step(Observed{Obs: later.obs(), At: at(60)})
	if n := of[Notify](m.Step(TimerFired{At: at(10).Add(HoldForSummary)})); len(n) != 0 {
		t.Fatalf("the newer turn was cut short: %v", n)
	}
	if n := of[Notify](m.Step(TimerFired{At: at(60).Add(HoldForSummary)})); len(n) != 1 {
		t.Fatalf("the newer turn: %v", n)
	}
	// Back at work while held: nothing.
	m = newMachine(summaryConfig("always"))
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	m.Step(Observed{Obs: auto.obs(), At: at(10)})
	m.Step(Observed{Obs: scene{activity: model.Working, since: 15}.obs(), At: at(15)})
	if !m.heldDeadline().IsZero() {
		t.Fatal("a turn already over still holds a deadline")
	}
	if n := of[Notify](m.Step(TimerFired{At: at(10).Add(HoldForSummary)})); len(n) != 0 {
		t.Fatalf("notified a turn already over: %v", n)
	}
}

// --- pruning, stop, determinism --------------------------------------------------------

func TestPruneOnFirstObservationThenEverySixHours(t *testing.T) {
	m := newMachine(testConfig())
	old := scene{activity: model.Idle, since: 1, ended: true}.obs()
	now := t0.Add(testConfig().EndedRetention.Duration + time.Hour)
	effs := m.Step(Observed{Obs: old, At: now})
	rf := of[RemoveFiles](effs)
	if len(rf) != 1 || !reflect.DeepEqual(rf[0].Paths, []string{"/state/s1.json"}) {
		t.Fatalf("%v", effs)
	}
	if rf := of[RemoveFiles](m.Step(Observed{Obs: old, At: now.Add(time.Hour)})); len(rf) != 0 {
		t.Fatalf("pruned again within %v: %v", PruneEvery, rf)
	}
	if rf := of[RemoveFiles](m.Step(Observed{Obs: old, At: now.Add(PruneEvery + time.Second)})); len(rf) != 1 {
		t.Fatal("not pruned after PruneEvery")
	}
}

func TestStopClearsDecorationAndSaves(t *testing.T) {
	m := newMachine(testConfig())
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	effs := m.Step(Stop{At: at(7)})
	want := []Effect{SaveMemory{Memory: m.Memory()}, ArmTimer{}, SetStatus{Value: ""}, SetGlyph{Window: "@1", Value: ""}}
	if fmt.Sprint(effs) != fmt.Sprint(want) {
		t.Fatalf("got %v\nwant %v", effs, want)
	}
	if effs := m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(8)}); effs != nil {
		t.Fatalf("stepped after Stop: %v", effs)
	}
}

func TestNoEffectsBeforeFirstObservation(t *testing.T) {
	m := newMachine(testConfig())
	for _, in := range []Input{TimerFired{At: at(1)}, MarkSeen{Key: "k", At: at(1)}, ConfigChanged{Config: testConfig(), At: at(1)}} {
		if effs := m.Step(in); len(effs) != 0 {
			t.Fatalf("%T before any observation: %v", in, effs)
		}
	}
}

func TestDeterministic(t *testing.T) {
	run := func() string {
		m := newMachine(summaryConfig("always"))
		var all []Effect
		for i, sc := range []scene{
			{activity: model.Working, since: 1},
			needsYou,
			{activity: model.Idle, since: 20, turnEnded: 20, message: "done"},
			{activity: model.Idle, since: 20, turnEnded: 20, visible: true},
		} {
			all = append(all, m.Step(Observed{Obs: sc.obs(), At: at(30 + i)})...)
		}
		return fmt.Sprint(all)
	}
	first := run()
	for i := 0; i < 10; i++ {
		if run() != first {
			t.Fatal("same inputs produced different effects")
		}
	}
}

// --- summaries and profiles ------------------------------------------------------

func TestSummaryRunsUnderTheSessionsProfile(t *testing.T) {
	m := newMachine(summaryConfig("always"))
	o := needsYou.obs()
	o.Hooks[0].State.ConfigDir = "/h/.claude-work"
	ss := of[StartSummary](m.Step(Observed{Obs: o, At: at(9)}))
	if len(ss) != 1 || ss[0].Profile.Dir != "/h/.claude-work" || ss[0].Profile.Default {
		t.Fatalf("%+v", ss)
	}
	// The default profile is named explicitly, not left to the environment.
	m = newMachine(summaryConfig("always"))
	ss = of[StartSummary](m.Step(Observed{Obs: needsYou.obs(), At: at(9)}))
	if len(ss) != 1 || ss[0].Profile.Dir != "/h/.claude" || !ss[0].Profile.Default {
		t.Fatalf("%+v", ss)
	}
}

func TestPerProfileSummaryPolicy(t *testing.T) {
	c := summaryConfig("always")
	m := newMachine(c)
	o := needsYou.obs()
	o.Hooks[0].State.ConfigDir = "/h/.claude-work"
	o.Profiles = []model.Profile{testProfiles[0], {Name: "work", Dir: "/h/.claude-work", Summaries: "off"}}
	if ss := of[StartSummary](m.Step(Observed{Obs: o, At: at(9)})); len(ss) != 0 {
		t.Fatalf("work profile has summaries off: %+v", ss)
	}
	// An "always" override beats a global "off".
	m = newMachine(summaryConfig("off"))
	o.Profiles = []model.Profile{testProfiles[0], {Name: "work", Dir: "/h/.claude-work", Summaries: "always"}}
	if ss := of[StartSummary](m.Step(Observed{Obs: o, At: at(10)})); len(ss) != 1 {
		t.Fatalf("override not applied: %+v", ss)
	}
}

func TestNoSummaryWithoutAProfile(t *testing.T) {
	m := newMachine(summaryConfig("always"))
	o := needsYou.obs()
	o.Hooks[0].State.ConfigDir = "/somewhere/unknown"
	if ss := of[StartSummary](m.Step(Observed{Obs: o, At: at(9)})); len(ss) != 0 {
		t.Fatalf("summarized under no known profile: %+v", ss)
	}
}

func TestNotificationNamesTheProfileWhenSeveralExist(t *testing.T) {
	m := newMachine(testConfig())
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
	o := scene{activity: model.NeedsApproval, since: 8}.obs()
	o.Hooks[0].State.ConfigDir = "/h/.claude-work"
	n := of[Notify](m.Step(Observed{Obs: o, At: at(9)}))
	if len(n) != 1 || !strings.Contains(n[0].Argv[2], "[work] ") {
		t.Fatalf("%v", n)
	}
	// With a single profile, no tag.
	m = newMachine(testConfig())
	one := scene{activity: model.Working, since: 5}.obs()
	one.Profiles = testProfiles[:1]
	m.Step(Observed{Obs: one, At: at(6)})
	w := scene{activity: model.NeedsApproval, since: 8}.obs()
	w.Profiles = testProfiles[:1]
	if n := of[Notify](m.Step(Observed{Obs: w, At: at(9)})); len(n) != 1 || strings.Contains(n[0].Argv[2], "[") {
		t.Fatalf("%v", n)
	}
}

// --- closed conversations ---------------------------------------------------------

func closedObs(ids ...string) core.Observation {
	o := core.Observation{Profiles: testProfiles}
	for _, id := range ids {
		o.Conversations = append(o.Conversations, core.Conversation{Agent: model.Claude, SessionID: id,
			ConfigDir: "/h/.claude", Cwd: "/w", Title: "T " + id, FirstPrompt: "build it", LastPrompt: "ship it",
			LastMessage: "Shipped.", Last: at(1)})
	}
	return o
}

func TestLiveSummaryUsesTheLivePrompt(t *testing.T) {
	m := newMachine(summaryConfig("always"))
	ss := of[StartSummary](m.Step(Observed{Obs: needsYou.obs(), At: at(9)}))
	if len(ss) != 1 || ss[0].SystemPrompt != LiveSummaryPrompt {
		t.Fatalf("%+v", ss)
	}
}

func TestSummaryWhenASessionCloses(t *testing.T) {
	m := newMachine(summaryConfig("always"))
	live := scene{activity: model.Working, since: 5}.obs()
	live.Conversations = closedObs("s1").Conversations
	m.Step(Observed{Obs: live, At: at(6)})
	ended := scene{activity: model.Working, since: 8, ended: true}.obs()
	ended.Conversations = live.Conversations
	ss := of[StartSummary](m.Step(Observed{Obs: ended, At: at(9)}))
	if len(ss) != 1 || ss[0].Key != "claude:s1" || ss[0].SystemPrompt != ClosedSummaryPrompt ||
		!strings.Contains(ss[0].Input, "build it") || ss[0].Profile.Dir != "/h/.claude" {
		t.Fatalf("%+v", ss)
	}
}

func TestClosedConversationsAreSummarisedOnlyOnRequest(t *testing.T) {
	m := newMachine(summaryConfig("always"))
	obs := closedObs("c1", "c2", "c3")
	if ss := of[StartSummary](m.Step(Observed{Obs: obs, At: at(2)})); len(ss) != 0 {
		t.Fatalf("no bulk backfill of closed conversations: %+v", ss)
	}
	ss := of[StartSummary](m.Step(RequestSummary{Key: "claude:c2", At: at(3)}))
	if len(ss) != 1 || ss[0].Key != "claude:c2" || ss[0].SystemPrompt != ClosedSummaryPrompt {
		t.Fatalf("%+v", ss)
	}
	effs := m.Step(SummaryDone{Key: ss[0].Key, Hash: ss[0].Hash, Text: "Built and shipped the thing", At: at(4)})
	for _, s := range published(t, effs).Sessions {
		if s.Key == "claude:c2" && s.Summary != "Built and shipped the thing" {
			t.Fatalf("summary not shown: %+v", s)
		}
	}
	// Asked again with the same input: already summarised.
	if ss := of[StartSummary](m.Step(RequestSummary{Key: "claude:c2", At: at(5)})); len(ss) != 0 {
		t.Fatalf("regenerated: %+v", ss)
	}
	// A request is consumed: later observations do not summarise c1 or c3.
	if ss := of[StartSummary](m.Step(Observed{Obs: obs, At: at(6)})); len(ss) != 0 {
		t.Fatalf("%+v", ss)
	}
}

// A turn that ends while its own background shell runs: "wait" keeps the
// session in WORKING without a notification; "act" (a server left running
// to try) notifies.
func TestBackgroundShellTurn(t *testing.T) {
	for _, c := range []struct {
		reply  string
		notify bool
		group  core.Group
	}{
		{"Build running in the background; will report when done [wait]", false, core.GroupWorking},
		{"Dev server is up on :5173; try the new tool [act]", true, core.GroupYourTurn},
	} {
		m := newMachine(summaryConfig("always"))
		m.Step(Observed{Obs: scene{activity: model.Working, since: 5}.obs(), At: at(6)})
		sh := done(false, "Started the build in the background.")
		sh.shell = true
		effs := m.Step(Observed{Obs: sh.obs(), At: at(10)})
		ss := of[StartSummary](effs)
		if s := session(t, published(t, effs)); !s.BackgroundShell || s.Group != core.GroupYourTurn || len(of[Notify](effs)) != 0 || len(ss) != 1 {
			t.Fatalf("%q: held for the summary: %+v %v", c.reply, s, effs)
		}
		if !strings.Contains(ss[0].Input, "background shell command") {
			t.Fatalf("input:\n%s", ss[0].Input)
		}
		effs = m.Step(SummaryDone{Key: ss[0].Key, Hash: ss[0].Hash, Text: c.reply, At: at(12)})
		s := session(t, published(t, effs))
		if (len(of[Notify](effs)) == 1) != c.notify || s.Group != c.group {
			t.Fatalf("%q: group %s, %v", c.reply, s.Group, effs)
		}
	}
}

// A turn that ends in front of the user (its pane visible) while its own
// background shell runs is never YOUR TURN, so it notifies no one; its
// summary is still made, on battery too, because the verdict decides
// whether it shows as WORKING or IDLE.
func TestSeenBackgroundShellTurnGetsAVerdict(t *testing.T) {
	for _, c := range []struct {
		reply   string
		group   core.Group
		battery bool
	}{
		{"Benchmarks running in the background; will report when done [wait]", core.GroupWorking, false},
		{"Benchmarks running in the background; will report when done [wait]", core.GroupWorking, true},
		{"Dev server is up on :5173; try the new tool [act]", core.GroupIdle, false},
	} {
		m := newMachine(summaryConfig("ac"))
		m.Step(Observed{Obs: scene{activity: model.Working, since: 5, visible: true, battery: c.battery}.obs(), At: at(6)})
		sh := done(false, "Started the benchmarks in the background.")
		sh.shell, sh.visible, sh.battery = true, true, c.battery
		effs := m.Step(Observed{Obs: sh.obs(), At: at(10)})
		ss := of[StartSummary](effs)
		if s := session(t, published(t, effs)); !s.BackgroundShell || s.Group != core.GroupIdle || len(ss) != 1 {
			t.Fatalf("%q battery=%v: seen, its summary is made: %+v %v", c.reply, c.battery, s, effs)
		}
		effs = m.Step(SummaryDone{Key: ss[0].Key, Hash: ss[0].Hash, Text: c.reply, At: at(12)})
		if s := session(t, published(t, effs)); len(of[Notify](effs)) != 0 || s.Group != c.group {
			t.Fatalf("%q battery=%v: group %s, %v", c.reply, c.battery, s.Group, effs)
		}
	}
	// Without a background shell, a seen turn end has nothing for a
	// verdict to decide: no summary.
	m := newMachine(summaryConfig("ac"))
	m.Step(Observed{Obs: scene{activity: model.Working, since: 5, visible: true}.obs(), At: at(6)})
	plain := done(false, "Done.")
	plain.visible = true
	if ss := of[StartSummary](m.Step(Observed{Obs: plain.obs(), At: at(10)})); len(ss) != 0 {
		t.Fatalf("seen, no background shell: %v", ss)
	}
}

// starts are the StartSummary effects that are working titles.
func titleJobs(effs []Effect) []StartSummary {
	var out []StartSummary
	for _, s := range of[StartSummary](effs) {
		if s.Title {
			out = append(out, s)
		}
	}
	return out
}

// A live conversation gets a working title from its recent prompts: after
// TitleFirstAfter prompts, then after every TitleEvery new ones. It
// replaces the agent's first-prompt title.
func TestWorkingTitle(t *testing.T) {
	m := newMachine(summaryConfig("always"))
	busy := func(n int) scene { return scene{activity: model.Working, since: n, prompts: n} }
	if j := titleJobs(m.Step(Observed{Obs: busy(2).obs(), At: at(20)})); len(j) != 0 {
		t.Fatalf("2 prompts: %v", j)
	}
	effs := m.Step(Observed{Obs: busy(3).obs(), At: at(21)})
	j := titleJobs(effs)
	if len(j) != 1 || j[0].SystemPrompt != TitlePrompt || !j[0].Basis.Equal(at(3)) ||
		!strings.Contains(j[0].Input, "Current title: Project onboarding") || !strings.Contains(j[0].Input, "3. prompt 3") {
		t.Fatalf("3 prompts: %+v", j)
	}
	effs = m.Step(SummaryDone{Key: j[0].Key, Hash: j[0].Hash, Text: "\"Sketch-mode text constraints.\"", At: at(22), Title: true, Basis: j[0].Basis})
	s := session(t, published(t, effs))
	if s.Title != "Sketch-mode text constraints" || s.TitleSource != "working" {
		t.Fatalf("title %q (%s)", s.Title, s.TitleSource)
	}
	if m.Memory().Titles["claude:s1"].Text != "Sketch-mode text constraints" {
		t.Fatal("not kept in memory")
	}
	// 4 new prompts: not yet; 5: again, from the working title.
	if j := titleJobs(m.Step(Observed{Obs: busy(7).obs(), At: at(30)})); len(j) != 0 {
		t.Fatalf("4 new prompts: %v", j)
	}
	j = titleJobs(m.Step(Observed{Obs: busy(8).obs(), At: at(31)}))
	if len(j) != 1 || !strings.Contains(j[0].Input, "Current title: Sketch-mode text constraints") {
		t.Fatalf("5 new prompts: %+v", j)
	}
	// A reply that is not a title keeps the current one, and waits for the
	// next TitleEvery prompts (no retry loop).
	effs = m.Step(SummaryDone{Key: j[0].Key, Hash: j[0].Hash, Text: "The latest prompts are about wiring up title generation for the dashboard and more.", At: at(32), Title: true, Basis: j[0].Basis})
	if s := session(t, published(t, effs)); s.Title != "Sketch-mode text constraints" {
		t.Fatalf("kept: %q", s.Title)
	}
	if j := titleJobs(m.Step(Observed{Obs: busy(8).obs(), At: at(33)})); len(j) != 0 {
		t.Fatalf("retried: %v", j)
	}
}

func TestNoWorkingTitleWhenTheUserTitledItOrSummariesAreOff(t *testing.T) {
	m := newMachine(summaryConfig("always"))
	m.Step(SetAlias{Key: "claude:s1", Value: "mine", At: at(1)})
	if j := titleJobs(m.Step(Observed{Obs: scene{activity: model.Working, since: 5, prompts: 8}.obs(), At: at(20)})); len(j) != 0 {
		t.Fatalf("alias: %v", j)
	}
	off := newMachine(summaryConfig("off"))
	if j := titleJobs(off.Step(Observed{Obs: scene{activity: model.Working, since: 5, prompts: 8}.obs(), At: at(20)})); len(j) != 0 {
		t.Fatalf("summaries off: %v", j)
	}
	// Not for a closed conversation.
	closed := newMachine(summaryConfig("always"))
	if j := titleJobs(closed.Step(Observed{Obs: scene{activity: model.Idle, since: 5, prompts: 8, ended: true}.obs(), At: at(20)})); len(j) != 0 {
		t.Fatalf("closed: %v", j)
	}
}

func TestCleanTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Sketch-mode text constraints":     "Sketch-mode text constraints",
		"\"Quoted title.\"":                "Quoted title",
		"**Bold**":                         "Bold",
		"Title\nwith an explanation after": "",
		"one two three four five six seven eight nine ten eleven": "",
		strings.Repeat("x", 81):                                   "",
		"":                                                        "",
	} {
		if got := cleanTitle(in); got != want {
			t.Errorf("%q → %q want %q", in, got, want)
		}
	}
}
