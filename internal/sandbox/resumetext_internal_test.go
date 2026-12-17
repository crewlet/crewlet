package sandbox

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A RUN THAT DID NOT SUCCEED SAYS WHY, even when it also wrote a report: the
// reviewer judges the run on this text, whether to send it back and what the
// requester still needs.
func TestARunsReportSaysWhyItDidNotSucceed(t *testing.T) {
	t.Parallel()
	failed := runReport(PendingRun{}, Result{
		Text:  "Outcome: partial — the migration is written, the tests were not run",
		Error: "the harness exited with status 137",
	})
	if !strings.Contains(failed, "did NOT fully succeed") ||
		!strings.Contains(failed, "Outcome: partial") ||
		!strings.Contains(failed, "Why it did not succeed: the harness exited with status 137") {
		t.Errorf("a failed run with a report reads:\n%s", failed)
	}

	// Said once: a reason that IS the report is not repeated as its own why.
	same := runReport(PendingRun{}, Result{Text: "ran out of turns", Error: "ran out of turns"})
	if strings.Count(same, "ran out of turns") != 1 {
		t.Errorf("a reason equal to the report was repeated:\n%s", same)
	}

	// A success carries no why, whatever an earlier stage left in Error.
	ok := runReport(PendingRun{}, Result{Success: true, Text: "Outcome: succeeded", Error: "a warning"})
	if strings.Contains(ok, "Why it did not succeed") {
		t.Errorf("a successful run was given a reason it failed:\n%s", ok)
	}

	// And a run with no report says its error.
	bare := runReport(PendingRun{}, Result{Error: "the harness produced no output"})
	if !strings.Contains(bare, "Error: the harness produced no output") {
		t.Errorf("a run with only an error reads:\n%s", bare)
	}
}

// A RUN'S REPORT IS ITS OWN ACCOUNT, addressed to nobody: the run was the
// executor, so an instruction to "continue the task" would be read by the
// reviewer as the executor's own claim and filed on the work item as what the
// turn did.
func TestARunsReportInstructsNobody(t *testing.T) {
	t.Parallel()
	got := runReport(PendingRun{}, Result{Success: true, Text: "Outcome: succeeded",
		DeliveredRefs: []string{"pr/42"}})
	if !strings.HasPrefix(got, "The executor's run succeeded.") ||
		!strings.Contains(got, "Delivered: pr/42") || !strings.Contains(got, "Outcome: succeeded") {
		t.Errorf("the report reads:\n%s", got)
	}
	for _, instruction := range []string{"Continue the task", "do NOT redo", "report the outcome"} {
		if strings.Contains(got, instruction) {
			t.Errorf("the report instructs its reader (%q):\n%s", instruction, got)
		}
	}
}

// A RUN WHOSE SUB-AGENT WAS CUT SAYS ITS REPORT IS NOT ITS WHOLE WORK, success
// or not, so the reviewer and the turn never read its answer as complete; one
// whose sub-agents' ends are unknown says that; the launch's record carries the
// mark; and a box nobody read leaves its sub-agents' ends unknown.
//
// Mutation: drop the report's line, the record's field or the unread box's
// mark, and a check goes red.
func TestARunWhoseSubAgentWasCutSaysItsReportIsNotItsWholeWork(t *testing.T) {
	t.Parallel()
	for gap, words := range map[types.SubagentGap]string{types.SubagentCut: subagentCutWords,
		types.SubagentUnknown: subagentUnknownWords} {
		got := runReport(PendingRun{}, Result{Success: true, Text: "Outcome: succeeded", SubagentGap: gap})
		if !strings.HasPrefix(got, "The executor's run succeeded.\n"+words+"\n") {
			t.Errorf("a %s run's report reads:\n%s", gap, got)
		}
		if rec := collectedRecord(PendingRun{}, LaunchRecord{}, Result{SubagentGap: gap}, 0, time.Time{}); rec.SubagentGap != gap {
			t.Errorf("a %s run's record carries %q", gap, rec.SubagentGap)
		}
	}
	whole := runReport(PendingRun{}, Result{Success: true, Text: "Outcome: succeeded"})
	if strings.Contains(whole, subagentCutWords) || strings.Contains(whole, subagentUnknownWords) {
		t.Errorf("a run whose sub-agents finished reads:\n%s", whole)
	}
	if got := unreadSpend(Result{}, types.SpendWhyBoxLost).SubagentGap; got != types.SubagentUnknown {
		t.Errorf("a box nobody read leaves its sub-agents %q", got)
	}
	// Mutation: keep the verdict of a gap read before, and this goes red.
	if got := unreadSpend(Result{SpendGapExpected: true}, types.SpendWhyStopUnread); got.SpendGapExpected {
		t.Error("a box nobody read is expected to have spent what nobody read")
	}
}
