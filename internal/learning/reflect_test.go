package learning_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// --- fixtures -------------------------------------------------------------

// stubWorker is one post-turn worker whose every outcome is dialable.
type stubWorker struct {
	name   string
	skip   string
	skipFn func(learning.Turn) string
	out    events.Payload
	err    error
	panics bool

	mu   sync.Mutex
	seen []learning.Turn
}

func (w *stubWorker) Name() string { return w.name }

func (w *stubWorker) Skip(t learning.Turn) string {
	if w.skipFn != nil {
		return w.skipFn(t)
	}
	return w.skip
}

func (w *stubWorker) Reflect(_ context.Context, t learning.Turn) ([]events.Payload, error) {
	w.mu.Lock()
	w.seen = append(w.seen, t)
	w.mu.Unlock()
	if w.panics {
		var boom []int
		_ = boom[3] // a worker's own bug, not a returned error
	}
	if w.out == nil {
		return nil, w.err
	}
	return []events.Payload{w.out}, w.err
}

func (w *stubWorker) turns() []learning.Turn {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]learning.Turn(nil), w.seen...)
}

func (w *stubWorker) ran() int { return len(w.turns()) }

// recordingPub is a publisher that can also fail or blow up.
type recordingPub struct {
	mu     sync.Mutex
	sent   []*events.Event
	topics []string
	err    error
	panics bool
}

func (p *recordingPub) Publish(_ context.Context, topic string, ev *events.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.panics {
		panic("the broker's connection is closed")
	}
	p.sent = append(p.sent, ev)
	p.topics = append(p.topics, topic)
	return p.err
}

// snapshot copies what has been published so far.
//
// Every reader goes through it and none holds the lock while calling another,
// which is not tidiness: last() used to hold p.mu and then build its failure
// message by calling types(), which takes p.mu again. A sync.Mutex is not
// reentrant, so the deadlock was reachable only on the branch where the event
// was MISSING — the branch a mutation run produces. It cost that run ten
// minutes of test timeout instead of a one-line failure.
func (p *recordingPub) snapshot() []*events.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*events.Event(nil), p.sent...)
}

func (p *recordingPub) types() []string {
	var out []string
	for _, ev := range p.snapshot() {
		out = append(out, ev.Type)
	}
	return out
}

func (p *recordingPub) last(t *testing.T, kind string) *events.Event {
	t.Helper()
	sent := p.snapshot()
	for i := len(sent) - 1; i >= 0; i-- {
		if sent[i].Type == kind {
			return sent[i]
		}
	}
	t.Fatalf("no %s was published; saw %v", kind, p.types())
	return nil
}

func (p *recordingPub) count(kind string) int {
	n := 0
	for _, got := range p.types() {
		if got == kind {
			n++
		}
	}
	return n
}

func devOrg(mutate ...func(*org.Role)) *org.Organization {
	r := &org.Role{Name: "Dev"}
	for _, fn := range mutate {
		fn(r)
	}
	return &org.Organization{Name: "Acme", Roles: []*org.Role{r}}
}

// settledTurn is a done turn that engaged with its trigger.
func settledTurn() types.TurnCompleted {
	return types.TurnCompleted{
		Agent: "agent-uuid", AgentHandle: "dev", RoleName: "Dev", TurnID: "t1",
		ToolSequence: []string{"search"}, ReviewOutcome: "done",
		Outcome: "delivered",
	}
}

func reflector(t *testing.T, o *org.Organization, pub queue.Publisher, workers ...learning.Worker) *learning.Reflector {
	t.Helper()
	r, err := learning.NewReflector(o, pub, workers)
	if err != nil {
		t.Fatalf("NewReflector: %v", err)
	}
	return r
}

func reflectOnce(r *learning.Reflector, tc types.TurnCompleted) learning.Reflection {
	return r.Reflect(context.Background(), tc, events.TraceContext{})
}

// --- delivery -------------------------------------------------------------

// A TURN'S WAKE ON THE SEAT'S OWN SUBJECT REACHES THE WORKERS through the
// queue, with the turn's own trace — and a turn_completed does not: the
// dispatcher is attached to the seat's reflection subject, which only the
// seat's holder attaches, never to the fleet-wide event subject every node
// could take it from.
func TestADueReflectionReachesTheWorkersThroughTheSeatsOwnSubject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := memory.New()
	if err := q.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	w := &stubWorker{name: "w"}
	o := devOrg()
	r := reflector(t, o, q, w)
	// THE SEAT'S SUBJECT IS NAMED BY ITS ID, as its holder attaches it.
	seat, ok := o.AgentIDFor(o.Roles[0])
	if !ok {
		t.Fatal("the fixture's seat derives no id")
	}
	if err := q.Subscribe(ctx, topics.AgentReflect(seat), topics.AgentReflectGroup(seat), r.Handle); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ev := due(settledTurn(), events.NewTrace())
	if err := q.Publish(ctx, topics.AgentReflect(seat), ev); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if w.ran() != 1 {
		t.Fatalf("worker ran %d times; the dispatcher did not take the seat's wake", w.ran())
	}
	got := w.turns()[0]
	if got.Event.TurnID != "t1" || got.Role == nil || got.Role.Name != "Dev" {
		t.Errorf("turn = %+v, want the seat resolved from the org", got)
	}
	if got.Trace.TraceID != ev.TraceID {
		t.Errorf("trace = %q, want the turn's own %q", got.Trace.TraceID, ev.TraceID)
	}

	// Counterfactual: the completed turn itself, on the fleet-wide event
	// subject, reaches nobody.
	other := events.New(settledTurn(), events.NewTrace())
	if err := q.Publish(ctx, topics.Event(other.Type), other); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if w.ran() != 1 {
		t.Errorf("worker ran %d times; it is consuming the fleet-wide event subject", w.ran())
	}
}

// due is a turn's reflection wake, as the node that ran it publishes it.
func due(turn types.TurnCompleted, tr events.TraceContext) *events.Event {
	return events.New(types.ReflectionDue{Turn: turn}, tr)
}

func TestAnUnreadableDeliveryIsAckedRatherThanRedelivered(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w"}
	r := reflector(t, devOrg(), &recordingPub{}, w)
	for _, tc := range []struct {
		name string
		ev   *events.Event
	}{
		{"nothing at all", nil},
		{"an envelope with no body", &events.Event{Type: "reflection_due"}},
		{"the completed turn rather than its wake", events.New(settledTurn(), events.TraceContext{})},
		{"another type entirely", events.New(types.EpisodeWritten{}, events.TraceContext{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := r.Handle(context.Background(), tc.ev)
			if res.Outcome != queue.OutcomeAck {
				t.Errorf("outcome = %v, want an ack: redelivering it produces the same non-answer",
					res.Outcome)
			}
		})
	}
	if w.ran() != 0 {
		t.Errorf("worker ran %d times on events it cannot read", w.ran())
	}
}

// Reflection is work about a turn that is already over. A nak would buy a
// second pass to the same conclusion and, on a turn that reliably fails, a
// dead letter nobody is waiting on.
func TestAFailingPassStillAcks(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w", err: errors.New("the vendor is down")}
	r := reflector(t, devOrg(), &recordingPub{err: errors.New("broker refused")}, w)
	ev := due(settledTurn(), events.TraceContext{})
	if res := r.Handle(context.Background(), ev); res.Outcome != queue.OutcomeAck {
		t.Errorf("outcome = %v, want an ack", res.Outcome)
	}
	if w.ran() != 1 {
		t.Errorf("worker ran %d times", w.ran())
	}
}

// --- what reflection swallows ---------------------------------------------

func TestAWorkerFailureIsSwallowedAndNamed(t *testing.T) {
	t.Parallel()
	boom := errors.New("the store refused")
	first := &stubWorker{name: "first", err: boom}
	second := &stubWorker{name: "second", out: types.ReflectionCompleted{TurnID: "t1"}}
	pub := &recordingPub{}
	out := reflectOnce(reflector(t, devOrg(), pub, first, second), settledTurn())

	if !errors.Is(out.Failed["first"], boom) {
		t.Errorf("failed = %v, want the worker's own error kept", out.Failed)
	}
	if second.ran() != 1 {
		t.Error("one worker's failure cost the next one its pass")
	}
	if len(out.Ran) != 2 {
		t.Errorf("ran = %v, want both — a worker that failed still spent the turn's budget", out.Ran)
	}
}

func TestAPanickingWorkerCostsThePassNeitherItsPeersNorItsSentinel(t *testing.T) {
	t.Parallel()
	panicky := &stubWorker{name: "panicky", panics: true}
	after := &stubWorker{name: "after"}
	pub := &recordingPub{}

	out := reflectOnce(reflector(t, devOrg(), pub, panicky, after), settledTurn())

	if out.Failed["panicky"] == nil {
		t.Fatal("a panicking worker was reported as having succeeded")
	}
	if !strings.Contains(out.Failed["panicky"].Error(), "panicked") {
		t.Errorf("error = %v, want it to say what happened", out.Failed["panicky"])
	}
	if after.ran() != 1 {
		t.Error("the worker after the panicking one never ran")
	}
	// The sentinel is what flips the seat back to idle. Losing it leaves
	// the seat rendering as working for ever — the visible half of a bug
	// whose invisible half is simply no learning.
	if pub.count("reflection_completed") != 1 {
		t.Errorf("published %v, want the trailing sentinel", pub.types())
	}
}

func TestAPanickingPublisherDoesNotEscapeTheHandler(t *testing.T) {
	t.Parallel()
	r := reflector(t, devOrg(), &recordingPub{panics: true}, &stubWorker{name: "w"})
	res := r.Handle(context.Background(), due(settledTurn(), events.TraceContext{}))
	if res.Outcome != queue.OutcomeAck {
		t.Errorf("outcome = %v, want an ack; the panic must not reach the consumer goroutine", res.Outcome)
	}
}

func TestAPublishFailureDoesNotUndoTheLearning(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w", out: types.EpisodeWritten{TurnID: "t1"}}
	out := reflectOnce(reflector(t, devOrg(), &recordingPub{err: errors.New("broker refused")}, w), settledTurn())
	if len(out.Ran) != 1 || len(out.Failed) != 0 {
		t.Errorf("pass = %+v; a lost announcement is not a failed worker", out)
	}
}

// --- the gates ------------------------------------------------------------

func TestOnlySettledTurnsReachAWorkerThatAsksForThem(t *testing.T) {
	t.Parallel()
	// The rule is the dispatcher's vocabulary and the worker's policy: the
	// episodist must not record a turn the engine will reattempt, and
	// Turn.Settled is the shared definition.
	settledOnly := func(x learning.Turn) string {
		if x.Settled() {
			return ""
		}
		return "non_terminal"
	}
	for _, tc := range []struct {
		outcome     string
		settledOnly bool
		wantRun     bool
	}{
		{"done", true, true},
		{"failed", true, true},
		{"self_iterate", true, false},
		{"self_iterate", false, true},
		{"", true, false},
		// An outcome nothing recognises is not settled either: only done
		// and failed mean the turn ran its course.
		{"escalated", true, false},
	} {
		t.Run(fmt.Sprintf("%s/settled-only=%v", tc.outcome, tc.settledOnly), func(t *testing.T) {
			t.Parallel()
			w := &stubWorker{name: "w"}
			if tc.settledOnly {
				w.skipFn = settledOnly
			}
			turn := settledTurn()
			turn.ReviewOutcome = tc.outcome
			out := reflectOnce(reflector(t, devOrg(), &recordingPub{}, w), turn)
			if got := w.ran() == 1; got != tc.wantRun {
				t.Errorf("ran = %v, want %v (skips: %v)", got, tc.wantRun, out.Skipped)
			}
			if !tc.wantRun && out.Skipped["w"] != "non_terminal" {
				t.Errorf("skip reason = %q, want non_terminal", out.Skipped["w"])
			}
		})
	}
}

func TestAWorkerThatSkipsIsNotCountedAsHavingRun(t *testing.T) {
	t.Parallel()
	skipped := &stubWorker{name: "skipped", skip: "self_persisted"}
	pub := &recordingPub{}
	out := reflectOnce(reflector(t, devOrg(), pub, skipped), settledTurn())

	if skipped.ran() != 0 {
		t.Error("a worker that declared a skip was dispatched anyway")
	}
	if len(out.Ran) != 0 || out.Skipped["skipped"] != "self_persisted" {
		t.Errorf("pass = %+v", out)
	}
	// The count is what a dashboard plots as "did this company learn
	// anything". A pass whose every worker declined has to read as zero.
	ev := pub.last(t, "reflection_completed")
	if got := ev.Data.(*types.ReflectionCompleted).WorkersRun; got != 0 {
		t.Errorf("workers_run = %d, want 0", got)
	}
}

func TestASeatWhoseRoleIsGoneIsSkipped(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w"}
	pub := &recordingPub{}
	turn := settledTurn()
	turn.AgentHandle = "removed"
	out := reflectOnce(reflector(t, devOrg(), pub, w), turn)
	if out.Skip != learning.SkipNoRole || w.ran() != 0 {
		t.Errorf("pass = %+v, worker ran %d times", out, w.ran())
	}
	if len(pub.types()) != 0 {
		t.Errorf("published %v for a seat that does not exist", pub.types())
	}
	// Counterfactual: the same turn under its real role runs.
	if out := reflectOnce(reflector(t, devOrg(), pub, w), settledTurn()); out.Skip != "" {
		t.Errorf("the control pass skipped: %+v", out)
	}
}

func TestLearningIsOffOnlyWhenTheOperatorSaidSo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		toggle  org.Toggle
		wantRun bool
	}{
		{"silent", org.Toggle{}, true},
		{"explicitly on", org.On(), true},
		{"explicitly off", org.Off(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &stubWorker{name: "w"}
			o := devOrg(func(r *org.Role) { r.LearningEnabled = tc.toggle })
			out := reflectOnce(reflector(t, o, &recordingPub{}, w), settledTurn())
			if got := w.ran() == 1; got != tc.wantRun {
				t.Errorf("ran = %v, want %v (%+v)", got, tc.wantRun, out)
			}
			if !tc.wantRun && out.Skip != learning.SkipRoleDisabled {
				t.Errorf("skip = %q, want %q", out.Skip, learning.SkipRoleDisabled)
			}
		})
	}
}

func TestATurnThatEngagedWithNothingIsSkippedButStillAnnounced(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mutate  func(*types.TurnCompleted)
		wantRun bool
	}{
		// The turn recognised the trigger was for somebody else.
		{"the turn opted out", func(x *types.TurnCompleted) {
			x.ReviewOutcome = string(phase.Skipped)
		}, false},
		// It MEANT to opt out and never said so, so the turn finished
		// `done` having touched nothing outside the engine.
		{"it called nothing and called that done", func(x *types.TurnCompleted) {
			x.ToolSequence = nil
		}, false},
		{"it opted out having called tools anyway", func(x *types.TurnCompleted) {
			x.ReviewOutcome = string(phase.Skipped)
			x.ToolSequence = []string{"slack_post"}
		}, false},
		// A failed turn that called nothing failed AT something, and that
		// is worth learning from.
		{"it called nothing and failed", func(x *types.TurnCompleted) {
			x.ToolSequence = nil
			x.ReviewOutcome = "failed"
		}, true},
		{"it acted and finished done", func(*types.TurnCompleted) {}, true},
		// WHAT IT COMMITTED DECIDES where its tally says: reading with tools
		// and writing nothing taught the seat nothing worth remembering.
		{"it read with tools and committed nothing", func(x *types.TurnCompleted) {
			x.Turn = &types.TurnTally{Outcome: types.OutcomeNothing}
		}, false},
		{"it called nothing and said words", func(x *types.TurnCompleted) {
			x.ToolSequence = nil
			x.Turn = &types.TurnTally{Outcome: types.OutcomeWords}
		}, true},
		{"it moved work", func(x *types.TurnCompleted) {
			x.Turn = &types.TurnTally{Outcome: types.OutcomeMoved}
		}, true},
		// A REPLY ON A VENDOR'S CHAT commits nothing of the engine's own, and
		// the seat still answered somebody: it engaged.
		{"it reached somebody outside the engine and committed nothing", func(x *types.TurnCompleted) {
			x.Turn = &types.TurnTally{Outcome: types.OutcomeNothing}
			x.Acted = true
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &stubWorker{name: "w"}
			pub := &recordingPub{}
			turn := settledTurn()
			tc.mutate(&turn)
			out := reflectOnce(reflector(t, devOrg(), pub, w), turn)

			if got := w.ran() == 1; got != tc.wantRun {
				t.Fatalf("ran = %v, want %v (%+v)", got, tc.wantRun, out)
			}
			if tc.wantRun {
				return
			}
			if out.Skip != learning.SkipNoEngagement {
				t.Errorf("skip = %q, want %q", out.Skip, learning.SkipNoEngagement)
			}
			// A turn the dispatcher DECIDED not to learn from and a turn
			// reflection never reached look identical otherwise, and only
			// the second is a bug.
			ev := pub.last(t, "reflection_completed")
			if got := ev.Data.(*types.ReflectionCompleted).WorkersRun; got != 0 {
				t.Errorf("workers_run = %d, want 0", got)
			}
		})
	}
}

func TestARedeliveredTurnIsReflectedOnce(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w"}
	r := reflector(t, devOrg(), &recordingPub{}, w)
	first := reflectOnce(r, settledTurn())
	second := reflectOnce(r, settledTurn())

	if first.Skip != "" || second.Skip != learning.SkipDuplicate {
		t.Errorf("first = %+v, second = %+v", first, second)
	}
	if w.ran() != 1 {
		t.Errorf("worker ran %d times on one turn, want 1", w.ran())
	}
	// Counterfactual: a different turn is not a duplicate.
	other := settledTurn()
	other.TurnID = "t2"
	if out := reflectOnce(r, other); out.Skip != "" {
		t.Errorf("a distinct turn was refused as a duplicate: %+v", out)
	}
}

// The guard is BOUNDED, so it cannot be a memory leak in a process that runs
// for months. Past the bound a redelivery is reflected again — bounded
// duplication, which is what the engine promises instead of exactly-once.
func TestTheRedeliveryGuardIsBounded(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w"}
	r := reflector(t, devOrg(), &recordingPub{}, w)
	first := settledTurn()
	reflectOnce(r, first)
	for i := range 1024 {
		turn := settledTurn()
		turn.TurnID = fmt.Sprintf("filler-%d", i)
		reflectOnce(r, turn)
	}
	if out := reflectOnce(r, first); out.Skip != "" {
		t.Errorf("skip = %q, want the oldest id to have aged out of a bounded guard", out.Skip)
	}
}

func TestNothingWiredIsAFastPath(t *testing.T) {
	t.Parallel()
	pub := &recordingPub{}
	out := reflectOnce(reflector(t, devOrg(), pub), settledTurn())
	if out.Skip != learning.SkipNoWorkers {
		t.Errorf("skip = %q, want %q", out.Skip, learning.SkipNoWorkers)
	}
	if len(pub.types()) != 0 {
		t.Errorf("published %v with nothing wired to reflect", pub.types())
	}
}

// --- what the pass announces ----------------------------------------------

func TestLifecycleEventsHangOffTheTurnThatCausedThem(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w", out: types.EpisodeWritten{TurnID: "t1", AgentHandle: "dev"}}
	pub := &recordingPub{}
	r := reflector(t, devOrg(), pub, w)

	ev := due(settledTurn(), events.NewTrace())
	ev.ParentSpanID = "aaaaaaaaaaaaaaaa"
	r.Handle(context.Background(), ev)

	for _, kind := range []string{"episode_written", "reflection_completed"} {
		got := pub.last(t, kind)
		if got.TraceID != ev.TraceID || got.SpanID != ev.SpanID || got.ParentSpanID != ev.ParentSpanID {
			t.Errorf("%s carries trace %q/%q/%q, want the turn's %q/%q/%q — otherwise it renders "+
				"as background work with no cause", kind, got.TraceID, got.SpanID, got.ParentSpanID,
				ev.TraceID, ev.SpanID, ev.ParentSpanID)
		}
		if got.Source != "Dev" {
			t.Errorf("%s source = %q, want the seat", kind, got.Source)
		}
	}
	if pub.topics[0] != topics.Event("episode_written") {
		t.Errorf("published to %q", pub.topics[0])
	}
	if got := pub.last(t, "reflection_completed").Data.(*types.ReflectionCompleted); got.WorkersRun != 1 ||
		got.Agent != "agent-uuid" || got.AgentHandle != "dev" || got.ReviewOutcome != "done" {
		t.Errorf("sentinel = %+v", got)
	}
}

func TestAWorkerWithNothingToAnnounceStillCounts(t *testing.T) {
	t.Parallel()
	pub := &recordingPub{}
	out := reflectOnce(reflector(t, devOrg(), pub, &stubWorker{name: "quiet"}), settledTurn())
	if len(out.Ran) != 1 {
		t.Errorf("ran = %v", out.Ran)
	}
	if pub.count("reflection_completed") != 1 || len(pub.types()) != 1 {
		t.Errorf("published %v, want only the sentinel", pub.types())
	}
}

// --- wiring ---------------------------------------------------------------

func TestADispatcherRefusesWiringItCannotWorkWithout(t *testing.T) {
	t.Parallel()
	if _, err := learning.NewReflector(nil, &recordingPub{}, nil); err == nil {
		t.Error("a dispatcher with no org was accepted; every turn would skip on an unresolvable seat")
	}
	if _, err := learning.NewReflector(devOrg(), nil, nil); err == nil {
		t.Error("a dispatcher with no publisher was accepted")
	}
	if _, err := learning.NewReflector(devOrg(), &recordingPub{}, []learning.Worker{nil}); err == nil {
		t.Error("a nil worker was accepted; it panics on the first completed turn")
	}
	if _, err := learning.NewReflector(devOrg(), &recordingPub{}, nil); err != nil {
		t.Errorf("a dispatcher with no workers yet was refused: %v", err)
	}
	// A pass reports its skips and failures BY WORKER NAME, so two workers
	// sharing one would each erase the other's entry and an operator would
	// read one worker's failure as the other's.
	twins := []learning.Worker{&stubWorker{name: "same"}, &stubWorker{name: "same"}}
	if _, err := learning.NewReflector(devOrg(), &recordingPub{}, twins); err == nil {
		t.Error("two workers under one name were accepted")
	}
}

// The dispatcher is one object serving a whole node, and the queue may hand
// it several completed turns at once.
func TestConcurrentDeliveriesAreSafe(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w"}
	r := reflector(t, devOrg(), &recordingPub{}, w)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			turn := settledTurn()
			// Half the goroutines race on ONE id, so the dedup guard is
			// exercised under contention as well as the dispatch.
			if i%2 == 0 {
				turn.TurnID = fmt.Sprintf("t%d", i)
			}
			r.Handle(context.Background(), due(turn, events.TraceContext{}))
		})
	}
	wg.Wait()
	if got := w.ran(); got != 9 {
		t.Errorf("worker ran %d times, want 8 distinct turns plus one of the racing id", got)
	}
}

// --- the episodist as the worker -----------------------------------------

// THE REFLECTION WAKE STILL WRITES THE EPISODE, with nothing to gate it on a
// budget: the pass makes no model call, so a company at its token ceiling
// still records what its seats did. The real Episodist behind the
// dispatcher's own handler, taking the seat's wake as its holder does, writes
// the turn's row and announces it.
//
// Mutation: skip the pass for any reason the turn does not give, or drop the
// Episodist's write: this goes red.
func TestTheEpisodistWritesTheEpisodeOnAReflectionDueWake(t *testing.T) {
	t.Parallel()
	store := episodes(t)
	pub := &recordingPub{}
	r := reflector(t, devOrg(), pub, episodist(t, store))

	turn := settledTurn()
	if got := r.Handle(t.Context(), due(turn, events.NewTrace())); got.Outcome != queue.OutcomeAck {
		t.Fatalf("the wake was answered %+v, want an ack", got)
	}
	rows, err := store.Recent(t.Context(), turn.AgentHandle, 10)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(rows) != 1 || rows[0].TurnID != turn.TurnID {
		t.Fatalf("the seat holds %d episodes after its wake, want the turn's one", len(rows))
	}
	if pub.count("episode_written") != 1 || pub.count("reflection_completed") != 1 {
		t.Errorf("published %v, want the episode announced and the pass closed", pub.types())
	}
}

// --- surviving an apply ---------------------------------------------------
//
// The dispatcher is ONE PER PROCESS and an apply swaps what runs behind it.
// The alternative — rebuilding it per epoch — empties the redelivery ring,
// so a redelivery landing either side of a config change is reflected on
// twice.

func TestReconfigureSwapsTheWorkerSet(t *testing.T) {
	t.Parallel()
	before, after := &stubWorker{name: "before"}, &stubWorker{name: "after"}
	r := reflector(t, devOrg(), &recordingPub{}, before)

	if err := r.Reconfigure(devOrg(), []learning.Worker{after}); err != nil {
		t.Fatalf("Reconfigure: %v", err)
	}
	res := reflectOnce(r, settledTurn())
	if len(res.Ran) != 1 || res.Ran[0] != "after" {
		t.Fatalf("ran %v, want only the new epoch's worker", res.Ran)
	}
	if len(before.turns()) != 0 {
		t.Error("the previous epoch's worker still ran")
	}
}

// THE RING SURVIVES THE SWAP, which is the whole reason the dispatcher
// outlives an epoch: a redelivery arriving just after an apply must not be
// reflected on a second time.
func TestAReconfigureDoesNotForgetWhatWasAlreadyReflected(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w"}
	r := reflector(t, devOrg(), &recordingPub{}, w)
	if res := reflectOnce(r, settledTurn()); res.Skip != "" {
		t.Fatalf("the first pass was skipped: %s", res.Skip)
	}

	if err := r.Reconfigure(devOrg(), []learning.Worker{w}); err != nil {
		t.Fatalf("Reconfigure: %v", err)
	}
	if res := reflectOnce(r, settledTurn()); res.Skip != learning.SkipDuplicate {
		t.Fatalf("skip = %q after an apply, want the redelivery still "+
			"recognised as a duplicate", res.Skip)
	}
}

// A BAD WORKER SET LEAVES THE PREVIOUS ONE SERVING. Reflecting against a
// stale epoch is a far smaller wrong than not reflecting at all, and the
// caller cannot fix a duplicate worker name by trying again.
func TestARefusedReconfigureKeepsThePreviousEpochServing(t *testing.T) {
	t.Parallel()
	good := &stubWorker{name: "good"}
	r := reflector(t, devOrg(), &recordingPub{}, good)

	for _, bad := range [][]learning.Worker{
		{&stubWorker{name: "dup"}, &stubWorker{name: "dup"}},
		{nil},
	} {
		if err := r.Reconfigure(devOrg(), bad); err == nil {
			t.Fatalf("Reconfigure accepted %d bad workers", len(bad))
		}
	}
	if err := r.Reconfigure(nil, []learning.Worker{good}); err == nil {
		t.Fatal("Reconfigure accepted a nil org")
	}
	if res := reflectOnce(r, settledTurn()); len(res.Ran) != 1 || res.Ran[0] != "good" {
		t.Fatalf("ran %v, want the previous epoch's worker still serving", res.Ran)
	}
}

// AN APPLY THAT REMOVES EVERY WORKER really does stop the passes — the
// company turned learning off, and the fast path is what makes that free.
func TestReconfiguringToNoWorkersStopsThePasses(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w"}
	r := reflector(t, devOrg(), &recordingPub{}, w)
	if err := r.Reconfigure(devOrg(), nil); err != nil {
		t.Fatalf("Reconfigure: %v", err)
	}
	if res := reflectOnce(r, settledTurn()); res.Skip != learning.SkipNoWorkers {
		t.Fatalf("skip = %q, want no_workers", res.Skip)
	}
}

// THE NEW EPOCH'S ORG DECIDES. A seat the revision removed must stop being
// learned about, and one it added must start.
func TestReconfigureSwapsTheOrgTheSeatIsResolvedAgainst(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w"}
	r := reflector(t, devOrg(), &recordingPub{}, w)

	renamed := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "Engineer"}}}
	if err := r.Reconfigure(renamed, []learning.Worker{w}); err != nil {
		t.Fatalf("Reconfigure: %v", err)
	}
	if res := reflectOnce(r, settledTurn()); res.Skip != learning.SkipNoRole {
		t.Fatalf("skip = %q, want the removed role to stop being reflected on",
			res.Skip)
	}

	moved := settledTurn()
	moved.AgentHandle, moved.RoleName, moved.TurnID = "engineer", "Engineer", "t2"
	if res := reflectOnce(r, moved); res.Skip != "" {
		t.Fatalf("skip = %q, want the new epoch's role to be reflected on",
			res.Skip)
	}
}

// THE REDELIVERY RING IS BOUNDED, and that bound is the point: the guard is
// per-process and lives for months, so a set that only ever grew would be a
// slow leak keyed on every turn the company has ever taken. Past the bound,
// a redelivery of a turn this process reflected on long ago is no longer a
// case worth spending memory against — it is far outside any backend's
// redelivery window.
func TestTheRedeliveryGuardEvictsRatherThanGrowing(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "w"}
	r := reflector(t, devOrg(), &recordingPub{}, w)

	first := settledTurn()
	if res := reflectOnce(r, first); res.Skip != "" {
		t.Fatalf("the first pass was skipped: %s", res.Skip)
	}
	// One more than the ring holds, so the first id is evicted.
	for i := range learning.ReflectSeen {
		tc := settledTurn()
		tc.TurnID = fmt.Sprintf("filler-%d", i)
		reflectOnce(r, tc)
	}
	if res := reflectOnce(r, first); res.Skip == learning.SkipDuplicate {
		t.Fatal("an id far past the bound is still remembered, so the guard " +
			"grows without limit")
	}

	// And the RECENT ones are still remembered, which is what the guard is
	// actually for — an eviction policy that forgot everything would pass
	// the check above and dedupe nothing.
	recent := settledTurn()
	recent.TurnID = fmt.Sprintf("filler-%d", learning.ReflectSeen-1)
	if res := reflectOnce(r, recent); res.Skip != learning.SkipDuplicate {
		t.Fatalf("skip = %q for the most recent turn, want it deduped", res.Skip)
	}
}

// THE MARK GUARDS A GENUINE DUPLICATE once a pass has really run.
func TestTheMarkStillCollapsesARealRedelivery(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "episodist"}
	r := reflector(t, devOrg(), &recordingPub{}, w)

	tc := settledTurn()
	_ = r.Reflect(t.Context(), tc, events.TraceContext{})
	if got := r.Reflect(t.Context(), tc, events.TraceContext{}); got.Skip != learning.SkipDuplicate {
		t.Fatalf("skip = %q, want %q", got.Skip, learning.SkipDuplicate)
	}
	if len(w.turns()) != 1 {
		t.Errorf("worker ran %d times on one turn", len(w.turns()))
	}
}

// --- a turn that ran twice, and a turn that only parked ------------------ //

// THE REDELIVERY MARK IS ON THE UNIT OF WORK, not on the run.
//
// A turn that fails without reaching outside the engine is NAK'd and the same
// trigger runs again — under a new run id (ADR-0017). Keyed on that, every
// re-run takes a full second reflection pass; the episode row would still
// collapse on its own index, which is exactly what would make the second pass
// invisible.
func TestTwoRunsOfOneTriggerReflectOnce(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "episodist"}
	r := reflector(t, devOrg(), &recordingPub{}, w)

	first := settledTurn()
	first.TurnID, first.WorkKey = "run-1", "wk-1"
	if got := reflectOnce(r, first); got.Skip != "" {
		t.Fatalf("the first run was skipped: %s", got.Skip)
	}
	second := settledTurn()
	second.TurnID, second.WorkKey = "run-2", "wk-1"
	if got := reflectOnce(r, second); got.Skip != learning.SkipDuplicate {
		t.Errorf("the re-run reflected again (skip = %q) for one piece of work", got.Skip)
	}
	if w.ran() != 1 {
		t.Errorf("the worker ran %d times for one unit of work, want 1", w.ran())
	}
}

// AND A PARKED TURN DOES NOT SPEND THE MARK — and every agent seat's turn
// parks, since its executor is a detached run in a box, so a mark the park
// spent would have every such seat learn nothing at all.
//
// A suspended executor publishes `turn_completed` carrying the suspend's own
// self_iterate. Every worker declines it on [Turn.Settled] — but the mark was
// taken before they were asked, and it is never released, so the RESUMED
// half, which publishes under the same run, was refused as a duplicate. No
// episode, and the only symptom is an empty memory tab.
func TestAParkedTurnLeavesTheMarkForItsResumedHalf(t *testing.T) {
	t.Parallel()
	w := &stubWorker{name: "episodist"}
	r := reflector(t, devOrg(), &recordingPub{}, w)

	parked := settledTurn()
	parked.TurnID, parked.WorkKey = "run-1", "wk-1"
	// What a suspend publishes: the turn has not decided anything yet.
	parked.ReviewOutcome = "self_iterate"
	if got := reflectOnce(r, parked); got.Skip != "" {
		t.Fatalf("a parked turn was skipped wholesale as %q — each worker decides "+
			"on Settled for itself", got.Skip)
	}

	// The resume: the same run, finished this time.
	resumed := settledTurn()
	resumed.TurnID, resumed.WorkKey = "run-1", "wk-1"
	if got := reflectOnce(r, resumed); got.Skip != "" {
		t.Errorf("the resumed half was skipped as %q — the seat learns nothing "+
			"from any turn that used a sandbox", got.Skip)
	}
	// Twice: once for the park (a worker that takes no Settled gate wants
	// it) and once for the resume. What must not happen is the resume being
	// refused, which is what the mark did.
	if w.ran() != 2 {
		t.Errorf("the worker ran %d times, want the park and then the resume", w.ran())
	}
}

// A TURN IS MATCHED TO ITS SEAT BY HANDLE, NOT BY DISPLAY NAME.
//
// The handle is what addresses a seat — it names the inbox, derives the agent
// id, and is what the org chart resolves — and the turn carries both. Looking
// the seat up by its display name found nobody on any company whose seats
// declare a handle: every completed turn was skipped as SkipNoRole, and the
// company silently stopped learning. No episode, on a path whose every failure
// is best effort and therefore says nothing above debug.
func TestAReflectionResolvesItsSeatByHandle(t *testing.T) {
	t.Parallel()

	// A SEAT WHOSE HANDLE AND NAME DIFFER, which is the ordinary shape:
	// an operator writes a readable name and a short handle. With both
	// the same, a lookup by either works and the case proves nothing.
	seat := &org.Role{Name: "Senior Developer", DeclaredHandle: "dev"}
	company := &org.Organization{Name: "Acme", Roles: []*org.Role{seat}}
	if company.Role(seat.Name) != nil {
		t.Fatalf("the fixture's display name %q resolves a seat, so this case "+
			"cannot tell the two lookups apart", seat.Name)
	}

	w := &stubWorker{name: "w"}
	turn := settledTurn()
	turn.AgentHandle, turn.RoleName = "dev", "Senior Developer"
	if out := reflectOnce(reflector(t, company, &recordingPub{}, w), turn); out.Skip != "" {
		t.Errorf("a turn from a live seat was skipped as %q — the company learns "+
			"nothing from any turn, and the only trace is a debug line", out.Skip)
	}
	if w.ran() != 1 {
		t.Errorf("the worker ran %d times, want once", w.ran())
	}

	// AND THE DISPLAY NAME IS NOT AN ADDRESS: a turn carrying a handle
	// this company does not have is skipped, whatever its role says.
	gone := settledTurn()
	gone.AgentHandle, gone.RoleName = "not-a-handle", "Senior Developer"
	if out := reflectOnce(reflector(t, company, &recordingPub{}, w), gone); out.Skip != learning.SkipNoRole {
		t.Errorf("a turn naming no seat was not skipped: %q", out.Skip)
	}
}
