package usage_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// fleetNode is one engine's share of the usage domain, wired as the engine
// wires it: its own store, its own consumer and applier on the shared log, and
// the framework's write authority under its own usage publisher.
type fleetNode struct {
	id        string
	db        *store.DB
	runner    *statelog.Runner
	publisher *usage.Publisher
	authority *statelog.Publisher
	stop      func()
}

// fleetSeams is what a case puts in place of a node's own parts, each left out of use
// where it is nil.
type fleetSeams struct {
	db *store.DB
	// domain is the log as the node's build reads it, this build's where nil.
	domain      statelog.Domain
	generations func() (usage.Generations, bool)
	// records and log stand between the publisher and the real log.
	records func(logRecords) usage.Records
	log     func(usage.Log) usage.Log
	store   func(*store.DB) usage.Store
	// appender stands between the write authority and the broker.
	appender func(statelog.Appender) statelog.Appender
}

// logRecords is the log read by position, as the engine hands it to a publisher.
type logRecords struct {
	statelog.VerifiedLog
	log *js.DomainLog
}

func (r logRecords) LastSeq(ctx context.Context, subject string) (uint64, bool, error) {
	return r.log.LastSeq(ctx, subject)
}

func (r logRecords) Open(framed []byte) ([]byte, error) {
	return statelog.OpenRecord(r.Verifier, framed)
}

func (r logRecords) Bounds(ctx context.Context) (uint64, uint64, error) { return r.log.Bounds(ctx) }

// joinFleet brings a node up on cluster member q, applying the whole log.
func joinFleet(t *testing.T, q *js.Queue, id string, now time.Time) *fleetNode {
	t.Helper()
	return joinFleetWith(t, q, id, now, fleetSeams{})
}

// joinFleetWith is [joinFleet] over what with puts in place. The node has applied all the
// log held by the time it is answered.
func joinFleetWith(t *testing.T, q *js.Queue, id string, now time.Time, with fleetSeams) *fleetNode {
	t.Helper()
	spec := usage.Domain{}.Stream()
	db := with.db
	if db == nil {
		db = openStore(t)
	}
	domain := with.domain
	if domain == nil {
		domain = usage.Domain{}
	}

	// RETRIED UNTIL THE STREAM HAS A LEADER: a node that joins just after a
	// member was cut off asks a cluster that is still electing one, and the
	// broker answers a deadline rather than a stream. An engine's boot rides
	// the same election under its provisioning budget.
	var (
		log      *js.DomainLog
		stats    js.LogStats
		consumer *js.DomainConsumer
		err      error
	)
	deadline := time.Now().Add(45 * time.Second)
	for {
		if log, err = q.DomainLog(t.Context(), spec.Name); err == nil {
			if stats, err = log.Stats(t.Context()); err == nil {
				consumer, err = q.DomainConsumer(t.Context(), spec.Name, id, 0)
			}
		}
		if err == nil {
			break
		}
		if time.Now().After(deadline) { //fixedwait:measure the retry's own deadline: the broker's answer decides
			t.Fatalf("%s: open the log, its identity and a consumer: %v", id, err)
		}
		time.Sleep(250 * time.Millisecond) //fixedwait:liveness
	}
	// AT THE CHECKPOINT THE ROWS HOLD, as the engine builds a node's runner
	// — generation 1 on a node that never committed, which a fresh one is.
	checkpoint, found, err := statelog.CheckpointOf(t.Context(), db.Replicated(), spec.Name)
	if err != nil {
		t.Fatalf("%s: read the checkpoint: %v", id, err)
	}
	if !found {
		checkpoint.At.Generation = 1
	}
	// THE DOMAIN'S OWN STREAM, as the engine runs it — and its records are
	// SIGNED, as every state log's are (ADR-0031): the runner verifies each
	// frame under the fleet's keyring before the applier sees it, and the
	// write authority below signs under the same one.
	drained := make(chan struct{})
	runner, err := statelog.NewRunner(statelog.RunnerDeps{
		Domain: domain, Spec: spec,
		Applier: usage.NewApplier(), Fetch: consumer,
		Verifier: testVerifier(t), Log: log, Node: db, DB: db.Replicated(),
		Checkpoint: checkpoint.At, CheckpointStoredAt: checkpoint.StoredAt, NewestStoredAt: checkpoint.NewestAt,
		StreamCreatedAt: stats.CreatedAt.UTC(), NodeID: id,
		OnDrained: sync.OnceFunc(func() { close(drained) }),
		Before:    usage.Saver{Estate: db.Replicated().Reader(), Owed: db}.Lost,
	})
	if err != nil {
		t.Fatalf("%s: build the applier: %v", id, err)
	}
	rows, err := usage.NewRows(db.Replicated().Reader(), usage.Domain{}.Stream())
	if err != nil {
		t.Fatalf("%s: build the read seam: %v", id, err)
	}
	var appendTo statelog.Appender = log
	if with.appender != nil {
		appendTo = with.appender(log)
	}
	// ON THE SAME LOG, which the publisher writes and the runner applies.
	authority, err := statelog.NewPublisher(statelog.Deps{
		Domain: domain, Spec: spec, Log: appendTo,
		Records: statelog.VerifiedLog{Log: log, Verifier: testVerifier(t)},
		Signer:  testSigner(t), Rows: rows, Fence: usage.Fence{
			Ends: func(ctx context.Context) (statelog.LogEnds, error) {
				at, err := log.Stats(ctx)
				return statelog.LogEnds{First: at.FirstSeq, Last: at.LastSeq}, err
			},
			Committed: runner.Committed,
		},
		Gates: usage.NewGates(), Waiter: runner, Voids: runner, Identity: runner, NodeID: id,
		Generation:    func() uint32 { return runner.Committed().Generation },
		ResolveBudget: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("%s: build the write authority: %v", id, err)
	}
	// WHAT A CASE STANDS BETWEEN, and the engine's own wiring where it names nothing.
	reads := logRecords{log: log, VerifiedLog: statelog.VerifiedLog{Log: log, Verifier: testVerifier(t)}}
	var (
		records usage.Records = reads
		appends usage.Log     = authority
		own     usage.Store   = db
	)
	if with.records != nil {
		records = with.records(reads)
	}
	if with.log != nil {
		appends = with.log(authority)
	}
	if with.store != nil {
		own = with.store(db)
	}
	if with.generations == nil {
		with.generations = unseen
	}
	started(t, db, id, now)
	publisher, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(func() time.Time { return now }, nil),
		Store: own, Log: appends, Estate: db.Replicated().Reader(), NodeID: id, Caught: runner.Drained,
		Generations: with.generations,
		Zone:        func() *time.Location { return santiago },
		Now:         func() time.Time { return now },
		FireHistory: fireHistory, Records: records,
	})
	if err != nil {
		t.Fatalf("%s: build the publisher: %v", id, err)
	}

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()
	n := &fleetNode{id: id, db: db, runner: runner, publisher: publisher, authority: authority}
	n.stop = func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("%s: the applier stopped with %v", id, err)
		}
	}
	// REGISTERED AFTER THE STORE, so it runs BEFORE the store closes: an
	// applier still holding its pinned connection would fail the close.
	t.Cleanup(func() {
		if n.stop != nil {
			n.stop()
		}
	})
	select {
	case <-drained:
	case <-time.After(45 * time.Second): //fixedwait:liveness
		t.Fatalf("%s: the applier never reached the end of the log", id)
	}
	return n
}

// halt stops a node's applier for good, idempotently.
func (n *fleetNode) halt() {
	if n.stop != nil {
		n.stop()
		n.stop = nil
	}
}

// spendOf waits until a node's rows hold exactly `want` spend rows for the day
// and returns them.
func (n *fleetNode) spendOf(t *testing.T, day string, want int) []usage.SpendRow {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		rows, err := usage.Spend(t.Context(), n.db.Replicated(), usage.SpendQuery{From: day, To: day})
		if err != nil {
			t.Fatalf("%s: read the spend: %v", n.id, err)
		}
		if len(rows) == want {
			return rows
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s holds %d spend row(s) for %s after 30s, want %d: %+v",
				n.id, len(rows), day, want, rows)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A DEPARTED NODE'S SPEND IS STILL ANSWERED.
//
// This is the decision ADR-0020 records, and the reason the domain exists: a
// node's day was a question only that node's own audit log could answer, so a
// node that left took its history with it and every spend window after it
// under-reported the company by exactly its share. Here the day is replicated
// the moment it is published, and it survives the node twice over — in every
// peer's rows, and on the stream, where a node that joins AFTER the departure
// and never met the node that spent it replays the day from nothing.
func TestADepartedNodesSpendIsStillAnswered(t *testing.T) {
	t.Parallel()
	c := jetstreamtest.StartPartitionableCluster(t, 3, js.Config{})
	spec := usage.Domain{}.Stream()
	// THE CEILING IS THE ONE FIELD OVERRIDDEN: a member in a temporary
	// directory will not reserve the shipped gibibyte three times over, and
	// the size is not what is under test.
	if err := c.Client(t, 0).EnsureDomainStream(t.Context(), js.DomainStream{
		Name: spec.Name, Subjects: spec.Subjects, MaxBytes: 16 << 20,
		MaxMessageBytes: spec.MaxAppendBytes(),
		MaxPerSubject:   spec.MaxPerSubject, MaxAge: spec.MaxAge,
		Duplicates: spec.Duplicates,
	}); err != nil {
		t.Fatalf("provision the log: %v", err)
	}

	now := time.Date(2026, 9, 23, 17, 0, 0, 0, santiago)
	const day = "2026-09-23"
	departing := joinFleet(t, c.Client(t, 0), "node-a", now)
	staying := joinFleet(t, c.Client(t, 1), "node-b", now)
	// THE LATE JOINER'S CONNECTION IS MADE NOW, while the cluster is whole:
	// a client waits for its member to be routed to every peer, and after
	// the partition one of them is gone for good. The NODE is not built
	// until node-a has left.
	later := c.Client(t, 2)

	// NODE A's SEAT SPENDS, and node B's seat spends too — the answer is a
	// fleet's, and a node's own share is only part of it.
	ev := &events{t: t, db: departing.db}
	ev.phase(now.Add(-3*time.Hour), "seat-a", "ta", "execute", "", 700, 70)
	ev.turn(now.Add(-3*time.Hour+time.Minute), "seat-a", "alice", "ta", false, time.Minute)
	(&events{t: t, db: staying.db}).phase(now.Add(-time.Hour), "seat-b", "tb", "execute", "", 50, 5)
	for _, n := range []*fleetNode{departing, staying} {
		if err := n.publisher.Flush(t.Context()); err != nil {
			t.Fatalf("%s: flush: %v", n.id, err)
		}
	}
	before := staying.spendOf(t, day, 2)
	// WHERE EACH PUBLISHER'S LAST RECORD LANDED: a publish waits for its
	// own node to apply it, so every record either sent is at or below these.
	published := []statelog.Position{departing.runner.Committed(), staying.runner.Committed()}

	// NODE A LEAVES: its applier stops, its member is cut off from the
	// rest, and its own store — the only place its events ever lived — is
	// never read again.
	departing.halt()
	c.Partition(t, 0)

	// THE NODE THAT STAYED still answers for it.
	if got := staying.spendOf(t, day, 2); !slices.Equal(got, before) {
		t.Fatalf("after node-a left, node-b answers %+v, was %+v", got, before)
	}
	aliceOn := func(rows []usage.SpendRow) (int64, bool) {
		for _, r := range rows {
			if r.Node == "node-a" && r.AgentID == "seat-a" {
				return r.Input, r.Handle == "alice"
			}
		}
		return 0, false
	}
	if in, named := aliceOn(before); in != 700 || !named {
		t.Fatalf("node-b holds node-a's seat at input %d (named %v), want 700 "+
			"named alice: %+v", in, named, before)
	}

	// AND A NODE THAT JOINS AFTERWARDS, which never met node-a, replays the
	// day from the stream alone.
	joiner := joinFleet(t, later, "node-c", now)
	after := joiner.spendOf(t, day, 2)
	if !slices.Equal(after, before) {
		t.Fatalf("a node that joined after node-a left answers %+v, and the fleet "+
			"answered %+v", after, before)
	}
	// AND SO ARE ITS USAGE TOTALS, each read at the position its copy had
	// applied, in the copy's own transaction.
	for _, n := range []*fleetNode{staying, joiner} {
		for _, p := range published {
			if err := n.runner.WaitReached(t.Context(), p); err != nil {
				t.Fatalf("%s: reach %s: %v", n.id, p, err)
			}
		}
		totals, err := usage.MeterTotals(t.Context(), n.db.Replicated())
		if err != nil {
			t.Fatalf("%s: read the totals: %v", n.id, err)
		}
		if totals.InputTokens != 750 {
			t.Errorf("%s sums to %+v, want node-a's 700 input tokens and node-b's 50", n.id, totals)
		}
		if at := totals.At; at.Stream != spec.Name || at.Generation != 1 || at.Seq == 0 ||
			at.Seq > n.runner.Committed().Seq {
			t.Errorf("%s summed its totals at %s, want a position on %s its applier has reached", n.id, at,
				spec.Name)
		}
	}
}

// testSigner is this suite's record signer.
//
// EVERY RECORD ON EVERY STATE LOG IS SIGNED (ADR-0031), so a write authority
// built without one is refused at construction rather than producing records
// the fleet would refuse one at a time, on every node, for ever. The key is a
// fixture: what these cases are about is what the domain writes, and the
// signature's own rules are certified in [statelog].
func testSigner(t *testing.T) *recordseal.Signer {
	t.Helper()
	signer, err := recordseal.NewSigner(usage.Domain{}.Name(), recordseal.OneKey("k1", "test-material"))
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	return signer
}

// testVerifier opens what [testSigner] sealed.
func testVerifier(t *testing.T) *recordseal.Verifier {
	t.Helper()
	verifier, err := recordseal.NewVerifier(usage.Domain{}.Name(), recordseal.OneKey("k1", "test-material"))
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	return verifier
}
