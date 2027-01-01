package engine

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// joinIsOver reports that no join is under way. Asked AFTER a runner's new place where a test
// waits for one: that place moves as the file opens, before the join is recorded or a loop runs.
func joinIsOver(s *stateLog) bool {
	s.rejoinMu.Lock()
	defer s.rejoinMu.Unlock()
	return !s.rejoining
}

// A NODE THAT FALLS BELOW THE FLOOR WHILE RUNNING ADOPTS WITHOUT A RESTART.
//
// A node paused, partitioned or slow past the log's replay window is RUNNING
// when it finds out, so the join cannot run at boot alone. Staging: appliers
// halted, two barriers land unapplied, the log is purged past them (what the
// fleet's trim does), and a donor on the same broker holds this node's rows at
// the purged position, as a peer would (a barrier writes no rows). One
// heartbeat publish is run rather than waited for: the per-tick publish is
// [TestTheHeartbeatPublishesOnEveryTickAndNudge]'s.
func TestANodeBelowTheFloorAdoptsWhileRunning(t *testing.T) {
	t.Parallel()
	e, back, q := bootRejoinNode(t)
	running, at, last := pushBelowTheFloor(t, e, q)

	// THE DONOR: this node's own rows at the purged position.
	manifest := serveAdvancedDonor(t, e, back, q, running, at, last, nil)

	// THE HEARTBEAT NOTICES, the node adopts, and its appliers come back
	// over the artefact — with no restart and no operator.
	e.core.Load().log.publishPositions(t.Context())
	waitUntil(t, 90*time.Second, "the node to adopt the donor's snapshot", func() bool {
		return running.runner.Committed().Seq == last && joinIsOver(e.core.Load().log)
	})
	// THE ADOPTION IS RECORDED AS COMPLETE, in this node's own estate and
	// naming this donor's artefact.
	var recorded string
	var completedAt sql.NullInt64
	if err := back.Store.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `
			SELECT manifest, completed_at FROM statelog_adoption
			ORDER BY started_at DESC LIMIT 1`).Scan(&recorded, &completedAt)
	}); err != nil {
		t.Fatalf("read the newest adoption row: %v", err)
	}
	if !completedAt.Valid {
		t.Fatal("the newest adoption row has no completed_at — the adoption " +
			"happened and the node serves on it, and its own record says it " +
			"stopped partway")
	}
	if recorded != manifest.SHA256 {
		t.Fatalf("the newest adoption row names artefact %s, want the donor's %s",
			recorded, manifest.SHA256)
	}
	// AND THE LEDGER LOST NOTHING: it travels with the snapshot, so the
	// adopter inherits its donor's watermark (no loss, on a donor that never
	// swept). One recording a loss would answer its own backlog `unknown`.
	rows, err := worklet.NewRows(back.Store.Replicated().Reader(), worklet.Domain{}.Stream())
	if err != nil {
		t.Fatalf("build the tracker's read seam: %v", err)
	}
	if before, lost, err := rows.LostBefore(t.Context(), ""); err != nil || lost {
		t.Fatalf("the adopted ledger may have lost rows before %s (%v, %v) — a "+
			"ledger that travelled lost nothing, and every first attempt minted "+
			"before the join would be refused", before, lost, err)
	}
	// AND ITS APPLIERS CAME BACK OVER THE ARTEFACT: only a relaunched loop
	// past its start check, which a wrong artefact fails, applies this write.
	// The committed position proves nothing: Rejoined moves it before any
	// relaunch.
	if res := mustEvict(t, e, "a write after the adoption", "op-after", "node-y"); res.Position.Generation != at.Generation {
		t.Fatalf("the write after the adoption landed at %s, want generation %d", res.Position, at.Generation)
	}
	waitUntil(t, 30*time.Second, "the node to admit seats again", hydrated(t, e))
	if ok, domain := e.SeatsServiceable(t.Context()); !ok {
		t.Fatalf("the node cannot keep its seats after adopting: %s", domain)
	}
	// AND THE NEXT BEAT FINDS THE SAME HISTORY: every beat compares the
	// checkpoint's record with the log's at that sequence, so an adoption
	// kept only until then is none.
	e.core.Load().log.publishPositions(t.Context())
	if !e.StateLogHydrated(t.Context()) {
		t.Fatal("the node withdrew its seats at the first heartbeat after " +
			"adopting — the adopted checkpoint names another record than the " +
			"log holds at its sequence")
	}
	// AND THE CONSUMER WAS MOVED: nothing below the artefact's position is
	// pending for the applier to drop.
	pending, err := running.consumer.Pending(t.Context())
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if pending != 0 {
		t.Fatalf("%d record(s) pending after the adoption, want 0", pending)
	}
}

// AN EVICTED NODE'S SNAPSHOT IS TAKEN AS ANY OTHER'S, where its rows follow the log: it may be the only one there. So nobody has to
// readmit that node first for it.
//
// Mutation: leave out the offer of a node that these rows hold evicted.
func TestTheSnapshotOfAnEvictedNodeIsTaken(t *testing.T) {
	t.Parallel()
	e, back, q := bootRejoinNode(t)
	evictedAt(t, e, "donor", "out", worklet.Domain{})
	waitUntil(t, 20*time.Second, "its rows to hold the eviction", func() bool { return len(unevictedOn(t, e, "donor")) == 0 })
	running, at, last := pushBelowTheFloor(t, e, q)
	serveAdvancedDonor(t, e, back, q, running, at, last, nil)
	e.core.Load().log.publishPositions(t.Context())
	waitUntil(t, 90*time.Second, "the node to adopt the evicted donor's snapshot", func() bool {
		return running.runner.Committed().Seq == last
	})
	if left := unevictedOn(t, e, "donor"); len(left) != 0 {
		t.Errorf("after the adoption the donor isn't evicted on %v, so this shows nothing of an evicted one", left)
	}
}

// A STOP THAT LANDS MID-REJOIN ENDS THE JOIN, AND WAITS FOR WHAT IT RELAUNCHED.
//
// A running rejoin is a goroutine Stop waits for, and it relaunches the
// appliers on its way out whatever the join concluded. So the ask must read
// its context, or Stop sits out the offer window; and Stop must wait for the
// rejoin before halting the appliers, or the set it relaunched runs on against
// a store the caller closes next.
//
// A silent listener on the offer subject marks the ask, so the Stop lands
// inside the window; a live data node whose donor never answers (not up yet,
// or gone) holds the window open, as in production.
func TestAStopMidRejoinEndsTheJoinAndWaitsForItsAppliers(t *testing.T) {
	t.Parallel()
	e, _, q := bootRejoinNode(t)
	presentAsDataNode(t, e, "a-silent-peer")
	listener, err := q.DialOwned()
	if err != nil {
		t.Fatalf("dial the listener: %v", err)
	}
	t.Cleanup(listener.Close)
	asked := make(chan struct{}, 1)
	if _, err := listener.Subscribe(statelog.SubjectOffer, func(*nats.Msg) {
		select {
		case asked <- struct{}{}:
		default:
		}
	}); err != nil {
		t.Fatalf("listen for asks: %v", err)
	}
	// BEFORE the node falls below the floor, so the first ask the
	// heartbeat makes is one this case hears.
	if err := listener.Flush(); err != nil {
		t.Fatalf("flush the listener: %v", err)
	}
	pushBelowTheFloor(t, e, q)
	e.core.Load().log.publishPositions(t.Context())

	select {
	case <-asked:
	case <-time.After(90 * time.Second):
		t.Fatal("the heartbeat never asked the fleet for a snapshot, so this " +
			"case has no rejoin to stop")
	}
	// PAST THE ASK'S FLUSH: the listener hears the ask before the broker
	// answers the joiner's flush, and a Stop inside it says nothing about the
	// window. An in-process broker answers a flush in microseconds.
	time.Sleep(200 * time.Millisecond)
	s := e.core.Load().log
	started := time.Now()
	s.Stop()
	took := time.Since(started)

	s.applyMu.Lock()
	relaunched := s.applyStop != nil
	s.applyMu.Unlock()
	if relaunched {
		t.Fatal("Stop returned with appliers the rejoin relaunched still " +
			"registered — nothing will ever join them, and they run against a " +
			"store the engine closes next")
	}
	// HALF THE WINDOW separates the outcomes with room on both sides: sitting
	// it out takes all of it less the settle, cancelling a context switch.
	if limit := statelog.OfferWindow / 2; took >= limit {
		t.Fatalf("Stop took %s mid-rejoin — the join sat out the offer window "+
			"(%s) rather than reading the context it was stopped through",
			took, statelog.OfferWindow)
	}
}

// bootRejoinNode starts one node over its own embedded broker and returns it
// with its backends and that broker.
func bootRejoinNode(t testing.TB) (*Engine, *Backends, *jetstream.Queue) {
	t.Helper()
	n := openRejoinNode(t)
	e := n.start(t)
	// PRESENT, as a running data node is: a join waits for the live data
	// nodes' donors only, this node's own among them.
	presentAsDataNode(t, e, e.id)
	return e, n.back, n.q
}

// rejoinNode is the node [bootRejoinNode] stands up, unstarted, for a case
// that reaches its backends first (to front the fleet's register) or boots the
// same node twice.
type rejoinNode struct {
	boot    config.Bootstrap
	company *config.Company
	back    *Backends
	q       *jetstream.Queue
}

// openRejoinNode opens a [rejoinNode]'s backends, which the test closes.
func openRejoinNode(t testing.TB) *rejoinNode {
	t.Helper()
	return openRejoinNodeOver(t, nil)
}

// openRejoinNodeOver is [openRejoinNode] with wrap, when not nil, round the
// engine's store driver ([store.Options.WrapDriver]), which the replicated
// estate opens through too, so a case can fail one step of an install.
//
// The wrapped store is a SECOND HANDLE on the node's file (a path's claim is
// shared within a process): [OpenBackends]' handle is what the queue's
// publish listener writes through, and nothing detaches the listener, so that
// handle closes only after the queue.
func openRejoinNodeOver(t testing.TB, wrap func(driver.Driver) driver.Driver) *rejoinNode {
	t.Helper()
	b := testBootstrap(t)
	keepsStandIns(&b)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	listened := back.Store
	if wrap != nil {
		opts := storeOptions(&b, 0)
		opts.WrapDriver = wrap
		wrapped, openErr := store.OpenNode(t.Context(), b.Store.Path, opts)
		if openErr != nil {
			back.Close(context.Background())
			t.Fatalf("open the node's store through the wrapped driver: %v", openErr)
		}
		back.Store = wrapped
	}
	t.Cleanup(func() {
		back.Close(context.Background())
		if wrap != nil {
			_ = listened.Close()
		}
	})
	q, ok := back.Queue.(*jetstream.Queue)
	if !ok {
		t.Fatalf("the stream is %T, not the JetStream backend", back.Queue)
	}
	return &rejoinNode{boot: b, company: cfg, back: back, q: q}
}

// start boots the node over its backends — again, for a case that stopped it —
// and stops it when the test ends.
func (n *rejoinNode) start(t testing.TB) *Engine {
	t.Helper()
	e, err := New(t.Context(), Options{Bootstrap: &n.boot, Company: n.company, Backends: n.back})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	return e
}

// refusingHolds is a register refusing every trim hold, as a coordination
// store refusing this node's write does: a fault of the joiner's own, which
// every offer would meet. asked counts the refusals, telling a join that met
// the fault from one that never asked. Once lifted, each hold is put.
type refusingHolds struct {
	fleetRegister
	asked  atomic.Int64
	lifted atomic.Bool
}

func (r *refusingHolds) PutHold(ctx context.Context, h coord.TrimHold) error {
	if r.lifted.Load() {
		return r.fleetRegister.PutHold(ctx, h)
	}
	r.asked.Add(1)
	return errHoldRefused
}

// errHoldRefused is what a [refusingHolds] answers.
var errHoldRefused = errors.New("the coordination store refused this node's write")

// refusingPositions is a register whose positions read is refused once armed,
// as a coordination store that cannot be reached refuses it — the first fleet
// read a join makes, before it asks anybody for anything.
type refusingPositions struct {
	fleetRegister
	armed atomic.Bool
	own   atomic.Bool // refuses one node's row
}

// errPositionsRefused is what an armed [refusingPositions] answers, so a case
// can tell the refusal it staged from a failure the fixture made by accident.
var errPositionsRefused = errors.New("the coordination store refused the positions read")

func (r *refusingPositions) ReadablePositions(ctx context.Context) ([]coord.NodePositions, []string, error) {
	if r.armed.Load() {
		return nil, nil, errPositionsRefused
	}
	return r.fleetRegister.ReadablePositions(ctx)
}

func (r *refusingPositions) PositionsOf(ctx context.Context, nodeID string) (coord.NodePositions, bool, error) {
	if r.own.Load() {
		return coord.NodePositions{}, false, errPositionsRefused
	}
	return r.fleetRegister.PositionsOf(ctx, nodeID)
}

// refuseInstalled is a driver wrapper ([store.Options.WrapDriver]) that, once
// armed on the node's replicated file, refuses connections to any file put at
// that path in its place and lets the armed file through. So a join reads,
// closes and replaces its estate as always, and fails at exactly one step:
// opening the artefact its install renamed into place.
type refuseInstalled struct {
	mu      sync.Mutex
	path    string
	armedOn os.FileInfo

	// refused counts the connections turned away, telling a join that met
	// the failure from one that never reached the install.
	refused atomic.Int64
}

// errInstalledRefused is what [refuseInstalled] refuses a connection with.
var errInstalledRefused = errors.New("the store refused the file installed at this path")

// arm starts refusing any file put at path in place of the one there now.
func (r *refuseInstalled) arm(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("read the file to arm on: %v", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.path, r.armedOn = path, info
}

// replaced reports whether a connection to name would reach a file put in
// place of the one r was armed on.
func (r *refuseInstalled) replaced(name string) bool {
	r.mu.Lock()
	path, armedOn := r.path, r.armedOn
	r.mu.Unlock()
	if armedOn == nil || name != path {
		return false
	}
	now, err := os.Stat(name)
	return err == nil && !os.SameFile(now, armedOn)
}

// wrap is the [store.Options.WrapDriver] function: a method, so the value a
// case arms is the one the store connects through.
func (r *refuseInstalled) wrap(d driver.Driver) driver.Driver {
	return refuseInstalledDriver{inner: d, r: r}
}

type refuseInstalledDriver struct {
	inner driver.Driver
	r     *refuseInstalled
}

// Open hands back the inner driver's own connection, unwrapped, so every
// connection it lets through is exactly the one the store would have made.
func (d refuseInstalledDriver) Open(name string) (driver.Conn, error) {
	if d.r.replaced(name) {
		d.r.refused.Add(1)
		return nil, errInstalledRefused
	}
	return d.inner.Open(name)
}

// serveAdvancedDonor puts a live data node named donor beside e, answering offers with a snapshot
// of this node's own rows at last on the tracker's log, as a peer that applied that far
// holds them. offered, where given, has it offer an older one until it is asked for more.
func serveAdvancedDonor(t *testing.T, e *Engine, back *Backends, q *jetstream.Queue, running *runningLog,
	at statelog.Position, last uint64, offered *staleOffer) statelog.Manifest {

	t.Helper()
	return serveDonorNamed(t, "donor", e, back, q, running, at, last, offered)
}

// serveDonorNamed is [serveAdvancedDonor] for a peer named name, for a case with two.
func serveDonorNamed(t *testing.T, name string, e *Engine, back *Backends, q *jetstream.Queue, running *runningLog,
	at statelog.Position, last uint64, offered *staleOffer) statelog.Manifest {

	t.Helper()
	donorDir := t.TempDir()
	replicated := filepath.Join(donorDir, "crewlet-replicated.db")
	copyAdvancedTo(t, back, running, at, last, replicated)
	donorNode, _ := storetest.OpenEstate(t, filepath.Join(donorDir, "node.db"), store.Options{ReplicatedPath: replicated}, 1)
	t.Cleanup(func() { _ = donorNode.Close() })
	lag := uint64(0)
	var registered []statelog.Registered
	for _, domain := range registeredDomains() {
		registered = append(registered, statelog.Registered{
			Domain: domain, Spec: domain.Stream(),
			Health: func() statelog.Health { return statelog.Health{Drained: true, Lag: &lag} },
		})
	}
	snapDir := filepath.Join(donorDir, "snapshots")
	snapper, err := statelog.NewSnapshotter(statelog.SnapshotDeps{
		Domains: registered, File: donorNode.Replicated(), Dir: snapDir, NodeID: name,
		EngineVersion: "v0.0.0-test",
		Recipients:    func(context.Context) (int, error) { return 1, nil },
		Interval:      24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("NewSnapshotter: %v", err)
	}
	manifest, err := snapper.Take(t.Context())
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	serveDonor(t, e, q.Conn(), statelog.DonorDeps{
		NodeID: name,
		Dial:   func(context.Context) (*nats.Conn, error) { return q.DialOwned() },
		Newest: func() (statelog.Manifest, bool) {
			if offered == nil {
				return manifest, true
			}
			return offered.newest(manifest), true
		},
		Path: func(m statelog.Manifest) string {
			// THE NAME THE MANIFEST CARRIES, as the engine's own donor
			// uses: never another derivation of the file's name.
			return filepath.Join(snapDir, m.Artifact)
		},
		Holds: holdsNothing,
		Short: offered.asked,
	})
	return manifest
}

// staleOffer is a donor whose newest snapshot is older than its rows, until an ask it is
// too old for has it take another. The snapshot stops at seq on the log on, the tracker's
// where empty; stuck, where set, is a donor whose rows stop there too.
type staleOffer struct {
	on      string
	seq     uint64
	stuck   atomic.Bool
	retaken atomic.Bool
}

func (o *staleOffer) asked(statelog.OfferRequest) {
	if o != nil && !o.stuck.Load() {
		o.retaken.Store(true)
	}
}

func (o *staleOffer) newest(m statelog.Manifest) statelog.Manifest {
	if o.retaken.Load() {
		return m
	}
	m.Domains = maps.Clone(m.Domains)
	on := cmp.Or(o.on, worklet.Domain{}.Name())
	pos := m.Domains[on]
	pos.Seq = o.seq
	m.Domains[on] = pos
	return m
}

// trackerCheckpoint is the tracker's checkpoint in the node's replicated file.
func trackerCheckpoint(t *testing.T, e *Engine) statelog.Position {
	t.Helper()
	at, _, found, err := statelog.CursorFor(t.Context(),
		e.backends.Store.Replicated().Reader(), worklet.Domain{}.Stream().Name)
	if err != nil || !found {
		t.Fatalf("read the tracker's checkpoint: found %v, %v", found, err)
	}
	return at
}

// pushBelowTheFloor leaves a running node below its tracker log's floor, as
// the fleet's trim does to a node that has been away: [appendPastTheNode],
// then a purge up to the second barrier. It returns the tracker's running
// domain, the position the node had applied, and the last sequence appended:
// a peer's position and, since a purge at N keeps N, the log's first record.
func pushBelowTheFloor(t *testing.T, e *Engine, q *jetstream.Queue) (
	running *runningLog, at statelog.Position, last uint64) {

	t.Helper()
	running, at, log, last := appendPastTheNode(t, e, q)
	if err := log.Purge(t.Context(), last); err != nil {
		t.Fatalf("purge: %v", err)
	}
	return running, at, last
}

// appendPastTheNode stops a running node's appliers and lands two barriers on
// its tracker log that it never applies — with nothing purged, so the log
// still holds what the node lacks. It returns the tracker's running domain,
// the position the node had applied, the log, and the last sequence appended:
// the position a peer that applied those barriers would hold.
func appendPastTheNode(t *testing.T, e *Engine, q *jetstream.Queue) (
	running *runningLog, at statelog.Position, log *jetstream.DomainLog, last uint64) {

	t.Helper()
	return appendSubjectsPastTheNode(t, e, q, statelog.BarrierKind, statelog.BarrierKind)
}

// appendSubjectsPastTheNode is [appendPastTheNode] with one barrier on each of subjects,
// under the log's prefix.
func appendSubjectsPastTheNode(t *testing.T, e *Engine, q *jetstream.Queue, subjects ...string) (
	running *runningLog, at statelog.Position, log *jetstream.DomainLog, last uint64) {

	t.Helper()
	spec := worklet.Domain{}.Stream()
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	s := e.core.Load().log
	running = s.Domain(worklet.Domain{}.Name())
	if running == nil {
		t.Fatal("the tracker domain is not running")
	}

	// Left running, the collector's audit pins between the two staged below
	// and moves where they land.
	quietTheCollector(e)

	body, err := worklet.EncodeBarrier(statelog.Envelope{
		Kind:    statelog.BarrierKind,
		Subject: statelog.Subject{Kind: statelog.BarrierKind}, Gen: running.runner.Committed().Generation,
		Scope: statelog.ScopeSet{Paths: []string{statelog.FrameworkScope}},
	})
	if err != nil {
		t.Fatalf("encode a barrier: %v", err)
	}
	// THE NODE HAS APPLIED HISTORY of its own before it falls behind, so its
	// tracker rows hold a checkpoint. Not left to the collector's first
	// pass, which writes no barrier when it has nothing to judge.
	if _, _, err := log.Append(t.Context(), spec.SubjectPrefix+"."+statelog.BarrierKind,
		"", nil, running.signer.Seal(body)); err != nil {
		t.Fatalf("append the node's own barrier: %v", err)
	}

	// Settle: whatever was written to the tracker's log is applied.
	waitUntil(t, 20*time.Second, "the node to catch up on its own log", func() bool {
		_, end, err := log.Bounds(t.Context())
		return err == nil && running.runner.Committed().Seq == end
	})
	at = running.runner.Committed()

	s.haltAppliers()
	// AND NOTHING OF IT IS STILL WAITING ON THE LOG: the halted loop's last
	// fetch stays standing on the broker, and a record appended into it is
	// DELIVERED to the consumer's buffer for the next loop. A node long away
	// has nothing standing, so the barriers wait until nothing is.
	waitUntil(t, 20*time.Second, "the halted loop's last request to end", func() bool {
		cons, err := q.JetStream().Consumer(t.Context(), spec.Name, running.consumer.Name())
		if err != nil {
			return false
		}
		info, err := cons.Info(t.Context())
		return err == nil && info.NumWaiting == 0
	})
	for _, subject := range subjects {
		if last, _, err = log.Append(t.Context(), spec.SubjectPrefix+"."+subject,
			"", nil, running.signer.Seal(body)); err != nil {
			t.Fatalf("append a barrier: %v", err)
		}
	}
	if want := at.Seq + uint64(len(subjects)); last != want {
		t.Fatalf("the barriers landed at %d, want %d", last, want)
	}
	return running, at, log, last
}

// copyAdvancedTo writes a quiesced, self-contained copy of the node's
// replicated estate to path with its tracker checkpoint advanced to last: what
// a peer holds that applied the barriers past at (a barrier writes no rows).
// The checkpoint NAMES THE RECORD AT last by its broker instant, as a peer's
// commit wrote it ([moveCheckpoint]); one naming the node's record at at reads
// as diverged at the adopter's first heartbeat.
func copyAdvancedTo(t *testing.T, back *Backends, running *runningLog,
	at statelog.Position, last uint64, path string) {

	t.Helper()
	if _, err := storetest.ReplicatedDB(t, back.Store.Replicated()).Backup(t.Context(), path); err != nil {
		t.Fatalf("copy the replicated estate: %v", err)
	}
	copyDB, err := store.OpenEstate(t.Context(), store.EstateReplicated, path, store.Options{})
	if err != nil {
		t.Fatalf("open the copy: %v", err)
	}
	moveCheckpoint(t, running.log, copyDB, statelog.Position{
		Stream: worklet.Domain{}.Stream().Name, Generation: at.Generation, Seq: last,
	}, running.runner.StreamCreatedAt())
	if err := copyDB.Close(); err != nil {
		t.Fatalf("close the copy: %v", err)
	}
	if err := store.QuiesceCopy(t.Context(), path); err != nil {
		t.Fatalf("quiesce the copy: %v", err)
	}
}

// quietTheCollector stops the object collector, so nothing but the case itself
// appends to the tracker's log from here: a case reading the log's end or
// staging records at chosen sequences must not race the audit, which pins the
// tracker's estate with a barrier of its own a [collectorPoll] after boot.
//
// THE PASS AT BOOT IS NOT WAITED FOR: a collection pins only once it has an
// object past its grace to judge, and a node just booted holds none.
func quietTheCollector(e *Engine) { e.stopObjectCollector() }

// moveCheckpoint moves db's checkpoint on at's stream to at, keyed to created,
// NAMING THE RECORD log holds at that sequence by its broker instant, as every
// checkpoint an applier commits does (statelog's setCursor). Moved by sequence
// alone it would name the record it stood on before, and the applier loading
// it stops as diverged. A checkpoint at sequence zero, or at one the log does
// not hold (below a rebuilt log's first record, as a reanchor puts it), names
// no record.
func moveCheckpoint(t *testing.T, log *jetstream.DomainLog, db *store.DB,
	at statelog.Position, created time.Time) {

	t.Helper()
	var stored int64
	if at.Seq > 0 {
		_, _, storedAt, held, err := log.At(t.Context(), at.Seq)
		if err != nil {
			t.Fatalf("read the log's record at the checkpoint %s: %v", at, err)
		}
		if held {
			stored = store.EncodeTime(storedAt)
		}
	}
	if err := db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO statelog_cursor
				(stream, generation, seq, stream_created_at, stored_at, updated_at, applied_fields)
			VALUES (?, ?, ?, ?, ?, ?, '[]')
			ON CONFLICT (stream) DO UPDATE SET
				generation = excluded.generation, seq = excluded.seq,
				stream_created_at = excluded.stream_created_at, stored_at = excluded.stored_at`,
			at.Stream, int64(at.Generation), int64(at.Seq), store.EncodeTime(created), stored,
			store.EncodeTime(time.Now().UTC()))
		return err
	}); err != nil {
		t.Fatalf("move the copy's checkpoint to %s: %v", at, err)
	}
}

func waitUntil(t testing.TB, within time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("waited %s for %s", within, what)
}

// A LOST ESTATE IS REOPENED, AND ONLY THEN IS ANYTHING ASKED OF IT.
//
// A join whose rollback could not reopen the database, or that could not open
// the artefact it installed, leaves no replicated estate, which nothing else in
// a running node reopens and every step of a join reads. So the heartbeat's restore opens it, then the rejoin
// asks of what it opened. Staged as a failed join leaves a node (appliers
// halted, estate closed, heartbeat quiet): below the floor a lone node then
// finds no donor, reachable only over an open estate; with nothing missing
// the restore alone recovers. A reopened estate names everyone to the
// listener, its file maybe a donor's whose revocations no batch here named;
// a rejoin that found nobody changed no row and says nothing.
func TestALostEstateIsReopenedBeforeAnythingIsAskedOfIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		below bool
	}{
		{"below the floor", true},
		{"with nothing missing", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e, back, q := bootRejoinNode(t)
			s := e.core.Load().log
			quietHeartbeat(s)
			if c.below {
				pushBelowTheFloor(t, e, q)
			} else {
				s.haltAppliers()
			}
			if err := back.Store.CloseReplicated(); err != nil {
				t.Fatalf("close the replicated estate: %v", err)
			}
			heard := &heardMoves{}
			e.SetOnIdentityMoved(heard.hear)
			// WHILE IT IS SHUT THE COPY IS NOT SERVED: with the appliers
			// halted nothing else calls it wrong, and this node's seats
			// would be answered the failure rather than asked of a peer.
			if v := s.judgeCopy(t.Context()); !v.shut || v.answers(worklet.Domain{}.Name()) {
				t.Fatalf("a copy whose file is shut is judged %+v, want it shut — "+
					"every domain's copy out of service at once", v)
			}

			if err := s.restoreEstate(s.run); err != nil {
				t.Fatalf("restore: %v", err)
			}
			if !replicatedOpen(back.Store) {
				t.Fatal("the restore left the replicated estate closed — nothing " +
					"else in a running node reopens it")
			}
			if got := heard.take(); !slices.ContainsFunc(got,
				func(m iamdomain.Moved) bool { return m.Everyone }) {
				t.Errorf("a reopened estate told the credential listener %+v, "+
					"want everyone: its rows may be a donor's", got)
			}
			if v := s.judgeCopy(t.Context()); v.shut {
				t.Fatalf("a copy whose file the restore reopened is still judged shut: %+v", v)
			}
			if !c.below {
				return
			}
			if err := e.rejoin(s.run, s); !errors.Is(err, errNoDonor) {
				t.Fatalf("rejoin over the restored estate = %v, want %v — a lone "+
					"node below the floor has nobody to ask, which only a join "+
					"that could read its own checkpoints gets as far as learning",
					err, errNoDonor)
			}
			if got := heard.take(); slices.ContainsFunc(got,
				func(m iamdomain.Moved) bool { return m.Everyone }) {
				t.Errorf("a rejoin that found no donor told the credential "+
					"listener %+v: it changed no row", got)
			}
		})
	}
}

// A JOIN NOBODY CAN DONATE TO ENDS ON THE FLEET'S ANSWERS, NOT ON THE WINDOW.
//
// A node below the floor refuses every read and write while it asks. Every
// data node runs a donor, the asker's own included, and one holding nothing
// declines rather than staying silent, so the join waits for the live data
// nodes it lists and no longer: read off the listing's window, which ends
// DeadlineExceeded only if it closed first ([statelog.CollectOffers]).
//
// Mutation: a collection deaf to the donors listed sits the window out.
func TestALoneNodesJoinEndsOnItsOwnDonorsAnswer(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	listing := &listingWindow{fleetRegister: n.back.Fleet}
	n.back.Fleet = listing
	e := n.start(t)
	presentAsDataNode(t, e, e.id)
	s := e.core.Load().log
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	quietHeartbeat(s)
	pushBelowTheFloor(t, e, n.q)
	if err := e.rejoin(context.WithValue(s.run, joinUnderCase{}, true), s); !errors.Is(err, errNoDonor) {
		t.Fatalf("a lone node's rejoin = %v, want %v", err, errNoDonor)
	}
	switch ended := listing.ended(); {
	case ended == nil:
		t.Fatal("the join never listed its donors, so only the offer window could end it")
	case errors.Is(ended(), context.DeadlineExceeded):
		t.Fatalf("a lone node's join sat out the %v offer window rather than stopping "+
			"on its own donor's answer", statelog.OfferWindow)
	}
}

// joinUnderCase marks the context a case hands its join, so a fronted register
// tells the join's reads from the node's other callers.
type joinUnderCase struct{}

// listingWindow is a register keeping how the first bounded positions read
// under a case's join ended: the donor listing's, which runs on the offer
// collection's window ([Engine.joinExpectation]).
type listingWindow struct {
	fleetRegister
	mu     sync.Mutex
	listed func() error
}

func (l *listingWindow) NodeRecords(ctx context.Context, read coord.NodeRecordsRead) (coord.NodeRecords, error) {
	if _, bounded := ctx.Deadline(); bounded && ctx.Value(joinUnderCase{}) != nil {
		l.mu.Lock()
		if l.listed == nil {
			l.listed = ctx.Err
		}
		l.mu.Unlock()
	}
	return l.fleetRegister.NodeRecords(ctx, read)
}

// ended is the listing's window's Err, nil where the join listed nobody.
func (l *listingWindow) ended() func() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.listed
}

// quietHeartbeat stops the heartbeat requesting anything more of s, so a case that
// drives the restore or the rejoin itself is the only caller. A request already under
// way runs on.
func quietHeartbeat(s *stateLog) {
	s.rejoinMu.Lock()
	defer s.rejoinMu.Unlock()
	s.rejoin = nil
}

// holdHeartbeat has s's heartbeat find nothing more, from the end of a beat under way
// to the test's own, so a finding the case writes by hand is not taken back by a beat
// that does not bear it out, and a peer's row it makes up is judged by none. Such a
// case publishes no positions itself. One that goes on with a beating node lets go
// of it before.
func holdHeartbeat(t *testing.T, s *stateLog) (letGo func()) {
	t.Helper()
	s.publishing.Lock()
	letGo = sync.OnceFunc(s.publishing.Unlock)
	t.Cleanup(letGo)
	return letGo
}

// AN INSTALLED ARTEFACT MOVES THE CONSUMERS, WHICHEVER STEP OPENS IT.
//
// A join that installed an artefact and could not open it leaves the DONOR'S
// file at a checkpoint no consumer was moved to. Both steps that open it later
// (the heartbeat's restore, and a rejoin finding every domain current) must
// move every consumer there, or the broker delivers everything between for the
// applier to drop. The artefact is two records ahead, still on the log, so it
// reads current. The broker's consumer config is read because only a reset
// writes it: the applier drops stale records either way, and the runner's
// position comes from the checkpoint.
func TestAnInstalledArtefactMovesTheConsumersWhicheverStepOpensIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		current bool
		open    func(t *testing.T, e *Engine, back *Backends, s *stateLog) error
	}{
		{"the restore", false, func(_ *testing.T, _ *Engine, _ *Backends, s *stateLog) error {
			return s.restoreEstate(s.run)
		}},
		{"a rejoin that finds it current", true, func(t *testing.T, e *Engine, back *Backends, s *stateLog) error {
			if _, err := back.Store.OpenReplicated(t.Context(), estateLogs()); err != nil {
				t.Fatalf("open the installed artefact: %v", err)
			}
			if err := e.rejoin(s.run, s); !errors.Is(err, errNothingTaken) {
				return fmt.Errorf("it ends with %w, want nothing taken", err)
			}
			return nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e, back, q := bootRejoinNode(t)
			s := e.core.Load().log
			quietHeartbeat(s)
			running, at, _, last := appendPastTheNode(t, e, q)
			artefact := filepath.Join(t.TempDir(), "artefact.db")
			copyAdvancedTo(t, back, running, at, last, artefact)
			// WHAT A JOIN LEAVES when it installed an artefact and could
			// not open it: the file renamed into place, the estate closed.
			if err := back.Store.CloseReplicated(); err != nil {
				t.Fatalf("close the replicated estate: %v", err)
			}
			if err := store.AdoptFile(t.Context(), back.Store.ReplicatedFile(), artefact); err != nil {
				t.Fatalf("install the artefact: %v", err)
			}

			// AND NO JOIN HELD THEM to what this node had read, so a beat does once they are open.
			had := coord.StoodIn{StreamCreatedAt: running.runner.KeyedTo(), Generation: at.Generation, Seq: last + 1000,
				StoredAt: running.runner.KeyedTo().Add(time.Millisecond)}
			s.publishing.Lock()
			running.unjudged.Store(true)
			s.stood[running.domain.Name()] = had
			s.setOwnRead(running.spec.Name, statelog.KnownRead{By: statelog.WitnessNode, Stood: had})
			s.publishing.Unlock()
			if err := c.open(t, e, back, s); err != nil {
				t.Fatalf("%s over the installed artefact: %v", c.name, err)
			}
			waitUntil(t, 20*time.Second, "a beat to ask about what this node had read past the artefact", func() bool {
				s.publishPositions(t.Context())
				return !running.unjudged.Load()
			})
			if running.runner.LostRead() == nil {
				t.Errorf("%s: nobody is asked about what this node had read past the artefact", c.name)
			}
			js, err := natsjs.New(q.Conn())
			if err != nil {
				t.Fatalf("open a JetStream handle: %v", err)
			}
			cons, err := js.Consumer(t.Context(), worklet.Domain{}.Stream().Name,
				running.consumer.Name())
			if err != nil {
				t.Fatalf("look up the tracker's consumer: %v", err)
			}
			info, err := cons.Info(t.Context())
			if err != nil {
				t.Fatalf("read the tracker's consumer: %v", err)
			}
			if got := info.Config; got.DeliverPolicy != natsjs.DeliverByStartSequencePolicy ||
				got.OptStartSeq != last+1 {
				t.Fatalf("the consumer starts %s at %d, want at %d — the file's "+
					"checkpoint is %d, and a consumer left where the replaced file "+
					"had it delivers every record in between to be dropped",
					got.DeliverPolicy, got.OptStartSeq, last+1, last)
			}
		})
	}
}

// A REJOIN WHOSE OWN RECORD FAILS AFTER THE INSTALL IS STILL AN ADOPTION.
//
// The rename is the join's point of no return: from it the donor's file is the
// live database. A later failure of this node's HISTORY row (in the node
// estate, another file) must not read as "no donor", which skips moving the
// consumers and telling listeners the rows were replaced: a socket the donor's
// rows revoked streams on, and the now-current node never asks again. A
// trigger refuses the row's advance: the store failing that write, nothing
// else.
func TestARejoinWhoseRecordFailsAfterTheInstallIsAnAdoption(t *testing.T) {
	t.Parallel()
	e, back, q := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats",
		func() bool { return e.StateLogHydrated(t.Context()) })
	s := e.core.Load().log
	quietHeartbeat(s)
	running, at, last := pushBelowTheFloor(t, e, q)
	rows := filepath.Join(t.TempDir(), "crewlet-replicated.db")
	copyAdvancedTo(t, back, running, at, last, rows)
	standUpDonor(t, e, q, rows, statelog.Position{
		Stream: at.Stream, Generation: at.Generation, Seq: last,
	}, running.runner.KeyedTo())

	// THE INSTALLED PHASE IS THE FIRST UPDATE OF THE ROW the verified
	// phase inserted, so refusing every update refuses both phases after
	// the rename and nothing before it.
	if err := back.Store.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `CREATE TRIGGER refuse_the_adoption_row
			BEFORE UPDATE ON statelog_adoption
			BEGIN SELECT RAISE(ABORT, 'the node estate refused the write'); END`)
		return err
	}); err != nil {
		t.Fatalf("install the trigger: %v", err)
	}

	heard := &heardMoves{}
	e.SetOnIdentityMoved(heard.hear)
	if err := e.rejoin(s.run, s); err != nil {
		t.Fatalf("rejoin = %v, want an adoption — the donor's file is the live "+
			"database and only this node's history row of it is short", err)
	}
	if got := heard.take(); !slices.ContainsFunc(got,
		func(m iamdomain.Moved) bool { return m.Everyone }) {
		t.Fatalf("the credential listener heard %+v, want everyone: the rows are "+
			"a donor's, and a socket they revoked would go on streaming", got)
	}
	js, err := natsjs.New(q.Conn())
	if err != nil {
		t.Fatalf("open a JetStream handle: %v", err)
	}
	cons, err := js.Consumer(t.Context(), worklet.Domain{}.Stream().Name, running.consumer.Name())
	if err != nil {
		t.Fatalf("look up the tracker's consumer: %v", err)
	}
	info, err := cons.Info(t.Context())
	if err != nil {
		t.Fatalf("read the tracker's consumer: %v", err)
	}
	if got := info.Config; got.DeliverPolicy != natsjs.DeliverByStartSequencePolicy ||
		got.OptStartSeq != last+1 {
		t.Fatalf("the consumer starts %s at %d, want at %d — an adoption moves "+
			"every consumer to the file's checkpoint", got.DeliverPolicy, got.OptStartSeq, last+1)
	}
	// AND THE ROW SAYS WHAT HAPPENED TO IT: begun, never advanced.
	var completed sql.NullInt64
	if err := back.Store.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT completed_at FROM statelog_adoption
			ORDER BY started_at DESC LIMIT 1`).Scan(&completed)
	}); err != nil {
		t.Fatalf("read the adoption row: %v", err)
	}
	if completed.Valid {
		t.Fatal("the adoption row is complete although every write advancing it " +
			"was refused")
	}
}

// A REJOIN THAT MET A FAULT OF THIS NODE'S OWN REPLACED NOTHING, AND SAYS SO.
//
// The coordination store refuses the pin on the log's tail, which every offer
// would meet: nothing was installed or closed. So the rejoin must not announce
// the estate replaced (closing every dashboard socket and resetting every
// artifact room, on every retry), and answers as a node still behind, so its
// retry widens, naming the fault it met.
func TestARejoinThatMetAFaultOfItsOwnReplacesNothing(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	holds := &refusingHolds{fleetRegister: n.back.Fleet}
	n.back.Fleet = holds
	e := n.start(t)
	presentAsDataNode(t, e, e.id)
	waitUntil(t, 20*time.Second, "the node to admit seats",
		func() bool { return e.StateLogHydrated(t.Context()) })
	s := e.core.Load().log
	quietHeartbeat(s)
	running, at, last := pushBelowTheFloor(t, e, n.q)
	rows := filepath.Join(t.TempDir(), "crewlet-replicated.db")
	copyAdvancedTo(t, n.back, running, at, last, rows)
	standUpDonor(t, e, n.q, rows, statelog.Position{
		Stream: at.Stream, Generation: at.Generation, Seq: last,
	}, running.runner.KeyedTo())

	heard := &heardMoves{}
	e.SetOnIdentityMoved(heard.hear)
	err := e.rejoin(s.run, s)
	if !errors.Is(err, errJoinUnable) {
		t.Fatalf("rejoin = %v, want %v — a node whose own pin was refused is "+
			"behind, as when nobody could donate, and retries", err, errJoinUnable)
	}
	if !errors.Is(err, errHoldRefused) {
		t.Errorf("rejoin = %v, which does not name the fault it met: %v", err, errHoldRefused)
	}
	if holds.asked.Load() == 0 {
		t.Fatal("the join never asked for its pin, so nothing here met the fault")
	}
	if got := heard.take(); slices.ContainsFunc(got,
		func(m iamdomain.Moved) bool { return m.Everyone }) {
		t.Fatalf("the credential listener heard %+v: a join that installed nothing "+
			"announced the rows replaced, closing every socket on the node", got)
	}
	if got := trackerCheckpoint(t, e); got.Seq != at.Seq {
		t.Fatalf("the tracker's rows stand at %d after a join that installed "+
			"nothing, want the %d they held", got.Seq, at.Seq)
	}
}

// A REJOIN THAT FAILED BEFORE IT ASKED ANYBODY REPLACED NOTHING, AND SAYS
// NOTHING.
//
// The join's first fleet read, the positions register, is refused as by an
// unreachable coordination store. Nothing was asked, fetched, installed or
// closed, so the rejoin fails with that refusal and announces nothing (which
// would close every socket and reset every artifact room, on every retry).
// The one failure that does announce is
// [TestARejoinThatCouldNotOpenWhatItInstalledSaysTheRowsWereReplaced]'s.
func TestARejoinThatFailedBeforeItAskedReplacesNothing(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	positions := &refusingPositions{fleetRegister: n.back.Fleet}
	n.back.Fleet = positions
	e := n.start(t)
	presentAsDataNode(t, e, e.id)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	quietHeartbeat(s)
	running, at, _ := pushBelowTheFloor(t, e, n.q)

	heard := &heardMoves{}
	e.SetOnIdentityMoved(heard.hear)
	// ONLY THE ASKS COUNT below: a beat fails to read the register as they do.
	s.publishing.Lock()
	beats := sync.OnceFunc(s.publishing.Unlock)
	defer beats()
	if !running.runner.ObserveFleetGeneration(at.Generation + 1) {
		t.Fatal("the premise: a peer's reanchor past these rows established nothing")
	}
	positions.armed.Store(true)
	err := e.rejoin(s.run, s)
	if !errors.Is(err, errPositionsRefused) {
		t.Fatalf("rejoin = %v, want the refused positions read — the staging "+
			"never reached the join's first fleet read", err)
	}
	if errors.Is(err, statelog.ErrEstateNotRestored) {
		t.Fatalf("rejoin = %v: a join that failed before it asked anybody "+
			"reports the estate lost", err)
	}
	// NOBODY SAID WHETHER A SNAPSHOT IS COMING, which somebody is told from the second
	// ask in a row; then the same of the beats, which no ask is made without.
	lasted := func() time.Time { return time.Now().Add(2 * statelog.StallGrace) }
	if halt, stands := running.runner.Halted(lasted()); stands {
		t.Errorf("Halted = %+v after one failed ask, want none yet", halt)
	}
	untold := func(what string) {
		t.Helper()
		if halt, stands := running.runner.Halted(lasted()); !stands || halt.Cause != statelog.StopNotAsked {
			t.Errorf("Halted = %+v (%v) after %s, want %s", halt, stands, what, statelog.StopNotAsked)
		}
	}
	if err = e.rejoin(s.run, s); !errors.Is(err, errPositionsRefused) {
		t.Fatalf("the second rejoin = %v, want the refused positions read", err)
	}
	untold("two failed asks")
	running.runner.SnapshotAsked("")
	beats()
	s.publishPositions(t.Context())
	s.publishPositions(t.Context())
	untold("two beats that could not read the register")
	positions.armed.Store(false)
	if got := heard.take(); slices.ContainsFunc(got,
		func(m iamdomain.Moved) bool { return m.Everyone }) {
		t.Fatalf("the credential listener heard %+v: a join that failed before "+
			"it asked anybody announced the rows replaced, closing every socket "+
			"on the node", got)
	}
	if !replicatedOpen(n.back.Store) {
		t.Fatal("the replicated estate is closed after a join that never got as " +
			"far as closing it")
	}
	if got := trackerCheckpoint(t, e); got.Seq != at.Seq {
		t.Fatalf("the tracker's rows stand at %d after a join that installed "+
			"nothing, want the %d they held", got.Seq, at.Seq)
	}
}

// A REJOIN THAT COULD NOT OPEN WHAT IT INSTALLED SAYS THE ROWS WERE REPLACED.
//
// The donor's file was renamed to the live path and the store would not open
// it ([statelog.ErrEstateNotRestored]). Its revocations were never named here,
// and the restore that announces them is a heartbeat away at the soonest
// (never while the cause lasts), so this is the one failed join that
// announces the rows replaced. The control is
// [TestARejoinThatFailedBeforeItAskedReplacesNothing].
func TestARejoinThatCouldNotOpenWhatItInstalledSaysTheRowsWereReplaced(t *testing.T) {
	t.Parallel()
	refuse := &refuseInstalled{}
	n := openRejoinNodeOver(t, refuse.wrap)
	e := n.start(t)
	presentAsDataNode(t, e, e.id)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	quietHeartbeat(s)
	running, at, last := pushBelowTheFloor(t, e, n.q)
	rows := filepath.Join(t.TempDir(), "crewlet-replicated.db")
	copyAdvancedTo(t, n.back, running, at, last, rows)
	standUpDonor(t, e, n.q, rows, statelog.Position{
		Stream: at.Stream, Generation: at.Generation, Seq: last,
	}, running.runner.KeyedTo())

	heard := &heardMoves{}
	e.SetOnIdentityMoved(heard.hear)
	refuse.arm(t, n.back.Store.ReplicatedFile())
	// NO BEAT JUDGES THE VERDICT below, which no register row stands behind.
	s.publishing.Lock()
	defer s.publishing.Unlock()
	if !running.runner.ObserveFleetGeneration(at.Generation + 1) {
		t.Fatal("the premise: a peer's reanchor past these rows established nothing")
	}
	err := e.rejoin(s.run, s)
	if !errors.Is(err, statelog.ErrEstateNotRestored) {
		t.Fatalf("rejoin = %v, want %v — the artefact is installed and the "+
			"store would not open it", err, statelog.ErrEstateNotRestored)
	}
	// AND THE ALARM SAYS IT ONCE A PEER RE-ANCHORED THE LOG, or only a log line does.
	if halt, stands := running.runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopNotInstalled {
		t.Errorf("Halted = %+v (%v) with the database lost, want %s", halt, stands, statelog.StopNotInstalled)
	}
	if refuse.refused.Load() == 0 {
		t.Fatal("the store never turned the installed file away, so the join " +
			"failed somewhere else and nothing here met the failure")
	}
	if replicatedOpen(n.back.Store) {
		t.Fatal("the replicated estate is open after a join whose install the " +
			"store would not open")
	}
	if got := heard.take(); !slices.ContainsFunc(got,
		func(m iamdomain.Moved) bool { return m.Everyone }) {
		t.Fatalf("the credential listener heard %+v, want everyone: the file "+
			"at the live path is the donor's, and a socket its rows ended would "+
			"go on streaming until the restore opens it", got)
	}
}

// A BOOT WHOSE JOIN MET A FAULT OF ITS OWN COMES UP BEHIND.
//
// The same refused pin at boot. The join never reached the install, so this is
// a node nobody could donate to: it comes up on its own history, its coverage
// and seat admission say what it cannot answer for, and it asks again on its
// widening interval. Failing the boot would turn one refused write into a
// crash loop paying the broker's recovery on every attempt.
func TestABootWhoseJoinMetAFaultOfItsOwnComesUpBehind(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	presentAsDataNode(t, e, e.id)
	waitUntil(t, 20*time.Second, "the node to admit seats",
		func() bool { return e.StateLogHydrated(t.Context()) })
	quietHeartbeat(e.core.Load().log)
	running, at, last := pushBelowTheFloor(t, e, n.q)
	rows := filepath.Join(t.TempDir(), "crewlet-replicated.db")
	copyAdvancedTo(t, n.back, running, at, last, rows)
	standUpDonor(t, e, n.q, rows, statelog.Position{
		Stream: at.Stream, Generation: at.Generation, Seq: last,
	}, running.runner.KeyedTo())
	e.Stop(context.Background())

	// THE SAME NODE BOOTS AGAIN, below the floor, with a donor waiting and
	// its own pin refused.
	holds := &refusingHolds{fleetRegister: n.back.Fleet}
	n.back.Fleet = holds
	again, err := New(t.Context(), Options{Bootstrap: &n.boot, Company: n.company, Backends: n.back})
	if err != nil {
		t.Fatalf("New = %v, want a node that comes up behind — its own database "+
			"is open and untouched, and the fault is one it can retry past", err)
	}
	t.Cleanup(func() { again.Stop(context.Background()) })
	if holds.asked.Load() == 0 {
		t.Fatal("the boot never asked for its pin, so it never joined and " +
			"nothing here met the fault")
	}
	if got := trackerCheckpoint(t, again); got.Seq != at.Seq {
		t.Fatalf("the tracker's rows stand at %d after a join that installed "+
			"nothing, want the %d they held", got.Seq, at.Seq)
	}
}

// THE REJOIN A HEARTBEAT ASKED FOR IS THE ONE THAT RUNS, whatever becomes of the
// field after: a case takes it away while a request may be under way ([quietHeartbeat]).
//
// Mutation: read the field again as the request runs; the race detector reports the
// two, and a request that loses the race calls nothing.
func TestTheRejoinAHeartbeatAskedForIsTheOneThatRuns(t *testing.T) {
	t.Parallel()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, estateLogs())
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	asked := make(chan struct{})
	s := &stateLog{nodeID: "node-0", db: db, run: ctx, stop: cancel,
		rejoin: func(context.Context) error { close(asked); return nil }}
	t.Cleanup(s.Stop)
	s.requestRejoin(time.Now())
	quietHeartbeat(s)
	<-asked
}

// A REJOIN THAT NOBODY WAS ASKED FOR IS SAID ONCE for the log it is over, and again after five minutes, though every
// heartbeat tries it: a log can say nothing for days. Another log, or one that says nothing again after an ask, is news.
//
// NOT PARALLEL: it swaps the process-wide logger.
//
// Mutations: say it at each heartbeat; never again; or not for another log.
func TestARejoinNobodyWasAskedForIsSaidOnce(t *testing.T) {
	logs := captureLogs(t)
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, estateLogs())
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	var says error
	s := &stateLog{nodeID: "node-0", db: db, run: ctx, stop: cancel, rejoin: func(context.Context) error { return says }}
	t.Cleanup(s.Stop)
	over := func(domain string) error { return &fleetUnasked{domain: domain, err: errors.New("no leader")} }
	for i, beat := range []struct {
		says  error
		later bool // The last line is five minutes old by then.
		want  int  // How many lines there are after it.
	}{
		{over("tracker"), false, 1}, {over("tracker"), false, 1}, {over("tracker"), false, 1},
		{over("pages"), false, 2}, {over("pages"), false, 2}, {over("pages"), true, 3}, {over("pages"), false, 3},
		{errNoDonor, false, 4}, {over("pages"), false, 5}, {over("pages"), false, 5},
	} {
		s.rejoinMu.Lock()
		if says, s.rejoinAfter = beat.says, (time.Time{}); beat.later {
			s.unaskedSaid = s.unaskedSaid.Add(-RejoinRetryCeiling)
		}
		s.rejoinMu.Unlock()
		s.requestRejoin(time.Now())
		waitUntil(t, 10*time.Second, "the heartbeat's request to finish", func() bool {
			s.rejoinMu.Lock()
			defer s.rejoinMu.Unlock()
			return !s.rejoining
		})
		said := 0
		for _, record := range logs.records(t) {
			if record["msg"] == "statelog_rejoin_deferred" {
				said++
			}
		}
		if said != beat.want {
			t.Errorf("after heartbeat %d, over %v, it was said %d times, want %d", i+1, beat.says, said, beat.want)
		}
	}
}

// AN ASK THAT FOUND NOTHING TO TAKE WAITS LONGER BEFORE THE NEXT, AND IS SAID ONCE while beats go on asking: a beat and the
// join that answer differently would else go through it at every beat, for ever. Once a beat asks for nothing, or an ask came to
// something else, the next is news.
//
// NOT PARALLEL: it swaps the process-wide logger.
//
// Mutations: end it without an error, as an adoption; or say it each time.
func TestAnAskThatFoundNothingToTakeIsSaidOnceAndWaits(t *testing.T) {
	logs := captureLogs(t)
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, estateLogs())
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	var says error
	s := &stateLog{nodeID: "node-0", db: db, run: ctx, stop: cancel, rejoin: func(context.Context) error { return says }}
	t.Cleanup(s.Stop)
	for i, ask := range []struct {
		says  error
		pause time.Duration
		said  int
	}{
		{errNothingTaken, statelog.PositionHeartbeat, 1}, {errNothingTaken, 2 * statelog.PositionHeartbeat, 1},
		{errNoDonor, 4 * statelog.PositionHeartbeat, 1}, {errNothingTaken, 8 * statelog.PositionHeartbeat, 2},
		{nil, 0, 2}, {errNothingTaken, statelog.PositionHeartbeat, 3},
	} {
		s.rejoinMu.Lock()
		says, s.rejoinAfter = ask.says, time.Time{}
		s.rejoinMu.Unlock()
		s.requestRejoin(time.Now())
		waitUntil(t, 10*time.Second, "the heartbeat's request to finish", func() bool {
			s.rejoinMu.Lock()
			defer s.rejoinMu.Unlock()
			return !s.rejoining
		})
		said := 0
		for _, record := range logs.records(t) {
			if record["msg"] == "statelog_rejoin_adopted_nothing" {
				said++
			}
		}
		s.rejoinMu.Lock()
		pause := s.rejoinPause
		s.rejoinMu.Unlock()
		if said != ask.said || pause != ask.pause {
			t.Errorf("after ask %d, which ended with %v, it was said %d times and the next waits %s; want %d and %s", i+1, ask.says, said, pause, ask.said, ask.pause)
		}
	}
}

// A LOST ESTATE IS REOPENED ON THE NEXT HEARTBEAT; THE FLEET IS ASKED ON ITS
// OWN INTERVAL.
//
// The widening pause bounds how often the fleet is asked (an offer window spent
// refusing, or a whole transfer); a reopen of the node's own database asks
// nobody, and the node serves nothing until it succeeds. So they run on two
// schedules: no donor widens the pause and the next beat asks nobody; a lost
// estate widens it too (the next ask would fetch again) while the next beat
// still reopens, asking nothing; a failed reopen moves no schedule, and the
// beat after the cause reopens and only then asks. The store is real: the
// heartbeat decides on whether it has a replicated estate open.
func TestALostEstateIsReopenedAtOnceAndTheFleetAskedOnItsInterval(t *testing.T) {
	t.Parallel()
	type harness struct {
		s *stateLog
		// asks is how many times the fleet was asked, and closedAtAsk how
		// many of those found no replicated estate open.
		asks, closedAtAsk atomic.Int64
	}
	boot := func(t *testing.T, ask func(h *harness) error) *harness {
		t.Helper()
		db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"),
			store.Options{}, estateLogs())
		t.Cleanup(func() { _ = db.Close() })
		ctx, cancel := context.WithCancel(t.Context())
		// THE HEARTBEAT ASKS THIS STORE whether the replicated estate is open.
		h := &harness{s: &stateLog{nodeID: "node-0", db: db,
			run: ctx, stop: cancel}}
		t.Cleanup(h.s.Stop)
		h.s.rejoin = func(context.Context) error {
			h.asks.Add(1)
			if !replicatedOpen(h.s.db) {
				h.closedAtAsk.Add(1)
			}
			return ask(h)
		}
		return h
	}
	// request is one heartbeat that finds the node below the floor, and
	// reports whether it started anything.
	request := func(t *testing.T, h *harness) bool {
		t.Helper()
		began := h.s.requestRejoin(time.Now())
		waitUntil(t, 10*time.Second, "the heartbeat's request to finish", func() bool {
			h.s.rejoinMu.Lock()
			defer h.s.rejoinMu.Unlock()
			return !h.s.rejoining
		})
		return began
	}
	pause := func(h *harness) (time.Duration, time.Time) {
		h.s.rejoinMu.Lock()
		defer h.s.rejoinMu.Unlock()
		return h.s.rejoinPause, h.s.rejoinAfter
	}
	widened := func(t *testing.T, h *harness, why string) {
		t.Helper()
		if p, after := pause(h); p != statelog.PositionHeartbeat || !after.After(time.Now()) {
			t.Fatalf("%s left a pause of %s until %s, want %s from now — the next "+
				"heartbeat asks the fleet again", why, p, after, statelog.PositionHeartbeat)
		}
	}

	t.Run("an ask that found no donor", func(t *testing.T) {
		t.Parallel()
		h := boot(t, func(*harness) error { return errNoDonor })
		request(t, h)
		widened(t, h, "no donor")
		if request(t, h) || h.asks.Load() != 1 {
			t.Fatalf("the next heartbeat asked the fleet again (%d asks) inside "+
				"the pause", h.asks.Load())
		}
	})

	// Mutation: widen the pause for it as for any other, and a node comes back minutes after its logs.
	t.Run("a log that gave no answer, so nobody was asked", func(t *testing.T) {
		t.Parallel()
		h := boot(t, func(*harness) error { return &fleetUnasked{domain: "tracker", err: errors.New("no leader")} })
		h.s.rejoinPause = RejoinRetryCeiling // Of asks before.
		for asks := range int64(3) {
			if !request(t, h) || h.asks.Load() != asks+1 {
				t.Fatalf("heartbeat %d tried nothing (%d so far), want a try at each", asks+1, h.asks.Load())
			}
		}
		if p, after := pause(h); p != RejoinRetryCeiling || !after.IsZero() {
			t.Errorf("three tries that asked nobody leave a pause of %s until %s, want it as it was", p, after)
		}
	})

	t.Run("an ask that lost the estate", func(t *testing.T) {
		t.Parallel()
		h := boot(t, func(h *harness) error {
			if err := h.s.db.CloseReplicated(); err != nil {
				return err
			}
			return fmt.Errorf("%w: the artefact is installed and opening it "+
				"failed", statelog.ErrEstateNotRestored)
		})
		request(t, h)
		widened(t, h, "an ask that fetched and then lost the estate")
		if replicatedOpen(h.s.db) {
			t.Fatal("the staging did not leave the estate closed")
		}

		// THE NEXT HEARTBEAT, inside the pause: it reopens, and asks nobody.
		if !request(t, h) {
			t.Fatal("the next heartbeat did nothing — a node with no replicated " +
				"estate serves nothing, and reopening it waits on nobody")
		}
		if n := h.asks.Load(); n != 1 {
			t.Fatalf("the heartbeat that reopened the estate asked the fleet too "+
				"(%d asks) — a whole transfer again, inside the interval that "+
				"bounds exactly that", n)
		}
		if !replicatedOpen(h.s.db) {
			t.Fatal("the next heartbeat left the replicated estate closed")
		}
		widened(t, h, "the reopen")
	})

	t.Run("a reopen that fails", func(t *testing.T) {
		t.Parallel()
		h := boot(t, func(*harness) error { return errNoDonor })
		// A DIRECTORY WHERE THE FILE WAS: an open failure an operator fixes,
		// fixed below by putting the file back.
		path := h.s.db.ReplicatedFile()
		if err := h.s.db.CloseReplicated(); err != nil {
			t.Fatalf("close the replicated estate: %v", err)
		}
		if err := os.Rename(path, path+".aside"); err != nil {
			t.Fatalf("move the file aside: %v", err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatalf("put a directory in its place: %v", err)
		}

		request(t, h)
		if replicatedOpen(h.s.db) {
			t.Fatal("the staging did not make the reopen fail")
		}
		if n := h.asks.Load(); n != 0 {
			t.Fatalf("the fleet was asked %d time(s) with no replicated estate "+
				"open — every step of a join reads it", n)
		}
		if p, after := pause(h); p != 0 || !after.IsZero() {
			t.Fatalf("a failed reopen set a pause of %s until %s — it asked "+
				"nobody, so it has nothing to wait out", p, after)
		}

		if err := os.Remove(path); err != nil {
			t.Fatalf("remove the directory: %v", err)
		}
		if err := os.Rename(path+".aside", path); err != nil {
			t.Fatalf("put the file back: %v", err)
		}
		request(t, h)
		if !replicatedOpen(h.s.db) {
			t.Fatal("the heartbeat after the cause was gone left the estate closed")
		}
		if h.asks.Load() != 1 || h.closedAtAsk.Load() != 0 {
			t.Fatalf("the fleet was asked %d time(s), %d of them over a closed "+
				"estate — want once, after the reopen", h.asks.Load(),
				h.closedAtAsk.Load())
		}
	})
}

// A RECREATION VERDICT ITS ROWS NO LONGER BEAR OUT IS RE-KEYED BY A JOIN.
//
// A join re-keys every runner to the file it leaves against the live instant;
// the restore after a failed join cannot always. A runner left un-re-keyed
// judges rows keyed to the live stream by its stale instant and stops as
// recreated, where a reanchor refuses because the rows ARE the live stream's.
// The heartbeat reads the live instant every beat, so it names the verdict
// stale and asks for the re-keying join. Staged as a failed re-key leaves it.
func TestARecreationVerdictItsRowsNoLongerBearOutIsReKeyedByAJoin(t *testing.T) {
	t.Parallel()
	e, _, _ := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	name := running.domain.Name()
	mustEvict(t, e, "a write for the rows to hold", "op-before", "node-x")
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the tracker's log: %v", err)
	}
	live := stats.CreatedAt

	s.haltApplier(name)
	at, keyed, _, err := statelog.CursorFor(t.Context(), s.db.Replicated(),
		running.spec.Name)
	if err != nil {
		t.Fatalf("read the checkpoint: %v", err)
	}
	never := live.Add(-time.Hour)
	if err := running.runner.Rejoined(at, keyed, never); err != nil {
		t.Fatalf("stage the verdict: %v", err)
	}
	s.resumeApplier(t.Context(), name)
	waitUntil(t, 10*time.Second, "the tracker to stop as recreated", func() bool {
		return errors.Is(running.runner.Stopped(), statelog.ErrStreamRecreated)
	})

	s.publishPositions(t.Context())
	waitUntil(t, 30*time.Second, "the heartbeat's join to re-key the tracker", func() bool {
		return running.runner.StreamIdentity() == nil && running.runner.Stopped() == nil && joinIsOver(s)
	})
	if got := running.runner.StreamCreatedAt(); statelog.IdentityOf(live, got, true) != statelog.StreamSame {
		t.Fatalf("the tracker is keyed to %s after the join, want the live %s", got, live)
	}
	mustEvict(t, e, "a write after the join", "op-after", "node-y")
}

// A RESTORE WAITS FOR A RECOVERY IN PROGRESS.
//
// The restore re-keys every runner to the reopened file's checkpoint and
// relaunches every applier, so a reanchor between its reopen and re-key would
// be re-keyed back and relaunched mid-transition: the restore takes the
// exclusion the join and the reanchor take.
func TestARestoreWaitsForARecoveryInProgress(t *testing.T) {
	t.Parallel()
	e, back, _ := bootRejoinNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	s.haltAppliers()
	if err := back.Store.CloseReplicated(); err != nil {
		t.Fatalf("close the replicated estate: %v", err)
	}

	// A RECOVERY IN PROGRESS holds the restore off, since the file the
	// restore reopens holds every log's rows.
	s.recovering.Lock()
	unlock := s.recovering.Unlock
	done := make(chan error, 1)
	go func() { done <- s.restoreEstate(s.run) }()
	select {
	case err := <-done:
		unlock()
		t.Fatalf("the restore ran to its end (%v) while a recovery held the node", err)
	case <-time.After(300 * time.Millisecond):
	}
	if replicatedOpen(back.Store) {
		unlock()
		t.Fatal("the restore reopened the estate while a recovery held the node")
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatalf("the restore, once the recovery ended: %v", err)
	}
	if !replicatedOpen(back.Store) {
		t.Fatal("the restore left the estate closed")
	}
}

// hydrated is [Engine.StateLogHydrated] as the condition a wait polls, under
// the test's own context.
func hydrated(t testing.TB, e *Engine) func() bool {
	t.Helper()
	return func() bool { return e.StateLogHydrated(t.Context()) }
}

// EVERY RECORD ON A LOG WITH GAPS HAS ITS ROW, however often its applier ends and runs
// again while the company writes: after a rejoin that found no donor, and over a halt.
// The usage log keeps no loop waiting at a hole, so a record handed over late is passed
// by the checkpoint and acknowledged as a copy, with nothing said.
//
// Mutation: hand back what the loop held in place of the consumer, and days are missing.
func TestAnApplierRunAgainLeavesNoRecordOfAGappedLogBehind(t *testing.T) {
	t.Parallel()
	for name, rejoins := range map[string]bool{
		"a rejoin that found no donor":     true,
		"the appliers halted and launched": false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := openRejoinNode(t)
			e := n.start(t)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			s := e.core.Load().log
			quietHeartbeat(s)
			quietRetention(t, e)
			if rejoins {
				pushBelowTheFloor(t, e, n.q) // the tracker, so the join has something to ask for
				s.launchAppliers(s.run)
			}
			running := s.Domain(usage.Domain{}.Name())

			const day = "2026-01-01"
			writing, stop := context.WithCancel(t.Context())
			defer stop()
			var wg sync.WaitGroup
			var mu sync.Mutex
			written := map[string]uint64{}
			count := func() int {
				mu.Lock()
				defer mu.Unlock()
				return len(written)
			}
			for w := range 48 {
				wg.Go(func() {
					for i := 0; writing.Err() == nil; i++ {
						node := fmt.Sprintf("node-%02d-%05d", w, i)
						// ON THE LOG IS ENOUGH: a halted applier leaves its row pending.
						if res, err := askTurns(writing, running, node, day, 1); err == nil && res.Position.Seq > 0 {
							mu.Lock()
							written[node] = res.Position.Seq
							mu.Unlock()
						}
					}
				})
			}
			for range 6 {
				before := count()
				waitUntil(t, 60*time.Second, "the company to write on", func() bool { return count() >= before+10 })
				if !rejoins {
					s.haltAppliers()
					s.launchAppliers(s.run)
				} else if err := e.rejoin(s.run, s); !errors.Is(err, errNoDonor) {
					t.Fatalf("the rejoin answered %v, want no donor", err)
				}
			}
			stop()
			wg.Wait()
			_, last, err := running.log.Bounds(t.Context())
			if err != nil {
				t.Fatalf("read the usage log's bounds: %v", err)
			}
			waitUntil(t, 60*time.Second, "the usage log to be applied", func() bool {
				return running.runner.Committed().Seq >= last
			})
			var missing []uint64
			for node, seq := range written {
				if countRows(t, e, `SELECT COUNT(*) FROM usage_turns WHERE day = ? AND node = ?`, day, node) == 0 {
					missing = append(missing, seq)
				}
			}
			slices.Sort(missing)
			if len(missing) > 0 {
				t.Errorf("%d of %d days on the log have no row below the checkpoint at %d, the first at %d",
					len(missing), len(written), last, missing[0])
			}
		})
	}
}
