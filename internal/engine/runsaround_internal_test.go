package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	queuemem "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/worklet"
)

// runsRig is a node holding seat swe's runs on one store, under a coordinator
// whose claude-code runner reads notes and whose quiet runner reads none.
type runsRig struct {
	e      *Engine
	store  *sandbox.CoordStore
	steers *runSteers
	desk   *runsDesk
}

func newRunsRig(t *testing.T) *runsRig {
	t.Helper()
	store := sandbox.NewCoordStore(coordmem.NewFleet(), unmeasuredFleet)
	steers, _ := steersOver(t, steerRing, store)
	reads := sandbox.NewFakeRunner("claude-code")
	reads.TakesNotes = true
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: sandbox.NewFakeProvider()},
		Runners:   map[string]sandbox.Runner{"claude-code": reads, "quiet": sandbox.NewFakeRunner("quiet")},
	})
	if err != nil {
		t.Fatal(err)
	}
	coordinator, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
		Fleet:   sandboxtest.Fleet(nil),
		Answers: testAnswers(), Queue: queuemem.NewBroker().Client(), Pending: store, Manager: manager,
		Resume: nilResumer{}, Audience: nobodyAudience{}, Node: "n1", Pushes: noPushes{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Stop)
	e := &Engine{id: "n1", runSteers: steers}
	e.sandbox.Store(&sandboxRuntime{pending: store, coordinator: coordinator})
	return &runsRig{e: e, store: store, steers: steers, desk: newRunsDesk(e)}
}

// launch is turn's run of seat swe working for requester under harness, asked
// task, charged to item; it answers the run's job.
func (r *runsRig) launch(t *testing.T, turn, requester, harness, task, item string) string {
	t.Helper()
	run := sandbox.PendingRun{TurnID: turn, AgentID: sweAgent, AgentHandle: "swe", Role: "SWE", Harness: harness,
		Requester: requester, TaskDescription: task, ConversationKey: "chatlet:c1", TraceID: "tr-1",
		CreatedAt: time.Now().UTC(), Steer: sandbox.RunSteer{Seat: r.steers.anchor(turn, sweAgent, "swe")}}
	if item != "" {
		run.WorkItem = &types.WorkItem{Backend: types.WorkWorklet, ID: item, Key: item}
	}
	return r.begin(t, run)
}

// begin opens run's launch and suspends it working, its job's id returned.
func (r *runsRig) begin(t *testing.T, run sandbox.PendingRun) string {
	t.Helper()
	turn := run.TurnID
	opened, err := r.store.BeginLaunch(t.Context(), run, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch %s: %v", turn, err)
	}
	if suspended, err := r.store.MarkSuspended(t.Context(), turn,
		sandbox.Suspension{Launch: sandboxtest.JobOf(t, r.store, turn),
			State: json.RawMessage(`{"version":4}`), Iteration: 1}); err != nil || !suspended {
		t.Fatalf("MarkSuspended %s = %v, %v", turn, suspended, err)
	}
	return opened.LaunchID
}

// park parks turn's job on a question put to its requester.
func (r *runsRig) park(t *testing.T, turn, job string) {
	t.Helper()
	ask := sandboxtest.Question("Which branch?", sandbox.AskToRequester)
	if got, err := r.store.RecordAsk(t.Context(), turn, job, ask); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk %s = %v, %v", turn, got, err)
	}
	if err := r.store.MarkAwaiting(t.Context(), turn, sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("MarkAwaiting %s: %v", turn, err)
	}
}

// refusedFor is why err refused a call, "" for none.
func refusedFor(err error) builtin.RunRefusal {
	if refused, ok := errors.AsType[*builtin.RunRefused](err); ok {
		return refused.Reason
	}
	return ""
}

// A RUN IS SHOWN ITS OWN SEAT'S RUNS WHOLE, whoever asked for each: whom it works for,
// its conversation, its start and its title, inside the fence of what its turn was asked,
// in `list_runs`' answer and in a launch's brief alike. Another seat's run for another
// requester is shown by its stage and item alone, since its task carries that requester's
// words.
//
// Mutations, each red: withhold an own run that works for somebody else; name nobody it
// works for; show another seat's run whole.
func TestARunIsShownItsOwnSeatsRunsWhole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRunsRig(t)
	job := r.launch(t, "run-a", "ana", "claude-code", "fix the login page\nall of it", "ENG-1")
	r.launch(t, "run-b", "ana", "claude-code", "add the logout button\nand its tests", "ENG-1")
	r.launch(t, "run-c", "bob", "claude-code", "bob's login plan", "ENG-2")
	r.launchOn(t, "run-q", "qa", "bob", "ENG-1", "")
	around, err := r.desk.Around(ctx, &turnctx.Turn{RunID: "run-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(around) != 3 {
		t.Fatalf("run-a is shown %d runs, want its seat's other two and qa's: %+v", len(around), around)
	}
	same, own, other := around[0], around[1], around[2]
	if same.Turn != "run-b" || !same.SameRequester || same.Title != "add the logout button" || same.Item != "ENG-1" ||
		!same.SameConversation || same.Conversation != "chatlet" || !same.TakesMessages || same.Started.IsZero() ||
		same.Label.Source != provenance.SourceExecutorSession || same.Stage != string(sandbox.StageRunning) {
		t.Errorf("the same requester's run is shown as %+v", same)
	}
	if own.Turn != "run-c" || own.SameRequester || own.Title != "bob's login plan" || own.Conversation != "chatlet" ||
		own.Item != "ENG-2" || own.Started.IsZero() || own.ForKind != string(executorkeep.WorkedForSeat) ||
		own.For != "bob" || own.Label.Source != provenance.SourceExecutorSession {
		t.Errorf("the seat's own run for another requester is shown as %+v, want it whole", own)
	}
	if other.Turn != "run-q" || other.OwnSeat || other.Title != "" || other.For != "" || other.Item != "ENG-1" ||
		!other.Started.IsZero() || other.Stage != string(sandbox.StageRunning) {
		t.Errorf("another seat's run for another requester is shown as %+v, want its stage and item alone", other)
	}
	b := provenance.NewBoundary()
	brief := prompts.RunsAround(around, b, prompts.RunsMeet{})
	list := builtin.NewRunTools(r.desk)[0]
	got, err := list.CallForTurn(turnctx.WithJob(ctx, job), &turnctx.Turn{RunID: "run-a", Boundary: b}, nil)
	if err != nil || got.Failed {
		t.Fatalf("list_runs = %+v, %v", got, err)
	}
	for where, text := range map[string]string{"the brief": brief, "list_runs": got.Output} {
		fences := provenance.Fences(text, b)
		for _, title := range []string{"add the logout button", "bob's login plan"} {
			if !slices.ContainsFunc(fences, func(f string) bool {
				return strings.Contains(f, title) && strings.Contains(f, "source=executor_session")
			}) {
				t.Errorf("%s shows %q in no fence of what its turn was asked:\n%s", where, title, text)
			}
		}
		if strings.Contains(text, "work of run-q") {
			t.Errorf("%s shows what another seat's run was asked for bob:\n%s", where, text)
		}
	}
	if !strings.Contains(brief, "a run for `bob`, running") || !strings.Contains(brief, "a run for another requester, running") {
		t.Errorf("the brief does not say whom each run works for:\n%s", brief)
	}
}

// A RUN IS LISTED AS TAKING A MESSAGE WHERE A MEET'S REACHES IT NOW: at work under a harness
// that reads one between its steps, waiting for a person's answer, or about to go on from a
// wait by itself. Never one that waits for a permission or for another run, nor one whose
// end is decided.
//
// Mutations, each red: list by its steps alone; or list one whose end is decided.
func TestARunIsListedAsTakingAMessageWhereAMeetsReachesIt(t *testing.T) {
	t.Parallel()
	r := newRunsRig(t)
	for name, tc := range map[string]struct {
		run  sandbox.PendingRun
		want bool
	}{
		"at work": {sandbox.PendingRun{Harness: "claude-code", Status: sandbox.StatusRunning}, true},
		"at work, reading no message as it works": {sandbox.PendingRun{Harness: "quiet",
			Status: sandbox.StatusRunning}, false},
		"waiting for an answer": {sandbox.PendingRun{Status: sandbox.StatusAwaiting, Question: "Which branch?"}, true},
		"waiting for a permission": {sandbox.PendingRun{Status: sandbox.StatusAwaiting, Question: "May I?",
			HeldCall: &sandbox.HeldCall{ID: "h-1"}}, false},
		"waiting for another run": {sandbox.PendingRun{Status: sandbox.StatusAwaiting, Question: "Its tests first",
			WaitsFor: &sandbox.RunWait{Turn: "run-c"}}, false},
		"waiting on its own calls": {sandbox.PendingRun{Status: sandbox.StatusAwaiting,
			ParkedCalls: []sandbox.CallWait{{Ask: true}}}, true},
		"waiting on its own calls, its end decided": {sandbox.PendingRun{Status: sandbox.StatusAwaiting,
			ParkedCalls: []sandbox.CallWait{{Ask: true}}, Ending: &sandbox.RecordedEnding{}}, false},
		"just answered": {sandbox.PendingRun{Status: sandbox.StatusAnswered}, true},
		"just answered, its end decided": {sandbox.PendingRun{Status: sandbox.StatusAnswered,
			Ending: &sandbox.RecordedEnding{}}, false},
	} {
		tc.run.TurnID, tc.run.AgentHandle, tc.run.LaunchID = "run-b", "swe", "job-1"
		got := r.desk.aroundOf(sandbox.PendingRun{TurnID: "run-a", AgentHandle: "swe"}, tc.run)
		if got.TakesMessages != tc.want {
			t.Errorf("%s: the run is listed as taking a message: %v, want %v", name, got.TakesMessages, tc.want)
		}
	}
}

// NO WAIT PASSES BETWEEN RUNS FOR ONE PERSON UNDER TWO PINS (ADR-0109): a run
// handed on for ana under worklet is refused a wait on another seat's run for
// her under doclet, as another requester's, the refusal saying it is ana's work
// under other permissions; a run for her under worklet takes the wait.
//
// Mutation: leave the pin out of the requester check, or drop the refusal's
// own words for it, and this goes red.
func TestNoWaitPassesBetweenRunsForOnePersonUnderTwoPins(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRunsRig(t).charted(t)
	forAna := func(turn, seat string, grants ...iam.Grant) string {
		agent := uuid.NewSHA1(uuid.NameSpaceOID, []byte(seat)).String()
		return r.begin(t, sandbox.PendingRun{TurnID: turn, AgentID: agent, AgentHandle: seat, Role: seat,
			Harness: "claude-code", Requester: "cto", TaskDescription: "ana's work", ConversationKey: "chatlet:c1",
			TraceID: "tr-1", CreatedAt: time.Now().UTC(), Steer: sandbox.RunSteer{Seat: r.steers.anchor(turn, agent, seat)},
			WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ana", Grants: &grants}})
	}
	job := forAna("run-a", "swe", iam.GrantWorklet)
	forAna("run-qa", "qa", iam.GrantDoclet)
	forAna("run-qa2", "qa", iam.GrantWorklet)
	refused := r.desk.Wait(ctx, "run-a", job, "run-qa", "its tests first", "")
	if refusedFor(refused) != builtin.RunRefusedRequester || !strings.Contains(refused.Error(), "other permissions") {
		t.Errorf("a wait across pins answered %v, want refused naming the permissions", refused)
	}
	if err := r.desk.Wait(ctx, "run-a", job, "run-qa2", "its tests first", ""); err != nil {
		t.Errorf("a wait on another seat's run under one pin was refused: %v", err)
	}
}

// waitsRig is a runs rig whose waits' wakes are caught rather than published,
// over a store whose rows a case may edit as a read returns them.
type waitsRig struct {
	*runsRig
	mu    sync.Mutex
	woken []wokenRun
	edit  map[string]func(*sandbox.PendingRun) bool
}

// wokenRun is one wake the watch put on the seat's control topic: the run and
// job it names, and how the run it waited for left as the seat's holder reads
// it on that wake ([Engine.waitedFor]), nil for a job parked on its own calls.
type wokenRun struct {
	TurnID, LaunchID string
	Waited           *types.RunWaited
	Called           []types.CallReturned
}

// edited is a store answering each row as its case's edit leaves it: dropped
// where the edit says gone.
type edited struct {
	sandbox.PendingStore
	rig *waitsRig
}

func (s edited) apply(run sandbox.PendingRun) (sandbox.PendingRun, bool) {
	s.rig.mu.Lock()
	edit := s.rig.edit[run.TurnID]
	s.rig.mu.Unlock()
	if edit == nil {
		return run, true
	}
	return run, edit(&run)
}

func (s edited) Get(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error) {
	run, found, err := s.PendingStore.Get(ctx, turnID)
	if err != nil || !found {
		return run, found, err
	}
	run, found = s.apply(run)
	return run, found, nil
}

func (s edited) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	runs, err := s.PendingStore.ListActiveForSeat(ctx, handle)
	return s.kept(runs), err
}

func (s edited) ListActive(ctx context.Context) ([]sandbox.PendingRun, error) {
	runs, err := s.PendingStore.ListActive(ctx)
	return s.kept(runs), err
}

// kept is runs as the case's edits leave them.
func (s edited) kept(runs []sandbox.PendingRun) []sandbox.PendingRun {
	var out []sandbox.PendingRun
	for _, run := range runs {
		if run, kept := s.apply(run); kept {
			out = append(out, run)
		}
	}
	return out
}

func newWaitsRig(t *testing.T) *waitsRig {
	t.Helper()
	w := &waitsRig{runsRig: newRunsRig(t), edit: map[string]func(*sandbox.PendingRun) bool{}}
	rt := w.e.sandbox.Load()
	w.e.sandbox.Store(&sandboxRuntime{pending: edited{PendingStore: rt.pending, rig: w}, coordinator: rt.coordinator})
	w.e.runWaits.deliver = func(ctx context.Context, run sandbox.PendingRun) error {
		woke := wokenRun{TurnID: run.TurnID, LaunchID: run.LaunchID}
		if waited, left := w.e.waitedFor(ctx, run); left {
			woke.Waited = &waited
		}
		if run.WaitsOnOwnCalls() {
			woke.Called = run.CallsReturned()
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		w.woken = append(w.woken, woke)
		return nil
	}
	return w
}

// answers is every wake the watch delivered so far.
func (w *waitsRig) answers() []wokenRun {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.woken)
}

// A WAIT PARKS AND IS ANSWERED ON EACH WAY ITS RUN LEAVES. A run's wait is
// recorded on its job as a question put to nobody, and nothing answers it while
// the run it waits for holds its slot; once that run parks on a person or in a meet, ends
// with its end owed (the first lines of its reviewer's account told, whoever it
// worked for), finishes (its turn over and its end owed, or logged where it could
// not be owed, its harness's passes after it running), or is gone with nothing on
// record, the wait's own job is woken once, its holder reading how. Of a run that
// holds an email of the agent's the holder is told how it ended and none of its words.
//
// Mutation: answer a wait while its run still holds a slot (answer-early), withhold
// the report of a run that worked for somebody else, tell that of one that holds an email,
// or read a finishing run's end off its row alone, and this goes red.
func TestAWaitParksAndIsAnsweredOnEachWayItsRunLeaves(t *testing.T) {
	t.Parallel()
	owed, err := json.Marshal(executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted,
		CompletedWork: "landed the logout button\non branch logout"})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		requester string
		logged    bool
		held      executorkeep.EmailHeld
		leave     func(*testing.T, *waitsRig, string)
		left      types.RunLeft
		outcome   string
		report    string
	}{
		"parks on a person": {requester: "ana", left: types.RunLeftParked,
			outcome: string(sandbox.StageParkedQuestion),
			leave:   func(t *testing.T, w *waitsRig, job string) { w.park(t, "run-t", job) }},
		"parks in a meet": {requester: "ana", left: types.RunLeftParked,
			outcome: string(sandbox.StageWaiting),
			leave:   func(t *testing.T, w *waitsRig, job string) { w.parkInMeet(t, "run-t", job, uuid.New()) }},
		"ends": {requester: "ana", left: types.RunLeftEnded, outcome: "completed",
			report: "landed the logout button\non branch logout",
			leave: func(_ *testing.T, w *waitsRig, _ string) {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.edit["run-t"] = func(run *sandbox.PendingRun) bool {
					run.Ending, run.OwedEnd = &sandbox.RecordedEnding{ID: "e-1"}, owed
					return true
				}
			}},
		"ends for another requester": {requester: "bob", left: types.RunLeftEnded, outcome: "completed",
			report: "landed the logout button\non branch logout",
			leave: func(_ *testing.T, w *waitsRig, _ string) {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.edit["run-t"] = func(run *sandbox.PendingRun) bool {
					run.Ending, run.OwedEnd = &sandbox.RecordedEnding{ID: "e-1"}, owed
					return true
				}
			}},
		"finishes": {requester: "ana", left: types.RunLeftEnded, outcome: "completed",
			report: "landed the logout button\non branch logout",
			leave: func(_ *testing.T, w *waitsRig, _ string) {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.edit["run-t"] = func(run *sandbox.PendingRun) bool {
					run.Ending, run.Status = &sandbox.RecordedEnding{ID: "e-1"}, sandbox.StatusFinishing
					run.OwedEnd = owed
					return true
				}
			}},
		"finishes, its end logged as it could not be owed": {requester: "ana", logged: true,
			left: types.RunLeftEnded, outcome: "completed", report: "landed the logout button\non branch logout",
			leave: func(_ *testing.T, w *waitsRig, _ string) {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.edit["run-t"] = func(run *sandbox.PendingRun) bool {
					run.Ending, run.Status = &sandbox.RecordedEnding{ID: "e-1"}, sandbox.StatusFinishing
					return true
				}
			}},
		"is gone": {requester: "ana", left: types.RunLeftGone,
			leave: func(_ *testing.T, w *waitsRig, _ string) {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.edit["run-t"] = func(*sandbox.PendingRun) bool { return false }
			}},
		"ends, holding an email": {requester: "ana", left: types.RunLeftEnded, outcome: "completed",
			leave: func(_ *testing.T, w *waitsRig, _ string) {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.edit["run-t"] = func(run *sandbox.PendingRun) bool {
					run.Ending, run.OwedEnd, run.Emails = &sandbox.RecordedEnding{ID: "e-1"}, owed, executorkeep.EmailWritten
					return true
				}
			}},
		"is gone, logged as holding an email": {requester: "ana", logged: true, held: executorkeep.EmailOfMany,
			left: types.RunLeftEnded, outcome: "completed",
			leave: func(_ *testing.T, w *waitsRig, _ string) {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.edit["run-t"] = func(*sandbox.PendingRun) bool { return false }
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			w := newWaitsRig(t)
			w.e.runWaits.logged = func(_ context.Context, _, turn string) (executorkeep.Ending, executorkeep.EmailHeld, bool) {
				if !tc.logged || turn != "run-t" {
					return executorkeep.Ending{}, executorkeep.EmailNone, false
				}
				return executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted,
					CompletedWork: "landed the logout button\non branch logout"}, tc.held, true
			}
			waiter := w.launch(t, "run-w", "ana", "claude-code", "fix the login page", "ENG-1")
			target := w.launch(t, "run-t", tc.requester, "claude-code", "add the logout button", "ENG-1")
			if err := w.desk.Wait(ctx, "run-w", waiter, "run-t", "it pushes the branch I need", "login"); err != nil {
				t.Fatal(err)
			}
			row := mustRow(t, w.store, "run-w")
			if row.WaitsFor == nil || row.WaitsFor.Turn != "run-t" || row.Question == "" || row.Branch != "login" {
				t.Fatalf("the wait is recorded as %+v, %q", row.WaitsFor, row.Question)
			}
			if err := w.store.MarkAwaiting(ctx, "run-w", sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			if waiting, err := w.e.answerWaits(ctx, "swe"); err != nil || waiting != 1 || len(w.answers()) != 0 {
				t.Fatalf("while its run works the wait is answered %v (%d waiting, %v)", w.answers(), waiting, err)
			}
			tc.leave(t, w, target)
			if _, err := w.e.answerWaits(ctx, "swe"); err != nil {
				t.Fatal(err)
			}
			if _, err := w.e.answerWaits(ctx, "swe"); err != nil {
				t.Fatal(err)
			}
			got := w.answers()
			if len(got) != 1 {
				t.Fatalf("the wait was answered %d times, want once: %+v", len(got), got)
			}
			given := got[0]
			if given.TurnID != "run-w" || given.LaunchID != waiter || given.Waited == nil {
				t.Fatalf("the wait is answered as %+v", given)
			}
			if waited := *given.Waited; waited.Turn != "run-t" || waited.Left != tc.left ||
				waited.Outcome != tc.outcome || waited.Report != tc.report {
				t.Errorf("the run waited for is said to have left as %+v", waited)
			}
		})
	}
}

// A WAIT THAT WOULD CLOSE A CYCLE OF RUNS IS REFUSED. A run waiting for one
// that waits on it, directly or through a third, is refused before anything is
// recorded, as is a wait on itself or on a run holding no slot; a wait on a
// chain of runs ending at one waiting on nobody is recorded.
//
// Mutation: check only a direct cycle (cycle-one-hop), and the three-run ring
// is recorded; walk one hop and call the rest a cycle, and the chain is refused.
func TestAWaitThatWouldCloseACycleOfRunsIsRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRunsRig(t)
	jobs := map[string]string{}
	for _, turn := range []string{"run-a", "run-b", "run-c", "run-d"} {
		jobs[turn] = r.launch(t, turn, "ana", "claude-code", "work of "+turn, "")
	}
	parked := r.launch(t, "run-p", "ana", "claude-code", "a parked run", "")
	r.park(t, "run-p", parked)
	// run-b waits on run-c, and run-c on run-a, each still working as its
	// harness ends.
	for waiter, target := range map[string]string{"run-b": "run-c", "run-c": "run-a"} {
		if err := r.desk.Wait(ctx, waiter, jobs[waiter], target, "its branch comes first", ""); err != nil {
			t.Fatalf("%s waiting on %s: %v", waiter, target, err)
		}
	}
	for target, want := range map[string]builtin.RunRefusal{
		"run-c": builtin.RunRefusedCycle, "run-b": builtin.RunRefusedCycle, "run-a": builtin.RunRefusedSelf,
		"run-p": builtin.RunRefusedNotWorking,
	} {
		if got := refusedFor(r.desk.Wait(ctx, "run-a", jobs["run-a"], target, "its branch comes first", "")); got != want {
			t.Errorf("run-a waiting on %s was refused %q, want %q", target, got, want)
		}
	}
	if row := mustRow(t, r.store, "run-a"); row.WaitsFor != nil || row.Question != "" {
		t.Fatalf("a refused wait was recorded: %+v", row.WaitsFor)
	}
	// A CHAIN ENDING AT A RUN WAITING ON NOBODY is no cycle, however long:
	// run-c waits on run-a, which waits on nothing.
	if err := r.desk.Wait(ctx, "run-d", jobs["run-d"], "run-c", "its branch comes first", ""); err != nil {
		t.Errorf("a wait closing no cycle was refused: %v", err)
	}
}

// THE RUN CALLS COUNTER'S CATALOGUE ENTRY NAMES EVERY VALUE IT COUNTS but the
// run tools'. The metrics catalogue is a leaf the assistant imports, reading
// neither this package's values nor the tools' names, so its text names the
// tools by role (a rename moves nothing it says) and this holds the rest to
// what is counted: every outcome, every refusal's reason and the engine's own
// answer to a wait.
//
// Mutation: add a refusal reason or an outcome, or rename `wait_answered`,
// without the catalogue's text, and this is red.
func TestTheRunCallsCounterNamesEveryValueItCounts(t *testing.T) {
	t.Parallel()
	var shows string
	for _, in := range metrics.Catalogue() {
		if in.Name == metrics.SeatRunCalls {
			shows = in.Shows
		}
	}
	if shows == "" {
		t.Fatalf("the catalogue has no entry for %s", metrics.SeatRunCalls)
	}
	var counted []string
	for _, tool := range runCallTools {
		if !slices.Contains([]runCallTool{runToolList, runToolWait}, tool) {
			counted = append(counted, string(tool))
		}
	}
	for _, outcome := range runCallOutcomes {
		counted = append(counted, string(outcome))
	}
	for _, reason := range builtin.RunRefusals {
		counted = append(counted, string(reason))
	}
	for _, value := range counted {
		if !strings.Contains(shows, "`"+value+"`") {
			t.Errorf("%s's catalogue text names no `%s`, a value it counts", metrics.SeatRunCalls, value)
		}
	}
}

// launchOn is turn's run of seat working for requester, charged to item and in
// conversation, under a harness that reads notes; it answers the run's job.
func (r *runsRig) launchOn(t *testing.T, turn, seat, requester, item, conversation string) string {
	t.Helper()
	agent := uuid.NewSHA1(uuid.NameSpaceOID, []byte(seat)).String()
	run := sandbox.PendingRun{TurnID: turn, AgentID: agent, AgentHandle: seat, Role: seat, Harness: "claude-code",
		Requester: requester, TaskDescription: "work of " + turn, ConversationKey: conversation, TraceID: "tr-1",
		CreatedAt: time.Now().UTC(), Steer: sandbox.RunSteer{Seat: r.steers.anchor(turn, agent, seat)}}
	if item != "" {
		run.WorkItem = &types.WorkItem{Backend: types.WorkWorklet, ID: item, Key: item}
	}
	opened, err := r.store.BeginLaunch(t.Context(), run, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch %s: %v", turn, err)
	}
	if suspended, err := r.store.MarkSuspended(t.Context(), turn,
		sandbox.Suspension{Launch: sandboxtest.JobOf(t, r.store, turn),
			State: json.RawMessage(`{"version":4}`), Iteration: 1}); err != nil || !suspended {
		t.Fatalf("MarkSuspended %s = %v, %v", turn, suspended, err)
	}
	return opened.LaunchID
}

// charted is r over the chart the audience cases read: agent seats cto, swe
// and qa, and ada, a person.
func (r *runsRig) charted(t *testing.T) *runsRig {
	t.Helper()
	r.e.epoch.current.Store(&Company{Org: audienceChart(t)})
	return r
}

// OTHER SEATS' RUNS ON THE SAME WORK ARE LISTED BY HOW THEY RELATE. A run is
// shown, after its own seat's, other seats' runs on its work item, in its
// conversation or on an item the tracker links to its item, each naming its
// seat and relation, another requester's by stage and item alone; a run of
// another seat on other work is not shown.
//
// Mutation: drop the linked items from the listing's work (own-item-only), or
// show another seat's run on other work, and this goes red.
func TestOtherSeatsRunsOnTheSameWorkAreListedByHowTheyRelate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRunsRig(t)
	r.desk.links = func(context.Context, types.WorkItem) []string {
		return []string{types.WorkItem{Backend: types.WorkWorklet, ID: "ENG-2"}.Ref()}
	}
	r.launchOn(t, "run-a", "swe", "ana", "ENG-1", "chatlet:c1")
	r.launchOn(t, "run-own", "swe", "ana", "", "")
	r.launchOn(t, "run-item", "qa", "ana", "ENG-1", "")
	r.launchOn(t, "run-thread", "pm", "ana", "", "chatlet:c1")
	r.launchOn(t, "run-linked", "ops", "bob", "ENG-2", "")
	r.launchOn(t, "run-far", "qa", "ana", "ENG-9", "chatlet:c9")
	around, err := r.desk.Around(ctx, &turnctx.Turn{RunID: "run-a"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]prompts.RunAround{}
	var order []string
	for _, run := range around {
		got[run.Turn], order = run, append(order, run.Turn)
	}
	if len(order) != 4 || order[0] != "run-own" || !got["run-own"].OwnSeat {
		t.Fatalf("run-a is shown %v, want its seat's run first and three of other seats'", order)
	}
	for turn, want := range map[string]prompts.RunRelation{"run-item": prompts.RelationSameItem,
		"run-thread": prompts.RelationSameConversation, "run-linked": prompts.RelationLinkedItem} {
		if run := got[turn]; run.OwnSeat || run.Relation != want {
			t.Errorf("%s is shown as %+v, want another seat's run %s", turn, run, want)
		}
	}
	if linked := got["run-linked"]; linked.SameRequester || linked.Title != "" {
		t.Errorf("another requester's run of another seat is shown as %+v", linked)
	}
	if brief := prompts.RunsAround(around, provenance.NewBoundary(), prompts.RunsMeet{}); !strings.Contains(brief,
		"turn `run-item` (seat qa), running, on the same work item as yours") {
		t.Errorf("the brief does not relate another seat's run:\n%s", brief)
	}
}

// A RUN IS SHOWN WHO WORKS ON ANOTHER PART OF ITS GOAL, after the runs on its own work: the
// runs of other seats on items under the same top-level one, each by which part it is on, its
// title told where the turn may read the tracker for whom it works for (ADR-0109). The tracker
// is asked once, about the items being worked on alone; a failed read tells of no such run and
// costs the listing nothing else. A run shown so can be waited for.
//
// Mutations, each red: call one linked to the caller's item a part of its goal; show a run on
// other work; tell a title whatever the turn may read; or fail the listing with the read.
func TestARunIsShownWhoWorksOnAnotherPartOfItsGoal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, turn := sessionsRig(t)
	r.desk.links = func(context.Context, types.WorkItem) []string { return []string{taskItem("2").Ref()} }
	var asked []worklet.SameTreeQuery
	var fails error
	r.desk.tree = func(_ context.Context, q worklet.SameTreeQuery) (map[string]worklet.TreeTask, error) {
		asked = append(asked, q)
		return map[string]worklet.TreeTask{"2": {Title: "read the file"}, "5": {Title: "write the parser"}}, fails
	}
	r.launchOn(t, "run-part", "qa", "cto", "5", "")
	r.launchOn(t, "run-bobs", "cto", "bob", "5", "")
	r.launchOn(t, "run-linked", "qa", "bob", "2", "")
	r.launchOn(t, "run-far", "qa", "cto", "9", "")
	r.launchOn(t, "run-own", "swe", "cto", "5", "")
	type line struct {
		turn, title string
		relation    prompts.RunRelation
	}
	const linked, part = prompts.RelationLinkedItem, prompts.RelationSameTopLevelItem
	for name, tc := range map[string]struct {
		grants []iam.Grant
		fails  error
		want   []line
	}{
		"work read through Worklet": {grants: []iam.Grant{iam.GrantWorklet}, want: []line{{"run-own", "", ""},
			{"run-linked", "read the file", linked}, {"run-part", "write the parser", part},
			{"run-bobs", "write the parser", part}}},
		"work with no task tracking": {grants: []iam.Grant{iam.GrantDoclet}, want: []line{{"run-own", "", ""},
			{"run-linked", "", linked}, {"run-part", "", part}, {"run-bobs", "", part}}},
		"a tracker that cannot say": {grants: []iam.Grant{iam.GrantWorklet}, fails: errors.New("no node answers"),
			want: []line{{"run-own", "", ""}, {"run-linked", "", linked}}},
	} {
		turn.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "cto", Grants: &tc.grants}
		asked, fails = nil, tc.fails
		around, err := r.desk.Around(ctx, turn)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got []line
		for _, run := range around {
			got = append(got, line{run.Turn, run.ItemTitle, run.Relation})
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: the run is shown %+v, want %+v", name, got, tc.want)
		}
		if want := []worklet.SameTreeQuery{{Of: "1", Among: []string{"5", "2", "9"}, Fresh: statelog.Freshness{
			Level: statelog.DefaultReadLevel(statelog.SurfaceSeat)}}}; !reflect.DeepEqual(asked, want) {
			t.Errorf("%s: the tracker is asked %+v, want %+v", name, asked, want)
		}
	}
	fails = nil
	job := sandboxtest.JobOf(t, r.store, "run-a")
	if err := r.desk.Wait(ctx, "run-a", job, "run-part", "its parser first", ""); err != nil {
		t.Errorf("a run on another part of the goal could not be waited for: %v", err)
	}
}

// listings is a store counting the listings of its runs.
type listings struct {
	sandbox.PendingStore
	made atomic.Int32
}

func (l *listings) ListActive(ctx context.Context) ([]sandbox.PendingRun, error) {
	l.made.Add(1)
	return l.PendingStore.ListActive(ctx)
}

func (l *listings) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	l.made.Add(1)
	return l.PendingStore.ListActiveForSeat(ctx, handle)
}

// THE RUNS AROUND A RUN ARE ONE BOUNDED LISTING: every other run of its seat, then at most
// [sandbox.MaxRunsAround] of other seats', those on its work before those on other parts of
// its goal however long each has been at it, and all of them off one listing of the runs.
//
// Mutations, each red: bound the others by age alone; bound the seat's own; or list the runs
// a second time.
func TestTheRunsAroundARunAreOneBoundedListing(t *testing.T) {
	t.Parallel()
	r := newRunsRig(t)
	store := &listings{PendingStore: r.store}
	r.e.sandbox.Store(&sandboxRuntime{pending: store, coordinator: r.e.sandbox.Load().coordinator})
	r.desk.tree = func(context.Context, worklet.SameTreeQuery) (map[string]worklet.TreeTask, error) {
		return map[string]worklet.TreeTask{"5": {Title: "write the parser"}}, nil
	}
	var want []string
	launch := func(name, seat, item string, n, shown int) {
		for i := range n {
			turn := fmt.Sprintf("%s-%d", name, i)
			r.launchOn(t, turn, seat, "ana", item, "")
			if i < shown {
				want = append(want, turn)
			}
		}
	}
	r.launchOn(t, "run-a", "swe", "ana", "1", "")
	launch("own", "swe", "7", sandbox.MaxRunsAround+1, sandbox.MaxRunsAround+1)
	launch("part", "qa", "5", sandbox.MaxRunsAround, 0)
	launch("near", "qa", "1", 3, 3)
	for i := range sandbox.MaxRunsAround - 3 {
		want = append(want, fmt.Sprintf("part-%d", i))
	}
	around, err := r.desk.Around(t.Context(), &turnctx.Turn{RunID: "run-a"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, run := range around {
		got = append(got, run.Turn)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the runs around run-a are %v, want %v", got, want)
	}
	if made := store.made.Load(); made != 1 {
		t.Errorf("the runs were listed %d times, want once", made)
	}
}

// recordWrote records a call of turn's job that created or wrote records, as
// the bridge records a call's update.
func (r *runsRig) recordWrote(t *testing.T, turn, job string, records ...types.WrittenRecord) {
	t.Helper()
	row := mustRow(t, r.store, turn)
	if _, err := r.store.AppendBridgeCall(t.Context(), turn, sandbox.BridgeAppend{Launch: job, Round: row.Round,
		Call:  sandbox.BridgeCall{Name: "create_work_item", Seq: 1, StartedAt: time.Now().UTC()},
		Wrote: records}); err != nil {
		t.Fatalf("AppendBridgeCall %s: %v", turn, err)
	}
}

// A RUN AND THE RUN ON THE TICKET IT FILED SEE EACH OTHER. A run answering a
// chat thread files a ticket and posts in a second thread through its tools;
// the ticket wakes another seat and a reply in the second thread a third. Each
// woken run is shown the thread's as the run that filed or wrote what it is
// on, and the thread's run, in its brief and `list_runs`, each of them as a run
// on what it filed or wrote, though none shares another's item or
// conversation. The keys are the real ones: a thread's as Chatlet records a
// post and stamps a reply in it, an item's conversation as the tracker names
// it. A run whose calls wrote other work is shown to none.
//
// Mutation: relate the runs by item and conversation alone (written-unmatched),
// or name both ways alike (one-way), and this goes red.
func TestARunAndTheRunOnTheTicketItFiledSeeEachOther(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRunsRig(t)
	threadOf := func(room, message string) string {
		return chatlet.MessageConversation(chatlet.Channel{ID: room, Kind: chatlet.KindPublic},
			chatlet.Message{ID: message})
	}
	ticket := types.WorkItem{Backend: types.WorkWorklet, ID: "ENG-7"}
	thread := r.launchOn(t, "run-thread", "swe", "ana", "", threadOf("room-1", "msg-0"))
	r.recordWrote(t, "run-thread", thread, types.ItemWritten(ticket),
		types.ConversationWritten(threadOf("room-2", "msg-4")))
	r.launchOn(t, "run-ticket", "qa", "ana", "ENG-7", worklet.ItemConversation("ENG-7"))
	r.launchOn(t, "run-reply", "pm", "ana", "", threadOf("room-2", "msg-4"))
	other := r.launchOn(t, "run-other", "ops", "ana", "ENG-9", threadOf("room-9", "msg-0"))
	r.recordWrote(t, "run-other", other, types.ItemWritten(types.WorkItem{Backend: types.WorkWorklet, ID: "ENG-8"}),
		types.ConversationWritten(threadOf("room-7", "msg-0")))
	for caller, want := range map[string]map[string]prompts.RunRelation{
		"run-ticket": {"run-thread": prompts.RelationWroteWhatYouAreOn},
		"run-reply":  {"run-thread": prompts.RelationWroteWhatYouAreOn},
		"run-thread": {"run-ticket": prompts.RelationOnWhatYouWrote, "run-reply": prompts.RelationOnWhatYouWrote},
		"run-other":  {},
	} {
		around, err := r.desk.Around(ctx, &turnctx.Turn{RunID: caller})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]prompts.RunRelation{}
		for _, run := range around {
			got[run.Turn] = run.Relation
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s is shown %v, want %v", caller, got, want)
		}
	}
	b := provenance.NewBoundary()
	list := builtin.NewRunTools(r.desk)[0]
	got, err := list.CallForTurn(turnctx.WithJob(ctx, thread), &turnctx.Turn{RunID: "run-thread", Boundary: b}, nil)
	if err != nil || got.Failed {
		t.Fatalf("list_runs = %+v, %v", got, err)
	}
	if !strings.Contains(got.Output, `"`+string(prompts.RelationOnWhatYouWrote)+`"`) {
		t.Errorf("list_runs does not relate the woken runs to the thread's:\n%s", got.Output)
	}
	around, err := r.desk.Around(ctx, &turnctx.Turn{RunID: "run-ticket"})
	if err != nil {
		t.Fatal(err)
	}
	if brief := prompts.RunsAround(around, b, prompts.RunsMeet{}); !strings.Contains(brief,
		"turn `run-thread` (seat swe), running, it filed or wrote the work item or conversation you are on") {
		t.Errorf("the ticket's run's brief does not say the thread's run filed its work:\n%s", brief)
	}
}

// A WAIT CYCLE THROUGH ANOTHER SEAT'S RUN IS REFUSED. The walk follows each wait
// into another seat's runs, reading a run the caller is not shown, so a ring
// through two seats is refused as one within a seat is; a wait on another
// seat's run of another requester is refused before it.
//
// Mutation: walk only the runs the caller is shown (shown-only), and the ring
// through a run of another item is recorded.
func TestAWaitCycleThroughAnotherSeatsRunIsRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRunsRig(t).charted(t)
	jobs := map[string]string{
		"run-a":   r.launchOn(t, "run-a", "swe", "founder", "ENG-1", ""),
		"run-b":   r.launchOn(t, "run-b", "qa", "founder", "ENG-1", ""),
		"run-d":   r.launchOn(t, "run-d", "qa", "founder", "ENG-7", ""),
		"run-bob": r.launchOn(t, "run-bob", "qa", "bob", "ENG-1", ""),
	}
	// run-b waits on run-d, its own seat's, and run-d on run-a, a run it is
	// not shown, as a record of its wait any writer could make.
	if err := r.desk.Wait(ctx, "run-b", jobs["run-b"], "run-d", "its migration first", ""); err != nil {
		t.Fatal(err)
	}
	wait := &sandbox.RunWait{Turn: "run-a", Seat: "swe", Reason: "the API first"}
	if got, err := r.store.RecordAsk(ctx, "run-d", jobs["run-d"], sandbox.Ask{
		Question: sandbox.RunWaitQuestion(wait.Reason), Wait: wait}); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk of run-d's wait = %v, %v", got, err)
	}
	if got := refusedFor(r.desk.Wait(ctx, "run-a", jobs["run-a"], "run-b", "its tests first", "")); got !=
		builtin.RunRefusedCycle {
		t.Errorf("a ring through another seat's runs was refused %q, want cycle", got)
	}
	if got := refusedFor(r.desk.Wait(ctx, "run-a", jobs["run-a"], "run-bob", "its tests first", "")); got !=
		builtin.RunRefusedRequester {
		t.Errorf("a wait on another seat's run of another requester was refused %q, want requester", got)
	}
}

// A JOB PARKED ON ITS OWN CALL IS ANSWERED ONCE, AT ITS PARK. A call its
// harness was answered still running before its ceiling parks the job on it,
// put to nobody; nothing answers it while the job still works, and once its
// run is collected and parked (which waited for the call first) the wait is
// answered at once, as an answer by turn to that job naming the call, and
// only once.
//
// Mutation: answer a call wait while its job still works (answer-early), or
// leave it to the target-run branch, and this goes red.
func TestAJobParkedOnItsOwnCallIsAnsweredOnceAtItsPark(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newWaitsRig(t)
	job := w.launch(t, "run-c", "ana", "claude-code", "fix the login page", "ENG-1")
	call := sandbox.CallWait{Tool: "delegate", Seq: 4}
	if outcome, err := w.store.RecordAsk(ctx, "run-c", job, sandbox.Ask{Call: &call}); err != nil ||
		outcome != sandbox.AskRecorded {
		t.Fatalf("parking the job on its call: %v, %v", outcome, err)
	}
	if waiting, err := w.e.answerWaits(ctx, "swe"); err != nil || len(w.answers()) != 0 {
		t.Fatalf("while its job still works the call wait is answered %v (%d waiting, %v)", w.answers(),
			waiting, err)
	}
	if err := w.store.MarkAwaiting(ctx, "run-c", sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := w.e.answerWaits(ctx, "swe"); err != nil {
			t.Fatal(err)
		}
	}
	got := w.answers()
	if len(got) != 1 {
		t.Fatalf("the call wait was answered %d times, want once: %+v", len(got), got)
	}
	if given := got[0]; given.TurnID != "run-c" || given.LaunchID != job || given.Waited != nil ||
		len(given.Called) != 1 || given.Called[0] != (types.CallReturned{Tool: "delegate", Seq: 4}) {
		t.Errorf("the call wait is answered as %+v", given)
	}
}

// A RUN PARKED ON ITS OWN CALLS HAS NOT LEFT ITS SEAT. The engine answers such
// a park at once and the run carries straight on, so to every other run it is
// working: a wait on it is not answered by the park, a new wait on it is
// taken, and it is listed as running, never as waiting for a run.
//
// Mutation: drop the own-calls case from waitedOf, and the waiting run is
// woken with a false account of a run that never left; drop it from the
// wait's refusal, and a wait on the run is refused; drop it from StageOf, and
// the run is listed as waiting_for_run.
func TestARunParkedOnItsOwnCallsHasNotLeftItsSeat(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newWaitsRig(t)
	parked := w.launch(t, "run-c", "ana", "claude-code", "fix the login page", "ENG-1")
	waiter := w.launch(t, "run-w", "ana", "claude-code", "ship the release", "ENG-1")
	if err := w.desk.Wait(ctx, "run-w", waiter, "run-c", "its fix first", ""); err != nil {
		t.Fatal(err)
	}
	call := sandbox.CallWait{Tool: "delegate", Seq: 4}
	if outcome, err := w.store.RecordAsk(ctx, "run-c", parked, sandbox.Ask{Call: &call}); err != nil ||
		outcome != sandbox.AskRecorded {
		t.Fatalf("parking the job on its call: %v, %v", outcome, err)
	}
	for _, turn := range []string{"run-w", "run-c"} {
		if err := w.store.MarkAwaiting(ctx, turn, sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.e.answerWaits(ctx, "swe"); err != nil {
		t.Fatal(err)
	}
	for _, given := range w.answers() {
		if given.TurnID == "run-w" {
			t.Errorf("the wait on a run parked on its own call was answered: %+v", given)
		}
	}
	if got := len(w.answers()); got != 1 {
		t.Errorf("%d answers were given, want the parked call's own: %+v", got, w.answers())
	}
	other := w.launch(t, "run-x", "ana", "claude-code", "update the docs", "ENG-1")
	if err := w.desk.Wait(ctx, "run-x", other, "run-c", "its fix first", ""); err != nil {
		t.Errorf("a wait on a run parked on its own call was refused: %v", err)
	}
	row, found, err := w.store.Get(ctx, "run-c")
	if err != nil || !found {
		t.Fatalf("Get: %v, %v", found, err)
	}
	if stage := sandbox.StageOf(row); stage != sandbox.StageRunning {
		t.Errorf("a run parked on its own call is listed as %q, want running", stage)
	}
}

// A RUN IS TOLD ITS SEAT'S OWN ENDED TURNS WHOEVER ASKED FOR THEM: asked of the log
// for the run's conversation and work item, since its turn first read the
// conversation or, where it read none, since its work began, and after the position
// its last brief told through; and each told with its words and whom it worked for,
// another requester's among them. A company that keeps no session tells none.
//
// Mutation: withhold another requester's turn or its words, ask from the wrong mark
// (the row's creation, where the work began before it), or read the log with the
// switch off, and this goes red.
func TestARunIsToldItsSeatsEndedTurnsWhoeverAsked(t *testing.T) {
	t.Parallel()
	r := newRunsRig(t)
	began := time.Now().UTC().Add(-time.Minute)
	r.begin(t, sandbox.PendingRun{TurnID: "run-a", AgentID: sweAgent, AgentHandle: "swe", Role: "SWE",
		Harness: "claude-code", Requester: "ana", TaskDescription: "fix the login page", ConversationKey: "chatlet:c1",
		TraceID: "tr-1", CreatedAt: time.Now().UTC(), WorkSince: began,
		WorkItem: &types.WorkItem{Backend: types.WorkWorklet, ID: "ENG-1", Key: "ENG-1"},
		Steer:    sandbox.RunSteer{Seat: r.steers.anchor("run-a", sweAgent, "swe")}})
	run := mustRow(t, r.store, "run-a")
	at := func(seq uint64) statelog.Position {
		return statelog.Position{Stream: executordomain.Domain{}.Stream().Name, Generation: 1, Seq: seq}
	}
	ended := func(turn, conversation, item string, seq uint64, worked *executorkeep.WorkedFor) executordomain.Session {
		return executordomain.Session{Handle: "swe", Turn: turn, ConversationKey: conversation, WorkItem: item,
			WorkedFor: worked, AskExcerpt: "asked " + turn, EndedAtPosition: at(seq),
			Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, CompletedWork: "landed " + turn}}
	}
	item := run.WorkItem.Ref()
	var asked executordomain.EndedSinceAsk
	r.desk.ended = func(_ context.Context, ask executordomain.EndedSinceAsk) (executordomain.EndedSince, error) {
		asked = ask
		return executordomain.EndedSince{Total: 3, Unbriefed: 2, Position: at(40), Turns: []executordomain.Session{
			ended("bobs", "chatlet:c1", "", 10, &executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "bob"}),
			ended("items", "chatlet:c9", item, 20, &executorkeep.WorkedFor{Kind: executorkeep.WorkedForOwn}),
			ended("served", "chatlet:c8", "", 30, nil)}}, nil
	}
	got, err := r.desk.Meanwhile(t.Context(), "run-a", 7)
	if err != nil {
		t.Fatal(err)
	}
	if asked.Handle != "swe" || asked.ConversationKey != "chatlet:c1" || asked.WorkItem != item || asked.Briefed != 7 ||
		asked.After != 0 || !asked.At.Equal(began) {
		t.Errorf("the log was asked %+v", asked)
	}
	if got.Total != 3 || got.Unbriefed != 2 || got.Briefed != 7 || got.Through != at(40).Packed() || len(got.Turns) != 3 {
		t.Fatalf("the run is told %+v", got)
	}
	for i, want := range []struct {
		turn, kind, name   string
		conversation, item bool
	}{{"bobs", "seat", "bob", true, false}, {"items", "own", "", false, true}, {"served", "", "", true, false}} {
		s := got.Turns[i]
		if s.Turn != want.turn || s.Ask != "asked "+want.turn || s.CompletedWork != "landed "+want.turn ||
			s.ForKind != want.kind || s.For != want.name || s.SameConversation != want.conversation ||
			s.SameItem != want.item {
			t.Errorf("turn %d is told as %+v, want %+v with its words", i, s, want)
		}
	}

	read := at(5).Packed()
	r.begin(t, sandbox.PendingRun{TurnID: "run-b", AgentID: sweAgent, AgentHandle: "swe", Role: "SWE",
		Harness: "claude-code", Requester: "ana", TaskDescription: "carry on", ConversationKey: "chatlet:c1",
		TraceID: "tr-1", CreatedAt: time.Now().UTC(), Base: &sandbox.ConversationBase{ReadThrough: read},
		Steer: sandbox.RunSteer{Seat: r.steers.anchor("run-b", sweAgent, "swe")}})
	if _, err := r.desk.Meanwhile(t.Context(), "run-b", 0); err != nil {
		t.Fatal(err)
	}
	if asked.After != read {
		t.Errorf("a turn that read its conversation through %d asks after %d", read, asked.After)
	}

	off := &Company{Config: &config.Company{}}
	off.Config.TurnEngine.ConversationSession.Enabled = org.Off()
	r.e.epoch.current.Store(off)
	if got, err := r.desk.Meanwhile(t.Context(), "run-a", 7); err != nil || got.Total != 0 || len(got.Turns) != 0 {
		t.Errorf("with the switch off the run is told %+v, %v", got, err)
	}
}

// THE BYTES DECIDE HOW MANY ENDED TURNS ARE TOLD, not their number: as many short turns
// of a busy chat as the read hands over are each told, and leave little of the section
// unused.
//
// Mutation: hand over half as many, and most of the section stays empty.
func TestTheShortTurnsOfABusyChatFillTheirSection(t *testing.T) {
	t.Parallel()
	m := prompts.Meanwhile{Total: executordomain.MaxEndedSince}
	for i := range executordomain.MaxEndedSince {
		m.Turns = append(m.Turns, prompts.SeatTurn{TurnEnding: prompts.TurnEnding{Turn: uuid.NewString(),
			EndedAt: time.Unix(int64(i), 0), Outcome: string(executorkeep.OutcomeCompleted), Delivered: true,
			Ask: strings.Repeat("a", 100), CompletedWork: strings.Repeat("w", 200)},
			SameConversation: true, ForKind: "seat", For: "bob", Position: int64(i + 1)})
	}
	got := prompts.SeatMeanwhile(m, "swe", provenance.NewBoundary())
	if told := strings.Count(got, "\n### Turn "); told != len(m.Turns) || len(got) < prompts.MeanwhileMaxBytes*3/4 {
		t.Errorf("%d of %d short turns are told, in %d of the section's %d bytes", told, len(m.Turns), len(got),
			prompts.MeanwhileMaxBytes)
	}
}

// A STOPPED RUN IS SHOWN IN FLIGHT, finishing, until how it ended is said, and as an
// ended turn from then on: never in neither list, nor in both.
//
// Mutation: drop a run from those in flight once its ending is decided, or keep it there
// once its row owes its end, and this goes red.
func TestAStoppedRunIsInFlightUntilItsEndIsSaid(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRunsRig(t)
	r.launch(t, "run-a", "ana", "claude-code", "fix the login page", "ENG-1")
	r.launch(t, "run-b", "ana", "claude-code", "add the logout button", "ENG-1")
	r.desk.ended = func(context.Context, executordomain.EndedSinceAsk) (executordomain.EndedSince, error) {
		return executordomain.EndedSince{}, nil
	}
	shown := func(when, stage string, ended int) {
		t.Helper()
		around, err := r.desk.Around(ctx, &turnctx.Turn{RunID: "run-a"})
		if err != nil {
			t.Fatal(err)
		}
		meanwhile, err := r.desk.Meanwhile(ctx, "run-a", 0)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		for _, run := range around {
			got = run.Stage
		}
		if got != stage || len(meanwhile.Turns) != ended {
			t.Errorf("%s: the run is shown in flight as %q and %d turns are told as ended, want %q and %d",
				when, got, len(meanwhile.Turns), stage, ended)
		}
	}
	shown("at work", string(sandbox.StageRunning), 0)
	if _, ok, err := r.store.DecideEnding(ctx, "run-b", sandbox.Decision{Reason: "stopped",
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	shown("its ending decided", string(sandbox.StageFinishing), 0)
	if _, wrote, err := r.store.OweEnd(ctx, "run-b", []byte(`{"outcome":"stopped"}`), sandbox.EndFacts{}); err != nil || !wrote {
		t.Fatalf("OweEnd: %v, %v", wrote, err)
	}
	shown("its end owed", "", 1)
}

// A RUN WAITED FOR ENDED AS THE LOG SAYS, also where a later turn's end took its row.
//
// Mutation: read a taken row as none, and the wait is answered as if the run had gone
// with nothing said.
func TestAWaitedRunsEndIsReadThoughALaterTurnTookItsRow(t *testing.T) {
	t.Parallel()
	landed := executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, CompletedWork: "landed it"}
	unread := errors.New("no node answers")
	for name, c := range map[string]struct {
		read  executordomain.SessionRead
		err   error
		ended bool
		fails error
	}{
		"its row stands": {read: executordomain.SessionRead{Session: executordomain.Session{Ending: &landed,
			Emails: executorkeep.EmailOfMany}}, ended: true},
		"its row taken": {err: fmt.Errorf("read: %w", &executordomain.TakenError{Turn: "run-b", Ending: landed,
			Emails: executorkeep.EmailOfMany}), ended: true},
		"no row":    {err: executordomain.ErrNotFound},
		"not ended": {},
		"not read":  {err: unread, fails: unread},
	} {
		got, held, ended, err := endingRead(c.read, c.err)
		if ended != c.ended || !errors.Is(err, c.fails) || ended && (got.CompletedWork != landed.CompletedWork ||
			held != executorkeep.EmailOfMany) {
			t.Errorf("%s: the run ended %v as %+v, %v; want %v, %v", name, ended, got, err, c.ended, c.fails)
		}
	}
}

// A TURN WHOSE END IS DECIDED AND NOT YET LOGGED IS TOLD, off its run's row: one in
// the run's conversation or on its item, whoever asked, counted as ended since the
// last brief; once where the log has it by then. Not one of other work, one still
// undecided, or one whose end this build cannot read.
//
// Mutation: read the log alone, tell a run's end twice, or tell any run of the seat,
// and this goes red.
func TestATurnWhoseEndIsNotLoggedYetIsTold(t *testing.T) {
	t.Parallel()
	r := newRunsRig(t)
	seat := func(turn, requester, item, conversation, end string) {
		t.Helper()
		run := sandbox.PendingRun{TurnID: turn, AgentID: sweAgent, AgentHandle: "swe", Role: "SWE",
			Harness: "claude-code", Requester: requester, TaskDescription: "asked " + turn, ConversationKey: conversation,
			TraceID: "tr-1", CreatedAt: time.Now().UTC(),
			Steer: sandbox.RunSteer{Seat: r.steers.anchor(turn, sweAgent, "swe")}}
		if item != "" {
			run.WorkItem = &types.WorkItem{Backend: types.WorkWorklet, ID: item, Key: item}
		}
		r.begin(t, run)
		if end == "" {
			return
		}
		if _, wrote, err := r.store.OweEnd(t.Context(), turn, []byte(end), sandbox.EndFacts{}); err != nil || !wrote {
			t.Fatalf("OweEnd %s: %v, %v", turn, wrote, err)
		}
	}
	const landed = `{"outcome":"completed","completed_work":"landed it"}`
	seat("run-a", "ana", "ENG-1", "chatlet:c1", "")
	seat("run-talk", "bob", "", "chatlet:c1", landed)
	seat("run-item", "bob", "ENG-1", "chatlet:c2", landed)
	seat("run-both", "ana", "ENG-1", "chatlet:c1", landed)
	seat("run-other", "ana", "ENG-2", "chatlet:c3", landed)
	seat("run-works", "ana", "ENG-1", "chatlet:c1", "")
	seat("run-newer", "ana", "ENG-1", "chatlet:c1", `{"outcome":"an-outcome-of-a-newer-build"}`)
	r.desk.ended = func(context.Context, executordomain.EndedSinceAsk) (executordomain.EndedSince, error) {
		return executordomain.EndedSince{Total: 1, Turns: []executordomain.Session{{Handle: "swe", Turn: "run-both",
			ConversationKey: "chatlet:c1", Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted},
			EndedAtPosition: statelog.Position{Stream: executordomain.Domain{}.Stream().Name, Generation: 1, Seq: 3}}}}, nil
	}
	got, err := r.desk.Meanwhile(t.Context(), "run-a", 0)
	if err != nil {
		t.Fatal(err)
	}
	told := map[string]prompts.SeatTurn{}
	for _, s := range got.Turns {
		told[s.Turn] = s
	}
	if len(got.Turns) != 3 || got.Total != 3 || got.Unbriefed != 2 {
		t.Errorf("the run is told %d turns of %d, %d since its brief: %+v", len(got.Turns), got.Total, got.Unbriefed, got.Turns)
	}
	if s := told["run-talk"]; s.CompletedWork != "landed it" || s.Ask != "asked run-talk" || s.For != "bob" ||
		!s.SameConversation || s.SameItem || s.Position != 0 {
		t.Errorf("the turn of its conversation is told as %+v", s)
	}
	if s := told["run-item"]; !s.SameItem || s.SameConversation {
		t.Errorf("the turn on its item is told as %+v", s)
	}
	if _, ok := told["run-both"]; !ok {
		t.Error("the turn the log has by then is not told")
	}
}

// A WATCH KEEPS NOTHING OF A WAIT PAST ITS BACKSTOP: a run goes on from a wait under another
// job, so nothing reads the one it was answered for again.
//
// Mutation: drop what is past its backstop only where the wait is read again, and the node
// keeps one entry for each wait it ever answered.
func TestAWatchKeepsNothingOfAWaitPastItsBackstop(t *testing.T) {
	t.Parallel()
	var w runWaits
	at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	wait := func(job string) sandbox.PendingRun { return sandbox.PendingRun{TurnID: "run-1", LaunchID: job} }
	if !w.due(wait("job-1"), at) || w.due(wait("job-1"), at.Add(runWaitBackstop-1)) ||
		!w.due(wait("job-1"), at.Add(runWaitBackstop)) {
		t.Error("a wait is not answered once in each backstop")
	}
	if !w.due(wait("job-2"), at.Add(2*runWaitBackstop)) || len(w.delivered) != 1 {
		t.Errorf("the watch holds %v, want the newest wait alone", w.delivered)
	}
}
