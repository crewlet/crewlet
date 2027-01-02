package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/words"
	"github.com/crewlet/crewlet/internal/worklet"
)

// together serves the broker's store as it lies to both nodes at once, so that one goes on while the other starts.
func (n *lostRead) together(t *testing.T) *externaltest.Server {
	t.Helper()
	dir := n.node.Stream.StoreDir
	srv := externaltest.Start(t, queue.MaxPayloadBytes, func(o *server.Options) {
		o.StoreDir, o.JetStreamMaxStore = dir, 3*brokertest.StoreMaxBytes // the account's limit beside the streams that lie there
	})
	for _, b := range []*config.Bootstrap{&n.node, &n.aged} {
		b.Stream.Type, b.Stream.URL, b.Stream.Token = config.StreamNATS, srv.URL(), externaltest.Token
		b.Stream.StoreDir, b.Stream.StoreMaxBytes = "", 0
	}
	return srv
}

// bootPresent is [bootNodeWith] of a node that holds its presence and watches the others', as only a whole start does.
func bootPresent(t *testing.T, b *config.Bootstrap, cfg *config.Company) (*Engine, *Backends) {
	t.Helper()
	e, back := bootNodeWith(t, b, cfg, func(back *Backends) {
		claimPresences(t, back.Coord, map[string][]string{b.Node.ID: {"data"}})
	})
	e.startDataView(t.Context())
	return e, back
}

// leaves takes back what [bootPresent] claimed, as a node that stops does.
func leaves(t *testing.T, back *Backends, node string) {
	t.Helper()
	lease := askStore(t, "read "+node+"'s presence", func(ctx context.Context) (*coord.Lease, error) {
		lease, _, err := back.Coord.TryAcquire(ctx, coord.NodeResource(node), coord.AcquireOptions{Owner: node + ":1", TTL: standInLease,
			Meta: map[string]any{"roles": []string{"data"}}})
		return lease, err
	})
	if gone, err := back.Coord.Release(t.Context(), lease.Resource, lease.Owner, lease.Epoch); err != nil || !gone {
		t.Fatalf("%s's presence goes: %v, %v", node, gone, err)
	}
}

// answersNothing is each log that e answers nothing from, with why.
func answersNothing(t *testing.T, e *Engine) map[string]statelog.ReadRefusal {
	t.Helper()
	s, out := e.core.Load().log, map[string]statelog.ReadRefusal{}
	s.publishPositions(t.Context())
	floors := s.readFloors(t.Context())
	for _, running := range s.running() {
		health, err := s.health(t.Context(), running, floors)
		if err != nil {
			t.Fatalf("the health of %s: %v", running.spec.Name, err)
		}
		if why := health.Refusal(time.Now()); why != "" {
			out[running.spec.Name] = why
		}
	}
	return out
}

// keptEarlier has the stopped node have read domain's log up to the same record, but by than it did, in what it keeps
// itself: its own database, whose word it returns, and its snapshots' manifests. The log lacks that record, so nothing
// there says when it was written. A MANIFEST MOVES ALSO WHERE IT NAMES AN EARLIER RECORD: left as it was, it would be the
// later of the two, and the node would ask by that.
func (n *lostRead) keptEarlier(t *testing.T, domain statelog.Domain, by time.Duration) statelog.KnownRead {
	t.Helper()
	own, _ := n.saysEarlier(t, domain, by)
	n.manifestsSay(t, domain, func(at *statelog.DomainPosition) {
		if !at.Holds.StoredAt.IsZero() {
			at.Holds.StoredAt = at.Holds.StoredAt.Add(-by)
		}
	})
	return own
}

// saysEarlier is [lostRead.keptEarlier] in the node's own database alone, for one that keeps no snapshot, with when it had read it.
func (n *lostRead) saysEarlier(t *testing.T, domain statelog.Domain, by time.Duration) (statelog.KnownRead, time.Time) {
	t.Helper()
	ctx, stream := t.Context(), domain.Stream().Name
	db, err := store.OpenNode(ctx, n.node.Store.Path, storeOptions(&n.node, 0))
	if err != nil {
		t.Fatal(err)
	}
	known, err := statelog.ReadTo(ctx, db)
	own := known[stream]
	if err != nil || own.Stood.Seq == 0 {
		t.Fatalf("the node's own database says %+v of %s (%v)", own, stream, err)
	}
	read := own.Stood.StoredAt
	own.Stood.StoredAt = read.Add(-by)
	if err := errors.Join(statelog.WriteReadTo(ctx, db, map[string]statelog.KnownRead{stream: own}), db.Close()); err != nil {
		t.Fatal(err)
	}
	return own, read
}

// manifestsSay has the manifests of the stopped node's snapshots say of domain's log what change makes of it.
func (n *lostRead) manifestsSay(t *testing.T, domain statelog.Domain, change func(at *statelog.DomainPosition)) {
	t.Helper()
	for _, file := range n.manifests(t) {
		m, err := statelog.ReadManifest(file)
		if err != nil {
			t.Fatal(err)
		}
		at := m.Domains[domain.Name()]
		change(&at)
		m.Domains[domain.Name()] = at
		body, err := json.Marshal(m)
		if err == nil {
			err = os.WriteFile(file, body, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// readEarlier is [lostRead.keptEarlier], and the same in the register that runs, where the restore left it no row. WHERE THE NODE STANDS
// is the record its rows hold, by that one's own instant: an eviction names the place.
func (n *lostRead) readEarlier(t *testing.T, runs *Engine, domain statelog.Domain, by time.Duration) {
	t.Helper()
	ctx, own := t.Context(), n.keptEarlier(t, domain, by)
	if err := runs.backends.Fleet.PutPositions(ctx, coord.NodePositions{NodeID: n.node.Node.ID, At: own.Stood.StoredAt,
		Domains: map[string]coord.DomainPosition{domain.Name(): {StreamCreatedAt: own.Stood.StreamCreatedAt,
			Generation: own.Stood.Generation, Seq: own.Stood.Seq, CheckpointStoredAt: own.Stood.StoredAt.Add(by),
			Stood: own.Stood}}}); err != nil {
		t.Fatal(err)
	}
}

// servesEveryLog waits until e does.
func servesEveryLog(t *testing.T, who string, e *Engine) {
	t.Helper()
	var last map[string]statelog.ReadRefusal
	defer func() {
		if t.Failed() {
			t.Logf("%s refuses %q", who, refusals(e, last))
		}
	}()
	waitUntil(t, 30*time.Second, who+" to serve every log", func() bool {
		last = answersNothing(t, e)
		return len(last) == 0 && e.StateLogHydrated(t.Context())
	})
}

// generations is where e's rows stand on each log that keeps one.
func generations(e *Engine) map[string]uint32 {
	out := map[string]uint32{}
	for _, running := range e.core.Load().log.running() {
		if running.domain.ClaimsIdentity() {
			out[running.spec.Name] = running.runner.Committed().Generation
		}
	}
	return out
}

// answersBeside holds e, which lacks what it had read of stream, to asking once: its texts send nobody back to the
// database that was moved aside, the verb refuses without the flag, and with it opens nothing while other serves. Until
// then its own removal has it answer first, and another's counts it for none that has all of the log.
func answersBeside(t *testing.T, e *Engine, other, stream string) {
	t.Helper()
	var running *runningLog
	for _, one := range e.core.Load().log.running() {
		if one.spec.Name == stream {
			running = one
		}
	}
	var lost *statelog.LostRead
	defer func() {
		if t.Failed() {
			t.Logf("on %s the node asks %+v", stream, lost)
		}
	}()
	waitUntil(t, 20*time.Second, "the question to name who serves the log", func() bool {
		e.core.Load().log.publishPositions(t.Context())
		lost = running.runner.LostRead()
		return lost == nil || len(lost.ServedBy) > 0
	})
	if lost == nil || !slices.Equal(lost.ServedBy, []string{other}) {
		t.Fatalf("on %s the node asks %+v, want a question that names %s as serving it", stream, lost, other)
	}
	halt, stands := running.runner.Halted(time.Now())
	if !stands || halt.Cause != statelog.StopReadBefore || !strings.Contains(halt.Way, "`-discard`") {
		t.Fatalf("the log stands as %+v (%v), want the way on", halt, stands)
	}
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil || view.Case != statelog.ReanchorServed || view.Barred != "" {
		t.Fatalf("the status says %+v (%v), want case %s", view, err, statelog.ReanchorServed)
	}
	countsAsHolder(t, e, other, running, false)
	keepsWhatItRead(t, e, stream, true)
	ask := ReanchorRequest{Stream: stream, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt)}
	before := running.runner.Committed()
	_, err = e.Reanchor(t.Context(), ask)
	said, _ := statelog.Tell(err)
	if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(said, other+"\" serves the log as it is") ||
		!strings.Contains(said, lost.Read.String()) {
		t.Fatalf("with no flag it says %q (%v), want what is given up and who serves the log", said, err)
	}
	ask.Discard = true
	plan, err := e.Reanchor(t.Context(), ask)
	if err != nil || plan.Case != statelog.ReanchorServed || plan.Generation != before.Generation || plan.ReadBefore == nil ||
		plan.ReadBefore.String() != lost.Read.String() {
		t.Fatalf("the answer = %+v (%v), want case %s in generation %d, naming %s", plan, err, statelog.ReanchorServed,
			before.Generation, lost.Read)
	}
	if again := running.runner.LostRead(); again != nil {
		t.Fatalf("answered, it asks %+v", again)
	}
	e.core.Load().log.publishPositions(t.Context())
	countsAsHolder(t, e, other, running, true)
	keepsWhatItRead(t, e, stream, false)
}

// countsAsHolder holds e to whether it is among those that have all of running's log, by which another node may be
// removed: not while it asks what became of more that it had read, whoever else serves the log, and once it is answered.
func countsAsHolder(t *testing.T, e *Engine, other string, running *runningLog, counts bool) {
	t.Helper()
	rows, _, err := e.core.Load().log.fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, on := range e.holdersOfData(t.Context(), rows) {
		if on.log == running.domain.Name() && (on.unread != nil || on.nodes[e.id] != counts || !on.nodes[other]) {
			t.Errorf("those with all of %s are %v (%v), want %s, and %s: %v", running.spec.Name, on.nodes, on.unread, other, e.id, counts)
		}
	}
}

// keepsWhatItRead holds e to whether its own removal is told that it had read more of stream than that holds: while it
// asks, when it doesn't go down for good either, and no more once it is answered.
func keepsWhatItRead(t *testing.T, e *Engine, stream string, keeps bool) {
	t.Helper()
	rows, _, err := e.core.Load().log.fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	more := e.readMoreOf(t.Context(), rows, []string{e.id})[e.id]
	if more.unread != nil || strings.Contains(more.clause(len(more.logs)), stream+" up to record ") != keeps {
		t.Errorf("its removal is told %+v, want %s among it: %v", more, stream, keeps)
	}
	if !keeps {
		return
	}
	still, held := errors.AsType[*stillKeeps](e.keepsNothing(t.Context()))
	if !held || !strings.HasPrefix(still.what, "it had read ") || !strings.Contains(still.what, stream+" up to record ") {
		t.Errorf("as it goes for good it is held by %v, want what it had read of %s", still, stream)
	}
}

// staysUnjudged holds b, which runs on a's rows, to five minutes of beats that can't settle what it had read of the
// identity log, since its own database doesn't take the question: it asks nothing yet, and its row says so. For a it runs
// all the while, stands where its rows do, and is neither gone nor one that serves the log. Then a beat settles it.
func staysUnjudged(t *testing.T, b, a *Engine) {
	t.Helper()
	ctx, domain := t.Context(), iamdomain.Domain{}
	s, name := b.core.Load().log, domain.Name()
	running, r := s.Domain(name), quietRetention(t, a)
	do := func(statement string) {
		t.Helper()
		if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, statement)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	had := running.runner.LostRead()
	do("ALTER TABLE statelog_read_to RENAME TO statelog_read_to_away")
	s.publishing.Lock()
	running.runner.GivesUpRead()
	running.unjudged.Store(true)
	s.publishing.Unlock()
	var last time.Time
	for beat := range 30 {
		publishAll(t, []*Engine{b, a})
		row, found, err := s.fleet.PositionsOf(ctx, s.nodeID)
		at, stands := row.Domains[name], running.runner.Committed()
		if err != nil || !found || row.At.Equal(last) || at.Seq != stands.Seq || at.Generation != stands.Generation || at.Asks != nil ||
			!running.unjudged.Load() {
			t.Fatalf("beat %d: the row is %+v of %s (%v), want it written again, at %s, and saying nothing of a question", beat, at, row.At,
				err, stands)
		}
		last = row.At
	}
	shared, err := r.read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	theirs := a.core.Load().log.Domain(name)
	clock, err := readLog(ctx, r.logClockOf(theirs))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(shared.counted(theirs, clock, nil), func(p statelog.NodePosition) bool {
		return p.NodeID == s.nodeID && p.Seq == running.runner.Committed().Seq
	}) {
		t.Errorf("the trim counts %+v, want the node where its rows stand", shared.counted(theirs, clock, nil))
	}
	stats, err := theirs.log.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := a.core.Load().log.runNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	peers := standingPeers(shared.positions, name, a.id, stats.CreatedAt.UTC(), runs, nil, nil)
	if i := slices.IndexFunc(peers, func(p statelog.PeerStanding) bool { return p.Node == s.nodeID }); i < 0 || !peers[i].Runs ||
		peers[i].Asks || peers[i].AsksNothing {
		t.Errorf("the other node weighs %+v, want this one running, and nothing said of a question", peers)
	}
	var refused *statelog.EvictionRefusal
	if _, err := a.core.Load().gate.Evict(ctx, GateRequest{Node: s.nodeID, OpID: statelog.NewOpID(time.Now(), "evict-unjudged"),
		By: gateOperator}); !errors.As(err, &refused) || refused.NodeID != s.nodeID {
		t.Errorf("its eviction with no force = %v, want it refused, since it runs", err)
	}
	do("ALTER TABLE statelog_read_to_away RENAME TO statelog_read_to")
	publishAll(t, []*Engine{b})
	row, _, err := s.fleet.PositionsOf(ctx, s.nodeID)
	if lost := running.runner.LostRead(); err != nil || lost == nil || had == nil || lost.Read != had.Read || running.unjudged.Load() ||
		row.Domains[name].Asks == nil || !*row.Domains[name].Asks {
		t.Fatalf("once it can be settled the node asks %+v and its row says %+v (%v), want %+v", lost, row.Domains[name], err, had)
	}
}

// failsToAnswer gives e's answer about stream while its own database can't take it: nothing changed then, so the node asks
// on, and the same answer is given again. It answers what the failed one said was done.
func failsToAnswer(t *testing.T, e *Engine, stream string) Reanchored {
	t.Helper()
	s := e.core.Load().log
	do := func(statement string) {
		t.Helper()
		if err := s.db.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), statement)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	stood := generations(e)
	do("ALTER TABLE statelog_read_to RENAME TO statelog_read_to_away")
	done, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	do("ALTER TABLE statelog_read_to_away RENAME TO statelog_read_to")
	if err == nil || !strings.Contains(err.Error(), "Nothing changed; re-run the reanchor") {
		t.Fatalf("an answer that its own database didn't take = case %s in generation %d (%v), want it to say that nothing changed",
			done.Case, done.Generation, err)
	}
	if now := generations(e); !maps.Equal(now, stood) {
		t.Fatalf("it stands at %v, want %v as before", now, stood)
	}
	return done
}

// A NODE TOLD TO MOVE ITS ROWS ASIDE GOES ON WITH ONE ANSWER, and the node that serves the log never stops: no
// generation is opened that nobody needs. Here the other node wrote on past what this one had read, so the log diverged.
//
// Mutations: open the next generation all the same; count a node that asks itself as serving; keep the word in the row.
func TestANodeWhoseRowsWereMovedAsideGoesOnBesideTheOthers(t *testing.T) {
	t.Parallel()
	stream, tracker := worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	n := readsPastACopy(t)
	other := n.aged.Node.ID
	n.brokerBack(t)
	n.together(t)

	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	waitUntil(t, 20*time.Second, "the other node to admit seats", hydrated(t, a))
	for i := range 12 {
		retitle(t, a, fmt.Sprintf("op-on-%d", i), "t-1", "written on by the other node")
	}
	a.core.Load().log.publishPositions(t.Context())

	b, back := bootPresent(t, &n.node, n.cfg)
	runner := b.core.Load().log.Domain(tracker).runner
	waitUntil(t, 20*time.Second, "the node to find another record at its checkpoint", func() bool {
		b.core.Load().log.publishPositions(t.Context())
		return errors.Is(runner.StreamIdentity(), statelog.ErrLogDiverged)
	})
	view, err := b.ReanchorStatus(t.Context(), stream)
	if err != nil || !strings.Contains(view.Discarding, statelog.MoveAside) || !strings.Contains(view.Discarding, statelog.AsksOnce) {
		t.Fatalf("the status says %q (%v), want how its rows are given up and that it then asks", view.Discarding, err)
	}
	stopNode(b, back)

	n.drops(t, false)
	a.core.Load().log.publishPositions(t.Context())
	b, back = bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	for _, running := range b.core.Load().log.running() {
		if running.runner.LostRead() != nil {
			answersBeside(t, b, other, running.spec.Name)
		}
	}
	servesEveryLog(t, "the node", b)
	servesEveryLog(t, "the other node", a)
	retitle(t, b, "op-beside", "t-1", "written by the node that was asked")
	waitApplied(t, a.core.Load().log.Domain(tracker))
	if title := taskState(t, a, "t-1").title; title != "written by the node that was asked" {
		t.Fatalf("the other node reads %q, want what this one wrote", title)
	}
	for on, gen := range generations(a) {
		if gen != 0 {
			t.Errorf("the other node stands at generation %d of %s, want the one it was in", gen, on)
		}
	}
	stopNode(b, back)

	// THE NODE'S OWN SNAPSHOT STILL NAMES THE RECORD, and it was given up for good.
	n.manifests(t)
	b, _ = bootPresent(t, &n.node, n.cfg)
	asksNothing(t, b)
	servesEveryLog(t, "the node, started again,", b)
}

// A NODE WITH AN EMPTY DISK WHOSE OWN ROW CAN'T BE READ COSTS A HEALTHY FLEET NOTHING. It takes a snapshot of the others and asks
// nothing where a trim removed what the logs began with. On logs that are whole it reads them from the start and asks about each:
// every answer is a command of its own that opens no generation, so the other two serve on from the rows they had. Evicting
// the node and taking it back answers none, since nobody can say whether it read on after that.
//
// Mutations: come to a case that opens a generation; say nothing of the other logs.
func TestAnEmptyNodeWhoseRowCantBeReadGoesOnBesideTheOthers(t *testing.T) {
	t.Parallel()
	for name, trimmed := range map[string]bool{"on whole logs": false, "on a trimmed one": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tracker := worklet.Domain{}.Name()
			n := readsPastACopy(t)
			third := *n
			third.aged.Node.ID, third.aged.Store.Path = "node-third", filepath.Join(t.TempDir(), "third", "crewlet.db")
			if err := os.CopyFS(filepath.Dir(third.aged.Store.Path), os.DirFS(filepath.Dir(n.aged.Store.Path))); err != nil {
				t.Fatal(err)
			}
			n.together(t)
			third.aged.Stream, third.aged.Coordination = n.aged.Stream, n.aged.Coordination

			others := map[string]*Engine{}
			for _, node := range []*config.Bootstrap{&n.aged, &third.aged} {
				e, _ := bootPresent(t, node, n.cfg)
				quietRetention(t, e)
				others[node.Node.ID] = e
			}
			a := others[n.aged.Node.ID]
			for id, e := range others {
				waitUntil(t, 30*time.Second, id+" to admit seats", hydrated(t, e))
			}
			retitle(t, a, "op-healthy", "t-1", "written while the node was away")
			if trimmed {
				offersItsRows(t, a)
				trimsTo(t, a.core.Load().log.fleet, a.core.Load().log.Domain(tracker), 3)
			}
			for id, e := range others {
				servesEveryLog(t, id, e)
			}
			before := map[string]map[string]uint32{}
			for id, e := range others {
				before[id] = generations(e)
			}

			n.drops(t, true)
			n.forgetsSnapshots(t)
			SeedStore(t, &n.node)
			b, back := bootNodeWith(t, &n.node, n.cfg, func(back *Backends) {
				claimPresences(t, back.Coord, map[string][]string{n.node.Node.ID: {"data"}})
				unreadRow(t, back, n.node.Node.ID, false)
			})
			b.startDataView(t.Context())
			quietRetention(t, b)
			asks := func() (streams []string) {
				b.core.Load().log.publishPositions(t.Context())
				for _, running := range b.core.Load().log.running() {
					if running.runner.LostRead() != nil {
						streams = append(streams, running.spec.Name)
					}
				}
				return streams
			}
			for _, running := range b.core.Load().log.running() {
				waitUntil(t, 30*time.Second, "the node to read "+running.spec.Name+" to its end", running.runner.Drained)
			}
			open := asks()
			t.Logf("of %d logs the node asks about %d: %v", len(b.core.Load().log.running()), len(open), open)
			if trimmed != (len(open) == 0) {
				t.Fatalf("the node asks about %v, want none: %v", open, trimmed)
			}

			if !trimmed {
				gate := a.NodeGate()
				res, err := gate.Evict(t.Context(), GateRequest{Node: n.node.Node.ID, OpID: statelog.NewOpID(time.Now(), "out"), By: gateOperator, Force: true})
				if err != nil || !res.Complete() {
					t.Fatalf("the eviction = %+v (%v), want every log to hold it", res, err)
				}
				waitUntil(t, 30*time.Second, "the others to take the node back", func() bool {
					b.core.Load().log.publishPositions(t.Context())
					res, err = gate.Readmit(t.Context(), GateRequest{Node: n.node.Node.ID, OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator})
					return err == nil && res.Complete()
				})
				for _, running := range b.core.Load().log.running() {
					waitApplied(t, running)
				}
				if again := asks(); !slices.Equal(again, open) {
					t.Fatalf("evicted and taken back the node asks about %v, want %v as before", again, open)
				}
			}
			for _, stream := range open {
				running := b.runningOf(domainOn(t, stream))
				waitUntil(t, 30*time.Second, "the question to name who serves "+stream, func() bool {
					b.core.Load().log.publishPositions(t.Context())
					lost := running.runner.LostRead()
					return lost != nil && len(lost.ServedBy) == len(others)
				})
				refusal := running.runner.StreamIdentity()
				for _, want := range []string{"serve the log as it is", "opens no new generation", "Each log that this node asks about takes an answer of its own"} {
					if refusal == nil || !strings.Contains(refusal.Error(), want) {
						t.Errorf("the refusal of %s says %v, want %q in it", stream, refusal, want)
					}
				}
				view, err := b.ReanchorStatus(t.Context(), stream)
				if err != nil || view.Case != statelog.ReanchorServed {
					t.Fatalf("the status of %s says %+v (%v), want case %s", stream, view, err, statelog.ReanchorServed)
				}
				ask := ReanchorRequest{Stream: stream, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt)}
				if _, err = b.Reanchor(t.Context(), ask); err == nil || !strings.Contains(err.Error(), "serve the log as it is") {
					t.Fatalf("with no flag the reanchor of %s says %v, want who serves it", stream, err)
				}
				ask.Discard = true
				if plan, err := b.Reanchor(t.Context(), ask); err != nil || plan.Case != statelog.ReanchorServed || plan.Generation != 0 {
					t.Fatalf("the answer on %s = %+v (%v), want case %s and no new generation", stream, plan, err, statelog.ReanchorServed)
				}
			}
			servesEveryLog(t, "the node", b)
			retitle(t, b, "op-back", "t-1", "written by the node that came back")
			for id, e := range others {
				waitApplied(t, e.core.Load().log.Domain(tracker))
				servesEveryLog(t, id, e)
				if now := generations(e); !maps.Equal(now, before[id]) {
					t.Errorf("%s stands in %v, want %v as before", id, now, before[id])
				}
				if title := taskState(t, e, "t-1").title; title != "written by the node that came back" {
					t.Errorf("%s reads %q, want what the node that came back wrote", id, title)
				}
			}

			stopNode(b, back)
			b, _ = bootPresent(t, &n.node, n.cfg)
			asksNothing(t, b)
			servesEveryLog(t, "the node, started again,", b)
		})
	}
}

// domainOn is the domain whose log stream is.
func domainOn(t *testing.T, stream string) statelog.Domain {
	t.Helper()
	for _, domain := range registeredDomains() {
		if domain.Stream().Name == stream {
			return domain
		}
	}
	t.Fatalf("no domain's log is %s", stream)
	return nil
}

// ONE NODE CHOSEN FOR A WHOLE RESTORE stays the one that goes on: the other takes its snapshot, asks about a log that the
// chosen one had nothing to re-anchor on, and one answer there leaves the chosen one serving.
//
// Mutations: open the next generation all the same; refuse because another log was re-anchored elsewhere; go on where the
// node's own database didn't take the answer; have a row say that nothing is asked before that is settled, or write none; keep
// what was given up as read in the own database, or don't mark it there, so that the older snapshot asks again.
func TestOneNodeChosenForARestoreIsNeverStoppedByTheOther(t *testing.T) {
	t.Parallel()
	identity := iamdomain.Domain{}.Stream().Name
	n, a, chosen := oneChosen(t)
	offersItsRows(t, a)
	s := a.core.Load().log
	defer func() {
		if t.Failed() {
			t.Logf("the chosen node refuses %v and stands at %v, on the identity log at %d", answersNothing(t, a), generations(a),
				s.Domain(iamdomain.Domain{}.Name()).runner.Committed().Seq)
		}
	}()

	n.drops(t, false)
	b, back := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	takesTheRowsOf(t, b, a)
	staysUnjudged(t, b, a)
	failsToAnswer(t, b, identity)
	answersBeside(t, b, n.aged.Node.ID, identity)
	// STARTED AGAIN BEFORE ANY BEAT, it asks nothing: its own database says what was given up, which its snapshot still names.
	n.manifests(t)
	stopNode(b, back)
	b, _ = bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	asksNothing(t, b)
	servesEveryLog(t, "the node", b)
	servesEveryLog(t, "the chosen node, afterwards,", a)
	writesIdentity(t, b, "written-beside")
	s.publishPositions(t.Context())
	if now := generations(a); !maps.Equal(now, chosen) {
		t.Fatalf("the chosen node stands at %v, want %v as before", now, chosen)
	}
}

// AN ANSWER THAT GIVES EMAILS UP STOPS EMAIL FIRST, though nothing is re-anchored: this node had read that an answer went
// out, and neither its rows nor the log say so any more. The stop is there where the answer then fails, and the same answer
// given again finds it. An answer about another log stops nothing.
//
// Mutations: take the node's word back with no stop, or before it; leave EmailStopped out beside the error.
func TestAnAnswerBesideTheOthersStopsEmail(t *testing.T) {
	t.Parallel()
	stream := emaildomain.Domain{}.Stream().Name
	n := beforeACopy(t)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany + `
email:
  domain: agents.example.com
  budget: {received: {day: 9}}
`))
	if err != nil {
		t.Fatal(err)
	}
	n.cfg = cfg
	takes := func(e *Engine, i int) {
		t.Helper()
		mail := emailToSWE(t, i)
		mail.To = []email.Target{{Agent: "ceo"}}
		var last error
		defer func() {
			if t.Failed() {
				t.Logf("email %d: %v", i, last)
			}
		}()
		waitUntil(t, emailsWithin, "an email to be accepted", func() bool {
			var s email.Standing
			s, last = emailBook(t, e).Take(t.Context(), mail)
			return last == nil && s.State == email.StateAccepted
		})
		waitApplied(t, e.core.Load().log.Domain(emaildomain.Domain{}.Name()))
	}

	// BOTH READ THE FIRST EMAIL, and the copy holds it. Only the node reads the second.
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	takes(e, 1)
	stopNode(e, back)
	n.aged.Stream = n.node.Stream
	a, back := bootNode(t, &n.aged, n.cfg)
	waitUntil(t, 20*time.Second, "the other node to admit seats", hydrated(t, a))
	for _, running := range a.core.Load().log.running() {
		waitApplied(t, running)
	}
	stopNode(a, back)
	n.copied = filepath.Join(brokertest.TempDir(t), "with-an-email")
	copyStoppedBroker(t, n.copied, n.node.Stream.StoreDir)
	e, back = bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats again", hydrated(t, e))
	takes(e, 2)
	stopNode(e, back)
	n.brokerBack(t)
	n.together(t)

	a, _ = bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	n.drops(t, false)
	// SOMEBODY HAS LIFTED THE STOP OF THIS LOSS BEFORE, or the second look of either node stops email itself, five seconds
	// after its first, and where the questions about the other logs take longer the answer finds that one.
	if err := tellEmailLoss(t.Context(), a.backends.Fleet, coord.EmailLoss{Upto: time.Now(), Stopped: true}); err != nil {
		t.Fatal(err)
	}
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	stands := func() coord.EmailStop {
		t.Helper()
		stop, _, err := a.backends.Fleet.EmailStop(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return stop
	}
	for _, running := range b.core.Load().log.running() {
		if running.spec.Name != stream && running.runner.LostRead() != nil {
			answersBeside(t, b, n.aged.Node.ID, running.spec.Name)
		}
	}
	if stop := stands(); stop.By != "" {
		t.Fatalf("an answer about another log stops email: %+v", stop)
	}
	if done := failsToAnswer(t, b, stream); !done.EmailStopped || done.EmailStoppedAlready || stands().By != reanchorStopsAs {
		t.Fatalf("an answer that failed says %+v, with the stop %+v; want email stopped before it", done, stands())
	}
	first := stands()
	view, err := b.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	done, err := b.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	if err != nil || done.Case != statelog.ReanchorServed || !done.EmailStopped || !done.EmailStoppedAlready {
		t.Fatalf("the answer = %+v (%v), want case %s and that email was stopped already", done, err, statelog.ReanchorServed)
	}
	if stop := stands(); !strings.HasPrefix(stop.Reason, first.Reason) || !stop.At.Equal(first.At) {
		t.Errorf("the stop stands as %+v, want it as the first answer left it, %+v", stop, first)
	}
	servesEveryLog(t, "the node", b)
	servesEveryLog(t, "the other node, afterwards,", a)
}

// AN EVICTION GAVE THE NODE'S ROWS UP, so what they had read is given up with them: it takes the chosen node's snapshot
// over them, is taken back, and asks nothing, not after another start either. The snapshot is from before the eviction, so
// at first the log alone says it.
//
// Mutations: ask all the same; judge by the rows' word alone; keep the word in the own database; say nothing of it in the
// eviction's answer, or say it of a log that holds all the node had read.
func TestANodeThatWasEvictedComesBackAndAsksNothing(t *testing.T) {
	t.Parallel()
	identity := iamdomain.Domain{}.Stream().Name
	n, a, chosen := oneChosen(t)
	n.readEarlier(t, a, iamdomain.Domain{}, time.Minute)
	offersItsRows(t, a)
	res, err := a.core.Load().gate.Evict(t.Context(), GateRequest{Node: n.node.Node.ID, Force: true,
		OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("the eviction = %+v (%v), want every log to hold it", res, err)
	}
	givesUpWhatIsGone(t, a, n.node.Node.ID, res)

	b, back := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	takesTheRowsOf(t, b, a)
	asksNothing(t, b)
	known, err := statelog.ReadTo(t.Context(), b.core.Load().log.db)
	if err != nil || known[identity].GivenUp.Seq == 0 {
		t.Fatalf("its own database says %+v of the identity log (%v), want what was given up", known[identity], err)
	}
	if res, err := a.core.Load().gate.Readmit(t.Context(), GateRequest{Node: n.node.Node.ID,
		OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("the readmission = %+v (%v), want every log to hold it", res, err)
	}
	servesEveryLog(t, "the node, taken back,", b)
	servesEveryLog(t, "the chosen node", a)
	if now := generations(a); !maps.Equal(now, chosen) {
		t.Fatalf("the chosen node stands at %v, want %v as before", now, chosen)
	}
	stopNode(b, back)
	b, _ = bootPresent(t, &n.node, n.cfg)
	asksNothing(t, b)
	servesEveryLog(t, "the node, started again,", b)
}

// WHAT A NODE GAVE UP OF ONE LOG ANSWERS FOR NO OTHER AS IT STARTS, wherever that one stands in the list. Both its databases
// are gone and its row can't be read, so nobody can say what it had read, but of the one log that a snapshot of its names: what
// that lost was given up with the node's eviction. It asks about every other log that holds a record. The one it gives up is
// THE FIRST IN THE LIST, so that all the others are judged after it.
//
// Mutation: have what a log gives up count for the logs after it.
func TestWhatOneLogGivesUpAtAStartAnswersNoOther(t *testing.T) {
	t.Parallel()
	gone := registeredDomains()[0]
	n := readsPastACopy(t)
	n.brokerBack(t)
	n.together(t)
	n.manifestsSay(t, gone, func(at *statelog.DomainPosition) { at.Holds.StoredAt = at.Holds.StoredAt.Add(-time.Minute) })
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	res, err := a.core.Load().gate.Evict(t.Context(), GateRequest{Node: n.node.Node.ID, Force: true,
		OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() || len(res.Domains) < 2 {
		t.Fatalf("the eviction = %+v (%v), want every log to hold it", res, err)
	}

	n.drops(t, true)
	SeedStore(t, &n.node)
	b, _ := bootNodeWith(t, &n.node, n.cfg, func(back *Backends) {
		claimPresences(t, back.Coord, map[string][]string{n.node.Node.ID: {"data"}})
		unreadRow(t, back, n.node.Node.ID, false)
	})
	s := b.core.Load().log
	for _, d := range res.Domains {
		running := s.Domain(d.Domain)
		lost := running.runner.LostRead()
		if d.Domain == gone.Name() {
			if own := s.ownRead(running.spec.Name); lost != nil || own.GivenUp.Seq == 0 {
				t.Errorf("the node asks about %+v on %s, and gave up %+v, want what its snapshot names given up", lost, d.Domain, own.GivenUp)
			}
			continue
		}
		if lost == nil || lost.Unread == "" || lost.By != statelog.WitnessRegister {
			t.Errorf("the node asks about %+v on %s, want the question over its row: nobody can say what it had read there", lost, d.Domain)
		}
	}
}

// evictedAt is when the log took e's eviction of node, forced, which every log holds.
func evictedAt(t *testing.T, e *Engine, node, op string, on statelog.Domain) time.Time {
	t.Helper()
	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: node, Force: true,
		OpID: statelog.NewOpID(time.Now(), op), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("the eviction of %s = %+v (%v), want every log to hold it", node, res, err)
	}
	i := slices.IndexFunc(res.Domains, func(d DomainGate) bool { return d.Domain == on.Name() })
	_, _, at, held, err := e.core.Load().log.Domain(on.Name()).log.At(t.Context(), res.Domains[i].Position.Seq)
	if err != nil || !held {
		t.Fatalf("the eviction of %s at %s can't be read: %v, %v", node, res.Domains[i].Position, held, err)
	}
	return at
}

// readsJustBefore has the stopped node have read domain's log so shortly before the instant at that an eviction then doesn't
// give it up, by a millisecond.
func (n *lostRead) readsJustBefore(t *testing.T, domain statelog.Domain, at time.Time) {
	t.Helper()
	read := n.keptEarlier(t, domain, 0).Stood.StoredAt
	n.keptEarlier(t, domain, read.Sub(at.Add(time.Millisecond-statelog.EvictionRoom))) //fixedwait:stated instants of the model's clock
}

// asksEvicted waits until node, e, asks about domain's log as one that stands evicted, and answers with its refusal.
func asksEvicted(t *testing.T, e *Engine, node string, domain statelog.Domain, servedBy ...string) string {
	t.Helper()
	runner := e.core.Load().log.Domain(domain.Name()).runner
	waitUntil(t, 20*time.Second, "the node to ask as an evicted one", func() bool {
		e.core.Load().log.publishPositions(t.Context())
		lost := runner.LostRead()
		return lost != nil && lost.Evicted == node && slices.Equal(lost.ServedBy, servedBy)
	})
	return runner.StreamIdentity().Error()
}

// AN EVICTION THAT CAME WITHIN TEN SECONDS of what the node had read doesn't give that up, so the node asks on once it has
// the rows of one that serves the log, in the same generation. ITS OWN ANSWER WORKS THERE as on any node, since that opens
// no generation, and so does another eviction. Readmitted, it is told all that a node that counts is told.
//
// Mutations: refuse its answer for the eviction; have the second one not answer either; tell it to put a database back;
// have the eviction stand once it is undone.
func TestAnEvictionTooSoonAfterAReadIsStillAskedAbout(t *testing.T) {
	t.Parallel()
	identity := iamdomain.Domain{}
	for name, tc := range map[string]struct{ evicts, readmits bool }{
		"evicted once more": {evicts: true}, "answered on it": {}, "readmitted before that": {readmits: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n, a, _ := oneChosen(t)
			node := n.node.Node.ID
			n.readsJustBefore(t, identity, evictedAt(t, a, node, "first", identity))
			offersItsRows(t, a)
			b, back := bootPresent(t, &n.node, n.cfg)
			quietRetention(t, b)
			takesTheRowsOf(t, b, a)
			const first, whole = "readmit this node first", "put it back, keep the present one, and re-anchor there"
			said := asksEvicted(t, b, node, identity, n.aged.Node.ID)
			if !strings.Contains(said, "`-discard`") || !strings.Contains(said, first) || strings.Contains(said, whole) {
				t.Fatalf("it is refused with %q, want its own answer, and a readmission before an older database", said)
			}
			readmit := func() {
				t.Helper()
				if res, err := a.core.Load().gate.Readmit(t.Context(), GateRequest{Node: node,
					OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator}); err != nil || !res.Complete() {
					t.Fatalf("the readmission = %+v (%v), want every log to hold it", res, err)
				}
			}
			runner := b.core.Load().log.Domain(identity.Name()).runner
			if tc.readmits {
				readmit()
				waitUntil(t, 20*time.Second, "it to ask as one that counts", func() bool {
					b.core.Load().log.publishPositions(t.Context())
					lost := runner.LostRead()
					return lost != nil && lost.Evicted == "" && len(lost.ServedBy) > 0
				})
				if said = runner.StreamIdentity().Error(); strings.Contains(said, first) || !strings.Contains(said, whole) {
					t.Fatalf("readmitted, it is refused with %q, want the whole way", said)
				}
			}
			view, err := b.ReanchorStatus(t.Context(), identity.Stream().Name)
			if err != nil {
				t.Fatal(err)
			}
			_, err = b.Reanchor(t.Context(), ReanchorRequest{Stream: identity.Stream().Name, By: reanchorOperator,
				Confirm: statelog.ConfirmationOf(view.CreatedAt)})
			if told, _ := statelog.Tell(err); !strings.Contains(told, "serves the log as it is") ||
				strings.Contains(told, first) == tc.readmits || strings.Contains(told, whole) != tc.readmits {
				t.Fatalf("with no flag its reanchor says %q (%v), want what the refusal says", told, err)
			}
			if tc.evicts {
				evictedAt(t, a, node, "second", identity)
			} else if done, err := answersWith(t, b, identity.Stream().Name, false); err != nil || done.Case != statelog.ReanchorServed {
				t.Fatalf("its own answer = %+v (%v), want case %s", done, err, statelog.ReanchorServed)
			}
			waitUntil(t, 20*time.Second, "the question to end", func() bool {
				b.core.Load().log.publishPositions(t.Context())
				return runner.LostRead() == nil
			})
			if !tc.readmits {
				readmit()
			}
			servesEveryLog(t, "the node, taken back,", b)
			stopNode(b, back)
			b, _ = bootPresent(t, &n.node, n.cfg)
			asksNothing(t, b)
			servesEveryLog(t, "the node, started again,", b)
		})
	}
}

// WHILE NOBODY SERVES THE LOG an evicted node's own answer would open a generation, which it is refused. The refusal names
// what works instead, as printed: another eviction, or a readmission, after which it asks as a node that counts.
//
// Mutations: name its own answer; have the second eviction not answer either; have the eviction stand once it is undone.
func TestAnEvictedNodeBesideOneThatAsksIsEvictedOnceMore(t *testing.T) {
	t.Parallel()
	identity := iamdomain.Domain{}
	for name, evicts := range map[string]bool{"evicted once more": true, "readmitted": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := readsPastACopy(t, "read-before-the-restore")
			n.brokerBack(t)
			n.together(t)
			n.keptEarlier(t, worklet.Domain{}, time.Hour) // which the first eviction gives up
			away := *n
			away.node = n.twin(t)
			node := away.node.Node.ID
			n.drops(t, false)
			n.removes(t, store.ReplicatedPath(away.node.Store.Path, away.node.Store.ReplicatedPath))
			a, _ := bootPresent(t, &n.node, n.cfg)
			quietRetention(t, a)
			away.readsJustBefore(t, identity, evictedAt(t, a, node, "first", identity))
			b, back := bootPresent(t, &away.node, n.cfg)
			quietRetention(t, b)
			said := asksEvicted(t, b, node, identity)
			if done, err := answersWith(t, b, identity.Stream().Name, true); err == nil {
				t.Fatalf("evicted, it goes on in a generation of its own: %+v", done)
			}
			asks := func() *statelog.LostRead {
				b.core.Load().log.publishPositions(t.Context())
				return b.core.Load().log.Domain(identity.Name()).runner.LostRead()
			}
			verb := map[bool]string{true: "evict", false: "readmit"}[evicts]
			named := regexp.MustCompile("`crewlet retention " + verb + " (\\S+) -confirm (\\S+?)( -force)?`").FindStringSubmatch(said)
			if named == nil || named[1] != named[2] || (named[3] != "") != evicts {
				t.Fatalf("it is refused with %q, want the command to %s it", said, verb)
			}
			if !evicts {
				if res, err := a.core.Load().gate.Readmit(t.Context(), GateRequest{Node: named[1],
					OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator}); err != nil || !res.Complete() {
					t.Fatalf("the readmission = %+v (%v), want every log to hold it", res, err)
				}
				waitUntil(t, 20*time.Second, "it to ask as one that counts", func() bool {
					lost := asks()
					return lost != nil && lost.Evicted == ""
				})
				return
			}
			evictedAt(t, a, named[1], "second", identity)
			waitUntil(t, 20*time.Second, "the question to end", func() bool { return asks() == nil })
			stopNode(b, back)
			b, _ = bootPresent(t, &away.node, n.cfg)
			asksNothing(t, b)
		})
	}
}

// twin is another node with everything this one has on its disk, which had read as far.
func (n *lostRead) twin(t *testing.T) config.Bootstrap {
	t.Helper()
	other := n.node
	other.Node.ID, other.Store.Path = "node-other", filepath.Join(t.TempDir(), "other", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(other.Store.Path), os.DirFS(filepath.Dir(n.node.Store.Path))); err != nil {
		t.Fatal(err)
	}
	return other
}

// givesUpWhatIsGone holds the answer of an eviction of node, asked of e, to node's row: on each log that lacks the record
// the row names, and on no other, it names that record. The identity log is one.
func givesUpWhatIsGone(t *testing.T, e *Engine, node string, res GateResult) {
	t.Helper()
	if res.ReadKnown == nil || res.ReadKnown.Unread || res.ReadKnown.Report.IsZero() {
		t.Errorf("the eviction goes by the report %+v, want the one that %s wrote", res.ReadKnown, node)
	}
	s := e.core.Load().log
	rows, _, err := s.fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stands := map[string]coord.DomainPosition{}
	for _, row := range rows {
		if row.NodeID == node {
			stands = row.Domains
		}
	}
	for _, d := range res.Domains {
		stood := stands[d.Domain].Stood
		on := s.Domain(d.Domain).log
		held, err := statelog.HoldsRecord(t.Context(), on, stood.Seq, stood.StoredAt)
		if err != nil {
			t.Fatal(err)
		}
		if gone := stood.Seq > 0 && !held; gone != (d.GivesUp != nil) || gone && d.GivesUp.Seq != stood.Seq {
			t.Errorf("the eviction gives up %v on %s, whose log holds what the node had read, %+v: %v", d.GivesUp, d.Domain,
				stood, held)
		}
		if d.Domain == (iamdomain.Domain{}).Name() && d.GivesUp == nil {
			t.Error("the eviction names nothing on the identity log, which lacks what only this node had read")
		}
	}
}

// AN EVICTION NAMES ONLY WHAT THE LOG LOST: not a record it holds, nor one that a trim took, which nobody lost.
//
// Mutations: name each record that isn't on the log; judge it by its number; pass over one of a deleted log; answer a report
// where there is none.
func TestAnEvictionNamesOnlyWhatTheLogLost(t *testing.T) {
	t.Parallel()
	n := beforeACopy(t)
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	tracker := s.Domain(worklet.Domain{}.Name())
	for i := range 4 {
		retitle(t, e, fmt.Sprintf("op-%d", i), "t-1", fmt.Sprintf("written %d", i))
	}
	at := tracker.runner.Committed().Seq
	live, stored := tracker.runner.KeyedTo(), func(seq uint64) time.Time {
		_, _, stored, ok, err := tracker.log.At(t.Context(), seq)
		if err != nil || !ok {
			t.Fatalf("the record at %d: %v (%v)", seq, ok, err)
		}
		return stored
	}
	first, last := stored(1), stored(at)
	stream, err := jetStreamOn(t, back).Stream(t.Context(), tracker.spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(t.Context(), natsjs.WithPurgeSequence(3)); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		stood coord.StoodIn
		gone  bool
	}{
		"it had read nothing":        {},
		"the log holds it":           {coord.StoodIn{StreamCreatedAt: live, Seq: at, StoredAt: last}, false},
		"the log holds another":      {coord.StoodIn{StreamCreatedAt: live, Seq: at, StoredAt: last.Add(-time.Minute)}, true},
		"it is past the log's end":   {coord.StoodIn{StreamCreatedAt: live, Seq: at + 9, StoredAt: last}, true},
		"a trim took it":             {coord.StoodIn{StreamCreatedAt: live, Seq: 1, StoredAt: first}, false},
		"it is of a log now deleted": {coord.StoodIn{StreamCreatedAt: live.Add(-time.Hour), Seq: 1, StoredAt: first}, true},
	} {
		if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-gone",
			Domains: map[string]coord.DomainPosition{tracker.domain.Name(): {StreamCreatedAt: live, Seq: 1, Stood: c.stood}}}); err != nil {
			t.Fatal(err)
		}
		past, report, err := s.readPast(t.Context(), "node-gone")
		if read, gone := past[tracker.domain.Name()]; err != nil || report.IsZero() || gone != c.gone ||
			gone && read.Seq != c.stood.Seq || len(past) > 1 {
			t.Errorf("where %s its eviction gives up %+v by a report of %s (%v), want something: %v", name, past, report, err, c.gone)
		}
		// Its removal says the same, unless an eviction gave that up before.
		rows, _, err := s.fleet.ReadablePositions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var want []words.Said
		if c.gone {
			want = []words.Said{words.Said(fmt.Sprintf("%s up to record %d of generation 0", tracker.spec.Name, c.stood.Seq))}
		}
		gone := logEvictions{tracker.domain.Name(): {"node-gone": true}}
		if more := s.ReadMore(t.Context(), rows, logEvictions{}, []string{"node-gone"}); len(more) != 1 || !slices.Equal(more["node-gone"].logs, want) ||
			more["node-gone"].unread != nil {
			t.Errorf("where %s its removal is told %+v, want %v", name, more, want)
		}
		if more := s.ReadMore(t.Context(), rows, gone, []string{"node-gone"}); len(more["node-gone"].logs) > 0 || more["node-gone"].unread != nil {
			t.Errorf("where %s, and an eviction gave it up, its removal is told %+v", name, more)
		}
		if loses, what := losesOnceDown(t, e, "node-gone"); (loses == coord.LosesCopies) != c.gone || (len(what) > 0) != c.gone {
			t.Errorf("where %s its removal, once it is down, loses %q: %q, want something: %v", name, loses, what, c.gone)
		}
	}
	// One that never had the company's data has nothing to lose, though the fleet knows it by another record.
	if err := s.fleet.PutCaptureStamp(t.Context(), coord.CaptureStampRecord{NodeID: "node-seats", CaptureStampVersion: 1}); err != nil {
		t.Fatal(err)
	}
	if loses, what := losesOnceDown(t, e, "node-seats"); loses != "" || len(what) > 0 {
		t.Errorf("the removal of a node without the company's data loses %q: %q", loses, what)
	}
	// NO ROW IS NO WORD, never that nothing was read.
	if past, report, err := s.readPast(t.Context(), "node-unheard-of"); err != nil || !report.IsZero() || len(past) > 0 {
		t.Errorf("a node with no row had read %+v by a report of %s (%v), want no report", past, report, err)
	}
}

// WHAT A REANCHOR DECIDED IS NAMED TO NOBODY AGAIN, by the eviction or the removal of a node from before it: whoever opened
// the generation asked about it then, and nothing answers it now. That node is told the same of itself. What was read in the
// generation that is open, or in a later one, is named, and so is what it had read of a log that nobody re-anchored.
//
// Mutations: name what stood in an earlier generation; pass over what stood in this one; judge by this node's rows alone;
// name what was read of the log before this one; pass over what a row said that can't be read since.
func TestWhatAReanchorDecidedIsNamedToNobodyAgain(t *testing.T) {
	t.Parallel()
	n, a, _ := oneChosen(t)
	s := a.core.Load().log
	tracker := s.Domain(worklet.Domain{}.Name())
	live, end := tracker.runner.KeyedTo(), tracker.runner.Committed().Seq
	// IT ASKS, and its row names no record that is missing: that it asks is enough.
	//
	// Mutations: go by what the row names alone; take one that asks nothing for one that does.
	for name, stood := range map[string]coord.StoodIn{
		"nobody can say how far":            {},
		"a record that the log still holds": {StreamCreatedAt: live, Generation: 1, Seq: end, StoredAt: tracker.runner.Stance().StoredAt},
	} {
		for _, asks := range []bool{true, false} {
			more := s.ReadMore(t.Context(), []coord.NodePositions{{NodeID: "node-asks", Domains: map[string]coord.DomainPosition{tracker.domain.Name(): {
				StreamCreatedAt: live, Generation: 1, Seq: end, Stood: stood, Asks: &asks}}}}, logEvictions{}, []string{"node-asks"})["node-asks"]
			want := ""
			if asks {
				want = "it asks what becomes of what it had read of " + tracker.spec.Name
			}
			if said := more.clause(1); more.unread != nil || said != want {
				t.Errorf("%s, asking %v: its removal says %q (%v), want %q", name, asks, said, more.unread, want)
			}
		}
	}
	// WITH NO BEAT MEANWHILE: one that read the row "in a later one" would believe it and stop the tracker there, as it
	// should, and what was read in the generation before would be named to nobody.
	letGo := holdHeartbeat(t, s)
	for name, c := range map[string]struct {
		created    time.Time
		generation uint32
		named      bool
	}{
		"before the reanchor":           {live, 0, false},
		"on a log before this one":      {live.Add(-time.Hour), 0, false},
		"in the generation that's open": {live, 1, true},
		"in a later one":                {live, 2, true},
	} {
		stood := coord.StoodIn{StreamCreatedAt: c.created, Generation: c.generation, Seq: end + 9, StoredAt: live.Add(time.Minute)}
		if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-gone", Domains: map[string]coord.DomainPosition{
			tracker.domain.Name(): {StreamCreatedAt: c.created, Generation: c.generation, Seq: 1, Stood: stood}}}); err != nil {
			t.Fatal(err)
		}
		past, _, err := s.readPast(t.Context(), "node-gone")
		if _, named := past[tracker.domain.Name()]; err != nil || named != c.named {
			t.Errorf("what it had read %s: its eviction gives up %+v (%v), want it named: %v", name, past, err, c.named)
		}
		if loses, what := losesOnceDown(t, a, "node-gone"); (loses == coord.LosesCopies) != c.named {
			t.Errorf("what it had read %s: its removal loses %q: %q, want it named: %v", name, loses, what, c.named)
		}
		// THE SAME ONCE THAT ROW CAN'T BE READ, by what it last said.
		if _, err := s.readRegister(t.Context()); err != nil {
			t.Fatal(err)
		}
		unreadRow(t, a.backends, "node-gone", false)
		if loses, what := losesOnceDown(t, a, "node-gone"); (loses == coord.LosesCopies) != c.named {
			t.Errorf("what it had read %s, by a row gone bad since: its removal loses %q: %q, want it named: %v", name, loses, what, c.named)
		}
	}
	// Its row says nothing of any log to the beats from here on.
	if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-gone"}); err != nil {
		t.Fatal(err)
	}
	letGo()
	// THE OTHER NODE RUNS ON ITS ROWS FROM BEFORE, which hold what no log does.
	b, _ := bootPresent(t, &n.node, n.cfg)
	bs := b.core.Load().log
	waitUntil(t, 30*time.Second, "the node to find its tracker re-anchored", func() bool {
		bs.publishPositions(t.Context())
		return errors.Is(bs.Domain(worklet.Domain{}.Name()).runner.StreamIdentity(), statelog.ErrGenerationPassed)
	})
	rows, _, err := s.fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, judge := range []*Engine{a, b} {
		more := judge.readMoreOf(t.Context(), rows, []string{b.id})[b.id]
		if said := more.clause(len(more.logs)); more.unread != nil || strings.Contains(said, tracker.spec.Name+" ") ||
			!strings.Contains(said, iamdomain.Domain{}.Stream().Name+" up to record ") {
			t.Errorf("%s says of the removal of %s: %q (%v), want the identity log alone, which nobody re-anchored", judge.id, b.id,
				said, more.unread)
		}
	}
}

// losesOnceDown is what the company loses by the removal of node, which is down, as e judges it: by which word it goes all
// the same, "" where it needs none.
func losesOnceDown(t *testing.T, e *Engine, node string) (coord.RemovalLoss, []words.Said) {
	t.Helper()
	fleet, err := e.fleetSight(t.Context())
	if err == nil {
		err = e.copiesOn(t.Context(), fleet, node)
	}
	if err != nil {
		t.Fatal(err)
	}
	n := fleet.of(node, nil)
	if n.there() || !n.heardOf() {
		t.Fatalf("%s runs: %v, and was heard of: %v, want one that is down", node, n.there(), n.heardOf())
	}
	loss, what, _ := n.loses(coord.NodeRemoval{Node: node}, map[string]bool{node: true})
	return loss, what
}

// WHAT A NODE READ AFTER IT WAS EVICTED NOBODY GAVE UP: it was taken back since, or read on as an evicted node does. So it
// asks about that, and about what nobody can name.
//
// Mutations: take any eviction for the decision; take another node's; have one stand that was undone.
func TestAnEvictionGivesUpOnlyWhatWasReadBeforeIt(t *testing.T) {
	t.Parallel()
	n := beforeACopy(t)
	e, _ := bootNode(t, &n.node, n.cfg)
	s, tracker := e.core.Load().log, e.core.Load().log.Domain(worklet.Domain{}.Name())
	judged := func(lost statelog.LostRead) (gone, stands bool) {
		t.Helper()
		gone, stands, err := s.gaveUpByEviction(t.Context(), tracker.domain, tracker.log, &lost)
		if err != nil {
			t.Fatal(err)
		}
		return gone, stands
	}
	gives := func(lost statelog.LostRead) bool {
		t.Helper()
		gone, _ := judged(lost)
		return gone
	}
	before := statelog.LostRead{Read: statelog.HeldRecord{Seq: 9, StoredAt: time.Now().Add(-time.Hour)}}
	after := statelog.LostRead{Read: statelog.HeldRecord{Seq: 9, StoredAt: time.Now().Add(time.Hour)}}
	appendEviction(t, tracker, "op-evict-other", "node-other")
	waitApplied(t, tracker)
	if gone, stands := judged(before); gone || stands {
		t.Fatalf("another node's eviction gives up what this one had read: %v, and has it stand evicted: %v", gone, stands)
	}
	appendEviction(t, tracker, "op-evict", n.node.Node.ID)
	waitApplied(t, tracker)
	if gone, stands := judged(after); gone || !stands {
		t.Fatalf("evicted, it gives up what it read since: %v, and it stands evicted: %v; want the second alone", gone, stands)
	}
	appendReadmission(t, tracker, "op-back", n.node.Node.ID)
	waitApplied(t, tracker)
	if _, stands := judged(after); stands {
		t.Fatal("taken back, it still stands evicted")
	}
	if !gives(before) || gives(after) || gives(statelog.LostRead{Unread: "unexpected end"}) || gives(statelog.LostRead{}) {
		t.Fatalf("it gives up what was read before: %v, after: %v, what can't be named: %v and %v; want the first alone",
			gives(before), gives(after), gives(statelog.LostRead{Unread: "unexpected end"}), gives(statelog.LostRead{}))
	}
}

// A HEALTHY NODE THAT IS ONLY STOPPED IS STARTED FIRST: opened past it, a new generation would keep it from its own log
// once it is back. The verb names it, and beside it once it runs opens nothing.
//
// Mutations: open the generation where nobody runs who serves the log, while this node's rows hold nothing of it yet, or on
// a log that never held a record.
func TestAHealthyNodeThatIsStoppedIsStartedFirst(t *testing.T) {
	t.Parallel()
	n := readsPastACopy(t, "only-this-node-read")
	other := n.aged.Node.ID
	n.brokerBack(t)
	n.together(t)
	a, back := bootPresent(t, &n.aged, n.cfg)
	servesEveryLog(t, "the other node", a)
	stood := generations(a)
	leaves(t, back, other)
	stopNode(a, back)

	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	tracker := b.core.Load().log.Domain(worklet.Domain{}.Name())
	waitApplied(t, tracker)
	named := func(running *runningLog, which statelog.ReanchorCase, holds bool) {
		t.Helper()
		stream := running.spec.Name
		ends, err := running.log.Stats(t.Context())
		if err != nil || (ends.LastSeq > 0) != holds {
			t.Fatalf("%s ends at %d (%v), want records on it: %v", stream, ends.LastSeq, err, holds)
		}
		view, err := b.ReanchorStatus(t.Context(), stream)
		if err != nil || view.Case != which || !strings.Contains(view.Forcing, other) {
			t.Fatalf("the status says %+v (%v), want case %s and %s named", view, err, which, other)
		}
		_, err = b.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
			Confirm: statelog.ConfirmationOf(view.CreatedAt)})
		if said, _ := statelog.Tell(err); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.HasPrefix(said, `"node-a" and "`+other+`" aren't running, `) {
			t.Fatalf("with the flag it says %q (%v) in case %s, want both stopped nodes named first", said, err, which)
		}
		if now, err := running.log.Stats(t.Context()); err != nil || now.LastSeq != ends.LastSeq {
			t.Fatalf("a refused answer left %s ending at %d (%v), and before it at %d", stream, now.LastSeq, err, ends.LastSeq)
		}
	}
	// So may the first node of all, which never came back from the restore: its last row is from before its first record.
	named(tracker, statelog.ReanchorLost, true)
	goesOn := beforeItsFirstRecord(t, b, tracker)
	named(tracker, statelog.ReanchorRecreated, true)
	goesOn()
	named(b.core.Load().log.Domain(iamdomain.Domain{}.Name()), statelog.ReanchorRecreated, false)

	a, _ = bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node, back,", a)
	for _, running := range b.core.Load().log.running() {
		if running.runner.LostRead() != nil {
			b.core.Load().log.publishPositions(t.Context())
			answersBeside(t, b, other, running.spec.Name)
		}
	}
	servesEveryLog(t, "the node", b)
	servesEveryLog(t, "the other node, afterwards,", a)
	if now := generations(a); !maps.Equal(now, stood) {
		t.Fatalf("the other node stands at %v, want %v as before it stopped", now, stood)
	}
}

// PAST A NODE THAT HAD READ MORE, an empty log is written on once what the refusals name is done, one after the other, and
// not before: whose rows hold a record that the log lost stops every write of it. While another node serves the log the
// force flag opens nothing and lifts nothing, so it is offered only where nobody does, and its answer names whose rows are
// still to be given up. One that may serve it and is stopped is started first; where it is gone for good, the flag goes on.
//
// Mutations: offer the flag beside who serves; open a generation with it there; leave out whose rows the writes wait on;
// leave the stopped one out because of the third one's rows.
func TestPastAThirdNodeALogIsWrittenOnceItsRowsAreGivenUp(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]pastAThird{
		"evicted":                                 {},
		"its rows moved aside":                    {aside: true},
		"forced, and evicted after":               {forced: true},
		"who serves it is stopped":                {stopped: true},
		"who served it is gone for good, evicted": {gone: true},
		"who served it is gone for good, forced":  {gone: true, forced: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.goesOn(t)
		})
	}
}

// WHERE THE THIRD NODE HAD ONLY READ THAT, and its rows are gone, nothing holds up a write to the log. So the force flag is
// offered beside who serves it, writes follow at once, and nobody's loss goes unsaid: that node asks for itself when it is
// back, naming the record that was given up here.
//
// Mutations: refuse the flag there; name that node as one the writes wait on; take what it had read for given up.
func TestPastANodeThatOnlyReadTheLogIsWrittenAtOnce(t *testing.T) {
	t.Parallel()
	stream, identity := iamdomain.Domain{}.Stream().Name, iamdomain.Domain{}.Name()
	n := readsPastACopy(t, "read-before-the-restore")
	third := n.node
	third.Node.ID, third.Store.Path = "node-away", filepath.Join(t.TempDir(), "away", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(third.Store.Path), os.DirFS(filepath.Dir(n.node.Store.Path))); err != nil {
		t.Fatal(err)
	}
	// IT READ ONE RECORD MORE than the node that answers, whose own question names less.
	e, back := bootNode(t, &third, n.cfg)
	waitUntil(t, 20*time.Second, "the third node to admit seats", hydrated(t, e))
	writesIdentity(t, e, "read-by-the-third-alone")
	e.core.Load().log.publishPositions(t.Context())
	stopNode(e, back)
	n.brokerBack(t)
	n.together(t)
	third.Stream, third.Coordination = n.node.Stream, n.node.Coordination
	n.removes(t, store.ReplicatedPath(third.Store.Path, third.Store.ReplicatedPath))
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	stood := generations(a)
	e, back = bootPresent(t, &third, n.cfg)
	quietRetention(t, e)
	var had *statelog.LostRead
	waitUntil(t, 20*time.Second, "the third node to ask", func() bool {
		publishAll(t, []*Engine{a, e})
		had = e.core.Load().log.Domain(identity).runner.LostRead()
		return had != nil
	})
	leaves(t, back, third.Node.ID)
	stopNode(e, back)

	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	said := ""
	waitUntil(t, 20*time.Second, "the refusal to say what the third node had read", func() bool {
		publishAll(t, []*Engine{a, b})
		_, err := answersWith(t, b, stream, false)
		said, _ = statelog.Tell(err)
		return strings.Contains(said, third.Node.ID) && strings.Contains(said, "with the force flag")
	})
	done, err := answersWith(t, b, stream, true)
	if err != nil || done.Case != statelog.ReanchorServed || done.Generation != 0 || len(done.WritesWaitOn) > 0 {
		t.Fatalf("the force flag, which it offers (%s), = %+v (%v), want case %s with nothing the writes wait on", said, done, err,
			statelog.ReanchorServed)
	}
	writesIdentity(t, a, "right-after-the-flag")
	writesIdentity(t, b, "and-from-who-answered")

	e, _ = bootPresent(t, &third, n.cfg)
	quietRetention(t, e)
	waitUntil(t, 20*time.Second, "the third node, back, to name what it had read", func() bool {
		publishAll(t, []*Engine{a, b, e})
		lost := e.core.Load().log.Domain(identity).runner.LostRead()
		view, err := e.ReanchorStatus(t.Context(), stream)
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator,
			Confirm: statelog.ConfirmationOf(view.CreatedAt)})
		said, _ = statelog.Tell(err)
		return lost != nil && len(lost.ServedBy) > 0 && strings.Contains(said, had.Read.String())
	})
	nodes := []*Engine{a, b, e}
	answeredBeside(t, nodes)
	for i, node := range nodes {
		writesIdentity(t, node, fmt.Sprintf("afterwards-on-%d", i))
		servesEveryLog(t, fmt.Sprintf("node %d, afterwards,", i), node)
	}
	if now := generations(a); !maps.Equal(now, stood) {
		t.Fatalf("the node that served stands at %v, want %v as before", now, stood)
	}
}

// WHOM THE ANSWER NAMES IS WHOM THE WRITES ARE REFUSED FOR, on the node that serves the log: by the third node's row and
// the log alone, whether the one that asks has read the log to its end or holds nothing of it yet.
//
// Mutations: decide it on the asking node by its own rows; on the serving one by another rule.
func TestTheAnswerNamesWhomTheWritesWaitOn(t *testing.T) {
	t.Parallel()
	for name, rowless := range map[string]bool{"its rows are read to the end": false, "it has none yet, and the log was trimmed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tracker, ctx := worklet.Domain{}, t.Context()
			n := readsPastACopy(t)
			n.brokerBack(t)
			n.together(t)
			a, _ := bootPresent(t, &n.aged, n.cfg)
			quietRetention(t, a)
			servesEveryLog(t, "the other node", a)
			for i := range 6 {
				retitle(t, a, fmt.Sprintf("op-since-%d", i), "t-1", fmt.Sprintf("since %d", i))
			}
			n.drops(t, false)
			b, _ := bootPresent(t, &n.node, n.cfg)
			quietRetention(t, b)
			s, asks := a.core.Load().log, b.core.Load().log.Domain(tracker.Name())
			serves := s.Domain(tracker.Name())
			waitUntil(t, 20*time.Second, "the node to ask beside the one that serves", func() bool {
				publishAll(t, []*Engine{a, b})
				return asks.runner.LostRead() != nil && len(asks.runner.LostRead().ServedBy) > 0
			})
			stats, err := serves.log.Stats(ctx)
			if err != nil {
				t.Fatal(err)
			}
			end, at := stats.LastSeq, stats.LastSeq-4
			record := func(seq uint64) time.Time {
				_, _, stored, held, err := serves.log.At(ctx, seq)
				if err != nil || !held {
					t.Fatalf("the log at %d: %v (%v)", seq, held, err)
				}
				return stored
			}
			stored, last := record(at), record(end)
			if rowless {
				beforeItsFirstRecord(t, b, asks)
				trimsTo(t, s.fleet, serves, at+2)
			}
			own, found, err := s.fleet.PositionsOf(ctx, s.nodeID)
			if err != nil || !found {
				t.Fatalf("the serving node's row: %v (%v)", found, err)
			}
			for what, change := range map[string]func(p *coord.DomainPosition){
				"on the log":                       func(*coord.DomainPosition) {},
				"past its end":                     func(p *coord.DomainPosition) { p.Seq = end + 50 },
				"at another record":                func(p *coord.DomainPosition) { p.CheckpointStoredAt = stored.Add(-time.Hour) },
				"on the log, diverged by its word": func(p *coord.DomainPosition) { p.LogDiverged = true },
				"with no instant":                  func(p *coord.DomainPosition) { p.CheckpointStoredAt = time.Time{} },
				"past its end, on another log": func(p *coord.DomainPosition) {
					p.Seq, p.StreamCreatedAt = end+50, p.StreamCreatedAt.Add(-time.Hour)
				},
			} {
				// FIRST AT THE LOG'S END, which takes back what the row before was found to be.
				for _, stage := range []func(p *coord.DomainPosition){
					func(p *coord.DomainPosition) { p.Seq, p.CheckpointStoredAt = end, last }, change} {
					row := own
					row.NodeID, row.At, row.Domains = "node-gone", time.Now().UTC(), maps.Clone(own.Domains)
					p := row.Domains[tracker.Name()]
					p.Seq, p.CheckpointStoredAt, p.LogDiverged = at, stored, false
					stage(&p)
					p.AppliedThrough = p.Seq
					row.Domains[tracker.Name()] = p
					if err := s.fleet.PutPositions(ctx, row); err != nil {
						t.Fatal(err)
					}
					publishAll(t, []*Engine{a, a}) // a row that moved is asked about once it stood for a beat ([peerLooks])
				}
				in, err := b.reanchorInputs(ctx, asks)
				if err != nil {
					t.Fatal(err)
				}
				plan, err := statelog.PermitReanchor(in, statelog.ReanchorGuard{Discard: true, Force: true,
					Confirm: statelog.ConfirmationOf(in.StreamCreatedAt)})
				var waits []string
				if past := serves.runner.Truncation(); past != nil {
					waits = []string{past.Peer}
				}
				if err != nil || plan.Case != statelog.ReanchorServed || !slices.Equal(plan.WritesWaitOn, waits) {
					t.Errorf("a row %s: the answer is %s and names %v (%v), want whom the serving node refuses its writes for, %v", what,
						plan.Case, plan.WritesWaitOn, err, waits)
				}
			}
		})
	}
}

// A NODE THAT DOESN'T SAY YET WHETHER IT ASKS, as one that took a snapshot since its last heartbeat, is waited for: the
// answer opens nothing past it, and once it says that it asks nothing, the same answer goes on beside it.
//
// Mutation: take a row that doesn't say it for one that says that its node asks.
func TestANodeThatDoesNotSayYetIsWaitedFor(t *testing.T) {
	t.Parallel()
	stream := worklet.Domain{}.Stream().Name
	n := readsPastACopy(t)
	n.brokerBack(t)
	n.together(t)
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	stood := generations(a)
	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)

	s := a.core.Load().log
	s.recovering.Lock() // as while it takes its snapshot, so that no beat judges
	s.Domain(worklet.Domain{}.Name()).unjudged.Store(true)
	publishAll(t, []*Engine{a, b})
	done, err := answersWith(t, b, stream, false)
	s.recovering.Unlock()
	if said, _ := statelog.Tell(err); !errors.Is(err, statelog.ErrReanchorRefused) ||
		!strings.Contains(said, `"node-aged" runs, and its row doesn't say whether it asks`) {
		t.Fatalf("beside a node that doesn't say it yet, the answer is %+v, %q (%v), want it waited for", done, said, err)
	}
	waitUntil(t, 20*time.Second, "the same answer to go on beside the other node", func() bool {
		publishAll(t, []*Engine{a, b})
		done, err = answersWith(t, b, stream, false)
		return err == nil
	})
	if done.Case != statelog.ReanchorServed || !maps.Equal(generations(a), stood) {
		t.Fatalf("the answer is %+v, and the other node stands at %v, want case %s and %v as before", done, generations(a),
			statelog.ReanchorServed, stood)
	}
	servesEveryLog(t, "the other node, afterwards,", a)
}

// pastAThird is how the third node's rows are given up, and what became of the node that serves the log.
type pastAThird struct{ forced, aside, stopped, gone bool }

func (c pastAThird) goesOn(t *testing.T) {
	t.Helper()
	stream := iamdomain.Domain{}.Stream().Name
	n := readsPastACopy(t, "read-before-the-restore")
	n.brokerBack(t)
	n.together(t)
	third := n.node // which had read as far as the node that is asked
	third.Node.ID, third.Store.Path = "node-away", filepath.Join(t.TempDir(), "away", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(third.Store.Path), os.DirFS(filepath.Dir(n.node.Store.Path))); err != nil {
		t.Fatal(err)
	}
	a, aBack := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	stood := generations(a)
	e, back := bootNode(t, &third, n.cfg)
	e.core.Load().log.publishPositions(t.Context())
	stopNode(e, back)
	refusesWrites := func(when string) {
		t.Helper()
		a.core.Load().log.publishPositions(t.Context())
		if _, err := a.IAMWriter().InvalidateAll(t.Context(), statelog.NewOpID(time.Now(), when), when); !errors.Is(err, statelog.ErrLogTruncated) {
			t.Fatalf("%s, a write to the log = %v, want it refused over the third node's rows", when, err)
		}
	}
	refusesWrites("before-anything")
	if c.stopped || c.gone {
		leaves(t, aBack, n.aged.Node.ID)
		stopNode(a, aBack)
	}
	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)

	if c.stopped || c.gone {
		_, err := answersWith(t, b, stream, false)
		said, _ := statelog.Tell(err)
		for _, want := range []string{third.Node.ID, n.aged.Node.ID + "\" aren't running, and may serve", "FIRST", "with the force flag"} {
			if !strings.Contains(said, want) {
				t.Errorf("with who serves it stopped, the refusal leaves out %q: %q (%v)", want, said, err)
			}
		}
		if strings.Contains(said, "re-anchor on") {
			t.Errorf("it sends somebody to the node whose rows the log lost: %s", said)
		}
	}
	if c.gone {
		// EACH WAY THAT THE REFUSAL NAMES works from the one node that is left, which asks.
		for !c.forced {
			_, err := answersWith(t, b, stream, false)
			said, _ := statelog.Tell(err)
			node := regexp.MustCompile("crewlet retention evict ([a-z-]+) -confirm").FindStringSubmatch(said)
			if err == nil {
				break
			}
			if node == nil && strings.Contains(said, "evict <node>") {
				node = regexp.MustCompile(`"(node-[a-z]+)"`).FindStringSubmatch(said)
			}
			if node == nil {
				t.Fatalf("nobody is left to evict, and it is refused: %q (%v)", said, err)
			}
			if res, err := b.core.Load().gate.Evict(t.Context(), GateRequest{Node: node[1],
				OpID: statelog.NewOpID(time.Now(), "evict-"+node[1]), By: gateOperator}); err != nil || !res.Complete() {
				t.Fatalf("the eviction of %s, which the refusal names, = %+v (%v)", node[1], res, err)
			}
		}
		if c.forced {
			done, err := answersWith(t, b, stream, true)
			if err != nil || done.Case != statelog.ReanchorRecreated || done.Generation != 1 {
				t.Fatalf("where nobody serves it the force flag = %+v (%v), want the next generation opened", done, err)
			}
		}
		b.core.Load().log.publishPositions(t.Context())
		writesIdentity(t, b, "written-on-alone")
		return
	}
	if c.stopped {
		a, _ = bootPresent(t, &n.aged, n.cfg)
		quietRetention(t, a)
	}

	said := ""
	waitUntil(t, 20*time.Second, "the refusal to say who serves the log", func() bool {
		a.core.Load().log.publishPositions(t.Context())
		_, err := answersWith(t, b, stream, false)
		said, _ = statelog.Tell(err)
		return strings.Contains(said, n.aged.Node.ID+"\" serves "+stream)
	})
	for _, want := range []string{"evict \"" + third.Node.ID + "\" on " + n.aged.Node.ID, statelog.MoveAside, "no node can write to it until the rows of \"" + third.Node.ID} {
		if !strings.Contains(said, want) {
			t.Errorf("the refusal leaves out %q: %s", want, said)
		}
	}
	if strings.Contains(said, "force flag") || strings.Contains(said, "re-anchor") {
		t.Errorf("it sends somebody where no write follows: %s", said)
	}
	if c.forced {
		done, err := answersWith(t, b, stream, true)
		if err != nil || done.Case != statelog.ReanchorServed || done.Generation != 0 || !slices.Equal(done.WritesWaitOn, []string{third.Node.ID}) {
			t.Fatalf("with the force flag = %+v (%v), want case %s in the open generation, and what the writes wait on", done, err,
				statelog.ReanchorServed)
		}
		refusesWrites("after-the-flag")
	}
	nodes := []*Engine{a, b}
	if c.aside {
		n.removes(t, store.ReplicatedPath(third.Store.Path, third.Store.ReplicatedPath))
		e, _ = bootPresent(t, &third, n.cfg)
		quietRetention(t, e)
		nodes = append(nodes, e)
	} else {
		asBefore := keepsItsRow(t, a)
		if res, err := a.core.Load().gate.Evict(t.Context(), GateRequest{Node: third.Node.ID,
			OpID: statelog.NewOpID(time.Now(), "evict-away"), By: gateOperator}); err != nil || !res.Complete() {
			t.Fatalf("the eviction = %+v (%v), want every log to hold it", res, err)
		}
		if !c.forced {
			answersAtOnce(t, b, asBefore)
		}
	}
	answeredBeside(t, nodes)
	if c.aside { // the eviction is on the log otherwise, and nothing is here
		publishAll(t, nodes)
		repeatedOpensNothing(t, b, b.core.Load().log.Domain(iamdomain.Domain{}.Name()), 0)
	}
	for i, node := range nodes {
		publishAll(t, nodes)
		writesIdentity(t, node, fmt.Sprintf("written-on-%d", i))
		servesEveryLog(t, fmt.Sprintf("node %d, afterwards,", i), node)
	}
	if now := generations(a); !maps.Equal(now, stood) {
		t.Fatalf("the node that served stands at %v, want %v as before", now, stood)
	}
}

// repeatedOpensNothing gives the command that answered b's question about running's log, which ends at last, once more,
// before b's rows hold any of it.
func repeatedOpensNothing(t *testing.T, b *Engine, running *runningLog, last uint64) {
	t.Helper()
	for _, force := range []bool{false, true} {
		_, err := answersWith(t, b, running.spec.Name, force)
		said, _ := statelog.Tell(err)
		now, statsErr := running.log.Stats(t.Context())
		if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(said, "nothing to re-anchor. Leave this node running") ||
			statsErr != nil || now.LastSeq != last {
			t.Fatalf("the command given again (forced: %v) says %q (%v), and the log ends at %d (%v), want it told that there's "+
				"nothing to do, and the log ending at %d", force, said, err, now.LastSeq, statsErr, last)
		}
	}
}

// keepsItsRow answers what puts e's row in the register back as it is now: e's next beat hasn't come yet.
func keepsItsRow(t *testing.T, e *Engine) (asBefore func()) {
	t.Helper()
	e.core.Load().log.publishPositions(t.Context())
	fleet, node := e.backends.Fleet, e.core.Load().nodeID
	row, _, err := fleet.PositionsOf(t.Context(), node)
	if err != nil || row.NodeID != node {
		t.Fatalf("%s's row is %+v (%v)", node, row, err)
	}
	return func() {
		if err := fleet.PutPositions(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
}

// answersAtOnce answers b's question on the identity log once b has read that log's first record, which is there since the
// row that asBefore puts back: the node of that row serves the log.
func answersAtOnce(t *testing.T, b *Engine, asBefore func()) {
	t.Helper()
	identity := iamdomain.Domain{}
	waitUntil(t, 20*time.Second, "the node that asks to read the first record", func() bool {
		return b.core.Load().log.Domain(identity.Name()).runner.Committed().Seq > 0
	})
	asBefore()
	done, err := answersWith(t, b, identity.Stream().Name, false)
	if err != nil || done.Case != statelog.ReanchorServed || done.Generation != 0 {
		t.Fatalf("right after the log's first record the answer = %+v (%v), want case %s and nothing opened", done, err,
			statelog.ReanchorServed)
	}
}

func publishAll(t *testing.T, nodes []*Engine) {
	t.Helper()
	for _, node := range nodes {
		node.core.Load().log.publishPositions(t.Context())
	}
}

// answeredBeside answers, with the discard flag alone, each question that a node after the first asks.
func answeredBeside(t *testing.T, nodes []*Engine) {
	t.Helper()
	for _, node := range nodes[1:] {
		for _, running := range node.core.Load().log.running() {
			var done Reanchored
			var err error
			waitUntil(t, 20*time.Second, running.spec.Name+" to be answered beside who serves it", func() bool {
				publishAll(t, nodes)
				if running.runner.LostRead() == nil {
					return true
				}
				done, err = answersWith(t, node, running.spec.Name, false)
				return err == nil
			})
			if done.Case != "" && (done.Case != statelog.ReanchorServed || len(done.WritesWaitOn) > 0) {
				t.Fatalf("%s is answered as %+v, want it served with nothing left to do", running.spec.Name, done)
			}
		}
	}
}

// answersWith answers e's question on stream as its operator does, with the force flag or without.
func answersWith(t *testing.T, e *Engine, stream string, force bool) (Reanchored, error) {
	t.Helper()
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	return e.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true, Force: force,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
}

// beforeItsFirstRecord takes the checkpoint of running's log off e's rows, as right after they were moved aside, and answers
// what puts it back and lets them go on.
func beforeItsFirstRecord(t *testing.T, e *Engine, running *runningLog) (goesOn func()) {
	t.Helper()
	s, stream := e.core.Load().log, running.spec.Name
	names := func(from, to string) {
		t.Helper()
		if err := s.estate().Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), "UPDATE statelog_cursor SET stream = ? WHERE stream = ?", to, from)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	s.haltApplier(running.domain.Name())
	names(stream, stream+"_AWAY")
	return func() {
		t.Helper()
		names(stream+"_AWAY", stream)
		s.launchApplier(running.domain.Name())
	}
}

// A LOG THAT WAS BUILT ANEW, BESIDE A NODE THAT LOST ITS DISK WITH THE BROKER'S: that one starts with nothing on an empty
// log and refuses none of it. The node that still has the rows is told to give none of them up for it, and goes on with all.
//
// Mutation: let a node that holds nothing of an empty log serve it beside rows.
func TestAnEmptyNodeBesideALogBuiltAnewDropsNobodysRows(t *testing.T) {
	t.Parallel()
	stream, tracker := worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	n := readsPastACopy(t)
	n.node.Stream.StoreDir = brokertest.TempDir(t)
	if err := os.RemoveAll(filepath.Dir(n.aged.Store.Path)); err != nil {
		t.Fatal(err)
	}
	n.together(t)
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the node that starts with nothing", a)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	a.core.Load().log.publishPositions(t.Context())
	b.core.Load().log.publishPositions(t.Context())
	if stats, err := b.core.Load().log.Domain(tracker).log.Stats(t.Context()); err != nil || stats.LastSeq != 0 {
		t.Fatalf("the log that was built anew ends at %d (%v), so this stages nothing", stats.LastSeq, err)
	}
	view, err := b.ReanchorStatus(t.Context(), stream)
	if err != nil || view.Case != statelog.ReanchorRecreated {
		t.Fatalf("the status says %+v (%v), want case %s", view, err, statelog.ReanchorRecreated)
	}
	plan, err := b.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	if err != nil || plan.Case != statelog.ReanchorRecreated || plan.Generation == 0 {
		t.Fatalf("the answer = %+v (%v), want case %s in a new generation", plan, err, statelog.ReanchorRecreated)
	}
	if title := taskState(t, b, "t-1").title; title != n.last {
		t.Fatalf("the node reads %q, want %q, which its rows alone had", title, n.last)
	}
}

// AN ANSWER GIVEN BEFORE THE FIRST RECORD IS APPLIED OPENS NOTHING EITHER: a node whose rows were just moved aside has no
// checkpoint yet, which alone would read as a log that was deleted and made again.
//
// Nor does the same command given again, with the force flag too: that node has nothing to do but run.
//
// Mutations: ask who serves the log only once the rows have a checkpoint; take a node without rows that asks nothing for
// one whose log was made again.
func TestAnAnswerBeforeTheFirstRecordOpensNothing(t *testing.T) {
	t.Parallel()
	stream, tracker := worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	n := readsPastACopy(t)
	n.brokerBack(t)
	n.together(t)
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	s, running := b.core.Load().log, b.core.Load().log.Domain(tracker)
	waitUntil(t, 20*time.Second, "the question to name who serves the log", func() bool {
		s.publishPositions(t.Context())
		lost := running.runner.LostRead()
		return lost != nil && len(lost.ServedBy) > 0
	})
	goesOn := beforeItsFirstRecord(t, b, running)
	stood := generations(a)
	before, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	view, err := b.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	plan, answered := b.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	a.core.Load().log.publishPositions(t.Context())
	after, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if why := answersNothing(t, a); view.Case != statelog.ReanchorServed || answered != nil || plan.Case != statelog.ReanchorServed ||
		after.LastSeq != before.LastSeq || len(why) > 0 || !maps.Equal(generations(a), stood) {
		t.Fatalf("the status says case %s; the answer = case %s in generation %d (%v); the log ends at %d, before it at %d; "+
			"the other node stands at %v, before it at %v, and refuses %v, want case %s and nothing changed there", view.Case, plan.Case,
			plan.Generation, answered, after.LastSeq, before.LastSeq, generations(a), stood, why, statelog.ReanchorServed)
	}
	repeatedOpensNothing(t, b, running, after.LastSeq)
	goesOn()
	retitle(t, a, "op-goes-on", "t-1", "written on by the other node")
	waitApplied(t, running) // from the log's first record on, which it reads once more
	retitle(t, b, "op-goes-on-here", "t-1", "written on by the node that answered")
	servesEveryLog(t, "the node that answered", b)
}

// NOR DOES ONE GIVEN RIGHT AFTER THE LOG'S FIRST RECORD: the row of the node that wrote it says 0 until its next beat, and
// it serves the log all the same.
//
// Mutation: count nobody whose rows hold none of the log's records.
func TestAnAnswerRightAfterTheLogsFirstRecordOpensNothing(t *testing.T) {
	t.Parallel()
	identity := iamdomain.Domain{}
	n := readsPastACopy(t, "only-this-node-read")
	n.brokerBack(t)
	n.together(t)
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	runner, stood := b.core.Load().log.Domain(identity.Name()).runner, generations(a)
	waitUntil(t, 20*time.Second, "the question to name who serves the log", func() bool {
		publishAll(t, []*Engine{a, b})
		lost := runner.LostRead()
		return lost != nil && len(lost.ServedBy) > 0
	})
	asBefore := keepsItsRow(t, a)
	writesIdentity(t, a, "the-first-record")
	answersAtOnce(t, b, asBefore)
	servesEveryLog(t, "the node that wrote it", a)
	writesIdentity(t, a, "the-second-record")
	writesIdentity(t, b, "the-third-record")
	if now := generations(a); !maps.Equal(now, stood) {
		t.Fatalf("the node that wrote it stands at %v, want %v as before", now, stood)
	}
}

// A DATA NODE THAT WAS AWAY SINCE BEFORE THE RESTORE comes back once the others went on in the generation that was open. It
// refuses its rows, and while they stand the nodes that serve the log write nothing there and say why. With its rows moved
// aside they write again, and it asks once like any other.
//
// Mutations: serve from its rows by their sequence alone; write past them; leave the way out of the alarm.
func TestANodeFromBeforeTheRestoreStopsTheWritesUntilItsRowsAreMovedAside(t *testing.T) {
	t.Parallel()
	stream, tracker := worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	n := readsPastACopy(t)
	away := *n
	away.node.Node.ID, away.node.Store.Path = "node-away", filepath.Join(t.TempDir(), "away", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(away.node.Store.Path), os.DirFS(filepath.Dir(n.node.Store.Path))); err != nil {
		t.Fatal(err)
	}
	n.brokerBack(t)
	n.together(t)
	away.node.Stream, away.node.Coordination = n.node.Stream, n.node.Coordination

	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	for _, running := range b.core.Load().log.running() {
		if running.runner.LostRead() != nil {
			answersBeside(t, b, n.aged.Node.ID, running.spec.Name)
		}
	}
	servesEveryLog(t, "the node that answered", b)

	c, back := bootPresent(t, &away.node, n.cfg)
	quietRetention(t, c)
	if why := answersNothing(t, c); why[stream] == "" || c.StateLogHydrated(t.Context()) {
		t.Fatalf("the node that was away refuses %v, want the tracker's log, whose history isn't its rows'", why)
	}
	for _, e := range []*Engine{a, b} {
		runner := e.core.Load().log.Domain(tracker).runner
		waitUntil(t, 20*time.Second, "a node that serves the log to see those rows", func() bool {
			e.core.Load().log.publishPositions(t.Context())
			return errors.Is(runner.Truncated(), statelog.ErrLogTruncated)
		})
		title := "refused"
		_, err := e.native.Load().writer.UpdateTask(t.Context(), "op-refused-"+e.core.Load().log.nodeID, "t-1", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
		requireTruncatedRefusal(t, err, away.node.Node.ID)
		past, stands := runner.Rewound(time.Now().Add(2 * statelog.StallGrace))
		fired := statelog.Evaluate(statelog.Reading{Rewound: &past})
		if !stands || len(fired) != 1 || fired[0].Kind != statelog.KindLogTruncated ||
			!strings.Contains(fired[0].Detail, away.node.Node.ID) || !strings.Contains(fired[0].Remedy, statelog.MoveAside) ||
			!strings.Contains(fired[0].Remedy, "`crewlet retention evict`") {
			t.Fatalf("it raises %+v (%v), want log_truncated with that node and both ways", fired, stands)
		}
	}
	stopNode(c, back)

	away.drops(t, false)
	c, _ = bootPresent(t, &away.node, n.cfg)
	quietRetention(t, c)
	lost := c.core.Load().log.Domain(tracker).runner.LostRead()
	if lost == nil || !slices.Equal(lost.ServedBy, []string{n.aged.Node.ID, n.node.Node.ID}) {
		t.Fatalf("with its rows moved aside it asks %+v, want one question that names both others", lost)
	}
	for i, e := range []*Engine{a, b} {
		runner := e.core.Load().log.Domain(tracker).runner
		waitUntil(t, 20*time.Second, "a node that serves the log to write again", func() bool {
			c.core.Load().log.publishPositions(t.Context())
			e.core.Load().log.publishPositions(t.Context())
			return runner.Truncated() == nil
		})
		retitle(t, e, fmt.Sprintf("op-again-%d", i), "t-1", "written again")
	}
	if now := generations(a)[stream]; now != 0 {
		t.Fatalf("the tracker's log stands at generation %d, want the one it was in", now)
	}
}

// offersItsRows waits until e has a snapshot of the rows it stands on now, so that a node that starts takes them then,
// before it says anything of its own. Longer than the longest pause between two tries, which one may have just begun.
func offersItsRows(t *testing.T, e *Engine) {
	t.Helper()
	s, want := e.core.Load().log, generations(e)
	waitUntil(t, snapshotSkipRetry+30*time.Second, "a snapshot of the rows the node stands on", func() bool {
		m, ok := newestSnapshot(s.snapshotDir)
		for _, running := range s.running() {
			ok = ok && (!running.domain.ClaimsIdentity() ||
				m.Domains[running.domain.Name()].Generation == want[running.spec.Name])
		}
		return ok
	})
}

// takesTheRowsOf waits until b stands where a does, by the snapshot that a itself takes and offers, AND A BEAT HAS HELD
// THEM to what b had read: until then a question from before still stands ([stateLog.judgesReadAgain]).
func takesTheRowsOf(t *testing.T, b, a *Engine) {
	t.Helper()
	s, bs, want := a.core.Load().log, b.core.Load().log, generations(a)
	waitUntil(t, 60*time.Second, "the node to take the chosen one's rows", func() bool {
		bs.rejoinMu.Lock()
		bs.rejoinAfter = time.Time{} // it asks the fleet at each beat
		bs.rejoinMu.Unlock()
		s.publishPositions(t.Context())
		bs.publishPositions(t.Context())
		return maps.Equal(generations(b), want) &&
			!slices.ContainsFunc(bs.running(), func(running *runningLog) bool { return running.unjudged.Load() })
	})
}

// oneChosen stages a restore under two nodes: a, which goes on, had read the tracker past the copy and re-anchored it, and
// nothing past it of the identity log, of which the other had. It answers where a stands on each log too.
func oneChosen(t *testing.T) (*lostRead, *Engine, map[string]uint32) {
	t.Helper()
	identity := iamdomain.Domain{}.Stream().Name
	n := beforeACopy(t)
	e, back := n.bootsApart(t)
	retitle(t, e, "op-both", "t-1", "both read this")
	stopNode(e, back)
	n.aged.Stream = n.node.Stream
	a, back := bootNode(t, &n.aged, n.cfg)
	waitUntil(t, 20*time.Second, "the other node to admit seats", hydrated(t, a))
	waitApplied(t, a.core.Load().log.Domain(worklet.Domain{}.Name()))
	stopNode(a, back)
	n.readsOn(t, "only-one-read-this")
	n.brokerBack(t)
	n.together(t)

	a, _ = bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	s := a.core.Load().log
	waitUntil(t, 20*time.Second, "the chosen node to find its tracker past the log", func() bool {
		s.publishPositions(t.Context())
		return s.Domain(worklet.Domain{}.Name()).runner.StreamIdentity() != nil
	})
	reanchorWhatItIsAheadOn(t, a)
	servesEveryLog(t, "the chosen node", a)
	chosen := generations(a)
	if chosen[identity] != 0 || chosen[worklet.Domain{}.Stream().Name] == 0 {
		t.Fatalf("the chosen node stands at %v, want the tracker re-anchored and not the identity log", chosen)
	}
	return n, a, chosen
}

// ONLY A NODE THAT RUNS AS THE ANSWER IS GIVEN, AND SAYS THAT IT ASKS NOTHING, is evidence that a log is served: a row from
// before it stopped still names a place on the log, and an older build's row says nothing of what it asks.
//
// Mutations: take the row's age alone, or the presence alone; take a row that doesn't say for one that asks nothing.
func TestARowIsEvidenceOnlyOfANodeThatRunsAndSaysSo(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	at := coord.StoreNowOn[coord.InPositions](now)
	stored := func(age time.Duration) coord.Stored[coord.InPositions] {
		return coord.StoredOn[coord.InPositions](now.Add(-age))
	}
	for name, c := range map[string]struct {
		took   coord.Stored[coord.InPositions]
		live   []statelog.Presence
		asks   *bool
		runs   bool
		asksNo bool
	}{
		"it runs and asks nothing":    {stored(time.Second), []statelog.Presence{{NodeID: "node-b"}}, new(false), true, true},
		"it runs and asks":            {stored(time.Second), []statelog.Presence{{NodeID: "node-b"}}, new(true), true, false},
		"it runs and doesn't say":     {stored(time.Second), []statelog.Presence{{NodeID: "node-b"}}, nil, true, false},
		"its row is from before":      {stored(donorRowFresh), []statelog.Presence{{NodeID: "node-b"}}, new(false), false, true},
		"it gave its presence up":     {stored(time.Second), []statelog.Presence{{NodeID: "node-c"}}, new(false), false, true},
		"nobody knows when it was so": {coord.Stored[coord.InPositions]{}, []statelog.Presence{{NodeID: "node-b"}}, new(false), false, true},
	} {
		rows := []coord.NodePositions{{NodeID: "node-b", StoredAt: c.took, Domains: map[string]coord.DomainPosition{
			"tracker": {Seq: 5, StreamCreatedAt: now, CheckpointStoredAt: now, Asks: c.asks}}}}
		peers := standingPeers(rows, "tracker", "node-a", now,
			func(row coord.NodePositions) bool { return runsNow(row, at, c.live) }, nil, nil)
		asks := c.asks != nil && *c.asks
		if len(peers) != 1 || peers[0].Runs != c.runs || peers[0].AsksNothing != c.asksNo || peers[0].Asks != asks {
			t.Errorf("%s: %+v, want runs %v, asks %v and asks nothing %v", name, peers, c.runs, asks, c.asksNo)
		}
	}
	for _, diverged := range []bool{false, true} {
		rows := []coord.NodePositions{{NodeID: "node-b", Domains: map[string]coord.DomainPosition{
			"tracker": {StreamCreatedAt: now, LogDiverged: diverged}}}}
		peers := standingPeers(rows, "tracker", "node-a", now, func(coord.NodePositions) bool { return false }, nil, nil)
		if len(peers) != 1 || peers[0].Diverged != diverged {
			t.Errorf("a row that says the log diverged (%v) is weighed as %+v", diverged, peers)
		}
	}
}

// AN EVICTION THAT ONLY THE LOG HOLDS gives up what the node had read as one in its rows does, ALSO ONCE IT IS TAKEN BACK: a node
// judges that as it starts or takes a snapshot, before its loop has come to either record. Asked until then, its operator is told to
// re-anchor for nothing. What the rows will never hold, or what the node read since, is still asked about.
//
// Mutations: go by the evictions that the rows hold alone; by the log's last word alone; by its newest eviction whatever became of it.
func TestAnEvictionTheRowsHaveNotReadAsksNothing(t *testing.T) {
	t.Parallel()
	evicted := func(t *testing.T, tracker *runningLog, node string) { appendEviction(t, tracker, "op-evict", node) }
	for name, tc := range map[string]struct {
		since time.Duration // when the record that is gone was written
		gates func(t *testing.T, tracker *runningLog, node string)
		back  bool
		asks  bool
	}{
		"evicted":                           {since: -time.Hour, gates: evicted},
		"evicted and taken back":            {since: -time.Hour, gates: evicted, back: true},
		"what it read since it was evicted": {since: time.Hour, gates: evicted, back: true, asks: true},
		"evicted by a node that was out": {since: -time.Hour, back: true, asks: true, gates: func(t *testing.T, tracker *runningLog, node string) {
			appendEviction(t, tracker, "op-evict-writer", "node-out")
			appendEvictionAs(t, tracker, "op-evict", node, 0, "node-out")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := beforeACopy(t)
			e, _ := bootNode(t, &n.node, n.cfg)
			s, tracker := e.core.Load().log, e.core.Load().log.Domain(worklet.Domain{}.Name())
			waitApplied(t, tracker)
			s.haltAppliers()
			at := tracker.runner.Committed().Seq
			had := statelog.KnownRead{By: statelog.WitnessSnapshot, Stood: coord.StoodIn{StreamCreatedAt: tracker.runner.KeyedTo(),
				Seq: at + 9, StoredAt: time.Now().Add(tc.since)}}
			asks := func() *statelog.LostRead {
				t.Helper()
				s.publishing.Lock() // as a beat does, which judges too
				defer s.publishing.Unlock()
				if err := s.judgeRead(t.Context(), tracker.domain, tracker.runner, tracker.log, []statelog.KnownRead{had}); err != nil {
					t.Fatal(err)
				}
				return tracker.runner.LostRead()
			}
			if asks() == nil {
				t.Fatal("it asks nothing about a record that neither its rows nor the log hold, so nothing was staged")
			}
			tc.gates(t, tracker, n.node.Node.ID)
			if tc.back {
				appendReadmission(t, tracker, "op-back", n.node.Node.ID)
			}
			if lost := asks(); (lost != nil) != tc.asks {
				t.Errorf("it asks %+v, want a question: %v", lost, tc.asks)
			}
			if now := tracker.runner.Committed().Seq; now != at {
				t.Fatalf("its rows went from %d to %d and can hold what the log says of it, which isn't this case", at, now)
			}
		})
	}
}

// ROWS WHOSE CHECKPOINT NAMES NO RECORD, as a reanchor leaves them where the log held none there, are judged as any: a question over them
// would otherwise stand for good, also once the log is whole again.
//
// Mutation: judge no rows whose checkpoint names none.
func TestAQuestionOverACheckpointThatNamesNoRecordIsJudged(t *testing.T) {
	t.Parallel()
	n := beforeACopy(t)
	e, _ := bootNode(t, &n.node, n.cfg)
	s := e.core.Load().log
	tracker := s.Domain(worklet.Domain{}.Name())
	waitApplied(t, tracker)
	s.publishPositions(t.Context()) // after which it knows what it had read
	s.haltAppliers()
	at, keyed := tracker.runner.Committed(), tracker.runner.KeyedTo()
	elsewhere := at
	elsewhere.Seq++
	for _, to := range []statelog.Position{elsewhere, at} {
		if err := tracker.runner.Rejoined(to, keyed, keyed); err != nil {
			t.Fatal(err)
		}
	}
	s.publishing.Lock()
	stance := tracker.runner.Stance()
	_, _, err := tracker.runner.ObserveRead(stance, &statelog.LostRead{By: statelog.WitnessNode,
		Read: statelog.HeldRecord{Generation: at.Generation, Seq: at.Seq + 9, StoredAt: time.Now()}})
	s.publishing.Unlock()
	if err != nil || stance.At.Seq == 0 || !stance.StoredAt.IsZero() {
		t.Fatalf("it stands at %+v (%v), want a checkpoint that names no record", stance, err)
	}
	s.publishPositions(t.Context())
	if lost := tracker.runner.LostRead(); lost != nil {
		t.Errorf("with rows and a log that hold all it had read, it still asks about %+v", lost)
	}
}

// WHAT AN EVICTED NODE HAD READ stands in nobody's way, in whatever generation its rows were left.
//
// Mutation: look up the eviction only of a peer whose rows are in this node's generation or a later one.
func TestAnEvictedNodesReadingIsAskedAboutByNobody(t *testing.T) {
	t.Parallel()
	tracker := worklet.Domain{}
	stream := tracker.Stream().Name
	_, a, chosen := oneChosen(t)
	running := a.core.Load().log.Domain(tracker.Name())
	created := running.runner.KeyedTo()
	// Its rows are an older copy's, and what it had read before that is of the generation that is open.
	row := coord.NodePositions{NodeID: "node-gone", Domains: map[string]coord.DomainPosition{tracker.Name(): {
		StreamCreatedAt: created, Stood: coord.StoodIn{StreamCreatedAt: created, Generation: chosen[stream], Seq: 1 << 30,
			StoredAt: time.Now()}}}}
	asked := func() []statelog.PeerRead {
		t.Helper()
		if err := a.backends.Fleet.PutPositions(t.Context(), row); err != nil {
			t.Fatal(err)
		}
		in, err := a.reanchorInputs(t.Context(), running)
		if err != nil {
			t.Fatal(err)
		}
		return in.PeersRead
	}
	if peers := asked(); len(peers) != 1 || peers[0].Node != row.NodeID {
		t.Fatalf("while it counts a reanchor asks about %+v, want what %s had read", peers, row.NodeID)
	}
	if res, err := a.core.Load().gate.Evict(t.Context(), GateRequest{Node: row.NodeID, Force: true,
		OpID: statelog.NewOpID(time.Now(), "evict-gone"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("the eviction = %+v (%v), want every log to hold it", res, err)
	}
	if peers := asked(); len(peers) != 0 {
		t.Errorf("evicted, it is still asked about: %+v", peers)
	}
}

// A MANIFEST NAMES WHAT ITS ROWS HOLD, never the checkpoint that barriers moved on, but on a log whose rows name no record.
//
// Mutation: name the checkpoint of any log.
func TestAManifestSaysHowFarItsRowsHoldTheLog(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	at := statelog.DomainPosition{StreamCreatedAt: now, Generation: 2, Seq: 9, CheckpointStoredAt: now.Add(9 * time.Second)}
	at.Holds.Generation, at.Holds.Seq, at.Holds.StoredAt = 2, 7, now.Add(7*time.Second)
	if read := readBySnapshot(worklet.Domain{}, at).Stood; read.Seq != 7 || !read.StoredAt.Equal(at.Holds.StoredAt) {
		t.Errorf("it had read %+v, want the record at 7 that its rows hold", read)
	}
	if read := readBySnapshot(usage.Domain{}, at).Stood; read.Seq != 9 || !read.StoredAt.Equal(at.CheckpointStoredAt) {
		t.Errorf("of the usage days it had read %+v, want the checkpoint at 9", read)
	}
	at.Holds.Generation = 1
	if read := readBySnapshot(worklet.Domain{}, at).Stood; read.Seq != 0 {
		t.Errorf("of a generation that its rows hold nothing of, it had read %+v, want nothing", read)
	}
}

// TWO NODES THAT BOTH ASK, each of which could evict the other: A NODE THAT RUNS is refused as a healthy node refuses it, and
// forced, the first eviction on the log decides. The other's applies nowhere, its answer says so, and it opens no
// generation: it takes the rows of the one that went on, once it is told of its eviction, as one does that was only cut off.
// Those are of a newer generation, which ends its question though its eviction doesn't answer it. IT GETS THEM HOWEVER LATE IT
// COMES BACK: once its eviction has taken effect the fleet counts it no more, and the one that went on, alone since, takes a
// snapshot for it all the same. Its own loop has to take that one: a snapshot that the test took itself, or a number of
// recipients given to it, would hide that nobody is there to take one for.
//
// Mutations: take a snapshot only for whom the fleet counts; evict one that runs without being told to; answer the second
// eviction by its append alone; let the evicted node re-anchor; ask it again about what the eviction gave up; ask on over rows
// of a newer generation.
func TestOfTwoNodesThatAskTheFirstEvictionDecides(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ cutOff, later, aged bool }{
		"both run":       {},
		"one is cut off": {cutOff: true},
		"one is cut off, and comes back once its eviction has taken effect": {cutOff: true, aged: true},
		"both run, and one reads on after its eviction":                     {later: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			identity := iamdomain.Domain{}
			n := readsPastACopy(t, "read-before-the-restore")
			n.brokerBack(t)
			n.together(t)
			if tc.later {
				for _, lacks := range []statelog.Domain{worklet.Domain{}, identity} {
					n.keptEarlier(t, lacks, -time.Hour)
				}
			}
			other := n.twin(t)
			n.drops(t, false)
			n.removes(t, store.ReplicatedPath(other.Store.Path, other.Store.ReplicatedPath))
			a, _ := bootPresent(t, &n.node, n.cfg)
			quietRetention(t, a)
			b, back := bootPresent(t, &other, n.cfg)
			quietRetention(t, b)
			publishAll(t, []*Engine{a, b})
			for _, e := range []*Engine{a, b} {
				if e.core.Load().log.Domain(identity.Name()).runner.LostRead() == nil {
					t.Fatal("a node whose rows the log lost asks nothing")
				}
			}
			evicts := func(e *Engine, node string, force bool) (GateResult, error) {
				return e.core.Load().gate.Evict(t.Context(), GateRequest{Node: node, Force: force,
					OpID: statelog.NewOpID(time.Now(), "evict-"+node), By: gateOperator})
			}
			var runs *statelog.EvictionRefusal
			if _, err := evicts(a, other.Node.ID, false); !errors.As(err, &runs) {
				t.Fatalf("the eviction of a node that runs = %v, want it refused", err)
			}
			if tc.cutOff {
				leaves(t, back, other.Node.ID)
				stopNode(b, back)
			}
			res, err := evicts(a, other.Node.ID, !tc.cutOff)
			if err != nil || !res.Complete() {
				t.Fatalf("the first eviction = %+v (%v), want every log to hold it", res, err)
			}
			givesUpWhatIsGone(t, a, other.Node.ID, res)
			if tc.later {
				waitUntil(t, 20*time.Second, "the evicted node to ask on", func() bool {
					b.core.Load().log.publishPositions(t.Context())
					lost := b.core.Load().log.Domain(identity.Name()).runner.LostRead()
					return lost != nil && lost.Evicted == other.Node.ID
				})
			}
			if !tc.cutOff {
				second, err := evicts(b, n.node.Node.ID, true)
				if err != nil || second.Complete() {
					t.Fatalf("the second eviction = %+v (%v), want it to apply nowhere", second, err)
				}
				for _, d := range second.Domains {
					var refusal *statelog.Unavailable
					if !errors.As(d.Err, &refusal) || refusal.Reason != statelog.ReasonEvicted {
						t.Errorf("on %s the second eviction = %+v, want it refused for the first one", d.Domain, d)
					}
				}
				if done, err := answersWith(t, b, identity.Stream().Name, true); err == nil {
					t.Fatalf("the evicted node goes on in a generation of its own: %+v", done)
				}
			}
			// The node of before the restore isn't coming back, and by its last row it could still serve the log.
			if res, err := evicts(a, "node-a", false); err != nil || !res.Complete() {
				t.Fatalf("the eviction of who is gone = %+v (%v), want every log to hold it", res, err)
			}
			if tc.aged {
				waitUntil(t, 20*time.Second, "every log's rows to hold both evictions", func() bool {
					return len(unevictedOn(t, a, other.Node.ID)) == 0 && len(unevictedOn(t, a, "node-a")) == 0
				})
				agesEvictions(t, a, statelog.EvictionFenceWindow+time.Minute)
				waitUntil(t, 20*time.Second, "the first one to have nobody to take a snapshot for", func() bool {
					others, err := a.recipients(t.Context(), a.core.Load().log)
					return err == nil && others == 0
				})
			}
			for _, running := range a.core.Load().log.running() {
				if running.runner.LostRead() == nil {
					continue
				}
				if done, err := answersWith(t, a, running.spec.Name, false); err != nil || done.Generation == 0 {
					t.Fatalf("the first one's reanchor of %s = %+v (%v), want a generation opened", running.spec.Name, done, err)
				}
			}
			servesEveryLog(t, "the first one", a)
			writesIdentity(t, a, "written-on")
			stood := generations(a)
			if tc.cutOff {
				b, _ = bootPresent(t, &other, n.cfg)
				quietRetention(t, b)
			}
			offersItsRows(t, a) // with the other one running, since for a node alone none is taken
			takesTheRowsOf(t, b, a)
			asksNothing(t, b)
			publishAll(t, []*Engine{b}) // a readmission goes by where its row stands
			if res, err := a.core.Load().gate.Readmit(t.Context(), GateRequest{Node: other.Node.ID,
				OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator}); err != nil || !res.Complete() {
				t.Fatalf("the readmission = %+v (%v), want every log to hold it", res, err)
			}
			servesEveryLog(t, "the other one, taken back,", b)
			servesEveryLog(t, "the first one, afterwards,", a)
			if now := generations(a); !maps.Equal(now, stood) {
				t.Fatalf("the first one stands at %v, want %v as before", now, stood)
			}
		})
	}
}
