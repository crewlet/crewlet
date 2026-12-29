package engine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
)

// A RUNNING NODE HAS SAID WHAT ITS BUILD READS ON EVERY LOG, exactly: a writer
// about to publish a field an older build cannot read waits on these records
// alone, so one missing holds every such writer in the fleet back, and one
// naming a field the build does not read lets a record past it.
//
// Mutation: leave a log out of [stateLog.recordReads], or record another
// log's fields, and this is red.
func TestARunningNodeHasSaidWhatItReadsOnEveryLog(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	for _, domain := range registeredDomains() {
		name := domain.Name()
		says, said, err := e.backends.Fleet.RecordReadsOf(t.Context(), name, e.selfNode())
		if err != nil || !said || !says.Says(domain.RecordFields().Names()) {
			t.Errorf("this node's record for %s reads %+v (%v, %v), want it naming exactly "+
				"what its build reads, %q", name, says, said, err, domain.RecordFields().Names())
		}
	}
}

// A REGISTER THAT LOST ITS RECORDS UNDER A RUNNING NODE HAS THEM AGAIN ON THE
// NEXT BEAT, with no restart: while one is missing every writer of a field an
// older build cannot read waits, naming the node and the log, and the beat that
// finds it missing opens the wait. So does one saying something else, as an
// older build started under this node's id would leave. The writes are refused
// while the records are gone, so no heartbeat repairs them before the wait is
// read shut. A beat whose own position row is refused still writes them.
//
// Mutation: write the records at boot alone, skip a log that already has a
// record whatever it says, or end the beat at a refused row, and this is red.
func TestALostRecordOfWhatANodeReadsIsWrittenAgainByTheNextBeat(t *testing.T) {
	t.Parallel()
	refused := &refusedReads{}
	e, js := aRunningNodeOver(t, nativeCleanupCompany, Options{}, func(b *Backends) {
		refused.stampedStore = b.Fleet
		b.Fleet = refused
	})
	ctx, s := t.Context(), e.core.Load().log
	exec, self := executordomain.Domain{}.Name(), e.selfNode()
	s.publishPositions(ctx)
	if why := e.followUpReaders(ctx); why != "" {
		t.Fatalf("with every record written the wait answers %q, want it open", why)
	}

	refused.down.Store(true)
	register, err := js.KeyValue(ctx, "crewlet_statelog_positions")
	if err != nil {
		t.Fatalf("open the register's bucket: %v", err)
	}
	for _, domain := range registeredDomains() {
		if err := register.Purge(ctx, coord.RecordReadsKey(domain.Name(), self)); err != nil {
			t.Fatalf("remove this node's record for %s: %v", domain.Name(), err)
		}
	}
	s.publishPositions(ctx)
	if why := e.followUpReaders(ctx); !strings.Contains(why, "node "+self+" has not said") ||
		!strings.Contains(why, "executor log") {
		t.Fatalf("with this node's record gone the wait answers %q, want it shut naming "+
			"the node and the log", why)
	}

	refused.down.Store(false)
	s.publishPositions(ctx)
	if why := e.followUpReaders(ctx); why != "" {
		t.Errorf("a beat after its record was lost the wait answers %q, want it open "+
			"with no restart", why)
	}
	saysThisBuilds(t, e, "a beat after its record was lost")

	if err := refused.stampedStore.PutRecordReads(ctx, coord.RecordReads{
		Log: exec, NodeID: self, Fields: []string{}}); err != nil {
		t.Fatalf("leave an older build's record: %v", err)
	}
	s.publishPositions(ctx)
	if why := e.followUpReaders(ctx); why != "" {
		t.Errorf("a beat after an older build's record stood the wait answers %q, want it open", why)
	}
	saysThisBuilds(t, e, "a beat after an older build's record stood")

	refused.rows.Store(true)
	for _, domain := range registeredDomains() {
		if err := register.Purge(ctx, coord.RecordReadsKey(domain.Name(), self)); err != nil {
			t.Fatalf("remove this node's record for %s: %v", domain.Name(), err)
		}
	}
	s.publishPositions(ctx)
	saysThisBuilds(t, e, "a beat whose position row was refused after its record was lost")

	// A RECORD THAT COULD NOT BE READ IS NOT A NODE THAT HAS NOT SAID: both hold
	// the writer back, and only the second is that node's to repair.
	// Mutation: read a store that refuses as a node with no record.
	refused.unread.Store(true)
	if why := e.followUpReaders(ctx); !strings.Contains(why, "could not be read") ||
		strings.Contains(why, "has not said") {
		t.Errorf("with the records unreadable the wait answers %q, want it shut saying so", why)
	}
}

// saysThisBuilds holds every log's record of this node to what its build reads.
func saysThisBuilds(t *testing.T, e *Engine, when string) {
	t.Helper()
	for _, domain := range registeredDomains() {
		got, said, err := e.backends.Fleet.RecordReadsOf(t.Context(), domain.Name(), e.selfNode())
		if err != nil || !said || !got.Says(domain.RecordFields().Names()) {
			t.Errorf("%s %s's record reads %+v (%v, %v), want this build's",
				when, domain.Name(), got, said, err)
		}
	}
}

// A NODE THAT CANNOT SAY WHAT IT READS DOES NOT START, and says so: started
// anyway under a newer build's id, it would apply while every writer still
// counted it at the newer's fields. It has published no position either, so
// nothing counts it, and made no log: the records come before the logs, and the
// logs before their appliers.
//
// Mutation: log the failure and go on, or write the records after the logs are
// provisioned or the appliers launched, and this is red. A refusal is an answer,
// so it comes back from one ask of each record: read every error as no answer
// ([bootPut]), and the boot asks the whole window for it and this is red.
func TestANodeThatCannotSayWhatItReadsDoesNotStart(t *testing.T) {
	t.Parallel()
	refused := &refusedReads{}
	refused.down.Store(true)
	var back *Backends
	_, err := aNodeBooted(t, nativeCleanupCompany, Options{}, nil, func(b *Backends) {
		back = b
		refused.stampedStore = b.Fleet
		b.Fleet = refused
	})
	if err == nil {
		t.Fatal("a node whose records could not be written started")
	}
	if !strings.Contains(err.Error(), "which fields this node's build reads") ||
		!errors.Is(err, errReadsRefused) {
		t.Errorf("the start answers %v, want it to say what could not be recorded and why", err)
	}
	if asks, logs := refused.asks.Load(), len(registeredDomains()); int(asks) != logs {
		t.Errorf("the refused records were asked %d times, want once for each of the %d logs", asks, logs)
	}
	rows, err := refused.stampedStore.Positions(t.Context())
	if err != nil || len(rows) != 0 {
		t.Errorf("a node that did not start published %+v (%v), want no position", rows, err)
	}
	js := jetStreamOf(t, back)
	for _, domain := range registeredDomains() {
		name := domain.Stream().Name
		if _, err := js.Stream(t.Context(), name); !errors.Is(err, natsjs.ErrStreamNotFound) {
			t.Errorf("a node that never said what it reads made the log %s (%v): its records "+
				"come before every log, or an applier runs before them", name, err)
		}
	}
}

// errReadsRefused is what [refusedReads] answers a write while it is down.
var errReadsRefused = errors.New("the store did not answer")

// stampedStore names the embedded fleet so the field is not called Fleet, which
// is one of the interface's own methods.
type stampedStore = coord.Fleet

// A STORE THAT DOES NOT ANSWER STOPS THE BOOT HERE AS IT DOES A STEP LATER: one
// line naming what the node was doing, the store unavailable, and the cause,
// from the same call. Whoever watches a node start reads one refusal, whichever
// of the two calls met the outage.
//
// Mutation: join every log's failure, or drop the engine's name or the store's
// own error from the refusal, and this is red.
func TestAnUnreachableStoreStopsTheBootInOneWordingAtEitherCall(t *testing.T) {
	t.Parallel()
	said := regexp.MustCompile(`^engine: [^\n]+: ` +
		regexp.QuoteMeta(coord.ErrUnavailable.Error()+": "+errNoAnswer.Error()) + `$`)
	for step, words := range map[string]string{
		"reads": "which fields this node's build reads",
		"join":  "read the fleet's published positions",
	} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			_, err := aNodeBooted(t, nativeCleanupCompany, Options{}, nil, func(b *Backends) {
				b.Fleet = &silentStore{stampedStore: b.Fleet, step: step}
			})
			if err == nil {
				t.Fatal("a node whose coordination store did not answer started")
			}
			if !errors.Is(err, coord.ErrUnavailable) || !errors.Is(err, errNoAnswer) ||
				!strings.Contains(err.Error(), words) || !said.MatchString(err.Error()) {
				t.Errorf("the start answers %q, want one line: the engine, %q, the store "+
					"unavailable and why", err, words)
			}
		})
	}
}

// A STORE THAT NEVER ANSWERS ENDS THE BOOT WITH ITS BRING-UP WINDOW, in the same
// one line, the deadline its cause: the step takes no time of its own, so whoever
// allows a boot its longest time allows for this one too.
//
// The store is the real one, asked under a window that has just ended: the boot's
// context expires when the test says so, never by time passing.
//
// Mutation: record the fields under a context that does not end, and this is
// red. That the window is the logs' own is
// [TestTheRecordsShareTheWindowTheLogsAreProvisionedIn]'s.
func TestAStoreThatHangsEndsTheBootWithItsWindow(t *testing.T) {
	t.Parallel()
	ended := make(chan struct{})
	hung := &hungStore{expire: sync.OnceFunc(func() { close(ended) })}
	_, err := aNodeBootedUnder(t, func(ctx context.Context) context.Context {
		return &expiringContext{Context: ctx, ended: ended}
	}, nativeCleanupCompany, Options{}, nil, func(b *Backends) {
		hung.stampedStore = b.Fleet
		b.Fleet = hung
	})
	if err == nil {
		t.Fatal("a node whose coordination store never answered started")
	}
	if hung.outside.Load() {
		t.Error("the write of what the node reads was given no deadline: it is outside the window")
	}
	said := regexp.MustCompile(`^engine: [^\n]*which fields this node's build reads[^\n]+: ` +
		regexp.QuoteMeta(coord.ErrUnavailable.Error()) + `: [^\n]*` +
		regexp.QuoteMeta(context.DeadlineExceeded.Error()) + `$`)
	if !errors.Is(err, coord.ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) ||
		!said.MatchString(err.Error()) {
		t.Errorf("the start answers %q, want one line: the engine, what it was recording, the "+
			"store unavailable and the deadline", err)
	}
}

// THE RECORDS SPEND THE WINDOW THE LOGS ARE PROVISIONED IN, and no time beside
// it: a boot's longest time is what its operator sizes a startup probe by. That
// window ends here before one ask's own term would, so each write shows it.
//
// WRITTEN AND NOT READ FIRST: a put an earlier process of this node sent can
// commit after a read that found nothing to repair.
//
// Mutation: record the fields under a term of the step's own, write one under no
// deadline, or read a record before writing it, and this is red.
func TestTheRecordsShareTheWindowTheLogsAreProvisionedIn(t *testing.T) {
	t.Parallel()
	step := &timedStep{}
	soon := sync.OnceValue(func() time.Time { return time.Now().Add(jsprovision.AskTerm(false) - 5*time.Second) })
	_, err := aNodeBootedUnder(t, func(ctx context.Context) context.Context {
		return &nearContext{Context: ctx, step: step, at: soon}
	}, nativeCleanupCompany, Options{}, nil, func(b *Backends) {
		real, ok := b.Queue.(*jetstream.Queue)
		if !ok {
			t.Fatalf("the stream is %T, not the JetStream backend this case needs", b.Queue)
		}
		b.Queue = &timedHost{Queue: real, step: step}
		b.Fleet = &timedStore{stampedStore: b.Fleet, step: step}
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	step.mu.Lock()
	defer step.mu.Unlock()
	logs := len(registeredDomains())
	if step.window.IsZero() || len(step.reads) != 0 || len(step.writes) != logs {
		t.Fatalf("before the first log was made, by %v, the boot read %d records and wrote %d, want none read "+
			"and %d written", step.window, len(step.reads), len(step.writes), logs)
	}
	for _, at := range step.writes {
		if !at.Equal(step.window) {
			t.Errorf("a record was written by %v, want the logs' own window, %v", at, step.window)
		}
	}
}

// nearContext is a context whose deadline is at until the first log is made, and
// none after. It never ends by it, so a slow machine fails nothing.
type nearContext struct {
	context.Context
	step *timedStep
	at   func() time.Time
}

func (c *nearContext) Deadline() (time.Time, bool) {
	c.step.mu.Lock()
	defer c.step.mu.Unlock()
	if c.step.made {
		return time.Time{}, false
	}
	return c.at(), true
}

// timedStep is the deadline each read and write of a record was given before
// the first log was provisioned, and the one that log's create was given; zero
// where a call had none.
type timedStep struct {
	mu            sync.Mutex
	reads, writes []time.Time
	made          bool
	window        time.Time
}

func (s *timedStep) note(ctx context.Context, to *[]time.Time) {
	at, _ := ctx.Deadline()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.made {
		*to = append(*to, at)
	}
}

// timedStore is a fleet store that notes them.
type timedStore struct {
	stampedStore
	step *timedStep
}

func (f *timedStore) RecordReadsOf(ctx context.Context, log, node string) (coord.RecordReads, bool, error) {
	f.step.note(ctx, &f.step.reads)
	return f.stampedStore.RecordReadsOf(ctx, log, node)
}

func (f *timedStore) PutRecordReads(ctx context.Context, r coord.RecordReads) error {
	f.step.note(ctx, &f.step.writes)
	return f.stampedStore.PutRecordReads(ctx, r)
}

// timedHost is a broker that notes the first log's.
type timedHost struct {
	*jetstream.Queue
	step *timedStep
}

func (h *timedHost) EnsureDomainStream(ctx context.Context, spec jetstream.DomainStream) error {
	window, _ := ctx.Deadline()
	h.step.mu.Lock()
	if !h.step.made {
		h.step.made = true
		h.step.window = window
	}
	h.step.mu.Unlock()
	return h.Queue.EnsureDomainStream(ctx, spec)
}

// A BOOT THAT WAITS ON THE STORE SAYS SO WHILE IT WAITS, once for each log it is
// recording: the wait can be the whole window, minutes, and the refusal at its
// end is otherwise the first anybody hears of it.
//
// Not parallel: it reads the process's own log.
//
// Mutation: write the records with no [jsprovision.WhenSlow], or one line for
// the step that names no log, and this is red.
func TestABootWaitingOnTheRegisterSaysWhichLogItIsRecording(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		s := &stateLog{fleet: unansweringStore{}, nodeID: "data-1"}
		ctx, cancel := context.WithTimeout(t.Context(), jsprovision.SequenceBudget(false))
		defer cancel()
		err := s.recordReads(ctx, s.writeReads(jsprovision.Clustered(false).Timing()))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a store that never answered = %v, want the window's end", err)
		}
	})
	waited := map[string]int{}
	for _, line := range logs.records(t) {
		if line["msg"] == "statelog_reads_record_slow" && line["node"] == "data-1" {
			waited[fmt.Sprint(line["domain"])]++
		}
	}
	for _, domain := range registeredDomains() {
		if n := waited[domain.Name()]; n != 1 {
			t.Errorf("%d lines say the boot is waiting to record what it reads on %s, want one", n, domain.Name())
		}
	}
}

// unansweringStore is a fleet store that never answers a record's write.
type unansweringStore struct{ stampedStore }

func (unansweringStore) PutRecordReads(ctx context.Context, _ coord.RecordReads) error {
	<-ctx.Done()
	return fmt.Errorf("%w: %w", coord.ErrUnavailable, ctx.Err())
}

// A BOOT WAITS OUT AN ELECTION OF THE REGISTER'S STREAM: a write nobody answers
// is asked again within the window, for a rolling upgrade restarts the broker's
// members as each node boots.
//
// Mutation: write the records at boot with a plain put, or take the client's "no
// response from stream" for an answer, and this is red.
func TestABootWritesItsRecordsThroughAnElection(t *testing.T) {
	t.Parallel()
	electing := &electingRecords{asked: map[string]int{}}
	e, _ := aRunningNodeOver(t, nativeCleanupCompany, Options{}, func(b *Backends) {
		electing.stampedStore = b.Fleet
		b.Fleet = electing
	})
	saysThisBuilds(t, e, "after an election")
	electing.mu.Lock()
	defer electing.mu.Unlock()
	for _, domain := range registeredDomains() {
		if n := electing.asked[domain.Name()]; n < 2 {
			t.Errorf("the record for %s was written in %d asks, want the unanswered one asked again",
				domain.Name(), n)
		}
	}
}

// electingRecords is a fleet store whose first write of each record meets a
// stream with no leader, in the client's own words.
type electingRecords struct {
	stampedStore
	mu    sync.Mutex
	asked map[string]int
}

func (f *electingRecords) PutRecordReads(ctx context.Context, r coord.RecordReads) error {
	f.mu.Lock()
	f.asked[r.Log]++
	first := f.asked[r.Log] == 1
	f.mu.Unlock()
	if first {
		return fmt.Errorf("%w: %w", coord.ErrUnavailable, natsjs.ErrNoStreamResponse)
	}
	return f.stampedStore.PutRecordReads(ctx, r)
}

// hungStore is a fleet store whose write of what a node reads waits until the
// caller's context ends, which it brings about.
type hungStore struct {
	stampedStore
	expire  func()
	outside atomic.Bool
}

func (f *hungStore) PutRecordReads(ctx context.Context, r coord.RecordReads) error {
	if _, set := ctx.Deadline(); !set {
		f.outside.Store(true)
	}
	f.expire()
	<-ctx.Done()
	return f.stampedStore.PutRecordReads(ctx, r)
}

// expiringContext is a context whose deadline passes when ended closes.
type expiringContext struct {
	context.Context
	ended chan struct{}
}

func (c *expiringContext) Done() <-chan struct{} { return c.ended }

func (c *expiringContext) Err() error {
	select {
	case <-c.ended:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// errNoAnswer is why [silentStore] does not answer.
var errNoAnswer = errors.New("no responders")

// silentStore is a fleet store that does not answer one step's call.
type silentStore struct {
	stampedStore
	step string
}

func (f *silentStore) PutRecordReads(ctx context.Context, r coord.RecordReads) error {
	if f.step == "reads" {
		return fmt.Errorf("%w: %w", coord.ErrUnavailable, errNoAnswer)
	}
	return f.stampedStore.PutRecordReads(ctx, r)
}

func (f *silentStore) Positions(ctx context.Context) ([]coord.NodePositions, error) {
	if f.step == "join" {
		return nil, fmt.Errorf("%w: %w", coord.ErrUnavailable, errNoAnswer)
	}
	return f.stampedStore.Positions(ctx)
}

func (f *silentStore) ReadablePositions(ctx context.Context) ([]coord.NodePositions, []string, error) {
	if f.step == "join" {
		return nil, nil, fmt.Errorf("%w: %w", coord.ErrUnavailable, errNoAnswer)
	}
	return f.stampedStore.ReadablePositions(ctx)
}

// refusedReads is a fleet store that refuses to record what a node reads while
// it is down, counting the asks it refused, a position row while rows is set, and
// to read any node's record while unread is, and does everything else.
type refusedReads struct {
	stampedStore
	down, rows, unread atomic.Bool
	asks               atomic.Int32
}

func (f *refusedReads) RecordReadsOf(ctx context.Context, log, node string) (coord.RecordReads, bool, error) {
	if f.unread.Load() {
		return coord.RecordReads{}, false, errReadsRefused
	}
	return f.stampedStore.RecordReadsOf(ctx, log, node)
}

func (f *refusedReads) PutPositions(ctx context.Context, row coord.NodePositions) error {
	if f.rows.Load() {
		return errReadsRefused
	}
	return f.stampedStore.PutPositions(ctx, row)
}

func (f *refusedReads) PutRecordReads(ctx context.Context, r coord.RecordReads) error {
	if f.down.Load() {
		f.asks.Add(1)
		return errReadsRefused
	}
	return f.stampedStore.PutRecordReads(ctx, r)
}
