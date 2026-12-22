package llm_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm"
)

// A WINDOW IS JUDGED THE SAME BY ITS RESET INSTANT AND BY THE TIME IT HAS LEFT:
// At and AtLeft share one rule, so a reader on its own clock (the balancer)
// and one judging another node's row from its stamp (the Models page, the
// Fleets view) agree. A window with nothing left has turned over, ok with
// its use unknown; one with time left keeps its state, read as a warning from
// llm.LimitWarnAt; and one whose turnover nobody said never turns over.
//
// Mutation: turn a window over with time still left, or keep one whose time
// ran out, or turn over a window with no reset said, and this is red.
func TestAWindowIsJudgedTheSameByItsResetAndByTheTimeItHasLeft(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	used := 0.85
	for _, c := range []struct {
		name  string
		state llm.LimitState
		left  time.Duration
		known bool
		want  llm.LimitState
		used  bool
	}{
		{"a reached window with a second left", llm.LimitReached, time.Second, true, llm.LimitReached, true},
		{"a reached window with nothing left", llm.LimitReached, 0, true, llm.LimitOK, false},
		{"a reached window past its reset", llm.LimitReached, -time.Minute, true, llm.LimitOK, false},
		{"an ok window used past the warning line", llm.LimitOK, time.Hour, true, llm.LimitWarning, true},
		{"a reached window with no reset said", llm.LimitReached, 0, false, llm.LimitReached, true},
	} {
		r := llm.LimitReading{Window: llm.LimitSession, State: c.state, Used: &used}
		got := r.AtLeft(c.left, c.known)
		if got.State != c.want || (got.Used != nil) != c.used {
			t.Errorf("%s: AtLeft read %s used %v, want %s (use known %v)", c.name, got.State, got.Used, c.want, c.used)
		}
		if c.known {
			r.ResetsAt = now.Add(c.left)
		}
		if at := r.At(now); at.State != got.State || (at.Used != nil) != (got.Used != nil) {
			t.Errorf("%s: At read %s where AtLeft read %s", c.name, at.State, got.State)
		}
	}
}

// A SIT-OUT IS THE WINDOW ITS OWN REPORT NAMED, whatever that name is: the vendor's
// name for a model's window need not be the model's, so the model an entry runs
// says which window it sits out only where the report named none.
//
// Mutation: tell a model's window by the entry's model alone, or drop the report's
// name, and this is red.
func TestASitOutIsTheWindowItsReportNamed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		window  llm.LimitWindow
		models  string
		sitting llm.LimitWindow
		of      string
		entry   string
		want    bool
	}{
		{"the plan's week, sat out", llm.LimitWeekly, "", llm.LimitWeekly, "", "claude-opus-5-6", true},
		{"the session while the week is sat out", llm.LimitSession, "", llm.LimitWeekly, "", "claude-opus-5-6", false},
		{"a window named nothing like the model", llm.LimitModel, "overage included", llm.LimitModel,
			"overage included", "claude-fable-5-2", true},
		{"another model's window beside a named one", llm.LimitModel, "fable", llm.LimitModel,
			"overage included", "claude-fable-5-2", false},
		{"no name, and the model's own window", llm.LimitModel, "opus", llm.LimitModel, "", "claude-opus-5-6", true},
		{"no name, and another model's window", llm.LimitModel, "sonnet", llm.LimitModel, "", "claude-opus-5-6", false},
		{"no name on either side", llm.LimitModel, "", llm.LimitModel, "", "claude-opus-5-6", false},
	} {
		r := llm.LimitReading{Window: c.window, Model: c.models}
		if got := r.SitsOut(c.sitting, c.of, c.entry); got != c.want {
			t.Errorf("%s: SitsOut = %v, want %v", c.name, got, c.want)
		}
	}
}
