package duty_test

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// observingDeep is an investigation that observes what it holds again.
type observingDeep struct{ observed []advisor.Observation }

func (observingDeep) Assigned() bool { return true }

func (d observingDeep) Deep(context.Context, time.Time, []advisor.Stored, []advisor.Stored,
	duty.DeepIO) (duty.ModelRun, error) {
	return duty.ModelRun{Observations: d.observed, Summary: map[string]any{"status": "done"}, Concluded: true}, nil
}

// EVERY PASS JUDGES AN APPLIED FIX'S EFFECT CHECK ON THE FLEET'S TIME, never
// the holder's own clock: a holder two hours ahead of the fleet finds neither
// fix ineffective whose check is still an hour off on the fleet's time, in the
// press's checks or in its investigation, and both once the check has passed.
//
// Mutation: judge either pass on the holder's own clock, and its fix is found
// ineffective an hour early.
func TestEveryPassJudgesTheEffectCheckOnTheFleetsTime(t *testing.T) {
	t.Parallel()
	applied := func(id string, class advisor.Class, source advisor.Source) (advisor.Stored, advisor.Observation) {
		s := openFinding(t, id, advisor.SeverityCosts, "dev", start)
		s.Observation.Finding.Class, s.Observation.Finding.Source = class, source
		s.State, s.EffectDueAt = advisor.StateApplied, fleettime.StoredDeadline(start.Add(-time.Hour))
		return s, s.Observation
	}
	for _, c := range []struct {
		label string
		ahead time.Duration
		want  int
	}{{"an hour before the check", 2 * time.Hour, 0}, {"once the check passed", 0, 2}} {
		rule, ruleSeen := applied("rule", advisor.ClassRoundCap, advisor.SourceEvidence)
		model, modelSeen := applied("model", advisor.ClassModel, advisor.SourceModel)
		l := &fakeLog{live: []advisor.Stored{rule, model},
			requested: []duty.Request{{Run: "pressed", By: "owner", Kind: advisordomain.RunKindDeep}}}
		c0 := &clock{now: start}
		d := newDuty(l, &fakeReader{signature: "r1", observed: []advisor.Observation{ruleSeen}}, nil, c0)
		ahead := c.ahead
		d.Fleet = fleettime.New(c0.Now, func() (time.Duration, time.Duration, bool) { return ahead, time.Second, true })
		d.Deep = observingDeep{observed: []advisor.Observation{modelSeen}}
		d.Claim = func(context.Context) (bool, error) { return true, nil }
		step(t, d)
		d.WaitDeep()
		found := 0
		for _, tr := range l.recorded {
			if tr.Step == advisor.StepIneffective {
				found++
			}
		}
		if found != c.want {
			t.Errorf("%s on the fleet's time: %d fixes found ineffective, want %d (recorded %+v)",
				c.label, found, c.want, l.recorded)
		}
	}
}
