package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT ENDS A SEAT'S OTHER HOLDS ENDS A FAILED RESUME'S WAIT TOO: a person
// resuming the seat, and a published company, each resume a job whose next
// attempt was an hour off, at once.
//
// Mutation: signal [sandbox.ResumeFailing] from only one of the two, and the
// other's job waits out its hour.
func TestAFailedResumeIsTriedAgainOnceAPersonOrARevisionMayHaveCuredIt(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, e *Engine){
		"a person resumes the seat": func(t *testing.T, e *Engine) {
			seat := seatIn(t, e, "swe")
			p := pauseSeat(t, e.backends.Fleet, seat, false)
			eventually(t, "this node to read the pause", func() bool {
				_, paused, _ := e.pauseOf(seat)
				return paused
			})
			if lifted, err := e.backends.Fleet.DeleteSeatPause(t.Context(), seat, p.Version); err != nil || !lifted {
				t.Fatalf("DeleteSeatPause = (%v, %v)", lifted, err)
			}
		},
		"a company is published": func(t *testing.T, e *Engine) {
			e.followCompany(t.Context(), e.Company())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDrainRig(t)
			e := r.start(t)
			stopWaiter(e)
			r.seedRun(t, e, "t1")
			pending, row := e.sandbox.Load().pending, r.run(t, e, "t1")
			claimed, won, err := pending.ClaimForResume(t.Context(), row.TurnID,
				sandbox.Tail{Launch: row.LaunchID, From: []string{sandbox.StatusRunning}}, leaseOf(row))
			if err != nil || !won {
				t.Fatalf("ClaimForResume = %v, %v", won, err)
			}
			if released, err := pending.ReleaseClaim(t.Context(), row.TurnID, sandbox.Release{Launch: row.LaunchID,
				To: claimed.ClaimedFrom, Fence: leaseOf(row), Collected: true, CollectedAt: time.Now().UTC(),
				ResumeBackedOff: true, Hold: &sandbox.Refusal{Condition: sandbox.ResumeFailing,
					Until: e.FleetTime().DeadlineIn(time.Hour)}}); err != nil || !released {
				t.Fatalf("ReleaseClaim = %v, %v", released, err)
			}
			if r.settled(t, e, "t1") {
				t.Fatal("the premise: the job is over before anything changed")
			}
			r.runner.Finish(sandbox.Result{Success: true, Text: "fixed the flaky test"})
			change(t, e)
			eventually(t, "the job to be resumed", func() bool { return r.settled(t, e, "t1") })
		})
	}
}
