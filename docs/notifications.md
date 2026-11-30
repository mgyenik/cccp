# Notifications: which turn ends need you

Status: built 2026-11-05, after correlating the daemon's notification log
with transcripts.

## What was wrong

Two complaints: notifications showing a previous turn's text, and
notifications when there was nothing to do.

**Stale text: two causes.**

* A session's one-line summary is generated after its turn ends (a few
  seconds of `claude -p`), but it was attached to the session whatever turn
  it had been written for. The notification fires as the turn ends, so it
  carried the previous turn's summary, and the cockpit showed that summary
  until the new one arrived.
* When background work reports, Claude Code feeds the report to the agent as
  a prompt (`<task-notification>…`, or `Another Claude session sent a
  message:` for a subagent's hand-back), and `UserPromptSubmit` fires for it.
  cccp recorded that as the user's last prompt: shown in the cockpit and fed
  to the summarizer.

**Notifications with nothing to do.** Every turn end (`Stop`) counted as
YOUR TURN, including the turns Claude Code starts on its own to take in a
background task's or subagent's report. In a session running several
agents these come every few minutes, and nearly all of them are progress
reports ("the agent is waiting on its sub-agent"). In one evening's log,
the three notifications within 74 seconds were all such turns.

## Telling the turns apart

The transcript records who started each turn: `turnOrigin` (`human`,
`task_notification`, `peer`) and `promptSource` (`typed`,
`suggestion_accepted`, `system`), on the entry that starts it (a subagent's
hand-back is a meta entry). Older entries carry neither; there a task
notification is recognised by its text. Claude Code's `last-prompt` entries
hold only what the user typed (8,165 of 8,165 checked), and the hook payload
carries only the prompt text (no origin field, 2.1.318), so the hook state
skips automatic prompts by their text.

Whether a report is the *last* one (all background work done) cannot be
derived: counting tasks launched minus tasks reported finished never
reached zero over two days of a busy session, even when the agent said
"nothing to act on".

## Rule

* A turn the user started notifies at once, as before.
* A turn Claude Code started (`Session.AutoTurn`) waits for its summary, and
  notifies only if the summary's verdict is `act`: the assistant's last
  message asks a question, wants a decision or approval, tells the user to do
  something, or says new work is ready to try. `wait` (progress, agents
  still running, what the assistant will do next) does not notify; the
  session still shows YOUR TURN in the cockpit and the status line.
* A turn that ends while a background shell command it started still runs
  (`Session.BackgroundShell`) is judged the same way, because it may be a
  build it is waiting on, or a server it left running for the user. On
  `wait` it stays in WORKING, shown as `background shell · …`, also once
  you have looked at it (until 2026-11-30 a seen one fell to IDLE); on `act` it
  is YOUR TURN and notifies. A turn that ends in front of you (its pane
  visible) is never YOUR TURN, but its summary is made all the same: the
  verdict still decides WORKING or IDLE (until 2026-11-30 summaries were
  made only for NEEDS YOU and YOUR TURN, so such a session stayed IDLE
  while its background shell ran). Claude Code's registry says so: status
  `shell` is idle at the prompt with a `local_bash` task unfinished
  (2.1.318). Background subagents do not change that status (it stays
  `idle`); their reports are automatic turns.
* A registry status cccp does not know never overrides the hooks' state
  (before `shell` was known, such sessions showed as UNKNOWN).
* It notifies anyway when no verdict can come: summaries off, no message
  to summarise, the summary failed, summaries paused, or no answer within
  2 minutes.
* On battery, `summaries = "ac"` still makes the summaries whose verdict
  decides something (`Session.VerdictDecides`): a notification waiting on
  it (an automatic turn's, or one that left background work running), or
  a turn end with its background shell running, seen or not; no others (2026-11-29: before, every such turn end
  notified on battery, progress reports included; the laptop going on
  battery at 02:59 turned an agy session's next "rebuilding and running
  rungs 5, 3 and 6 now" into a notification).
* A permission prompt or question during an automatic turn (NEEDS YOU)
  notifies at once.
* A summary is shown only for the state it was written for (keyed by the
  hash of its input).

Each decision is logged with its text: `notify KEY (GROUP, LOCATION): TITLE —
BODY`, `not notifying (background work, nothing to do) …`, or `not notifying
(pane visible) …` (once per state, so every attention state leaves a line)
(`journalctl --user -u cccp`).

## agy (2026-11-28)

The same complaint from agy sessions: notifications when there was nothing
to do, nearly always just after the agent finished running something. Over
three days of the daemon's log, the notifications for one agy session were
mostly of two kinds, neither the user's turn:

* **Turns agy started itself.** When a background task the agent started
  (`run_command` sent to the background, `task-NNN`) finishes, or another
  conversation sends a message, agy runs the agent again on its own. The
  turn ends with a `Stop` like any other, and cccp treated every agy `Stop`
  as a turn the user started: "waiting for `task-940` to finish" notified
  at once. Fixed as for Claude Code: such a turn is an automatic turn
  (`Session.AutoTurn`), and notifies only on the summary's `act`.
* **Subagents.** An agy subagent is a conversation of its own that runs
  inside its parent's agy process, so its hooks carry the parent's process
  and pane (`TMUX_PANE` is inherited). cccp keeps one session per process,
  the one with the latest hook event (for `/clear`), so each subagent took
  the parent's pane over while it ran, the parent was shown closed, and the
  subagent's `Stop` ("reported to the parent agent") was YOUR TURN in the
  parent's pane. Its report reaches the parent, which takes it in an
  automatic turn of its own. Fixed: a subagent (agy's conversation summary
  names a `parent_conversation_id`) is part of its parent, not a session,
  as Claude Code's subagents are.

**Telling them apart.** agy's hooks carry no origin (`PreInvocation` has
`invocationNum` and `initialNumSteps`; its `lastUserInput` is the user's
last input whatever started the execution, so it also made an automatic
execution look like a new prompt; fixed). The transcript does: an
execution the user started begins with a `USER_INPUT` step; one agy started
begins with the delivered message, a `SYSTEM_MESSAGE` reading `[Message] …
sender=<conversation>/task-NNN` (a task) or `sender=<conversation>` (a
conversation). Executions are delimited by agy's `executor_metadata` rows
(docs/agy-hooks.md, Interrupts): the latest began just after the previous
row's last step. Over 663 executions of 30 conversations, every one began
with one of the two: 506 with the user's input, 132 with a task's message,
25 with a conversation's. In 6 the user typed while it ran; those count as
the user's (they were there). So an execution is automatic when no step of
it is a `USER_INPUT` (`model.AgyAutoTurn`). Without agy's record (an older
agy, an unreadable database) a turn is taken as the user's, and notifies.

The parent link (`parent_conversation_id`, with `nesting_depth` 1 and
`agent_name` `self` or `research`) matched the transcripts for all 30
conversations: the 13 with a parent are exactly those whose first step is a
message from another conversation. The summary table's
`last_user_input_step_index` disagreed with the transcripts in 6 of 30, so
cccp reads the user's input from the transcript.

### Round two (2026-11-29)

After that fix, six agy notifications in a day: three were real (a
question, "awaiting your review", a decision), three were not:

* **A turn the user started that ended with background work running**
  ("kicked off the sweep … waiting for those to report back"). For Claude
  Code this is the background shell rule above; agy had none. agy keeps
  `not_fully_idle` in its conversation summary while a background command
  or a subagent the conversation started still runs (docs/agy-hooks.md,
  "Run status"); cccp now reads it as `Session.BackgroundShell`, shown as
  `background work · …` in WORKING on `wait`.
* **A summary with no verdict.** The summarizer once answered with a
  sentence about the assistant's message ("The assistant's last message
  says it's running measurements and waiting …"), and the line with the
  verdict, if any, after it. cccp read only the first line, found no
  verdict, and notified. It now takes the last line that ends with a
  verdict, and logs a live summary that has none (`summary for KEY has no
  verdict: …`), with the reply. The same input, run 24 times through cccp's
  summarizer command, gave a one-line `[wait]` every time: the miss is
  rare, and cccp does not record the replies it gets, so its form is
  inferred from what was stored.
* **The same turn, notified again 27 s later**, mid-execution: the next
  execution's first model call ran for 56 s, and cccp, deciding from the
  transcript whether one ran, took it for over after 10 s quiet. It now
  asks agy's run status (docs/agy-hooks.md).

## Measurement

The verdict is a model's judgment, so it was measured: the 35 automatic
turns among one session's 48 most recent turn ends, each labelled by hand
from its full text (act: asks, wants a decision, or has something ready to
try; 8 of them), run through cccp's own summarizer input and command.

| Prompt | Model | progress reports silenced | asks notified |
|---|---|---|---|
| verdict first ("act: …"), with the user's last prompt | haiku | 4 of 27 | 5 of 8 |
| verdict first, without the stale prompt, criteria spelled out | haiku | 19 of 27 | 7 of 8 |
| **verdict last ("… [act]"), same input** | **haiku** | **26 of 27** | **7 of 8** |
| verdict first, same input | sonnet | 27 of 27 | 5 of 8 |

What changed the result:

* **The user's last prompt misled it.** In an automatic turn it can be hours
  old; the summarizer answered it ("decide whether to restart the stuck
  agent", turn after turn) instead of the report. An automatic turn's input
  leaves it out and says the turn answered a background report.
* **The verdict written first contradicted the line written after it**
  ("act: none needed; …"). Asked for at the end of the line, after the line
  is written, it agreed with it.
* **A long message was cut**: the input kept the message's last 2,500 bytes
  and one ask was at its start; it keeps 6,000 now.

Limits of this measurement: one session, labels by one reader, one run of a
non-deterministic model. The remaining miss was a "reload to try it" at the
start of a long message; the remaining false alarm read "ready for me to
review" as the user's task. A missed ask is never lost: the session stays in
YOUR TURN in the cockpit.
