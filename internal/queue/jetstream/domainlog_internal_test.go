package jetstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// notYetVisibleJS answers `Stream` with "not found" for the first n calls and
// then answers: a create the metadata leader committed that the member which
// made it cannot see yet.
//
// EMBEDS THE INTERFACE: one method of dozens is under test, and a hand-written
// stub would be panics to keep in step with the vendored client.
type notYetVisibleJS struct {
	ledFake
	notFound atomic.Int32
	calls    atomic.Int32
}

func (f *notYetVisibleJS) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	f.calls.Add(1)
	if f.notFound.Add(-1) >= 0 {
		return noStream()
	}
	return holdsFrom(1)
}

// shortReadBack is the production timing with a read-back window short enough
// to wait out: the cases discriminate on how many looks the window held and
// what the last one said, the same at a tenth of a second as at five.
func shortReadBack() jsprovision.Timing {
	t := jsprovision.Clustered(false).Timing()
	t.ReadBack, t.PlacementRetry = 100*time.Millisecond, 5*time.Millisecond
	return t
}

// A CREATE THAT HAS NOT PROPAGATED YET IS WAITED OUT, not reported: a state
// log that cannot open the stream its own create just made takes the whole
// engine down.
//
// IN A SYNCTEST BUBBLE ([inBubble]): four looks at the placement cadence take
// fifteen milliseconds of the window's hundred, exactly.
func TestALookupWaitsOutACreateThatHasNotPropagated(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		js := &notYetVisibleJS{}
		js.notFound.Store(3)
		q := &Queue{js: js, timing: shortReadBack()}

		if _, err := q.openProvisioned(t.Context(), "CREWLET_USAGE_LOG"); err != nil {
			t.Fatalf("a stream that appeared on the fourth look was reported as %v", err)
		}
		if got := js.calls.Load(); got != 4 {
			t.Errorf("the lookup was made %d times, want 4 — three not-founds "+
				"waited out and the one that answered", got)
		}
	})
}

// inBubble runs f in a synctest bubble, where a timer fires at exactly its
// time and time moves only once every goroutine of the case is blocked.
//
// FOR THE CASES THAT HOLD A TIMER-DRIVEN READ TO A WINDOW: each claims how
// many requests the read's cadence fits inside the caller's budget, and on the
// machine's clock that is also a claim about how late a loaded race-detector
// run wakes a timer's goroutine. In the bubble the budgets are exact, so a
// case fails on the read's cadence and on nothing else.
func inBubble(t *testing.T, f func(*testing.T)) {
	t.Helper()
	synctest.Test(t, f)
}

// armedWaits records each wait a fake was handed: what it waited on, the
// instant it was armed and its deadline. In a bubbled case the deadline less
// the instant is exactly what the wait was handed.
type armedWaits struct {
	mu    sync.Mutex
	waits []armedWait
}

// armedWait is one wait an [armedWaits] recorded.
type armedWait struct {
	what         string
	at, deadline time.Time
}

func (w armedWait) String() string {
	const instant = "15:04:05.999999999"
	return fmt.Sprintf("%s armed at %s to end at %s", w.what, w.at.Format(instant),
		w.deadline.Format(instant))
}

// note records a wait on ctx for what, and reports whether ctx carried a
// deadline; one with none is not recorded.
func (w *armedWaits) note(ctx context.Context, what string) bool {
	deadline, ok := ctx.Deadline()
	if !ok {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.waits = append(w.waits, armedWait{what: what, at: time.Now(), deadline: deadline})
	return true
}

func (w *armedWaits) all() []armedWait {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.waits)
}

// AND A STREAM THAT REALLY IS GONE IS STILL REPORTED — with its own error,
// not the deadline's: the tolerance above is bounded so a genuinely missing
// stream names itself rather than hanging a boot (coord/kv's openBucket makes
// the trade the other way).
func TestAMissingStreamIsStillReportedAsMissing(t *testing.T) {
	t.Parallel()
	js := &notYetVisibleJS{}
	// More not-founds than [shortReadBack]'s window holds, so the wait
	// runs out rather than succeeding late.
	js.notFound.Store(1 << 30)
	q := &Queue{js: js, timing: shortReadBack()}

	_, err := q.openProvisioned(t.Context(), "CREWLET_NOTHING")
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Fatalf("a missing stream reported %v, want the broker's own "+
			"not-found rather than a bare deadline", err)
	}
}

// A CANCELLED CALLER IS NOT HELD for the whole tolerance: the retry shortens
// against the parent, so an interrupted boot gives the prompt back at once.
func TestACancelledLookupReturnsAtOnce(t *testing.T) {
	t.Parallel()
	js := &notYetVisibleJS{}
	js.notFound.Store(1 << 30)
	q := &Queue{js: js}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.openProvisioned(ctx, "CREWLET_NOTHING"); err == nil {
		t.Fatal("a cancelled lookup reported success")
	}
	if got := js.calls.Load(); got > 1 {
		t.Errorf("a cancelled lookup made %d calls, want at most the first", got)
	}
}

// deadlineJS is a metadata group that HOLDS every create it is asked — no
// reply, so each request ends when its own term does, as on a cluster whose
// group has not settled — and records the wait each one was handed.
type deadlineJS struct {
	jetstream.JetStream
	creates armedWaits
	// asked counts every create, undeadlined ones included; past holds,
	// what the case's budget can hold, a create is ANSWERED, so a create
	// no budget bounds still ends.
	asked, holds int
	undeadlined  bool
}

func (f *deadlineJS) CreateConsumer(ctx context.Context, _ string,
	_ jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	f.asked++
	if !f.creates.note(ctx, "create") {
		f.undeadlined = true
		return nil, errors.New("a create with no deadline, refused rather than held for ever")
	}
	if f.asked > f.holds {
		return nil, errors.New("a create asked more often than its budget holds, refused")
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// Consumer is the read-back ensureDurableConsumer makes when a create fails.
// It refuses too, so the DEADLINES the creates carried are the only path.
func (f *deadlineJS) Consumer(context.Context, string, string) (jetstream.Consumer, error) {
	return nil, errors.New("not there either")
}

// A DURABLE CONSUMER GETS THE PROVISIONING BUDGET, like every other replicated
// create on this path, never nats.go's 5s default, under which the slow-create
// breadcrumb ([jsprovision.SlowAfter]) could never fire.
//
// The create is HELD, as an unsettled group holds it, so it is re-asked until
// the budget is spent; in a bubble ([inBubble]) each deadline less its arming
// instant is exactly its term, held to the clustered ask term or what the
// budget had left, and the last deadline to the clustered budget from the call.
//
// Mutation: create on the caller's context and it is asked past the budget;
// a single-term budget, or a solo topology, ends the asking early.
func TestADurableConsumerCreateCarriesTheProvisioningBudget(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		// THE CLUSTERED TIMING AS PRODUCTION HAS IT, never the queue's own,
		// which a queue that misread its topology would get wrong.
		clustered := jsprovision.Clustered(true).Timing()
		// AT MOST ONE REQUEST A RE-ASK FITS IN THE BUDGET, whatever the
		// term: a create asked more often than that is one no budget bounds.
		js := &deadlineJS{holds: int(clustered.Budget/clustered.ReAsk) + 1}
		var logged bytes.Buffer
		// A NAMED CLUSTER is what selects the clustered budget — Replicas
		// does not, and a test that set only it would exercise the solo
		// path while claiming to cover this one. See [Queue.Clustered].
		q := &Queue{js: js, cfg: Config{ClusterName: "crewlet-test"},
			log: slog.New(slog.NewTextHandler(&logged, nil))}

		// A CALLER WITH NO DEADLINE OF ITS OWN, which is what a boot
		// passes.
		began := time.Now()
		_, _, _ = q.ensureDurableConsumer(t.Context(), "CREWLET_AGENT",
			jetstream.ConsumerConfig{Durable: "agent-ceo"})

		if js.undeadlined {
			t.Fatal("the create ran with no deadline, so nats.go's 5s default " +
				"applies and neither the budget nor the breadcrumb exists")
		}
		creates := js.creates.all()
		if len(creates) == 0 {
			t.Fatal("the create was never asked")
		}
		// THE BUDGET: the creates are asked until the clustered budget
		// from the call is spent, and no further.
		budgetEnds := began.Add(clustered.Budget)
		if last := creates[len(creates)-1]; !last.deadline.Equal(budgetEnds) {
			t.Errorf("the create was asked until %v after the call (%d requests), want "+
				"the %v clustered budget exactly", last.deadline.Sub(began), len(creates),
				clustered.Budget)
		}
		// AND EACH REQUEST ITS TERM: the clustered ask term, or what the
		// budget had left when it was asked.
		for i, c := range creates {
			want := min(clustered.AskTerm, budgetEnds.Sub(c.at))
			if got := c.deadline.Sub(c.at); got != want {
				t.Errorf("create %d, asked %v after the call, was handed %v, want %v — "+
					"the clustered %v ask term, or what the budget had left",
					i+1, c.at.Sub(began), got, want, clustered.AskTerm)
			}
		}
		// The breadcrumb the client's default never let fire.
		if line := logLine(t, &logged, "jetstream_consumer_slow"); !strings.Contains(line,
			"waited="+jsprovision.SlowAfter.String()) {
			t.Errorf("the slow-create breadcrumb fired at another threshold than %v: %s",
				jsprovision.SlowAfter, line)
		}
	})
}

// racedJS is a broker on which THIS node's create loses: the create reports
// the consumer already there, and the read-back finds it.
type racedJS struct {
	jetstream.JetStream
	created int
}

func (f *racedJS) CreateConsumer(context.Context, string,
	jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	f.created++
	return nil, jetstream.ErrConsumerExists
}

// The read-back answers, which is the whole point: the consumer exists,
// somebody else made it, and the boot must carry on.
func (f *racedJS) Consumer(context.Context, string, string) (jetstream.Consumer, error) {
	return nil, nil
}

// A CONSUMER THE READ-BACK RECOVERED WAS NOT CREATED BY THIS CALL.
//
// [queue.EventQueue] says EnsureSubscription "reports whether this call
// created it", and the read-back exists because somebody ELSE's create put the
// consumer there: derived from the lookup alone, every member of a fleet
// booting together claims every mailbox. Nothing branches on the bool, but the
// conformance suite holds both backends to it, and a count wrong on every node
// reads exactly like a correct one.
func TestAConsumerFoundByTheReadBackIsNotReportedAsCreated(t *testing.T) {
	t.Parallel()
	js := &racedJS{}
	q := &Queue{js: js, cfg: Config{ClusterName: "crewlet-test"}, log: slog.Default()}

	cons, won, err := q.ensureDurableConsumer(t.Context(), "CREWLET_AGENT",
		jetstream.ConsumerConfig{Durable: "agent-ceo"})
	if err != nil {
		t.Fatalf("a consumer a peer created failed the boot: %v", err)
	}
	if cons != nil {
		t.Errorf("the fake returns a nil consumer; got %v", cons)
	}
	if won {
		t.Error("a consumer recovered by the read-back was reported as created " +
			"by this call — on a fleet booting together every member claims to " +
			"have made every mailbox")
	}
	if js.created != 1 {
		t.Errorf("the create ran %d times, want exactly one attempt", js.created)
	}
}

// heldCreateJS is the shape a clustered boot actually produces: the create is
// HELD by the server while the metadata group settles, outlives its deadline,
// and comes back a timeout — with the consumer there all the same.
type heldCreateJS struct {
	jetstream.JetStream
	lookups atomic.Int32
	creates atomic.Int32
}

func (f *heldCreateJS) Consumer(context.Context, string, string) (jetstream.Consumer, error) {
	if f.lookups.Add(1) == 1 {
		// The propagation window: this node made it on an earlier boot
		// and has not been told about it yet.
		return nil, jetstream.ErrConsumerNotFound
	}
	return foundConsumer{}, nil
}

// CreateConsumer is HELD: no reply comes, and the request ends when its own
// term does — the deadline the caller set, never one the server chose.
func (f *heldCreateJS) CreateConsumer(ctx context.Context, _ string,
	_ jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	f.creates.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

// foundConsumer is the consumer the read-back finds: its state AGREES with a
// checkpoint of zero, so it is kept rather than rebuilt.
type foundConsumer struct {
	jetstream.Consumer
}

func (foundConsumer) CachedInfo() *jetstream.ConsumerInfo { return nil }

func (foundConsumer) Info(context.Context) (*jetstream.ConsumerInfo, error) {
	return &jetstream.ConsumerInfo{}, nil
}

// A HELD CREATE THAT TIMED OUT IS READ BACK, not just an explicit
// already-exists: no peer races the state-log consumer (its name carries the
// node id), but this node's own create meets the one it made on an earlier
// boot either as ErrConsumerExists (only when the configs differ) or
// as a TIMEOUT, the server holding the request while the metadata group
// settles, which is what a clustered boot produces.
//
// The read-back runs only once [jsprovision.Timing.Place] has re-asked the
// create for its WHOLE budget, and a caller's deadline would leave it a spent
// context, so the queue's own timing is shortened, IN A BUBBLE ([inBubble]) so
// every ask the budget holds is sent however loaded the run.
func TestAHeldConsumerCreateIsReadBackRatherThanReported(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		js := &heldCreateJS{}
		timing := jsprovision.Clustered(true).Timing()
		timing.Budget, timing.AskTerm, timing.ReAsk =
			300*time.Millisecond, 50*time.Millisecond, 20*time.Millisecond
		q := &Queue{js: js, cfg: Config{ClusterName: "crewlet-test"}, log: slog.Default(),
			timing: timing}

		cons, err := q.DomainConsumer(t.Context(), "CREWLET_TRACKER_LOG", "node-a", 0)
		if err != nil {
			t.Fatalf("a create that was held and timed out failed the boot, even "+
				"though the read-back found the consumer: %v", err)
		}
		if cons == nil {
			t.Fatal("no consumer came back")
		}
		// EXHAUSTED, NOT ANSWERED: a held create is re-asked until the budget
		// ends, one ask every term and pause it holds; fewer means the branch
		// was reached some other way.
		step := timing.AskTerm + timing.ReAsk
		if got, want := js.creates.Load(), int32((timing.Budget+step-1)/step); got != want {
			t.Errorf("the held create was sent %d time(s), want the %d its %v budget holds: "+
				"an unanswered create is asked again until its budget is spent",
				got, want, timing.Budget)
		}
		if got := js.lookups.Load(); got < 2 {
			t.Errorf("the consumer was looked up %d time(s); the read-back after "+
				"the timed-out create never ran", got)
		}
	})
}

// unsettledLookupJS is a metadata group that answers no read of the consumer
// until the consumer's create reaches it: every lookup is DROPPED — no reply,
// so it ends when its own term does — and the create is what settles the
// question. It records the wait each create was handed.
type unsettledLookupJS struct {
	jetstream.JetStream

	// lookups is ATOMIC: a lookup nobody answers stays outstanding while
	// the next is asked, so two of them can count at once.
	lookups atomic.Int32
	creates int
	armed   armedWaits
	// undeadlined is a create handed no deadline at all.
	undeadlined bool
	made        *jetstream.ConsumerInfo
}

func (f *unsettledLookupJS) Consumer(ctx context.Context, _, _ string) (jetstream.Consumer, error) {
	f.lookups.Add(1)
	if f.made == nil {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return reportingConsumer{info: f.made}, nil
}

func (f *unsettledLookupJS) CreateConsumer(ctx context.Context, _ string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	f.creates++
	if !f.armed.note(ctx, "create") {
		f.undeadlined = true
	}
	if err := ctx.Err(); err != nil {
		// A REQUEST ON A SPENT CONTEXT NEVER LEAVES THE CLIENT: nats.go
		// answers it with the context's own error and sends nothing.
		return nil, err
	}
	f.made = &jetstream.ConsumerInfo{Config: cfg}
	return reportingConsumer{info: f.made}, nil
}

// AN EXHAUSTED LOOKUP LEAVES THE CREATE ITS WHOLE BUDGET: the create's
// deadline is derived after the lookup returns, as at every other create
// site. Derived before, an unanswered lookup spends it, and on a solo broker,
// where the two are equal, the create is never sent.
//
// Staged so: Budget equal to Lookup, as solo production has them; a read term
// and pause well under the ceiling, so the lookup is EXHAUSTED rather than
// answered; a group silent until the create arrives. In a bubble ([inBubble])
// the create must be armed with the whole budget exactly.
//
// Mutation: derive the budget before the lookup, or hand the create three
// quarters of it, and it is armed short.
func TestAnExhaustedLookupLeavesTheCreateItsWholeBudget(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		timing := jsprovision.Clustered(false).Timing()
		timing.Budget, timing.Lookup = 500*time.Millisecond, 500*time.Millisecond
		timing.ReadTerm, timing.ReAsk = 50*time.Millisecond, 20*time.Millisecond
		timing.ReadBack = 200 * time.Millisecond
		js := &unsettledLookupJS{}
		q := &Queue{js: js, log: slog.Default(), timing: timing}

		if _, err := q.DomainConsumer(t.Context(), "CREWLET_TRACKER_LOG", "node-a", 0); err != nil {
			t.Fatalf("an open whose lookup went unanswered failed rather than "+
				"creating the consumer: %v", err)
		}
		if js.undeadlined {
			t.Error("the create was handed no deadline at all")
		}
		if armed := js.armed.all(); len(armed) != 1 ||
			armed[0].deadline.Sub(armed[0].at) != timing.Budget {
			t.Errorf("the create was armed as %v, want its whole %v budget once — "+
				"the lookup before it spent the rest", armed, timing.Budget)
		}
		if js.creates != 1 {
			t.Errorf("the consumer was created %d time(s), want once", js.creates)
		}
		if got := js.lookups.Load(); got < 2 {
			t.Errorf("the consumer was looked up %d time(s) before the create; the "+
				"lookup is asked again until its ceiling is spent, and once means "+
				"this case never reached the exhaustion it is about", got)
		}
	})
}

// existingOnCreateJS is a clustered boot whose lookup fell inside the
// propagation window, and whose create was answered with the consumer that
// was ALREADY THERE — which nats.go does when the configurations match, and
// they match for a node whose rows are gone, because it asks for DeliverAll
// from nothing exactly as it did on its first boot.
type existingOnCreateJS struct {
	ledFake

	// streamErr is what reading the stream answers; nil answers one whose
	// first survivor is 1.
	streamErr error

	creates, deletes int
}

func (f *existingOnCreateJS) Consumer(context.Context, string, string) (jetstream.Consumer, error) {
	return nil, jetstream.ErrConsumerNotFound
}

func (f *existingOnCreateJS) CreateConsumer(_ context.Context, _ string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	f.creates++
	if f.creates == 1 {
		// THE CONSUMER THE LAST RUN LEFT: it delivered and was told it
		// handled everything through 5.
		return reportingConsumer{info: &jetstream.ConsumerInfo{Config: cfg,
			Delivered: jetstream.SequenceInfo{Stream: 5},
			AckFloor:  jetstream.SequenceInfo{Stream: 5}}}, nil
	}
	return reportingConsumer{info: madeFrom(cfg)}, nil
}

func (f *existingOnCreateJS) DeleteConsumer(context.Context, string, string) error {
	f.deletes++
	return nil
}

func (f *existingOnCreateJS) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	if f.streamErr != nil {
		return nil, f.streamErr
	}
	return holdsFrom(1)
}

// reportingConsumer is a consumer whose state is the one the broker returned
// with it.
type reportingConsumer struct {
	jetstream.Consumer
	info *jetstream.ConsumerInfo
}

func (c reportingConsumer) CachedInfo() *jetstream.ConsumerInfo { return c.info }

// madeFrom is a consumer as the broker answers its create: at the place cfg asks for, with
// everything below it counted as read.
func madeFrom(cfg jetstream.ConsumerConfig) *jetstream.ConsumerInfo {
	below := jetstream.SequenceInfo{Stream: max(cfg.OptStartSeq, 1) - 1}
	return &jetstream.ConsumerInfo{Config: cfg, Delivered: below, AckFloor: below}
}

// A CREATE ANSWERED WITH AN EXISTING CONSUMER IS JUDGED LIKE A LOOKUP THAT
// FOUND ONE.
//
// Only a clustered member reaches this: its lookup is unanswered or inside the
// propagation window, and the create hands back the consumer that was there. A
// node that lost its rows asks for exactly the old configuration, so this is
// the path its consumer returns by, and taken as fresh it is never rebuilt.
//
// What the stream holds refines, never gates: unread, the consumer is judged on
// raw positions and still rebuilt (a rebuild is always correct), and the warning
// stays a warning, saying it may be records the log no longer holds rather than
// rows that went backwards.
func TestACreateAnsweredWithAnExistingConsumerIsJudged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		streamErr error
	}{
		{"what the stream holds read", nil},
		{"what the stream holds unreadable", errors.New("stream info refused")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			js := &existingOnCreateJS{streamErr: tc.streamErr}
			var logged bytes.Buffer
			q := &Queue{js: js, cfg: Config{ClusterName: "crewlet-test"},
				log: slog.New(slog.NewTextHandler(&logged, nil))}

			cons, err := q.DomainConsumer(t.Context(), "CREWLET_PAGES_LOG", "node-0", 0)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			if js.deletes != 1 || js.creates != 2 {
				t.Fatalf("the create came back with a consumer acknowledged through 5 "+
					"for a node whose rows are at 0, and it was deleted %d time(s) "+
					"and created %d — want it rebuilt once, or the node waits for "+
					"records the broker will never hand over again",
					js.deletes, js.creates)
			}
			held, err := cons.placed()
			if err != nil {
				t.Fatalf("the handle holds no consumer: %v", err)
			}
			if info := held.CachedInfo(); info.Delivered.Stream != 0 || info.AckFloor.Stream != 0 {
				t.Fatalf("the handle holds a consumer delivered through %d and "+
					"acknowledged through %d, want the rebuilt one",
					held.CachedInfo().Delivered.Stream, held.CachedInfo().AckFloor.Stream)
			}
			line := logLine(t, &logged, "jetstream_domain_consumer_rebuilt")
			if !strings.Contains(line, "level=WARN") {
				t.Errorf("a consumer acknowledged past the checkpoint was rebuilt "+
					"below a warning — the one drift that says the rows went "+
					"backwards: %s", line)
			}
			unread := strings.Contains(line, "still holds there could not be read")
			if unread != (tc.streamErr != nil) {
				t.Errorf("the rebuild's detail says what the log holds could not "+
					"be read: %t, want %t — unread, an acknowledged-past may be "+
					"records no longer held rather than a database that went "+
					"backwards, and the operator is told so: %s",
					unread, tc.streamErr != nil, line)
			}
		})
	}
}

// logLine is the one line logged under event, failing the case when there is
// not exactly one.
func logLine(t *testing.T, logged *bytes.Buffer, event string) string {
	t.Helper()
	var found []string
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, "msg="+event+" ") {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d line(s) logged as %s, want one:\n%s", len(found), event,
			logged.String())
	}
	return found[0]
}

// failedRebuildJS is a broker holding the consumer an earlier run left, whose
// metadata group refuses the rebuild in one of the ways a group that is not
// settled does.
type failedRebuildJS struct {
	ledFake

	// held is what the broker holds under this node's consumer name: nil
	// for nothing.
	held *jetstream.ConsumerInfo

	// deleteErr refuses the delete, so the consumer stays where it was:
	// every delete, or the first deleteRefusals where that is above zero.
	deleteErr      error
	deleteRefusals int
	// createErr refuses the create; with createLands the consumer is
	// placed all the same, which is a create whose answer was not the
	// outcome.
	createErr   error
	createLands bool
	// readBackErr answers every lookup after the open's own one, which is
	// the broker being asked what it holds and not saying.
	readBackErr error

	lookups, deletes, moves int
}

func (f *failedRebuildJS) ResetConsumerToSequence(context.Context, string, string,
	uint64) (*jetstream.ConsumerResetResponse, error) {

	f.moves++
	return &jetstream.ConsumerResetResponse{}, nil
}

// rebuiltAt is the creation instant of a consumer the fake's create makes,
// which is what tells it from the one the earlier run left.
var rebuiltAt = time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)

func (f *failedRebuildJS) Consumer(ctx context.Context, _, _ string) (jetstream.Consumer, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	f.lookups++
	if f.lookups > 1 && f.readBackErr != nil {
		return nil, f.readBackErr
	}
	if f.held == nil {
		return nil, jetstream.ErrConsumerNotFound
	}
	return reportingConsumer{info: f.held}, nil
}

func (f *failedRebuildJS) DeleteConsumer(context.Context, string, string) error {
	f.deletes++
	if f.deleteErr != nil && (f.deleteRefusals == 0 || f.deletes <= f.deleteRefusals) {
		return f.deleteErr
	}
	f.held = nil
	return nil
}

func (f *failedRebuildJS) CreateConsumer(_ context.Context, _ string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	fresh := &jetstream.ConsumerInfo{Config: cfg, Created: rebuiltAt,
		Delivered: jetstream.SequenceInfo{Stream: cfg.OptStartSeq - 1},
		AckFloor:  jetstream.SequenceInfo{Stream: cfg.OptStartSeq - 1}}
	if f.createErr != nil {
		if f.createLands {
			f.held = fresh
		}
		return nil, f.createErr
	}
	f.held = fresh
	return reportingConsumer{info: fresh}, nil
}

func (f *failedRebuildJS) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	return holdsFrom(1)
}

// failedRebuild is one case of [TestAFailedRebuildKeepsOnlyAConsumerThatCostsTime].
type failedRebuild struct {
	name string
	js   *failedRebuildJS
	// cause is the refusal the failed open must carry; nil for an
	// open that comes up.
	cause error
	// lookups is how many times the open asks for the consumer: its
	// own lookup, and the read-back only where one can change the
	// answer.
	lookups int
	// holds is the creation instant of the consumer a kept handle
	// names, and logged the line it is kept under.
	holds  time.Time
	logged string
}

// A FAILED REBUILD LEAVES A NODE ON ITS OLD CONSUMER ONLY WHEN THAT COSTS TIME
// RATHER THAN RECORDS, where the broker refused it:
//
//   - BEHIND and IN FLIGHT keep whichever consumer a lookup finds (a create
//     can place it and still report failure), and the node comes up.
//   - AHEAD, acknowledged or delivered, fails the open without asking: a node
//     left reading either can wait for ever.
//   - A broker holding none after the failure, or unable to say, fails it.
//
// A kept handle is checked for WHICH consumer it names: the wrong one fails
// every fetch. While nobody leads the metadata group it names none
// ([leaderlessRebuildCase]).
func TestAFailedRebuildKeepsOnlyAConsumerThatCostsTime(t *testing.T) {
	t.Parallel()
	// The broker's refusal of a delete it could not make (the last arm of
	// jsConsumerDeleteRequest), and of a lookup it could not answer.
	refused := &jetstream.APIError{Code: 500,
		ErrorCode: jetstream.ErrorCode(server.JSStreamGeneralErrorF), Description: "consumer delete failed"}
	// The answer a leaderless metadata group sends, which is asked again
	// for [resumeBound].
	notAvailable := &jetstream.APIError{Code: 503, ErrorCode: 10008,
		Description: "JetStream system temporarily unavailable"}
	// The create's own answer, so taken at once: a create that failed on the
	// broker's disk is asked again ([jsprovision.Timing.Remake]).
	createRefused := &jetstream.APIError{Code: 500,
		ErrorCode: jetstream.ErrorCode(server.JSStreamGeneralErrorF), Description: "consumer create failed"}
	lastRun := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	// THE LAST RUN'S CONSUMERS, against a checkpoint of 4.
	left := func(delivered, ackFloor uint64, inFlight int) *jetstream.ConsumerInfo {
		return &jetstream.ConsumerInfo{Created: lastRun,
			Config:        domainConsumerConfig("statelog__failed", 0),
			Delivered:     jetstream.SequenceInfo{Stream: delivered},
			AckFloor:      jetstream.SequenceInfo{Stream: ackFloor},
			NumAckPending: inFlight}
	}
	behind, inFlight := left(2, 2, 0), left(4, 2, 2)
	acknowledged, delivered := left(6, 6, 0), left(6, 4, 2)

	// cases fails each rebuild's delete with deleteErr.
	cases := func(deleteErr error) []failedRebuild {
		return []failedRebuild{
			{name: "behind, delete refused",
				js:      &failedRebuildJS{held: behind, deleteErr: deleteErr},
				lookups: 2, holds: lastRun,
				logged: "jetstream_domain_consumer_rebuild_failed"},
			{name: "in flight, delete refused",
				js:      &failedRebuildJS{held: inFlight, deleteErr: deleteErr},
				lookups: 2, holds: lastRun,
				logged: "jetstream_domain_consumer_rebuild_failed"},
			{name: "in flight, create refused after placing it",
				js: &failedRebuildJS{held: inFlight, createErr: createRefused,
					createLands: true},
				lookups: 2, holds: rebuiltAt,
				logged: "jetstream_domain_consumer_rebuilt"},
			{name: "acknowledged past, delete refused",
				js:    &failedRebuildJS{held: acknowledged, deleteErr: deleteErr},
				cause: deleteErr, lookups: 1},
			{name: "delivered past, delete refused",
				js:    &failedRebuildJS{held: delivered, deleteErr: deleteErr},
				cause: deleteErr, lookups: 1},
			{name: "acknowledged past, create refused after placing it",
				js: &failedRebuildJS{held: acknowledged, createErr: createRefused,
					createLands: true},
				cause: createRefused, lookups: 1},
			{name: "behind, deleted and not created again",
				js:    &failedRebuildJS{held: behind, createErr: createRefused},
				cause: createRefused, lookups: 2},
			{name: "in flight, delete refused and the broker cannot say what it holds",
				js: &failedRebuildJS{held: inFlight, deleteErr: deleteErr,
					readBackErr: refused},
				cause: deleteErr, lookups: 2},
		}
	}
	for _, failed := range []struct {
		name string
		err  error
		// once is whether the delete is asked exactly once, else again
		// for as long as an open waits for a leader.
		once bool
	}{
		{name: "refused", err: refused, once: true},
		{name: "leaderless past the open's wait", err: notAvailable},
	} {
		for _, tc := range cases(failed.err) {
			if !failed.once && tc.js.deleteErr == nil {
				continue // the delete is answered; only the create fails
			}
			t.Run(failed.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				// In the bubble an election that outlasts the open's wait
				// passes at once.
				inBubble(t, func(t *testing.T) {
					if failed.once {
						failedRebuildCase(t, tc)
					} else {
						leaderlessRebuildCase(t, tc.js)
					}
				})
			})
		}
	}
}

// failedRebuildCase opens a domain consumer on js, whose rebuild fails, and
// holds the open to what [TestAFailedRebuildKeepsOnlyAConsumerThatCostsTime]
// says of it.
func failedRebuildCase(t *testing.T, tc failedRebuild) {
	js, cause, lookups, holds, logged := tc.js, tc.cause, tc.lookups, tc.holds, tc.logged
	var out bytes.Buffer
	q := &Queue{js: js, cfg: Config{ClusterName: "crewlet-test"},
		log: slog.New(slog.NewTextHandler(&out, nil))}

	cons, err := q.DomainConsumer(t.Context(), "CREWLET_PAGES_LOG", "node-0", 4)
	if want := js.deleteRefusals + 1; js.deletes != want {
		t.Fatalf("the rebuild's delete was asked %d time(s), want %d: once, "+
			"and again after each answer that its group has no leader",
			js.deletes, want)
	}
	if js.lookups != lookups {
		t.Errorf("the open looked the consumer up %d time(s), want %d — "+
			"what the broker holds after a failed rebuild is asked where "+
			"it can keep the node up, and only there", js.lookups,
			lookups)
	}
	if cause != nil {
		if err == nil {
			t.Fatal("a consumer whose rebuild failed was kept where a node " +
				"left reading it can wait for ever, or where the broker " +
				"holds none or cannot say, and the boot reported success")
		}
		if !errors.Is(err, cause) {
			t.Errorf("the failed open does not carry the refusal it "+
				"failed on (%v): %v", cause, err)
		}
		return
	}
	if err != nil {
		t.Fatalf("a consumer whose drift costs only time failed the boot "+
			"when its rebuild failed: %v", err)
	}
	held, err := cons.placed()
	if err != nil {
		t.Fatalf("the kept handle names no consumer: %v", err)
	}
	if got := held.CachedInfo().Created; !got.Equal(holds) {
		t.Fatalf("the kept handle names the consumer created %s, want the "+
			"one the broker holds, created %s — a handle naming the "+
			"wrong one fails every fetch for the life of the process",
			got, holds)
	}
	// A KEPT ONE STANDS ELSEWHERE, and is not taken for a reader in place: the
	// applier's start has it moved.
	elsewhere := 0
	if logged == "jetstream_domain_consumer_rebuild_failed" {
		elsewhere = 1
	}
	if err := cons.ResumeAt(t.Context(), 4); err != nil {
		t.Fatalf("the applier's start did not place the kept reader: %v", err)
	}
	if js.moves != elsewhere {
		t.Errorf("the applier's start had the kept reader moved %d time(s), want %d", js.moves, elsewhere)
	}
	if line := logLine(t, &out, logged); !strings.Contains(line, "level=WARN") &&
		logged == "jetstream_domain_consumer_rebuild_failed" {
		t.Errorf("a consumer kept after its rebuild failed was not "+
			"reported as a warning: %s", line)
	}
}

// leaderlessRebuildCase opens a domain consumer on js, which disagrees with the checkpoint
// and can't be deleted, as nobody leads the metadata group. The open keeps none, which is
// what no fetch goes through, and the loop's start makes it anew at the checkpoint once
// somebody does, whichever way it disagreed.
//
//fixedwait:bubble
func leaderlessRebuildCase(t *testing.T, js *failedRebuildJS) {
	q := &Queue{js: js, cfg: Config{ClusterName: "crewlet-test"}, log: slog.New(slog.DiscardHandler)}
	began := time.Now()
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_PAGES_LOG", "node-0", 4)
	// A delete outlives the open that gives it up by as much again ([outliving]).
	if took := time.Since(began); took > 2*resumeBound {
		t.Errorf("the open waited %s for a leader, want %s at most", took, 2*resumeBound)
	}
	if err != nil {
		t.Fatalf("a node doesn't start while nobody leads the group that would rebuild its reader: %v", err)
	}
	if js.deletes < 2 {
		t.Errorf("the delete was asked %d time(s) while its group had no leader, want it asked again", js.deletes)
	}
	if cons.Placed() {
		t.Fatal("the open kept a consumer that disagrees with the checkpoint and that nobody could rebuild")
	}
	js.deleteErr, js.readBackErr = nil, nil
	if err := cons.ResumeAt(t.Context(), 4); err != nil {
		t.Fatalf("the applier's start did not place the reader once somebody led: %v", err)
	}
	if js.moves != 0 || js.held == nil || !js.held.Created.Equal(rebuiltAt) {
		t.Errorf("the reader was moved %d time(s) and the broker holds %+v, want one made anew", js.moves, js.held)
	}
}

// A REBUILD WHOSE DELETE MEETS AN ELECTION COMPLETES ONCE IT ENDS: a member
// answering that the metadata group has no leader says nothing of the
// consumer, so the delete is asked again ([jsprovision.Timing.Ask]) and the
// node comes up on the consumer rebuilt at its checkpoint.
//
// Mutation: take the leaderless answer as the delete's, and the consumer the
// last run left is kept.
func TestARebuildWhoseDeleteMeetsAnElectionCompletes(t *testing.T) {
	t.Parallel()
	notAvailable := &jetstream.APIError{Code: 503, ErrorCode: 10008,
		Description: "JetStream system temporarily unavailable"}
	behind := &jetstream.ConsumerInfo{Created: time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC),
		Config:    domainConsumerConfig("statelog__failed", 0),
		Delivered: jetstream.SequenceInfo{Stream: 2}, AckFloor: jetstream.SequenceInfo{Stream: 2}}
	inBubble(t, func(t *testing.T) {
		failedRebuildCase(t, failedRebuild{
			js:      &failedRebuildJS{held: behind, deleteErr: notAvailable, deleteRefusals: 1},
			lookups: 1, holds: rebuiltAt, logged: "jetstream_domain_consumer_rebuilt",
		})
	})
}

// droppedDeleteJS is a metadata group that drops the first delete it is asked
// for — a leader change, a routed queue discarded at its limit — and answers
// the second. It records the wait every delete was handed.
type droppedDeleteJS struct {
	jetstream.JetStream
	asked       int
	deletes     armedWaits
	undeadlined bool
}

func (f *droppedDeleteJS) DeleteConsumer(ctx context.Context, _, _ string) error {
	f.asked++
	if !f.deletes.note(ctx, "delete") {
		f.undeadlined = true
	}
	if f.asked == 1 {
		return nats.ErrTimeout
	}
	return nil
}

func (f *droppedDeleteJS) CreateConsumer(_ context.Context, _ string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	return reportingConsumer{info: madeFrom(cfg)}, nil
}

// A RESET'S DELETE IS RE-ASKED LIKE ITS CREATE, on a deadline of its own: it
// goes to the same metadata group, an adoption's context has no deadline (so
// nats.go's 5s default would decide a replicated write), and a dropped
// request must not fail the open of a consumer AHEAD of its rows.
//
// In a bubble ([inBubble]) each request's deadline less its arming instant is
// exactly its own clustered ask term. The provisioning budget bounding all the
// re-asks is not asserted: a group that never answers is told from a late one
// only by waiting the budget out.
//
// Mutation: ask once and the dropped delete fails the reset; arm one deadline
// for every re-ask, or read the topology as solo, and a term is wrong.
func TestAResetsDeleteIsReAskedOnADeadlineOfItsOwn(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		js := &droppedDeleteJS{}
		q := &Queue{js: js, cfg: Config{ClusterName: "crewlet-test"}, log: slog.Default()}
		c := &DomainConsumer{q: q, stream: "CREWLET_PAGES_LOG", name: "statelog__reset"}

		// A CALLER WITH NO DEADLINE OF ITS OWN, which is what an adoption
		// passes.
		if err := c.Reset(context.Background(), 3); err != nil {
			t.Fatalf("a reset whose first delete the group dropped failed instead of "+
				"asking again: %v", err)
		}
		if js.asked != 2 {
			t.Fatalf("the delete was asked %d time(s), want 2 — once dropped, once "+
				"answered", js.asked)
		}
		if js.undeadlined {
			t.Fatal("a delete carried no deadline, so nats.go's 5s default decides " +
				"a replicated write")
		}
		// THE CLUSTERED TERM AS PRODUCTION HAS IT, never the queue's own,
		// which a queue that misread its topology would get wrong.
		term := jsprovision.Clustered(true).AskTerm()
		for i, d := range js.deletes.all() {
			if got := d.deadline.Sub(d.at); got != term {
				t.Errorf("delete %d was handed %v from the instant it was asked, want "+
					"the clustered %v ask term of its own", i+1, got, term)
			}
		}
		if got := c.place; got != 4 {
			t.Fatalf("the reset landed at %d, want 4", got)
		}
	})
}

// firstReadJS holds one consumer the last run left, and records how what the
// stream holds was asked for; its first request is DROPPED, as an unsettled
// metadata group drops it.
type firstReadJS struct {
	ledFake
	held *jetstream.ConsumerInfo
	// unled is whether a member answers for its own copy, the stream having no leader.
	unled bool

	reads   int
	had     []bool
	until   []time.Time
	at      []time.Time
	deletes int
}

func (f *firstReadJS) Consumer(context.Context, string, string) (jetstream.Consumer, error) {
	return reportingConsumer{info: f.held}, nil
}

func (f *firstReadJS) RequestWithContext(ctx context.Context, _ string, _ []byte) (*nats.Msg, error) {
	f.reads++
	until, had := ctx.Deadline()
	f.until, f.had, f.at = append(f.until, until), append(f.had, had), append(f.at, time.Now())
	if f.reads == 1 {
		return nil, nats.ErrTimeout
	}
	// Everything below 5 was trimmed.
	if f.unled {
		return reply(&jetstream.StreamInfo{Cluster: &jetstream.ClusterInfo{}, State: jetstream.StreamState{FirstSeq: 5}})
	}
	return holdsFrom(5)
}

func (f *firstReadJS) DeleteConsumer(context.Context, string, string) error {
	f.deletes++
	return nil
}

func (f *firstReadJS) CreateConsumer(_ context.Context, _ string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	return reportingConsumer{info: madeFrom(cfg)}, nil
}

// THE FIRST RECORD HELD IS A READ: asked only where it can change the answer,
// re-asked when nobody replies, and bounded by the lookup ceiling, never the
// provisioning budget, which a dropped request would spend stalling its domain.
// Deliveries in flight for a stopped process, the commonest disagreement, are
// one no first record changes, so they skip the read.
//
// Staged twice: a consumer the broker placed at a trimmed stream's first
// survivor, kept once its dropped first read is re-asked, by a member's word
// where the stream has no leader, which a rebuild would have to wait for; and
// one holding deliveries in flight at its checkpoint, rebuilt without the read.
func TestTheFirstRecordHeldIsAReadAskedOnlyWhereItCounts(t *testing.T) {
	t.Parallel()
	// A LOOKUP CEILING FAR BELOW THE PROVISIONING BUDGET, so the deadline
	// shows which bounded the read; every other duration is production's.
	const ceiling = 3 * time.Second
	cfg := Config{ClusterName: "crewlet-test"}
	timing := jsprovision.Clustered(true).Timing()
	timing.Lookup = ceiling
	name := domainConsumerName("CREWLET_PAGES_LOG", "node-0")

	for who, unled := range map[string]bool{"a leader": false, "a member": true} {
		t.Run("placed at the first survivor, by the word of "+who, func(t *testing.T) {
			t.Parallel()
			// IN A SYNCTEST BUBBLE ([inBubble]), so the re-ask is held to its
			// cadence exactly.
			inBubble(t, func(t *testing.T) {
				js := &firstReadJS{unled: unled, held: &jetstream.ConsumerInfo{
					Config:    domainConsumerConfig(name, 2),
					Delivered: jetstream.SequenceInfo{Stream: 4},
					AckFloor:  jetstream.SequenceInfo{Stream: 4}}}
				q := &Queue{js: js, cfg: cfg, log: slog.Default(), timing: timing}
				if _, err := q.DomainConsumer(t.Context(), "CREWLET_PAGES_LOG", "node-0", 2); err != nil {
					t.Fatalf("open: %v", err)
				}
				if js.reads != 2 {
					t.Fatalf("the stream was asked for %d time(s), want 2 — a "+
						"dropped request asked again rather than being the whole answer",
						js.reads)
				}
				for i, had := range js.had {
					if !had {
						t.Fatalf("ask %d carried no deadline of its own", i+1)
					}
					if left := time.Until(js.until[i]); left > ceiling {
						t.Errorf("ask %d was given %v, past the %v lookup ceiling — it "+
							"is bounded as a write", i+1, left, ceiling)
					}
				}
				// ASKED AGAIN AT A READ'S CADENCE: the dropped request fails at
				// once, so the next follows a re-ask later — never after a
				// write's term spent waiting for a reply nobody will send.
				if gap := js.at[1].Sub(js.at[0]); gap != timing.ReAsk {
					t.Errorf("the dropped ask was asked again %v later, want the %v "+
						"re-ask after a request told nothing at once — it is held for "+
						"the %v read term or a write's %v term", gap, timing.ReAsk,
						timing.ReadTerm, timing.AskTerm)
				}
				if js.deletes != 0 {
					t.Fatal("a consumer the broker placed at the first survivor was " +
						"rebuilt once the first record held had been read")
				}
			})
		})
	}

	t.Run("in flight at the checkpoint", func(t *testing.T) {
		t.Parallel()
		js := &firstReadJS{held: &jetstream.ConsumerInfo{
			Config:        domainConsumerConfig(name, 2),
			Delivered:     jetstream.SequenceInfo{Stream: 4},
			AckFloor:      jetstream.SequenceInfo{Stream: 2},
			NumAckPending: 2}}
		q := &Queue{js: js, cfg: cfg, log: slog.Default(), timing: timing}
		if _, err := q.DomainConsumer(t.Context(), "CREWLET_PAGES_LOG", "node-0", 4); err != nil {
			t.Fatalf("open: %v", err)
		}
		if js.reads != 0 {
			t.Errorf("the stream was asked for %d time(s) for a consumer "+
				"holding deliveries at its checkpoint, which no first record "+
				"changes", js.reads)
		}
		if js.deletes != 1 {
			t.Errorf("a consumer holding a gone reader's deliveries was deleted "+
				"%d time(s), want it rebuilt once", js.deletes)
		}
	})
}

// silentLeader is a client whose stream's LEADER never answers the first lost
// requests — each waits out its context, as one reaching a member that still
// believes in a lost leader does — and answers every later one at once, as the
// newly elected leader.
type silentLeader struct {
	ledFake
	lost  atomic.Int32
	calls atomic.Int32
}

func (s *silentLeader) RequestWithContext(ctx context.Context, subject string, req []byte) (*nats.Msg, error) {
	s.calls.Add(1)
	if s.lost.Add(-1) < 0 {
		return leadersAnswer(subject, req)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// leadersAnswer is what the leader answers a read of the log with once it answers
// at all: its state, its newest record, or the one asked for by sequence.
func leadersAnswer(subject string, req []byte) (*nats.Msg, error) {
	if strings.Contains(subject, ".STREAM.INFO.") {
		return reply(&jetstream.StreamInfo{State: jetstream.StreamState{FirstSeq: 1, LastSeq: 7, Bytes: 640},
			Config: jetstream.StreamConfig{Name: "CREWLET_CODE_LOG", MaxBytes: 1 << 20}})
	}
	var asked server.JSApiMsgGetRequest
	if err := json.Unmarshal(req, &asked); err != nil {
		return nil, err
	}
	held := &server.StoredMsg{Subject: "crewlet.code.repo.r", Sequence: asked.Seq}
	if asked.LastFor != "" {
		held.Subject, held.Sequence = asked.LastFor, 7
	}
	return reply(server.JSApiMsgGetResponse{Message: held})
}

// A READ OF A DOMAIN LOG THAT ITS LEADER NEVER ANSWERED IS ASKED AGAIN, within
// the caller's budget, rather than waited on for the whole of it.
//
// A domain log allows no direct get, so its reads are answered by the stream's
// leader or by nobody, and a member that still believes in a lost leader stays
// silent. Held for the caller's whole context, one such request spends the
// caller's budget while a request a second later is answered by the new
// leader. Each read here is lost twice and then answered, inside a budget a
// whole-context wait would have spent on the first.
func TestADomainLogReadItsLeaderNeverAnsweredIsAskedAgain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		read func(ctx context.Context, l *DomainLog) error
	}{
		{"stats", func(ctx context.Context, l *DomainLog) error {
			stats, err := l.Stats(ctx)
			if err == nil && (stats.LastSeq != 7 || stats.MaxBytes != 1<<20) {
				err = errors.New("the stats are not the answer the leader gave")
			}
			return err
		}},
		{"last_on_a_subject_by_word", func(ctx context.Context, l *DomainLog) error {
			seq, ok, err := l.lastByWord(ctx, "crewlet.code.repo.r")
			if err == nil && (!ok || seq != 7) {
				err = errors.New("the last sequence is not the answer the leader gave")
			}
			return err
		}},
		{"record_at_a_sequence", func(ctx context.Context, l *DomainLog) error {
			_, _, _, ok, err := l.At(ctx, 3)
			if err == nil && !ok {
				err = errors.New("the record the leader answered with was reported gone")
			}
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := &silentLeader{}
				s.lost.Store(2)
				l := logOver(t, s)
				// A BUDGET WITH ROOM FOR TWO LOST REQUESTS, their re-asks
				// and the answer, and none for a wait on the first.
				ctx, cancel := context.WithTimeout(t.Context(), 2*(jsprovision.ReadTerm+jsprovision.ReAsk)+jsprovision.ReadTerm)
				defer cancel()
				if err := c.read(ctx, l); err != nil {
					t.Fatalf("a read its leader lost twice: %v", err)
				}
				if got := s.calls.Load(); got != 3 {
					t.Fatalf("the read was asked %d times, want 3 — two lost, one answered", got)
				}
			})
		})
	}
}

// AND ONE NOBODY EVER ANSWERS ENDS AT THE LOOKUP CEILING, for a caller with no
// deadline of its own: the trim tick reads every log's state in the loop that
// also evaluates the node's alarms, and a read asked until somebody answered
// would hold both for good.
//
// IN A SYNCTEST BUBBLE ([inBubble]), so the read ends AT its ceiling to the
// nanosecond.
//
// Mutation: hold a deadline-less read to another ceiling, and it ends there;
// ask until somebody answers, and it is still asked ten ceilings on.
func TestADomainLogReadNobodyAnswersEndsAtTheLookupCeiling(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		s := &silentLeader{}
		s.lost.Store(1 << 30)
		l := logOver(t, s)
		// A CEILING OF THREE REQUESTS, which is neither production's thirty
		// seconds nor the five one request of the client's is held to.
		ceiling := 3 * (jsprovision.ReadTerm + jsprovision.ReAsk)
		l.q.timing.Lookup = ceiling
		done := make(chan error, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		began := time.Now()
		go func() {
			_, err := l.Stats(ctx)
			done <- err
		}()
		select {
		case err := <-done:
			if !jsprovision.Unanswered(ctx, err) {
				t.Errorf("a read nobody answered ended with %v, not as silence", err)
			}
			if took := time.Since(began); took != ceiling {
				t.Errorf("a read nobody answered ended %v after it began, want "+
					"exactly its %v lookup ceiling (%d requests)", took, ceiling,
					s.calls.Load())
			}
		case <-time.After(10 * ceiling):
			cancel()
			<-done
			t.Fatalf("a read nobody answers was still being asked %v later, ten "+
				"times its %v ceiling (%d requests)", 10*ceiling, ceiling, s.calls.Load())
		}
	})
}

// logOver is a domain log whose stream's leader js answers for.
func logOver(t *testing.T, js jetstream.JetStream) *DomainLog {
	t.Helper()
	leader, err := jsapi.NewLeader(js, "CREWLET_CODE_LOG")
	if err != nil {
		t.Fatal(err)
	}
	return &DomainLog{name: "CREWLET_CODE_LOG", q: &Queue{timing: jsprovision.Clustered(true).Timing()}, leader: leader}
}

// slowLeader is a client whose stream's LEADER answers every request late — alive
// and only slow, its API queue backed up.
type slowLeader struct {
	ledFake
	late  time.Duration
	calls atomic.Int32
}

func (s *slowLeader) RequestWithContext(ctx context.Context, subject string, req []byte) (*nats.Msg, error) {
	s.calls.Add(1)
	select {
	case <-time.After(s.late): //fixedwait:simulated a leader whose backed-up API queue answers each request late
		return leadersAnswer(subject, req)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// A READ OF A DOMAIN LOG THAT ITS LEADER ANSWERS LATE IS STILL ANSWERED: each
// request is answered two re-asks after its term ends, as a backed-up leader
// answers. A request is presumed lost at its term and another asked,
// and the first one's late answer is taken; abandoned at its term, no answer
// from a leader slower than the term would ever be taken, and the gate reserve
// that admits every append and barrier through the usage reading would fail
// every write and linearizable read on the node at once.
func TestADomainLogReadItsLeaderAnswersLateIsAnswered(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		read func(ctx context.Context, l *DomainLog) error
	}{
		{"stats", func(ctx context.Context, l *DomainLog) error {
			_, err := l.Stats(ctx)
			return err
		}},
		{"last_on_a_subject_by_word", func(ctx context.Context, l *DomainLog) error {
			_, _, err := l.lastByWord(ctx, "crewlet.code.repo.r")
			return err
		}},
		{"record_at_a_sequence", func(ctx context.Context, l *DomainLog) error {
			_, _, _, _, err := l.At(ctx, 3)
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// IN A BUBBLE, so the premise below rests on the cadence alone:
			// the second request goes out a re-ask after the first's term,
			// and another before the first's answer.
			inBubble(t, func(t *testing.T) {
				s := &slowLeader{late: jsprovision.ReadTerm + 2*jsprovision.ReAsk}
				// A BUDGET TEN TERMS LONG, which an abandoned request
				// never reaches the end of with an answer: each is thrown
				// away two re-asks before it would have been answered.
				ctx, cancel := context.WithTimeout(t.Context(), 10*jsprovision.ReadTerm)
				defer cancel()
				if err := c.read(ctx, logOver(t, s)); err != nil {
					t.Fatalf("a read its leader answers %v late: %v", s.late, err)
				}
				// THE PREMISE: the answer taken came after a request's
				// term, so a second request was asked beside the first.
				if got := s.calls.Load(); got < 2 {
					t.Errorf("the read was asked %d time(s): its answer came inside the term, "+
						"and the case proves nothing about a late one", got)
				}
			})
		})
	}
}

// electing is a client whose stream has no leader as it is first asked: the member that answers
// states its own copy, which ends before the leader's.
type electing struct {
	ledFake
	asks int
}

func (e *electing) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	if e.asks++; e.asks == 1 {
		return reply(&jetstream.StreamInfo{Cluster: &jetstream.ClusterInfo{}, State: jetstream.StreamState{FirstSeq: 1, LastSeq: 3}})
	}
	return reply(&jetstream.StreamInfo{Cluster: &jetstream.ClusterInfo{Leader: "b"}, State: jetstream.StreamState{FirstSeq: 1, LastSeq: 7}})
}

// A LOG ENDS WHERE ITS LEADER SAYS, never where a member's own copy does: one that knows no leader
// states its own, and one whose copy stopped states an old one until it restarts.
//
// Mutation: take a reading that names no leader for the leader's.
func TestALogEndsWhereItsLeaderSays(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		js := &electing{}
		if end, err := logOver(t, js).End(t.Context()); err != nil || end != 7 {
			t.Errorf("the log ends at %d, %v after %d readings; want 7, as its leader says", end, err, js.asks)
		}
	})
}

// A LOG'S MEMBER COUNT IS THE STREAM'S OWN, AND EVERY STATE READ KEEPS IT.
//
// What a barrier that did not commit means turns on it (statelog's read
// index), so it is the replication factor the broker reports — never Tier A's,
// which the running stream may exceed — and a re-replication under a running
// node is seen at the next state read, not the next restart. An answer stating
// no factor leaves the last one standing; a log nobody has read is one member. One
// lowered while a short copy is refilled counts the member it goes back to.
func TestALogsMemberCountIsTheStreamsOwnAndEveryStateReadKeepsIt(t *testing.T) {
	t.Parallel()
	js := &stating{}
	l := logOver(t, js)
	if got := l.Members(); got != 1 {
		t.Fatalf("a log whose state nobody read is stored by %d members, want 1", got)
	}
	was := 1
	for _, step := range []struct {
		name     string
		replicas int
		mark     string
		want     int
	}{
		{"re-replicated to three", 3, "", 3},
		{"an answer stating no factor", 0, "", 3},
		{"lowered from five for a refill", 4, "5", 5},
		{"back to one", 1, "", 1},
	} {
		js.info.Config.Replicas, js.info.Config.Metadata = step.replicas, map[string]string{jsprovision.RefillCopies: step.mark}
		for read, state := range map[string]func(context.Context) (LogStats, error){"Stats": l.Stats, "AnyStats": l.AnyStats} {
			l.members.Store(int32(was))
			if _, err := state(t.Context()); err != nil {
				t.Fatalf("%s: read the log's state by %s: %v", step.name, read, err)
			}
			if got := l.Members(); got != step.want {
				t.Errorf("%s: by %s the log is stored by %d members, want %d", step.name, read, got, step.want)
			}
		}
		was = step.want
	}
}
