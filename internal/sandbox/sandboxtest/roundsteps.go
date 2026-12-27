package sandboxtest

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// roundStepsCases are the raw cases of the round's failed and repeated steps on
// a run's record ([sandbox.PendingRun.RoundSteps]).
var roundStepsCases = []struct {
	name string
	fn   func(*testing.T, sandbox.PendingStore, coord.SandboxRuns)
}{
	{"TheRoundsStepsRideTheParkAndTheResumeAndLeaveWithTheRound",
		testTheRoundsStepsRideTheParkAndTheResumeAndLeaveWithTheRound},
}

// THE ROUND'S STEPS RIDE THE PARK AND THE RESUME, AND LEAVE WITH THE ROUND. The
// two writes a collected job already makes put them on the run's record, each
// leaving what is there where it is handed none; a job carrying the round on
// keeps them, and a new round's first launch clears them.
//
// Mutations, each red: drop them from either write; clear them where a write is
// handed none, or on a job that carries the round on; keep them for a new round.
func testTheRoundsStepsRideTheParkAndTheResumeAndLeaveWithTheRound(t *testing.T, s sandbox.PendingStore,
	_ coord.SandboxRuns) {

	ctx := t.Context()
	const turn = "t-round-steps"
	round := mustLaunched(t, s, run(turn))
	steps := func(job string, calls ...string) *sandbox.RoundSteps {
		out := &sandbox.RoundSteps{Round: round, Job: job, Dropped: 2}
		for _, call := range calls {
			out.Steps = append(out.Steps, sandbox.KeptStep{Step: runstep.Step{Tool: "Bash", Call: call, Made: 3, Failed: 2,
				Worked: true, At: 7, Of: 9, First: "Exit code 1", Last: "FAIL a <0.1s> & more"}})
		}
		return out
	}
	holds := func(when string, want *sandbox.RoundSteps) {
		t.Helper()
		got, dropped := mustGet(t, s, turn).StepsOfRound()
		if want == nil {
			if got != nil || dropped != 0 || mustGet(t, s, turn).RoundSteps != nil {
				t.Errorf("%s the run holds %+v and %d dropped, want none", when, got, dropped)
			}
			return
		}
		same := slices.EqualFunc(got, want.Steps, func(s runstep.Step, kept sandbox.KeptStep) bool { return s == kept.Step })
		if !same || dropped != want.Dropped {
			t.Errorf("%s the run holds %+v and %d dropped, want %+v and %d", when, got, dropped, want.Steps, want.Dropped)
		}
	}
	park := func(held *sandbox.RoundSteps) {
		t.Helper()
		if err := s.MarkAwaiting(ctx, turn, sandbox.Clarification{AskedAt: time.Now().UTC(), Steps: held}); err != nil {
			t.Fatalf("MarkAwaiting: %v", err)
		}
	}
	holds("launched,", nil)
	first := steps(round, "go test ./a")
	park(first)
	holds("parked,", first)
	carried := run(turn)
	carried.Continues = true
	second := mustLaunched(t, s, carried)
	holds("carried on by another job,", first)
	park(nil)
	holds("parked with none handed,", first)

	third := mustLaunched(t, s, carried)
	mustClaim(t, s, turn)
	if ok, err := s.MarkResumeBegun(ctx, turn, second, sandbox.Fence{},
		sandbox.ResumeBegun{Carry: sandbox.ResumeCollects, Steps: steps(second, "of a job it left")}); err != nil || ok {
		t.Errorf("steps of a job the claim does not hold = %v, %v; want nothing written", ok, err)
	}
	holds("claimed,", first)
	both := steps(third, "go test ./a", "go vet ./...")
	// EACH CARRY IS SAID ONCE, so the write handed none says the other.
	for _, resumed := range []struct {
		carry  sandbox.ResumeCarry
		handed *sandbox.RoundSteps
	}{{sandbox.ResumeCollects, both}, {sandbox.ResumeCarriesOn, nil}} {
		if ok, err := s.MarkResumeBegun(ctx, turn, third, sandbox.Fence{},
			sandbox.ResumeBegun{Carry: resumed.carry, Steps: resumed.handed}); err != nil || !ok {
			t.Fatalf("MarkResumeBegun(%s) = %v, %v; want it written", resumed.carry, ok, err)
		}
		holds("resumed,", both)
	}
	mustLaunched(t, s, carried)
	holds("carried on after the resume,", both)
	mustLaunched(t, s, run(turn))
	holds("in a new round,", nil)
}
