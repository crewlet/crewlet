package sandbox

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
)

// THE ANSWER'S VERDICT IS THE LAUNCH'S, WHATEVER ITS BOX HOLDS AT OVER
// (ADR-2865). A failed answer keeps its error and kind though the box reports a
// success once the passes ended; a report the passes changed is left out, said
// so, and never shown as what the turn was answered with; and the record names
// what the run pushed.
//
// Mutation: judge the record by the box's read at OVER, keep the changed text, or
// read no pushes there, and a case goes red.
func TestTheAnswersVerdictIsTheLaunchsWhateverItsBoxHoldsAtOver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		answer   Result
		over     Result
		failed   bool
		response string
		notes    string
	}{
		{name: "a failed answer over a box that reads well",
			answer: Result{Error: "the model refused", Text: "half", InputTokens: 100},
			over:   Result{Success: true, Text: "half", InputTokens: 150},
			failed: true, response: "half"},
		{name: "a good answer over a box that reads failed",
			answer:   Result{Success: true, Text: "fixed it", InputTokens: 100},
			over:     Result{Error: "past its cap", ErrorKind: types.ExecutorErrorTurnCapExceeded, Text: "fixed it", InputTokens: 150},
			response: "fixed it"},
		{name: "a report the passes wrote over",
			answer: Result{Success: true, Text: "fixed it", InputTokens: 100},
			over:   Result{Success: true, Text: "a memory of it", InputTokens: 150},
			notes:  reportElsewhere},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			run := answeredAndFinishing(t, rig, tc.answer)
			rig.pushes.answer([]PushedRef{{Repo: "app", Ref: "refs/heads/fix", New: oidA, Pushes: 1}}, 0, nil)
			passesOver(t, rig, run, PassDone, "", tc.over)
			recs := rig.collected()
			if len(recs) != 1 {
				t.Fatalf("published %+v, want one record", recs)
			}
			rec := recs[0]
			if rec.Failed != tc.failed || (rec.Error != "") != tc.failed || (rec.ErrorKind != "") != tc.failed ||
				(tc.failed && !strings.Contains(rec.Error, tc.answer.Error)) {
				t.Fatalf("the record reads failed %v, %q (%q); want the answer's own verdict", rec.Failed, rec.Error,
					rec.ErrorKind)
			}
			if rec.Response != tc.response || rec.Notes != tc.notes {
				t.Fatalf("the record holds %q, noting %q; want %q, noting %q", rec.Response, rec.Notes, tc.response,
					tc.notes)
			}
			if rec.TotalTokens != 150 || len(rec.PushedRefs) != 1 {
				t.Fatalf("the record holds %d tokens and pushes %+v, want the job's 150 and its one push",
					rec.TotalTokens, rec.PushedRefs)
			}
		})
	}
}

// PASSES CUT BEFORE THE ANSWER WAS READ LEAVE IT A GOOD ONE (ADR-2865): a cut
// recorded while the completion is unclaimed has the claim take the passes whole,
// its read asking the job to end; the turn resumes on the answer it gave.
//
// Mutation: read the request that ended the passes as the run's end, and the turn
// resumes on a failure.
func TestPassesCutBeforeTheAnswerWasReadLeaveItAGoodOne(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := inItsPasses(t, rig)
	rig.runner.EndsAs(Result{Success: true, Text: "fixed it", InputTokens: 100, OutputTokens: 10,
		ScriptFinished: true})
	if won, err := rig.pending.EndPasses(t.Context(), "t1", run.LaunchID, PassCut, passesPastTurnCap); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	if err := rig.complete("t1"); err != nil {
		t.Fatalf("the completion: %v", err)
	}
	if rig.runner.Asks() == 0 {
		t.Fatal("the premise: the job was never asked to end its passes")
	}
	resumed := rig.resumer.calls()
	if len(resumed) != 1 || !resumed[0].Ended.Success || resumed[0].Ended.Text != "fixed it" {
		t.Fatalf("the turn resumed on %+v, want once, on its good answer", resumed)
	}
	if recs := rig.collected(); len(recs) != 1 || recs[0].Failed || recs[0].TotalTokens != 110 {
		t.Fatalf("published %+v, want one record of 110 tokens, not failed", recs)
	}
}

// WHY A BOX'S RECORD OF ITS PASSES WAS UNREAD IS HELD TO A LINE on the launch's
// record: it can quote the box's file, which the run's agent can write.
//
// Mutation: carry the reason as it came, and it goes red.
func TestWhyThePassesWereUnreadIsBounded(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := answeredAndFinishing(t, rig, Result{Success: true, Text: "fixed it", InputTokens: 100})
	passesOver(t, rig, run, PassDone, "", Result{Success: true, Text: "fixed it", InputTokens: 150,
		Passes: &PassReport{Unread: strings.Repeat("9", 20*PassWhyMax)}})
	recs := rig.collected()
	if len(recs) != 1 || recs[0].PassesUnread == "" || len(recs[0].PassesUnread) > PassWhyMax {
		t.Fatalf("published %+v, want one record whose reason fits in %d bytes", recs, PassWhyMax)
	}
}
