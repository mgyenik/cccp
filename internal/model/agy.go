package model

import "time"

// AgyConversation is one row of agy's conversation_summaries table.
type AgyConversation struct {
	ID           string
	Title        string
	Preview      string
	Workspaces   []string // absolute paths
	LastModified time.Time
	// Parent is the conversation that started this one as a subagent
	// (parent_conversation_id; "" for a conversation of its own). A
	// subagent runs inside its parent's agy process, so its hooks report
	// the parent's process and pane, and its reports go to the parent.
	Parent string
}

// AgyExecution is how an agy conversation's latest execution (the agent's
// run on one prompt) ended, from agy's own database (agydb.Executions).
type AgyExecution struct {
	Known    bool
	Reason   int // ExecutorTerminationReason
	LastStep int // the execution's last step index (transcript step_index)
	// PrevKnown: PrevLastStep is the last step of the execution before
	// this one, -1 when this one is the first. Where an execution begins
	// says who started it (AgyAutoTurn).
	PrevKnown    bool
	PrevLastStep int
}

// AgyAutoTurn reports whether agy started the conversation's latest
// execution itself: no step of it is the user's input. agy runs one on its
// own when a background task finishes or another conversation (a
// subagent) sends a message; the execution's first step is then that
// message, a SYSTEM_MESSAGE, instead of a USER_INPUT. The user can type
// into a running execution, which makes it theirs. Measured on 663
// executions of 30 conversations (agy 1.4.12 to 1.5.x): every one began
// with a USER_INPUT (506) or a delivered message (132 from a task, 25 from
// a conversation), and 6 had the user's input later in them.
//
// The latest execution is the recorded one when the transcript has no step
// after it (it ended), else a newer one not yet recorded (it runs, or its
// row is not written yet). Without agy's record it is not known to be
// automatic.
func AgyAutoTurn(t AgyMeta, ex AgyExecution) bool {
	if !ex.Known {
		return false
	}
	start := ex.LastStep + 1
	if t.LastStepIndex <= ex.LastStep {
		if !ex.PrevKnown {
			return false
		}
		start = ex.PrevLastStep + 1
	}
	return t.LastUserInputStep < start
}

// agy's ExecutorTerminationReason values cccp acts on.
const (
	AgyUserCanceled = 2
	AgyNoToolCall   = 4
)
