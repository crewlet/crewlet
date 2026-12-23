package sandbox

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

// limitedRig is a coordinator rig whose seat may start no turn, at its models'
// limit, for as long as refusing says so, and whose boxes are out of reach while
// silent says so.
type limitedRig struct {
	*coordRig
	silent *atomic.Bool
}

// limited is that rig, refusing from the start, with what it was told is over.
func limited(t *testing.T) (rig *limitedRig, over *overSpy, refusing *bool) {
	t.Helper()
	over, refusing = &overSpy{}, new(bool)
	*refusing = true
	rig = &limitedRig{}
	rig.coordRig = newCoordRigWith(t, func(o *CoordinatorOptions) {
		o.JobOver = over.over
		o.Gate = func(ctx context.Context, _, _ string, _ ResumeRoute) (context.Context, func(), error) {
			if *refusing {
				return nil, nil, &TurnRefused{Refusal: Refusal{Condition: conditionLimit,
					Reason: "every model of the seat's chain is at its usage limit"}}
			}
			return ctx, func() {}, nil
		}
	})
	rig.silent = rig.silencer()
	return rig, over, refusing
}

// silencer has the rig's boxes answer nothing, neither a poll nor a collection,
// for as long as what it returns says so.
func (r *coordRig) silencer() *atomic.Bool {
	silent := new(atomic.Bool)
	reach := func(context.Context, string) error {
		if silent.Load() {
			return errors.New("dial tcp: i/o timeout")
		}
		return nil
	}
	r.provider.AttachFunc, r.provider.ConnectFunc = reach, reach
	return silent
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
// announced at once, not at the schedule's next turn, and recorded on the event
// stream, which held no end of the job until then; and only once.
//
// Mutation: announce it as any other, and a job at work loses its tools; record
// its refusal as owed, and the next holder does not serve it; keep the schedule
// as it stood, and the finished job's end waits up to five minutes to be heard;
// announce it as a repeat, and no reader of the event stream hears of it.
func TestAJobGivenUpUnreachedIsNotSaidToBeOver(t *testing.T) {
	t.Parallel()
	rig, over, _ := limited(t)
	run := rig.launch("t1")
	ev, completion := rig.givenUp(t, rig.silent)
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

	rig.silent.Store(false)
	rig.runner.Finish(Result{Success: true})
	rig.now = rig.now.Add(DefaultPollInterval / 2)
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("fired %d as the box answered and its job was found finished, want 1", fired)
	}
	ev, completion, public := rig.heard(t)
	if completion.Unreached || public != 2 {
		t.Fatalf("the finished job's completion says unreached %v, %d records; want it seen over, "+
			"recorded beside its being given up", completion.Unreached, public)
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
	rig.now = rig.now.Add(DefaultPollInterval)
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("fired %d at the schedule's next turn, want 1", fired)
	}
	if _, _, public := rig.heard(t); public != 2 {
		t.Fatalf("the finished job is recorded %d times once announced again, want 2 records in all", public)
	}
}

// givenUp has the rig's waiter give t1's job up with its box out of reach, and
// is the completion it announced.
func (r *coordRig) givenUp(t *testing.T, silent *atomic.Bool) (*events.Event, types.ExecutorFinished) {
	t.Helper()
	silent.Store(true)
	r.now = r.now.Add(DefaultPollInterval)
	r.tick()
	r.now = r.now.Add(ConnectGiveUp)
	if fired := r.tick(); fired != 1 {
		t.Fatalf("fired %d after a full %s out of reach, want 1", fired, ConnectGiveUp)
	}
	ev, completion, _ := r.heard(t)
	return ev, completion
}

// A FAILED COLLECTION DOES NOT SAY A JOB GIVEN UP UNREACHED IS OVER. The first
// one fails as a rule, the box being as far out of reach for it as it was for the
// polls, so the count it leaves on the job's record says nothing of the job,
// which may work on behind a seat that may start no turn for hours.
//
// Mutation: let [LaunchRecord.CollectFailures] say it, to the waiter or to
// [PendingRun.ToolsOver], and a job at work loses its tools here or on its run's
// next holder.
func TestAFailedCollectionDoesNotSayAnUnreachedJobIsOver(t *testing.T) {
	t.Parallel()
	for name, polledAgain := range map[string]bool{
		"its box still out of reach at the next poll": true,
		"its box back before the next poll":           false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, over, refusing := limited(t)
			*refusing = false
			rig.launch("t1")
			ev, _ := rig.givenUp(t, rig.silent)
			if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); controlResult(err).Outcome == queue.OutcomeAck {
				t.Fatalf("a collection that could not reach the box answered %v, want it asked again", err)
			}
			if failed := rig.get("t1").Launch.CollectFailures; failed != 1 {
				t.Fatalf("the control: %d failed collections on the record, want 1", failed)
			}

			*refusing = true // its seat reaches its models' limit
			if polledAgain {
				rig.now = rig.now.Add(DefaultPollInterval)
				if fired := rig.tick(); fired != 1 {
					t.Fatalf("fired %d at the schedule's next turn, want 1", fired)
				}
				again, completion, _ := rig.heard(t)
				if !completion.Unreached {
					t.Error("the job is announced as seen over by a poll that did not reach its box")
				}
				ev = again
			}
			if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); controlResult(err).Outcome != queue.OutcomeAck {
				t.Fatalf("the refused completion answered %v, want it acknowledged", err)
			}

			rig.silent.Store(false)
			rig.now = rig.now.Add(DefaultPollInterval)
			if fired := rig.tick(); fired != 0 {
				t.Fatalf("the control: fired %d for a job found at work, want 0", fired)
			}
			if got := over.said(); len(got) != 0 {
				t.Errorf("a job at work was said to be over: %v", got)
			}
			if row := rig.get("t1"); row.ToolsOver() {
				t.Errorf("the record says a job at work is over, so its run's next holder would not serve it: %+v",
					row.Launch)
			}
		})
	}
}

// A JOB SEEN OVER WHOSE COLLECTION FAILED IS KNOWN TO BE OVER, by its record
// alone: the completion claimed for it said so, and the node taking its run over
// has nothing else to go by.
//
// Mutation: drop the release's word ([Release.SeenOver]), and the next holder
// serves the finished job its tools again.
func TestAFailedCollectionOfAJobSeenOverLeavesItOver(t *testing.T) {
	t.Parallel()
	rig, _, refusing := limited(t)
	*refusing = false
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true})
	rig.tick()
	ev, _, _ := rig.heard(t)
	rig.silent.Store(true)
	if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); controlResult(err).Outcome == queue.OutcomeAck {
		t.Fatalf("a collection that could not reach the box answered %v, want it asked again", err)
	}
	if row := rig.get("t1"); row.Status != StatusRunning || !row.ToolsOver() {
		t.Fatalf("the row is %s, its tools over %v; want it running and its job known to be over", row.Status,
			row.ToolsOver())
	}
}

// A JOB SEEN OVER STAYS OVER WHERE ITS BOX GOES SILENT. A box that stops
// answering after its job was found finished says nothing of the job, so its
// run's next holder, which may have served the box its tools again, is told that
// the job is over and not that it was given up.
//
// Mutation: say what the last poll found alone, and the next holder keeps the
// finished job's tools open until its box answers.
func TestAJobSeenOverStaysOverWhereItsBoxGoesSilent(t *testing.T) {
	t.Parallel()
	rig, _, _ := limited(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true})
	rig.tick()
	if _, completion, _ := rig.heard(t); completion.Unreached {
		t.Fatal("the control: a job found finished is announced as given up")
	}
	rig.silent.Store(true)
	rig.now = rig.now.Add(DefaultPollInterval)
	rig.tick()
	rig.now = rig.now.Add(ConnectGiveUp)
	rig.tick()

	if moved, err := rig.pending.ClaimOwnership(t.Context(), "t1", "node-b:1", rigLease.Epoch+1); err != nil || !moved {
		t.Fatalf("ClaimOwnership = %v, %v", moved, err)
	}
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("fired %d as the run's next holder took it over, want 1", fired)
	}
	if _, completion, _ := rig.heard(t); completion.Unreached {
		t.Error("a job this waiter saw over is announced to the run's next holder as given up unreached")
	}
}

// NOR IS IT FORGOTTEN WHERE THE BROKER REFUSED ITS ANNOUNCEMENT: made again with
// the box silent by then, it says all the same that the job is over, whose tools
// its seat's holder closes on that word, and is the end's one record on the event
// stream, beside that of the giving up where the job was given up before.
//
// Mutation: forget an announcement that did not go out, and the finished job is
// announced as given up, its tools left open.
func TestAJobSeenOverStaysOverWhereItsAnnouncementIsRefused(t *testing.T) {
	t.Parallel()
	for name, givenUp := range map[string]bool{"found finished": false, "given up, then found finished": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, over, _ := limited(t)
			run := rig.launch("t1")
			records := 1
			if givenUp {
				rig.givenUp(t, rig.silent)
				rig.silent.Store(false)
				records = 2
			}
			rig.runner.Finish(Result{Success: true})
			rig.failPublishes(errors.New("the broker is unreachable"))
			rig.now = rig.now.Add(DefaultPollInterval)
			if fired := rig.tick(); fired != 0 {
				t.Fatalf("the control: fired %d with the broker unreachable, want 0", fired)
			}
			rig.failPublishes(nil)
			ev, completion := rig.givenUp(t, rig.silent)
			if _, _, public := rig.heard(t); completion.Unreached || public != records {
				t.Errorf("the finished job's completion says unreached %v, %d records; want it seen over, %d",
					completion.Unreached, public, records)
			}
			if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); controlResult(err).Outcome != queue.OutcomeAck {
				t.Fatalf("the refused completion answered %v, want it acknowledged and owed", err)
			}
			if got, want := over.said(), []string{"t1/" + run.LaunchID}; !slices.Equal(got, want) {
				t.Errorf("the jobs said to be over are %v, want %v", got, want)
			}
		})
	}
}

// A JOB HEARD OVER WHILE ITS RUN IS TAKEN OVER IS SAID OVER ONCE MORE, after the
// takeover served its box its calls: the takeover decided that on a row read
// before the completion came, and the completion found nothing open to close. An
// earlier job's late completion says nothing of the job served.
//
// Mutation: say it as it is heard alone, and the finished job's tools stay open
// until its next announcement, or say it again by the run, and an earlier job's
// completion closes the tools of the job at work.
func TestAJobHeardOverDuringItsTakeoverIsSaidOverAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		unfenced bool
		launch   string // the job heard over, where not the run's own
		want     []string
	}{
		"its run fenced to the new holder":       {want: []string{"over", "served", "over"}},
		"its run's fence not taken by the store": {unfenced: true, want: []string{"over", "served", "over"}},
		"an earlier job of its run":              {launch: "launch-earlier", want: []string{"over", "served"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var (
				rig *coordRig
				did []string
				of  []string
			)
			rig = newCoordRigWith(t, func(o *CoordinatorOptions) {
				o.JobOver = func(_, launch string) { did, of = append(did, "over"), append(of, launch) }
				o.Gate = func(context.Context, string, string, ResumeRoute) (context.Context, func(), error) {
					return nil, nil, &TurnRefused{Refusal: Refusal{Condition: conditionLimit, Reason: "at its limit"}}
				}
				o.Recovered = func(ctx context.Context, run PendingRun) {
					completion, ev := announcementOf(run, rig.now, false)
					completion.LaunchID = cmp.Or(tc.launch, completion.LaunchID)
					if err := rig.coordinator.OnCompleted(ctx, completion, ev); !errors.Is(err, ErrResumeUnavailable) {
						t.Errorf("the completion heard during the takeover answered %v, want it refused", err)
					}
					did = append(did, "served")
				}
			})
			run := rig.launch("t1")
			if tc.unfenced {
				rig.coordinator.pending = &fencedByNobody{PendingStore: rig.pending}
			}
			if err := rig.recoverSeat(t.Context(), rigLease.Owner, rigLease.Epoch+1); err != nil {
				t.Fatalf("RecoverSeat: %v", err)
			}
			if !slices.Equal(did, tc.want) {
				t.Errorf("the takeover did %v, want %v", did, tc.want)
			}
			for _, launch := range of {
				if want := cmp.Or(tc.launch, run.LaunchID); launch != want {
					t.Errorf("job %s was said to be over, want %s", launch, want)
				}
			}
		})
	}
}

// killed counts the jobs the rig's boxes are told to kill from here on.
func (r *coordRig) killed() *int {
	n := new(int)
	r.provider.Made = func(box *FakeSandbox) {
		box.KillJobFunc = func(context.Context, string) error { *n++; return nil }
	}
	return n
}

// A JOB GIVEN UP UNREACHED AND FOUND AT WORK IS LEFT AT WORK. Its completion went
// out while its box was silent, and its seat could start no turn, so the
// completion is kept and goes out again once the seat may, long after the box
// answered again. Its collection asks the box before it ends anything: a job at
// work goes back to its waiter, no failure counted and its tools untouched, and
// is collected whole once it is over. A box that does not say is a collection
// that failed, and ends nothing.
//
// Mutation: collect the job as any other's, and the job at work is killed and
// its turn goes on with half a result.
func TestAJobGivenUpUnreachedAndFoundAtWorkIsLeftAtWork(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		poll   error // what the box answers when asked of the job
		failed int   // the failed collections on the record after
	}{
		"its box says it is at work": {},
		"its box does not say":       {poll: errors.New("exec: i/o timeout"), failed: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, over, refusing := limited(t)
			killed := rig.killed()
			rig.launch("t1")
			ev, _ := rig.givenUp(t, rig.silent)
			*refusing = false
			if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); controlResult(err).Outcome == queue.OutcomeAck {
				t.Fatalf("a collection that could not reach the box answered %v, want it asked again", err)
			}
			*refusing = true // its seat reaches its models' limit
			if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); controlResult(err).Outcome != queue.OutcomeAck {
				t.Fatalf("the refused completion answered %v, want it acknowledged and kept", err)
			}
			*killed = 0

			rig.silent.Store(false)
			rig.now = rig.now.Add(DefaultPollInterval)
			if fired := rig.tick(); fired != 0 {
				t.Fatalf("the control: fired %d for a job found at work, want 0", fired)
			}
			if tc.poll != nil {
				rig.runner.PollFunc = func(context.Context, Sandbox) (JobState, error) { return "", tc.poll }
			}
			*refusing = false
			rig.coordinator.Readmit(conditionLimit)
			rig.coordinator.inflight.Wait()

			if *killed != 0 || len(rig.resumer.calls()) != 0 {
				t.Fatalf("the kept completion killed the job at work %d times and resumed its turn %d times, "+
					"want neither", *killed, len(rig.resumer.calls()))
			}
			row := rig.get("t1")
			if row.Status != StatusRunning || row.Launch.CollectFailures != tc.failed || row.ToolsOver() {
				t.Errorf("the row is %s with %d failed collections, its tools over %v; want it running with %d, "+
					"its job at work", row.Status, row.Launch.CollectFailures, row.ToolsOver(), tc.failed)
			}
			if got := over.said(); len(got) != 0 {
				t.Errorf("a job at work was said to be over: %v", got)
			}
			if tc.poll != nil {
				return
			}

			rig.runner.Finish(Result{Success: true, Text: "shipped it"})
			rig.now = rig.now.Add(DefaultPollInterval / 2)
			if fired := rig.tick(); fired != 1 {
				t.Fatalf("fired %d as the job was found finished, want 1", fired)
			}
			ev, _, _ = rig.heard(t)
			if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); err != nil {
				t.Fatalf("collecting the finished job: %v", err)
			}
			if resumed := rig.resumer.calls(); len(resumed) != 1 || resumed[0].Ended.Text != "shipped it" {
				t.Fatalf("the turn was resumed with %+v, want once, with the whole of the job's result", resumed)
			}
		})
	}
}

// A JOB WHOSE TURN'S ANSWER IS READY IS COLLECTED BY A LATE COMPLETION THAT GAVE
// IT UP, though its harness's own passes keep its box at work: the row says that
// nothing of it calls the seat's tools any more, which were closed as the answer
// was announced.
//
// Mutation: ask the box alone whether the job is at work, and the answer waits
// for the passes' end, up to their bound.
func TestALateUnreachedCompletionCollectsAJobInItsPasses(t *testing.T) {
	t.Parallel()
	rig, over, refusing := limited(t)
	run := rig.launch("t1")
	late, _ := rig.givenUp(t, rig.silent)
	rig.silent.Store(false)
	rig.runner.PassCeiling = time.Hour
	rig.runner.Finishes(PassMark{Passes: []HarnessPass{PassMemory}, Bound: time.Hour})
	rig.runner.PollFunc = func(context.Context, Sandbox) (JobState, error) { return JobFinishing, nil }
	rig.now = rig.now.Add(DefaultPollInterval)
	if fired := rig.tick(); fired != 1 || rig.get("t1").JobPasses() == nil {
		t.Fatalf("the control: fired %d, the job's passes %+v; want its answer announced and its passes recorded",
			fired, rig.get("t1").JobPasses())
	}
	answered, completion, _ := rig.heard(t)
	if err := rig.coordinator.OnEvent(delivery(t.Context(), answered), answered); completion.Unreached ||
		controlResult(err).Outcome != queue.OutcomeAck {
		t.Fatalf("the answer's completion says unreached %v and was answered %v, want it refused and owed",
			completion.Unreached, err)
	}
	if got, want := over.said(), []string{"t1/" + run.LaunchID}; !slices.Equal(got, want) {
		t.Fatalf("the jobs said to be over are %v, want %v", got, want)
	}

	*refusing = false
	if err := rig.coordinator.OnEvent(delivery(t.Context(), late), late); err != nil {
		t.Fatalf("the late completion answered %v", err)
	}
	if resumed := len(rig.resumer.calls()); resumed != 1 {
		t.Errorf("the turn was resumed %d times, want once with its answer", resumed)
	}
}

// A JOB GIVEN UP UNREACHED IS STILL ENDED WHERE IT IS TO END: once its turn's
// deadline has passed, and where its launching node is ending it already, its
// collection ends it as any job's, and one found finished is collected.
//
// Mutation: leave every job given up unreached that its box says is at work, and
// one past its deadline works on with no bound.
func TestAJobGivenUpUnreachedIsStillEndedWhereItIsToEnd(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		deadline time.Duration // from the job's launch; none where zero
		before   func(*testing.T, *limitedRig, PendingRun)
		ended    bool // whether the engine cut the job off
	}{
		"its turn past its deadline": {deadline: 10 * time.Minute, ended: true,
			before: func(_ *testing.T, rig *limitedRig, _ PendingRun) { rig.now = rig.now.Add(15 * time.Minute) }},
		"its launching node ending it": {ended: true,
			before: func(t *testing.T, rig *limitedRig, run PendingRun) {
				if marked, err := rig.pending.MarkEndedAtTurnCap(t.Context(), "t1", run.LaunchID); err != nil || !marked {
					t.Fatalf("MarkEndedAtTurnCap = %v, %v", marked, err)
				}
			}},
		"finished since": {
			before: func(_ *testing.T, rig *limitedRig, _ PendingRun) { rig.runner.Finish(Result{Success: true}) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, _, refusing := limited(t)
			killed := rig.killed()
			var run PendingRun
			if tc.deadline > 0 {
				run = rig.launchUntil("t1", rig.now.Add(tc.deadline))
			} else {
				run = rig.launch("t1")
			}
			ev, completion := rig.givenUp(t, rig.silent)
			if !completion.Unreached {
				t.Fatal("the control: the job was not given up unreached")
			}
			*refusing = false
			rig.silent.Store(false)
			tc.before(t, rig, run)

			if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); err != nil {
				t.Fatalf("collecting the job: %v", err)
			}
			resumed := rig.resumer.calls()
			if len(resumed) != 1 || *killed == 0 {
				t.Fatalf("the job was killed %d times and its turn resumed %d times, want it ended and its turn "+
					"resumed once", *killed, len(resumed))
			}
			if resumed[0].Success == tc.ended {
				t.Errorf("the turn was resumed with a run whose success is %v, want its job cut off %v",
					resumed[0].Success, tc.ended)
			}
		})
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
