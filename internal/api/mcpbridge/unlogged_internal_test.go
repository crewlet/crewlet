package mcpbridge

import (
	"strings"
	"testing"
)

// EVERY ANSWER TO A CALL THE BRIDGE MAY LOG NOWHERE SAYS IT WAS NOT RUN, in the words
// the readers of a session's record tell such a call by (internal/sandbox/executor's
// grokUnrunCall): counted as logged, it would date a message's read too early.
//
// Mutation: word one of them another way.
func TestEveryUnloggedAnswerSaysTheCallWasNotRun(t *testing.T) {
	t.Parallel()
	for name, note := range map[string]string{"closing": closingNote, "ended": endedNote, "stopped": stoppedNote,
		"not recorded": unrecordedNote, "not run": unrunNote, "asks full": parksFullNote, "calls full": callsFullNote} {
		if !strings.Contains(note, "was not run") {
			t.Errorf("the %s answer is %q, want it to say the call was not run", name, note)
		}
	}
}
