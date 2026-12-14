package sandbox

import (
	"testing"
)

// bridgedSpend is a bridge session's running total, every figure distinct.
var bridgedSpend = EngineSpend{
	Aux:     AuxTokens{Input: 1200, Output: 90, CacheRead: 400, CacheWrite: 30},
	Workers: 2, WorkerInput: 6000, WorkerOutput: 500,
}

// bridgedRig is a coordinator rig with a job whose bridged calls already cost
// the engine [bridgedSpend].
func bridgedRig(t *testing.T, turnID string) *coordRig {
	t.Helper()
	rig := newCoordRig(t)
	launched := rig.launch(turnID)
	rig.coordinator.countRun("swe", StatusRunning)
	if recorded, err := rig.pending.AppendBridgeCall(t.Context(), turnID, BridgeAppend{
		Launch: launched.LaunchID, Call: BridgeCall{Name: "lookup_colleague"}, Spent: bridgedSpend,
	}); err != nil || !recorded {
		t.Fatalf("AppendBridgeCall = %v, %v", recorded, err)
	}
	return rig
}

// WHAT THE ENGINE SPENT ON A JOB BETWEEN SEGMENTS REACHES THE RESUME THAT PAYS
// FOR IT. A run's calls through the tool bridge after its segment ended have
// no segment's tally to add to, so they ride the resume request: the resuming
// segment's charge to the turn's work item is the only one that can include
// them (ADR-0022).
//
// Mutation: drop the bridged spend from the request, and the resume carries
// less than the job cost.
func TestACompletionsResumeCarriesWhatTheEngineSpentOnTheJob(t *testing.T) {
	t.Parallel()
	rig := bridgedRig(t, "t1")
	rig.runner.Finish(Result{Success: true, Text: lines("report", 7000),
		InputTokens: 900, OutputTokens: 200})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 {
		t.Fatalf("resumed %d times, want 1", len(calls))
	}
	if calls[0].Engine != bridgedSpend {
		t.Fatalf("the resume carries engine spend %+v, want the bridged calls' %+v",
			calls[0].Engine, bridgedSpend)
	}
	if calls[0].InputTokens != 900 || calls[0].OutputTokens != 200 {
		t.Fatalf("the job's own tokens moved: %d/%d", calls[0].InputTokens, calls[0].OutputTokens)
	}
}

// A PARKED JOB'S ENGINE SPEND IS PAID BY THE ANSWER'S RESUME. The completion
// that parks resumes nothing, and the answer's resume (days later, perhaps on
// another node) collects nothing, so the answer's resume reads the job's
// bridged spend off the job's own record.
//
// Mutation: leave the bridged spend off the answer's request, and the answer's
// resume carries less than the job cost.
func TestAParkedJobsEngineSpendReachesTheAnswersResume(t *testing.T) {
	t.Parallel()
	rig := bridgedRig(t, "asks")
	rig.ask("asks", whichBranch())
	rig.runner.Finish(Result{Text: lines("report", 7000), InputTokens: 700, OutputTokens: 80})

	payload, ev := rig.completion("asks")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := len(rig.resumer.calls()); got != 0 {
		t.Fatalf("a job that asked a question resumed %d times before any answer", got)
	}

	disposition, err := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", nil))
	if err != nil || disposition != AnswerConsumed {
		t.Fatalf("TryResumeFromAnswer = %q, %v", disposition, err)
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 || calls[0].Engine != bridgedSpend {
		t.Fatalf("the answer's resume carries %+v, want engine spend %+v", calls, bridgedSpend)
	}
}
