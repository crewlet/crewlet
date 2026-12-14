package subagent

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
)

// AN ANSWER IS CARRIED WHOLE while the answers together fit, so a task waiting
// on two workers is never handed a fragment.
func TestDependencyAnswersAreWholeWithinTheBudget(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("finding ", 2000) // 16 KB, past the old per-answer cut
	deps := []Result{
		{ID: "a", Status: StatusOK, Text: big},
		{ID: "b", Status: StatusOK, Output: map[string]any{"files": []any{"x.go"}}},
	}
	got := withDependencies("do the thing", deps).Text
	if !strings.Contains(got, big) || !strings.Contains(got, `{"files":["x.go"]}`) {
		t.Fatal("an answer within the budget was not carried whole")
	}
	if strings.Contains(got, "left out here") {
		t.Fatal("an answer within the budget was elided")
	}
}

// PAST THE BUDGET, AN ANSWER OVER ITS SHARE KEEPS BOTH ENDS AND SAYS ITS MIDDLE
// WAS LEFT OUT, within its share; one under its share is still whole.
//
// Mutation: carry the over-share answer whole, or keep only its start, and a
// case goes red.
func TestAFanInPastTheBudgetIsElidedNotCut(t *testing.T) {
	t.Parallel()
	huge := "FIRST ROW\n" + strings.Repeat("row of results\n", 9000) + "LAST ROW" // ~135 KB
	deps := []Result{
		{ID: "wide", Status: StatusOK, Text: huge},
		{ID: "small", Status: StatusOK, Text: "three files changed"},
	}
	got := withDependencies("merge them", deps).Text
	if strings.Contains(got, huge) {
		t.Fatal("the over-share answer was carried whole")
	}
	for _, want := range []string{"FIRST ROW", "LAST ROW", "left out here", "three files changed"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	if len(got) > dependencyBudget+4<<10 {
		t.Errorf("the prompt is %d bytes, past the %d-byte budget", len(got), dependencyBudget)
	}
}

// A WORKER'S ERROR REACHES ITS PARENT WHOLE: the cause of a wrapped error is
// at its end, which is what a five-hundred-rune cut used to remove.
func TestAWorkersErrorIsNotCut(t *testing.T) {
	t.Parallel()
	cause := errors.New(strings.Repeat("wrapping context: ", 60) + "the real cause: model key not found")
	for _, err := range []error{cause, &toolloop.BudgetError{Scope: ScopeSubagent}} {
		_, msg := classify("", "", err)
		if msg != err.Error() {
			t.Errorf("classify changed the message: %q", msg)
		}
	}
}

// A WORKER'S SUBMISSION REACHES ITS READERS AS WRITTEN — the parent reading
// the call's answer and a task that waited on it — rather than as the six-byte
// escapes an HTML-safe encoder writes for `<`, `>` and `&`. A worker's answer
// is very often the code it was sent to read, and neither reader is a page a
// tag could close.
func TestAWorkersSubmissionReachesItsReadersAsWritten(t *testing.T) {
	t.Parallel()
	const quoted = `if a < b && c > d { return "<ok>" }`
	done := Result{ID: "a", Status: StatusOK, Output: map[string]any{"snippet": quoted}}
	for reader, text := range map[string]string{
		"the parent":       renderResults([]Result{done}),
		"a dependent task": done.Answer(),
	} {
		if !strings.Contains(text, `if a < b && c > d { return \"<ok>\" }`) ||
			strings.Contains(text, `\u003c`) || strings.Contains(text, `\u0026`) {
			t.Errorf("%s is shown %s, want the submission's own `<`, `>` and `&`",
				reader, text)
		}
		if strings.HasSuffix(text, "\n") {
			t.Errorf("%s is shown an answer ending in the encoder's newline: %q",
				reader, text)
		}
	}
}
