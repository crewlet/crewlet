package emaildomain_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/objstore"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// THE WHOLE PATH: a decision reaches a real embedded broker, the framework's own applier
// and the shipped reader, with nothing between them mocked. Only the files are in memory,
// and the clock is the case's.

// harnessCeiling is what every harness provisions its log at: the least a node may give
// it, since the broker reserves a stream's whole ceiling on disk as it makes it.
const harnessCeiling = 64 << 20

// testKeys are the company's keys for email in every harness.
func testKeys(t testing.TB) *emaildomain.Keys {
	t.Helper()
	key := func(from byte) string {
		out := make([]byte, 32)
		for i := range out {
			out[i] = from + byte(i)
		}
		return secrets.EncodeKey(out)
	}
	keys, err := emaildomain.NewKeys(key(1), key(101))
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	return keys
}

// memFiles keeps files in memory, as the shipped ones keep them sealed in the object store.
type memFiles struct {
	mu    sync.Mutex
	kept  map[objstore.Key]kept
	fails error
}

type kept struct {
	body     email.Body
	original []byte
}

func (m *memFiles) Keep(_ context.Context, f emaildomain.File) (objstore.Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fails != nil {
		return objstore.Object{}, m.fails
	}
	k := kept{body: f.Body}
	if f.Original != nil {
		var err error
		if k.original, err = io.ReadAll(f.Original); err != nil {
			return objstore.Object{}, err
		}
	}
	size := int64(len(f.Body.Text) + len(f.Body.Order) + len(f.Body.Forwarded) + len(f.Body.Proposed) + len(f.Body.Bytes) + len(k.original))
	o := objstore.Object{Key: objstore.KeyAt(time.Now()), Hash: objstore.HashOf(k.original), Size: size}
	if m.kept == nil {
		m.kept = map[objstore.Key]kept{}
	}
	m.kept[o.Key] = k
	return o, nil
}

func (m *memFiles) at(o objstore.Object) (kept, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.kept[o.Key]
	if !ok {
		return kept{}, errors.New("no such file")
	}
	return k, nil
}

func (m *memFiles) Body(_ context.Context, o objstore.Object) (email.Body, error) {
	k, err := m.at(o)
	return k.body, err
}

func (m *memFiles) Original(_ context.Context, o objstore.Object) (io.ReadCloser, error) {
	k, err := m.at(o)
	return io.NopCloser(bytes.NewReader(k.original)), err
}

// count is how many files were ever kept.
func (m *memFiles) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.kept)
}

// broker is an embedded broker with the email log on it, for as many nodes as a case has.
func broker(t testing.TB) *js.Queue {
	t.Helper()
	q, err := js.Open(t.Context(), js.Config{StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("open a broker: %v", err)
	}
	t.Cleanup(func() {
		if err := q.Stop(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("stop the broker: %v", err)
		}
	})
	spec := emaildomain.Domain{}.Stream()
	if err := q.EnsureDomainStream(t.Context(), js.DomainStream{
		Name: spec.Name, Subjects: spec.Subjects, MaxBytes: harnessCeiling,
		MaxMessageBytes: spec.MaxAppendBytes(), Duplicates: spec.Duplicates,
	}); err != nil {
		t.Fatalf("provision the log: %v", err)
	}
	return q
}

// node is one data node of a harness: its own rows, applier and book over a log it may
// share with others.
type node struct {
	*emaildomain.Book
	// rows is what its book decides on, and moves what tells that they moved.
	rows  *emaildomain.Log
	moves *emaildomain.Moves
	// lag is how many records the node says its rows lack.
	lag atomic.Uint64
	// barriers is how often it asked for rows that hold the whole log, and barrier runs
	// each time, before it waits for them.
	barriers atomic.Int64
	barrier  atomic.Pointer[func()]
	*held
	t         testing.TB
	estate    store.ReplicatedHandle
	log       *js.DomainLog
	publisher *statelog.Publisher
	reader    *statelog.Reader
	metrics   *metrics.Recorder // what the publisher counts
	runner    *statelog.Runner
	signer    *recordseal.Signer
	verifier  *recordseal.Verifier
	// answers is the node's writing end of the log, and noLimits has nobody say what the
	// limits are, nor how much room there is.
	answers  *lossy
	noLimits atomic.Bool
	// noKeys has the company lack its keys until they are made, and made is how often they were.
	noKeys atomic.Bool
	made   atomic.Int64
	// stop ends the node's applier, so that its rows stand still.
	stop func()
}

// lossy is a log whose answers a case can lose: from the next record on, what is written is
// on it, and nobody says so.
type lossy struct {
	*js.DomainLog
	lost, silent atomic.Bool
}

func (l *lossy) Append(ctx context.Context, subject, id string, expect *uint64, body []byte) (uint64, bool, error) {
	seq, twice, err := l.DomainLog.Append(ctx, subject, id, expect, body)
	if l.lost.Load() {
		l.silent.Store(true)
		return 0, false, context.DeadlineExceeded
	}
	return seq, twice, err
}

func (l *lossy) LastSeq(ctx context.Context, subject string) (uint64, bool, error) {
	if l.silent.Load() {
		return 0, false, context.DeadlineExceeded
	}
	return l.DomainLog.LastSeq(ctx, subject)
}

// lose has the answers lost, until what it returns is called.
func (l *lossy) lose() (found func()) {
	l.lost.Store(true)
	return func() { l.lost.Store(false); l.silent.Store(false) }
}

// newNode is the node called id on q's log, its files shared with the others.
func newNode(t testing.TB, q *js.Queue, id string, files emaildomain.Files, limits func() book.Limits) *node {
	t.Helper()
	d := emaildomain.Domain{}
	spec := d.Stream()
	spec.MaxBytes = harnessCeiling
	ring := recordseal.OneKey("k1", "test-material")
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	log, err := q.DomainLog(t.Context(), spec.Name)
	must("open the log", err)
	stats, err := log.Stats(t.Context())
	must("read the log", err)
	consumer, err := q.DomainConsumer(t.Context(), spec.Name, id, 0)
	must("open the consumer", err)
	t.Cleanup(consumer.Close)
	db, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), id+".db"), store.Options{}, 1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})
	signer, err := recordseal.NewSigner(d.Name(), ring)
	must("NewSigner", err)
	verifier, err := recordseal.NewVerifier(d.Name(), ring)
	must("NewVerifier", err)
	moves := &emaildomain.Moves{}
	recorder, err := metrics.New()
	must("metrics.New", err)
	n := &node{t: t, estate: estate, log: log, signer: signer, verifier: verifier, held: &held{DomainConsumer: consumer},
		answers: &lossy{DomainLog: log}, metrics: recorder}
	runner, err := statelog.NewRunner(statelog.RunnerDeps{
		Domain: d, Spec: spec, Verifier: verifier, Applier: emaildomain.NewApplier(moves), Fetch: n.held,
		Log: log, Node: db, DB: estate, Checkpoint: statelog.Position{Stream: spec.Name},
		StreamCreatedAt: stats.CreatedAt.UTC(), NodeID: id,
	})
	must("NewRunner", err)
	rows, err := emaildomain.NewRows(estate.Reader(), spec)
	must("NewRows", err)
	fence := emaildomain.NewFence(estate.Reader(), id)
	fence.Floor = func(context.Context, uint32) (uint64, error) { return 0, nil }
	fence.Ends = func(ctx context.Context) (statelog.LogEnds, error) {
		first, last, err := log.Bounds(ctx)
		return statelog.LogEnds{First: first, Last: last}, err
	}
	fence.Committed = runner.Committed
	reserve, err := statelog.NewReserve(spec, func(ctx context.Context) (statelog.Usage, error) {
		stats, err := log.Stats(ctx)
		return statelog.Usage{Bytes: stats.Bytes, MaxBytes: stats.MaxBytes}, err
	})
	must("NewReserve", err)
	gen := func() uint32 { return runner.Committed().Generation }
	publisher, err := statelog.NewPublisher(statelog.Deps{
		Domain: d, Spec: spec, Log: n.answers, Signer: signer, Rows: rows, Fence: fence,
		Gates: emaildomain.NewGates(estate.Reader()), Standings: log, Peers: statelogtest.NoPeers,
		Records: statelog.VerifiedLog{Log: log, Verifier: verifier},
		Waiter:  runner, Voids: runner, Identity: runner, Admission: reserve, NodeID: id, Generation: gen,
		Metrics: recorder,
	})
	must("NewPublisher", err)
	index, err := statelog.NewReadIndex(d, spec, log, log.Members, signer, reserve,
		func(env statelog.Envelope) ([]byte, error) {
			n.barriers.Add(1)
			if run := n.barrier.Load(); run != nil {
				(*run)()
			}
			return emaildomain.EncodeBarrier(env)
		}, gen, nil)
	must("NewReadIndex", err)
	reader, err := statelog.NewReader(statelog.ReaderDeps{
		Domain: d, Spec: spec, DB: estate, Index: index, Waiter: runner,
		Health: func() (statelog.Health, error) {
			at, behind, first, floor := runner.Reached(), n.lag.Load(), uint64(1), uint64(0)
			h := statelog.Health{Position: at, AppliedThrough: at.Seq, Drained: true,
				Floor: statelog.Floor{State: statelog.FloorOK, ReadAt: time.Now()},
				Lag:   &behind, FirstSeq: &first, TrimFloor: &floor}
			if held, holds := runner.Deferred(); holds {
				h.Deferred, h.DeferredFrom, h.AppliedThrough = 1, held.Position.Seq, held.Position.Seq-1
			}
			return h, nil
		},
		Drain: func() float64 { return 2000 },
	})
	must("NewReader", err)
	keys := testKeys(t)
	n.moves = moves
	n.rows, err = emaildomain.NewLog(emaildomain.Options{
		Publisher: publisher, Reader: reader,
		Keys: func(context.Context) (*emaildomain.Keys, error) {
			if n.noKeys.Load() {
				return nil, emaildomain.ErrNoKeys
			}
			return keys, nil
		},
		MakeKeys: func(context.Context) (*emaildomain.Keys, error) {
			if n.noKeys.CompareAndSwap(true, false) {
				n.made.Add(1)
			}
			return keys, nil
		},
		Clock: func(context.Context) (time.Time, error) { return limits().Now, nil },
		Limits: func(context.Context) (book.Limits, error) {
			if n.noLimits.Load() {
				return book.Limits{}, errNoLimits
			}
			l := limits()
			l.Space = 0 // which Room says
			return l, nil
		},
		Room: func(context.Context) (int64, error) {
			if n.noLimits.Load() {
				return 0, errNoLimits
			}
			return limits().Space, nil
		},
	})
	must("NewLog", err)
	n.Book, err = emaildomain.NewBook(n.rows, files, moves)
	must("NewBook", err)
	n.publisher, n.reader, n.runner = publisher, reader, runner
	n.start(consumer)
	return n
}

var errNoLimits = errors.New("nobody can say what the limits are")

// start runs the node's applier until the case ends, or until it is stopped.
func (n *node) start(consumer *js.DomainConsumer) {
	// NOT ON THE CASE'S CONTEXT, whose end would hide a stop for any other reason.
	ctx, cancel := context.WithCancel(context.WithoutCancel(n.t.Context()))
	stopped := make(chan error, 1)
	go func() { stopped <- n.runner.Run(ctx) }()
	n.stop = sync.OnceFunc(func() {
		cancel()
		if err := <-stopped; err != nil && !errors.Is(err, context.Canceled) {
			n.t.Errorf("the applier stopped with %v", err)
		}
		consumer.Close()
	})
	n.t.Cleanup(n.stop)
}

// held is a node's end of the log, which a case can shut: what is written meanwhile reaches
// the node's rows once it is open again.
type held struct {
	*js.DomainConsumer
	mu   sync.Mutex
	shut chan struct{}
}

// Fetch waits until the log is open.
func (h *held) Fetch(ctx context.Context, messages, bytes int, wait time.Duration) ([]statelog.Message, error) {
	for {
		h.mu.Lock()
		shut := h.shut
		h.mu.Unlock()
		if shut == nil {
			got, err := h.DomainConsumer.Fetch(ctx, messages, bytes, wait)
			h.mu.Lock()
			shut = h.shut
			h.mu.Unlock()
			if shut == nil || err != nil {
				return got, err
			}
			// FETCHED WHILE IT WAS SHUT: handed over once it is open.
			select {
			case <-shut:
				return got, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		select {
		case <-shut:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// hold shuts the node's end of the log, and what it returns opens it again.
func (h *held) hold() (open func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	shut := make(chan struct{})
	h.shut = shut
	return sync.OnceFunc(func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.shut = nil
		close(shut)
	})
}

// read runs fn over the node's rows as they stand.
func (n *node) read(fn func(tx *sql.Tx) error) {
	n.t.Helper()
	if err := n.estate.Read(n.t.Context(), fn); err != nil {
		n.t.Fatalf("read the rows: %v", err)
	}
}
