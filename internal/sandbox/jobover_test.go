package sandbox

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// overSpy is every job a coordinator said is over
// ([CoordinatorOptions.JobOver]), in order.
type overSpy struct {
	mu   sync.Mutex
	jobs []string
}

func (s *overSpy) over(runID, launchID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = append(s.jobs, runID+"/"+launchID)
}

func (s *overSpy) said() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.jobs)
}

// limited is a coordinator rig whose seat may start no turn, at its models'
// limit, for as long as refusing says so.
func limited(t *testing.T) (rig *coordRig, over *overSpy, refusing *bool) {
	t.Helper()
	over, refusing = &overSpy{}, new(bool)
	*refusing = true
	rig = newCoordRigWith(t, func(o *CoordinatorOptions) {
		o.JobOver = over.over
		o.Gate = func(ctx context.Context, _, _ string, _ ResumeRoute) (context.Context, func(), error) {
			if *refusing {
				return nil, nil, &TurnRefused{Refusal: Refusal{Condition: conditionLimit,
					Reason: "every model of the seat's chain is at its usage limit"}}
			}
			return ctx, func() {}, nil
		}
	})
	return rig, over, refusing
}

// heard is the newest announcement the rig's waiter routed to the seat, and how
// many completions it put on the event stream.
func (r *coordRig) heard(t *testing.T) (*events.Event, types.ExecutorFinished, int) {
	t.Helper()
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	var newest *events.Event
	public := 0
	for _, p := range r.queue.published {
		switch p.topic {
		case topics.Event(types.ExecutorFinished{}.EventType()):
			public++
		case controlSubject(sweID):
			newest = p.event
		}
	}
	if newest == nil {
		t.Fatal("nothing was announced to the seat")
	}
	return newest, *newest.Data.(*types.ExecutorFinished), public
}

// A JOB'S END IS SAID BEFORE ITS TURN IS ASKED TO GO ON, so what serves the job's
// box closes whatever becomes of the completion, and a completion refused then is
// collected later, with the whole of what the job reported.
//
// Mutation: say it as the completion is claimed, and the refused job's end is said
// to nobody.
func TestAJobsEndIsSaidBeforeItsTurnIsAskedToGoOn(t *testing.T) {
	t.Parallel()
	rig, over, refusing := limited(t)
	run := rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "shipped it", InputTokens: 1200, OutputTokens: 90,
		DeliveredRefs: []string{"https://example.com/pull/7"}})
	rig.tick()
	ev, _, _ := rig.heard(t)

	if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); controlResult(err).Outcome != queue.OutcomeAck {
		t.Fatalf("the refused completion answered %v, want it acknowledged and owed", err)
	}
	if got, want := over.said(), []string{"t1/" + run.LaunchID}; !slices.Equal(got, want) {
		t.Fatalf("the jobs said to be over are %v, want %v while the completion waits", got, want)
	}
	if row := rig.get("t1"); row.Status != StatusRunning || !row.ToolsOver() {
		t.Fatalf("the row is %s, its tools over %v; want it running and its job known to be over", row.Status,
			row.ToolsOver())
	}

	*refusing = false
	if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); err != nil {
		t.Fatalf("the completion once its seat may start turns: %v", err)
	}
	resumed := rig.resumer.calls()
	if len(resumed) != 1 {
		t.Fatalf("the turn was resumed %d times, want once", len(resumed))
	}
	got := resumed[0]
	if got.Ended.Text != "shipped it" || got.InputTokens != 1200 || got.OutputTokens != 90 ||
		!slices.Equal(got.DeliveredRefs, []string{"https://example.com/pull/7"}) {
		t.Fatalf("the turn was resumed with %+v, want the whole of what the job reported", got)
	}
}

// A JOB GIVEN UP WITH ITS BOX OUT OF REACH IS NOT SAID TO BE OVER: it may be at
// work behind the outage, so its completion says so, its seat's holder closes
// nothing on it and owes it nothing, and a node taking the run over serves it
// its tools again. Once the box answers and the job is found finished, that is
// announced at once, not at the schedule's next turn, and is no second record of
// the completion on the event stream.
//
// Mutation: announce it as any other, and a job at work loses its tools; record
// its refusal as owed, and the next holder does not serve it; keep the schedule
// as it stood, and the finished job's end waits up to five minutes to be heard.
func TestAJobGivenUpUnreachedIsNotSaidToBeOver(t *testing.T) {
	t.Parallel()
	rig, over, _ := limited(t)
	run := rig.launch("t1")
	unreached := errors.New("dial tcp: i/o timeout")
	rig.provider.AttachFunc = func(context.Context, string) error { return unreached }
	rig.tick()
	rig.now = rig.now.Add(ConnectGiveUp)
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("fired %d after a full %s out of reach, want 1", fired, ConnectGiveUp)
	}
	ev, completion, _ := rig.heard(t)
	if !completion.Unreached {
		t.Fatalf("the completion of a job given up unreached does not say so: %+v", completion)
	}
	if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); controlResult(err).Outcome != queue.OutcomeAck {
		t.Fatalf("the refused completion answered %v, want it acknowledged", err)
	}
	if got := over.said(); len(got) != 0 {
		t.Fatalf("a job that may be at work was said to be over: %v", got)
	}
	if row := rig.get("t1"); row.ToolsOver() {
		t.Fatalf("the record says a job that may be at work is over: %+v", row.Launch)
	}

	rig.provider.AttachFunc = nil
	rig.runner.Finish(Result{Success: true})
	rig.now = rig.now.Add(DefaultPollInterval / 2)
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("fired %d as the box answered and its job was found finished, want 1", fired)
	}
	ev, completion, public := rig.heard(t)
	if completion.Unreached || public != 1 {
		t.Fatalf("the finished job's completion says unreached %v, recorded %d times; want it seen over, "+
			"recorded once", completion.Unreached, public)
	}
	if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); controlResult(err).Outcome != queue.OutcomeAck {
		t.Fatalf("the refused completion answered %v, want it acknowledged and owed", err)
	}
	if got, want := over.said(), []string{"t1/" + run.LaunchID}; !slices.Equal(got, want) {
		t.Fatalf("the jobs said to be over are %v, want %v", got, want)
	}
	if row := rig.get("t1"); !row.ToolsOver() {
		t.Fatal("the record does not say the finished job is over")
	}
}

// A RUN'S NEXT HOLDER HEARS OF ITS FINISHED JOB AT ONCE. What the last holder
// heard went with it where it crashed, its delivery in hand coming back only
// once the broker gives it up, and the next one served the run's box its tools
// again as it took the run over, so the announcement does not wait for a
// schedule that has grown to minutes.
//
// Mutation: keep the schedule as it stood across the move, and the poll after it
// fires nothing.
func TestARunsNextHolderHearsOfItsFinishedJobAtOnce(t *testing.T) {
	t.Parallel()
	rig, _, _ := limited(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true})
	for range reannounceCeilingPolls {
		rig.tick()
		rig.now = rig.now.Add(DefaultPollInterval)
	}
	if fired := rig.tick(); fired != 0 {
		t.Fatalf("the control: fired %d between two turns of the schedule, want 0", fired)
	}

	if moved, err := rig.pending.ClaimOwnership(t.Context(), "t1", "node-b:1", rigLease.Epoch+1); err != nil || !moved {
		t.Fatalf("ClaimOwnership = %v, %v", moved, err)
	}
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("fired %d as the run's next holder took it over, want 1", fired)
	}
	if fired := rig.tick(); fired != 0 {
		t.Fatalf("fired %d again under the same holder, want the schedule", fired)
	}
	if _, _, public := rig.heard(t); public != 1 {
		t.Fatalf("the event stream recorded the job's completion %d times, want once", public)
	}
}
