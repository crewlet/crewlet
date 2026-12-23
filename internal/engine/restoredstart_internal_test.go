package engine

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// restoredOwnLogs is a fleet whose vectors' and usage logs came back from an older
// copy, every other log untouched: the two each node follows from its own rows.
type restoredOwnLogs struct {
	// a holds the tail the copy missed, b was the copy's age and wrote the restored
	// logs since, and c is a node with no rows yet. One broker directory.
	a, b, c config.Bootstrap
	cfg     *config.Company

	// checkpoint is where a's rows stood on each log when it stopped, and since the
	// first sequence b was given on it after the restore.
	checkpoint, since map[string]uint64

	// untouched is the text of the vector the copy held and no node lost.
	untouched string

	// offered puts the snapshot a took of the tail on offer to a node that boots.
	offered func(*Backends)
}

// stageRestoredOwnLogs stages it for real: a writes, the broker is copied, a writes the
// tail, the two logs' own directories are brought back from the copy (not where
// restored is false), and b writes them since, times over so that the logs end above
// a's checkpoint where past is set. With replaced they do, and hold nothing at a's
// checkpoint any more: a later record of the same subject took its place, as on any log
// that keeps one record a subject, and the vectors start at the first one since. The
// tracker then loses its start, so a node with no rows has to adopt.
func stageRestoredOwnLogs(t *testing.T, restored, past, replaced bool) restoredOwnLogs {
	t.Helper()
	base := brokertest.TempDir(t)
	// ONE KEYRING, as a fleet has: each node opens the records the others signed.
	fleet := testBootstrap(t)
	node := func(id string) config.Bootstrap {
		b := fleet
		b.Node.ID = id
		b.Store.Path = filepath.Join(base, id, "crewlet.db")
		return b
	}
	d := restoredOwnLogs{a: node("node-a"), b: node("node-b"), c: node("node-c"),
		checkpoint: map[string]uint64{}, since: map[string]uint64{}, untouched: "copy"}
	brokertest.StoreIn(&d.a.Stream, filepath.Join(base, "stream"))
	d.b.Stream, d.c.Stream = d.a.Stream, d.a.Stream
	SeedStore(t, &d.a)
	SeedStore(t, &d.c)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	d.cfg = cfg
	own := []string{search.Domain{}.Name(), usage.Domain{}.Name()}
	stop := func(e *Engine, back *Backends) {
		e.Stop(context.Background())
		back.Close(context.Background())
	}

	// WHAT THE COPY HOLDS.
	e, back := bootNode(t, &d.a, cfg)
	waitUntil(t, 20*time.Second, "node A to admit seats", hydrated(t, e))
	putVector(t, e, "untouched", "copy", 1)
	putVector(t, e, "both-sides", "copy", 1)
	stop(e, back)
	copyDir := filepath.Join(base, "copy")
	copyStoppedBroker(t, copyDir, d.a.Stream.StoreDir)
	if err := os.CopyFS(filepath.Dir(d.b.Store.Path), os.DirFS(filepath.Dir(d.a.Store.Path))); err != nil {
		t.Fatalf("copy node A's store as node B's: %v", err)
	}

	// THE TAIL, and the snapshot A takes of it.
	e, back = bootNode(t, &d.a, cfg)
	waitUntil(t, 20*time.Second, "node A to admit seats again", hydrated(t, e))
	putVector(t, e, "both-sides", "tail", 2)
	const tail = 6
	for i := range tail {
		putVector(t, e, fmt.Sprintf("tail-%d", i), "tail", 1)
	}
	usageLog := e.core.Load().log.Domain(usage.Domain{}.Name())
	for i := range tail {
		publishTurns(t, usageLog, d.a.Node.ID, "2026-01-01", i+1)
	}
	// ITS LAST RECORD OF THE LOG IS ANOTHER NODE'S DAY, which that node replaces.
	publishTurns(t, usageLog, "node-z", "2026-01-01", 1)
	d.offered = snapshotOf(t, e, d.a.Node.ID)
	stop(e, back)
	// READ OFF THE STOPPED FILE: the node's own publisher writes until then.
	for _, name := range own {
		d.checkpoint[name] = stoppedCheckpoint(t, &d.a, streamNamed(t, name)).Seq
	}

	// THE RESTORE, into a directory of its own ([restoreBroker]).
	from := d.a.Stream.StoreDir
	now := filepath.Join(base, "now")
	copyStoppedBroker(t, now, from)
	if restored {
		for _, name := range own {
			bringBack(t, now, copyDir, streamNamed(t, name))
		}
	}
	restoreBroker(t, now, &d.a, &d.b, &d.c)

	// WRITTEN SINCE, by a node whose rows are the copy's age.
	e, back = bootNode(t, &d.b, cfg)
	b := e.core.Load().log
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, e))
	d.since[own[0]] = putVector(t, e, "both-sides", "since", 3)
	putVector(t, e, "since-only", "since", 1)
	d.since[own[1]] = publishTurns(t, b.Domain(own[1]), d.b.Node.ID, "2026-01-01", 9).Position.Seq
	if past {
		for i := range 3 * tail {
			putVector(t, e, fmt.Sprintf("since-%d", i), "since", 1)
		}
	}
	if replaced {
		// EVERY VECTOR OF THE COPY TOO, so that log starts at the first record since.
		d.untouched = "again"
		putVector(t, e, "untouched", d.untouched, 2)
		for i, seq := 0, uint64(0); seq <= d.checkpoint[own[0]]; i++ {
			seq = putVector(t, e, fmt.Sprintf("tail-%d", tail-1), fmt.Sprintf("again-%d", i), uint64(i+2))
		}
		for i, seq := 0, uint64(0); seq <= d.checkpoint[own[1]]; i++ {
			seq = publishTurns(t, b.Domain(own[1]), "node-z", "2026-01-01", 10+i).Position.Seq
		}
		for _, name := range own {
			if _, _, _, held, err := b.Domain(name).log.At(t.Context(), d.checkpoint[name]); err != nil || held {
				t.Fatalf("%s still holds a record at node A's checkpoint %d (%v), %v, so nothing is staged",
					name, d.checkpoint[name], held, err)
			}
		}
		if first, _, err := b.Domain(own[0]).log.Bounds(t.Context()); restored && (err != nil || first != d.since[own[0]] || first <= 1) {
			t.Fatalf("the vectors start at %d (%v), want the first record since at %d, past 1", first, err, d.since[own[0]])
		}
	}
	if restored {
		// NODE B'S TRIM IS STOPPED FIRST, whose tick would put back the row it had read.
		quietRetention(t, e)
		// THE FLOOR OF THE TAIL OUTLIVES IT: a tick publishes where the log starts,
		// which rises with every replaced record, and lowers it only past the log's end.
		for _, name := range own {
			row, _, err := b.fleet.Floor(t.Context(), name)
			if err != nil {
				t.Fatalf("read %s's floor: %v", name, err)
			}
			stats, err := b.Domain(name).log.Stats(t.Context())
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			row.Domain, row.Floor, row.At = name, max(row.Floor, d.since[name]+1), time.Now().UTC()
			row.RemovedFrom = stats.CreatedAt.UTC()
			if err := b.fleet.PutFloor(t.Context(), row); err != nil {
				t.Fatalf("leave the tail's floor on %s: %v", name, err)
			}
		}
	}
	// THE TRACKER LOSES ITS START, which A's snapshot covers.
	tracker := b.Domain(worklet.Domain{}.Name())
	barrierOn(t, tracker)
	if err := tracker.log.Purge(t.Context(), 2); err != nil {
		t.Fatalf("purge the tracker's log: %v", err)
	}
	stop(e, back)
	return d
}

// streamNamed is the stream of a registered domain.
func streamNamed(t *testing.T, domain string) string {
	t.Helper()
	entry, found := registrationFor(domain)
	if !found {
		t.Fatalf("no domain is named %s", domain)
	}
	return entry.Domain.Stream().Name
}

// bringBack replaces one stream's directory in the broker store at to with the one in
// the copy at from.
func bringBack(t *testing.T, to, from, stream string) {
	t.Helper()
	brought := 0
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() || entry.Name() != stream {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		brought++
		if err := os.RemoveAll(filepath.Join(to, rel)); err != nil {
			return err
		}
		if err := os.CopyFS(filepath.Join(to, rel), os.DirFS(path)); err != nil {
			return err
		}
		return fs.SkipDir
	})
	if err != nil || brought != 1 {
		t.Fatalf("bring %s back from the copy: %d directories, %v", stream, brought, err)
	}
}

// stoppedCheckpoint is where a stopped node's rows stand on stream.
func stoppedCheckpoint(t *testing.T, b *config.Bootstrap, stream string) statelog.Position {
	t.Helper()
	cursors, err := statelog.CursorsInFile(t.Context(), store.ReplicatedPath(b.Store.Path, b.Store.ReplicatedPath))
	if err != nil {
		t.Fatalf("read the stopped node's checkpoints: %v", err)
	}
	return cursors[stream].Position
}

// vectorOf is one page's vector as the embedding duty records it.
func vectorOf(e *Engine, page, text string, rev uint64) search.VectorRecord {
	const dim = 8
	subject := search.Subject{Source: search.SourcePage, ID: page}
	return search.VectorRecord{
		RecordEnvelope: search.RecordEnvelope{
			V: search.Domain{}.RecordVersion(), OpID: fmt.Sprintf("op-%s-%s", page, text),
			Subject: subject, Op: search.OpEmbed, CreatedAt: time.Now().UTC(),
			Writer: e.core.Load().nodeID,
			Scope:  statelog.ScopeSet{Paths: []string{search.ScopePath("ENG", subject)}},
		},
		Container: "ENG", Model: "suite-embed", Dim: dim, SourceRev: rev, TextSHA: text,
		Embedding: bytes.Repeat([]byte{0, 0, 128, 63}, dim),
	}
}

// putVector publishes one page's vector as the embedding duty does, and answers its
// sequence.
func putVector(t *testing.T, e *Engine, page, text string, rev uint64) uint64 {
	t.Helper()
	rec := vectorOf(e, page, text, rev)
	body, err := rec.Encode()
	if err != nil {
		t.Fatalf("encode %s's vector: %v", page, err)
	}
	env, err := search.Domain{}.Envelope(body)
	if err != nil {
		t.Fatalf("read %s's envelope: %v", page, err)
	}
	res, err := e.core.Load().log.Domain(search.Domain{}.Name()).publisher.Publish(t.Context(), statelog.Request{
		Subject: env.Subject, Scope: env.Scope, OpID: rec.OpID, Pattern: statelog.PatternAdditive,
		Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			stamped := rec
			stamped.Gen, stamped.Writer = stamp.Gen, stamp.Writer
			payload, err := stamped.Encode()
			return statelog.Decision{Payload: payload}, err
		},
	})
	if err != nil || res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("publish %s's vector: %+v, %v", page, res, err)
	}
	return res.Position.Seq
}

// holdsSince waits for e to hold what was written since the restore beside its own rows
// of what nobody touched, and says what it holds when it does not.
func (d *restoredOwnLogs) holdsSince(t *testing.T, e *Engine) {
	t.Helper()
	text := func(page, want string) bool {
		return countRows(t, e, `SELECT COUNT(*) FROM kb_vectors WHERE source_id = ? AND text_sha = ?`,
			page, want) == 1
	}
	for page, want := range map[string]string{
		"both-sides": "since", "since-only": "since", "untouched": d.untouched, "tail-0": "tail"} {
		waitUntil(t, 10*time.Second, fmt.Sprintf("%s's vector to be the one of the %s", page, want),
			func() bool { return text(page, want) })
	}
	waitUntil(t, 10*time.Second, "the day another node published since the restore", func() bool {
		return countRows(t, e, `SELECT COUNT(*) FROM usage_turns WHERE day = '2026-01-01' AND node = ? AND turns = 9`,
			d.b.Node.ID) == 1
	})
}

// A NODE READS ITS OWN COPY OF A RESTORED LOG FROM THE FIRST RECORD WRITTEN SINCE, by
// whichever way it comes to it: re-anchoring its rows, or adopting a snapshot taken
// before the restore. Followed from the end, a page embedded since keeps no vector here
// or the one the log lost, and a day another node published since stays missing.
//
// Mutations: the end in place of the first record since, in the reanchor and in the
// copy, and both cases lose what was written since; the copy left at its own
// checkpoint, and it stands past the end or skips what lies below it; the copy held to
// the floor the tail left, and no snapshot is usable.
func TestANodeReadsARestoredLogFromTheFirstRecordSince(t *testing.T) {
	t.Parallel()
	own := []string{search.Domain{}.Name(), usage.Domain{}.Name()}
	for name, past := range map[string]bool{"the log ends below its rows": false, "the log was written past them": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredOwnLogs(t, true, past, false)

			// ADOPTED, by a node that has no rows.
			c, back := bootNodeWith(t, &d.c, d.cfg, d.offered)
			for _, name := range own {
				if at := c.core.Load().log.Domain(name).runner.Committed(); at.Generation != 1 {
					t.Errorf("the copy's %s stands at %s, want the generation after its own", name, at)
				}
			}
			d.holdsSince(t, c)
			c.Stop(context.Background())
			back.Close(context.Background())

			// RE-ANCHORED, by the node whose rows hold the tail.
			a, _ := bootNode(t, &d.a, d.cfg)
			running := a.core.Load().log.Domain(own[0])
			waitUntil(t, 10*time.Second, "node A to find its vectors on another history", func() bool {
				a.core.Load().log.publishPositions(t.Context())
				return running.runner.StreamIdentity() != nil
			})
			view, err := a.ReanchorStatus(t.Context(), running.spec.Name)
			if err != nil || view.Case != statelog.ReanchorRestored || view.Cursor != d.since[own[0]]-1 {
				t.Fatalf("ReanchorStatus = %+v, %v, want the restored case at %d, below the first record since",
					view, err, d.since[own[0]]-1)
			}
			reanchorWhatItIsAheadOn(t, a)
			d.holdsSince(t, a)
		})
	}
}

// A COPY OF A LOG NOBODY RESTORED IS FOLLOWED FROM ITS OWN CHECKPOINT, at its own
// generation: what is above it is the tail the donor had not applied yet.
//
// Mutation: place every copy, and a fleet that lost nothing opens a generation on each
// adoption, each of which publishes every usage day of the fleet once more.
func TestACopyOfALogNobodyRestoredKeepsItsCheckpoint(t *testing.T) {
	t.Parallel()
	d := stageRestoredOwnLogs(t, false, false, false)
	c, _ := bootNodeWith(t, &d.c, d.cfg, d.offered)
	d.holdsSince(t, c)
	for _, name := range []string{search.Domain{}.Name(), usage.Domain{}.Name()} {
		at := c.core.Load().log.Domain(name).runner.Committed()
		if at.Generation != 0 || at.Seq < d.checkpoint[name] {
			t.Errorf("the copy's %s stands at %s, want generation 0 from %d", name, at, d.checkpoint[name])
		}
	}
}

// A NODE THAT WAS AWAY WHILE A LOG WAS RESTORED FINDS IT RESTORED, also where the log was
// written past its checkpoint since and keeps no record there to compare. Taken as its
// own history it goes on from above, and what was written below since is read by nothing.
// On a log nobody restored the same gap is ordinary compaction, and nothing happens.
//
// Mutations: the end alone decides, or a record that is gone settles it, and the
// restored case goes unnoticed; any gap counts as a restore, and the other one opens a
// generation on every restart.
func TestANodeThatWasAwayFindsARestoredLogWithNothingAtItsCheckpoint(t *testing.T) {
	t.Parallel()
	own := []string{search.Domain{}.Name(), usage.Domain{}.Name()}
	t.Run("restored", func(t *testing.T) {
		t.Parallel()
		d := stageRestoredOwnLogs(t, true, false, true)
		a, _ := bootNode(t, &d.a, d.cfg)
		for _, name := range own {
			running := a.core.Load().log.Domain(name)
			waitUntil(t, 10*time.Second, "node A to find "+name+" on another history", func() bool {
				a.core.Load().log.publishPositions(t.Context())
				return running.runner.StreamIdentity() != nil
			})
		}
		reanchorWhatItIsAheadOn(t, a)
		d.holdsSince(t, a)
	})
	t.Run("never restored", func(t *testing.T) {
		t.Parallel()
		d := stageRestoredOwnLogs(t, false, false, true)
		a, _ := bootNode(t, &d.a, d.cfg)
		d.holdsSince(t, a)
		for _, name := range own {
			running := a.core.Load().log.Domain(name)
			if _, err := running.runner.VerifyCheckpoint(t.Context()); err != nil {
				t.Fatalf("verify %s's checkpoint: %v", name, err)
			}
			if at := running.runner.Committed(); at.Generation != 0 || running.runner.StreamIdentity() != nil {
				t.Errorf("%s stands at %s, identity %v, on a log nobody restored", name, at,
					running.runner.StreamIdentity())
			}
		}
	})
}

// reanchorForced re-anchors running on e, whose rows lack records that are gone from the
// log: refused, naming them, until the operator accepts it.
func reanchorForced(t *testing.T, e *Engine, running *runningLog) {
	t.Helper()
	first, _, err := running.log.Bounds(t.Context())
	if err != nil {
		t.Fatalf("read the log's ends: %v", err)
	}
	view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
	if err != nil || !strings.Contains(view.Lacking, fmt.Sprintf("starts at %d now", first)) {
		t.Fatalf("ReanchorStatus = %+v, %v, want what this node's rows lack", view, err)
	}
	ask := ReanchorRequest{Stream: running.spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator}
	if _, err := e.Reanchor(t.Context(), ask); !errors.Is(err, statelog.ErrReanchorRefused) {
		t.Fatalf("a reanchor over records that are gone answered %v, want a refusal", err)
	}
	ask.Force = true
	if _, err := e.Reanchor(t.Context(), ask); err != nil {
		t.Fatalf("the reanchor the operator accepted: %v", err)
	}
}

// trimBelow removes running's records below to as a tick does, whatever its terms permit.
func trimBelow(t *testing.T, back *Backends, running *runningLog, to uint64) {
	t.Helper()
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read %s: %v", running.spec.Name, err)
	}
	name, at := running.domain.Name(), running.runner.Committed()
	was, _, err := back.Fleet.Floor(t.Context(), name)
	if err != nil {
		t.Fatalf("read %s's floor: %v", name, err)
	}
	now, err := running.log.Clock(t.Context())
	if err != nil {
		t.Fatalf("read %s's clock: %v", name, err)
	}
	newest, err := newestBelow(t.Context(), running.log.Since, to, now)
	if err != nil {
		t.Fatalf("find the newest record of %s below %d: %v", name, to, err)
	}
	r := &retention{fleet: back.Fleet, nodeID: "node-trim"}
	if first, err := r.apply(t.Context(), running.log, running.domain, at.Generation, statelog.TrimDecision{
		To: to, Terms: []statelog.Term{{Name: statelog.TermApplied, Seq: to, Known: true}},
	}, statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}, stats.CreatedAt, newest,
		fleetInputs{at: time.Now().UTC(), previous: map[string]coord.TrimFloor{name: was}}); err != nil || first != to {
		t.Fatalf("trim %s below %d: %d, %v", name, to, first, err)
	}
}

// ROWS THAT LACK WHAT A TRIM REMOVED OF A RESTORED LOG SAY SO. A node away while a log
// was restored, written and trimmed again finds nothing of it at its checkpoint, and
// what its reanchor would follow the log from is what the trim left: it asks a peer for a
// snapshot instead, and a reanchor goes on without the records only on the operator's word.
//
// Mutations: the start alone decides, and the reanchor serves a hole nobody hears of; the
// heartbeat asks nothing, and the node waits for an operator with a donor beside it; any
// raised start counts, and [TestANodeThatWasAwayFindsARestoredLogWithNothingAtItsCheckpoint]
// is refused over records that were only replaced.
func TestANodeAwayWhileARestoredLogWasTrimmedAsksForASnapshot(t *testing.T) {
	t.Parallel()
	vectors := search.Domain{}.Name()
	d := stageRestoredOwnLogs(t, true, true, false)
	a, back := bootNode(t, &d.a, d.cfg)
	s := a.core.Load().log
	running := s.Domain(vectors)
	asked := make(chan struct{}, 1)
	s.rejoinMu.Lock()
	s.rejoin = func(context.Context) error {
		select {
		case asked <- struct{}{}:
		default:
		}
		return nil
	}
	s.rejoinMu.Unlock()
	beat := func() bool {
		s.publishPositions(t.Context())
		return running.lacksSince.Load()
	}
	waitUntil(t, 10*time.Second, "node A to find its vectors on another history", func() bool {
		beat()
		return running.runner.StreamIdentity() != nil
	})
	if beat() {
		t.Fatal("a node whose log still holds every record since the restore says it lacks some")
	}

	// THE TRIM, its row before its purge, past the first two records since.
	// NOT BESIDE THE NODE'S OWN DUTY, whose tick would put back the row it had read.
	quietRetention(t, a)
	trimBelow(t, back, running, d.since[vectors]+2)
	waitUntil(t, 10*time.Second, "node A to say what its rows lack", beat)
	select {
	case <-asked:
	case <-time.After(20 * time.Second): //fixedwait:liveness
		t.Fatal("node A lacks records only a peer holds, and asked for no snapshot")
	}
	need, err := s.replayable(t.Context(), s.openLogs())
	if err != nil || !slices.Contains(need.behind, vectors) {
		t.Fatalf("the join it asks for finds %v behind (%v), want %s among them", need.behind, err, vectors)
	}
	quietHeartbeat(s)
	reanchorForced(t, a, running)
}

// A LOG RESTORED, WRITTEN PAST A NODE'S ROWS AND TRIMMED PAST THEM AGAIN IS STILL
// ANOTHER HISTORY, though it holds no record of it down there any more: it starts one past
// the checkpoint, as a log does whose trim removed only what the node had consumed. By the
// newest record removed the two are told apart, at the node and for a copy of its rows.
//
// Mutations: the runner asks nothing of the trim, and the node goes on serving without
// the records; the copy is not held to it, and a new node adopts the same hole.
func TestANodeARestoredLogWasTrimmedPastFindsItAnotherHistory(t *testing.T) {
	t.Parallel()
	vectors := search.Domain{}.Name()
	for name, restored := range map[string]bool{"restored": true, "never restored": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredOwnLogs(t, restored, true, false)
			b, back := bootNode(t, &d.b, d.cfg)
			quietRetention(t, b)
			trimBelow(t, back, b.core.Load().log.Domain(vectors), d.checkpoint[vectors]+1)
			b.Stop(context.Background())
			back.Close(context.Background())

			a, _ := bootNode(t, &d.a, d.cfg)
			quietRetention(t, a)
			s := a.core.Load().log
			quietHeartbeat(s)
			running := s.Domain(vectors)
			stats, err := running.log.Stats(t.Context())
			if err != nil || stats.FirstSeq != d.checkpoint[vectors]+1 {
				t.Fatalf("the premise: the vectors start at %d (%v), want one past node A's checkpoint at %d",
					stats.FirstSeq, err, d.checkpoint[vectors])
			}
			copied := statelog.Manifest{Domains: map[string]statelog.DomainPosition{}}
			for _, l := range s.running() {
				cp, _, err := statelog.CheckpointOf(t.Context(), s.estate(), l.spec.Name)
				if err != nil {
					t.Fatalf("read %s's checkpoint: %v", l.spec.Name, err)
				}
				copied.Domains[l.domain.Name()] = statelog.DomainPosition{Stream: cp.At.Stream, Generation: cp.At.Generation,
					Seq: cp.At.Seq, StreamCreatedAt: cp.KeyedTo, CheckpointStoredAt: cp.StoredAt, NewestStoredAt: cp.NewestAt}
			}
			if !restored {
				if _, err := running.runner.VerifyCheckpoint(t.Context()); err != nil || running.runner.StreamIdentity() != nil {
					t.Fatalf("on a log nobody restored its rows are %v (%v)", running.runner.StreamIdentity(), err)
				}
				waitUntil(t, 10*time.Second, "node A to follow the vectors to their end", func() bool {
					at := running.runner.Committed()
					return at.Generation == 0 && at.Seq == stats.LastSeq
				})
				if _, refused, unread := s.weighCopy(t.Context(), s.openLogs(), copied); refused != nil || unread != nil {
					t.Fatalf("a copy of its rows is refused: %v, %v", refused, unread)
				}
				return
			}
			waitUntil(t, 10*time.Second, "node A to say what its rows lack", func() bool {
				s.publishPositions(t.Context())
				return running.runner.StreamIdentity() != nil && running.lacksSince.Load()
			})
			if need, err := s.replayable(t.Context(), s.openLogs()); err != nil || !slices.Contains(need.behind, vectors) {
				t.Fatalf("a join finds %v behind (%v), want %s among them", need.behind, err, vectors)
			}
			if _, refused, unread := s.weighCopy(t.Context(), s.openLogs(), copied); unread != nil ||
				!errors.Is(refused, statelog.ErrCopyUnusable) || !strings.HasPrefix(refused.Error(), vectors) {
				t.Fatalf("a copy of its rows is weighed as %v (%v), want it refused by its vectors", refused, unread)
			}

			// THE OPERATOR'S WORD HOLDS: what it went on without is not found missing again.
			reanchorForced(t, a, running)
			gone, err := s.removedOf(running.domain)(t.Context(), stats.CreatedAt, stats.LastSeq)
			if err != nil || gone.NewestAt.IsZero() {
				t.Fatalf("the trim says it removed %+v (%v), want the newest record it did", gone, err)
			}
			cp, _, err := statelog.CheckpointOf(t.Context(), s.estate(), running.spec.Name)
			if err != nil || cp.At.Generation != 1 || gone.Newer(cp.NewestAt) {
				t.Fatalf("re-anchored, the rows stand at %+v (%v), want them past a record of %s", cp, err, gone.NewestAt)
			}
			waitUntil(t, 10*time.Second, "node A to follow the vectors to their end", func() bool {
				at := running.runner.Committed()
				return running.runner.StreamIdentity() == nil && at.Generation == 1 && at.Seq == stats.LastSeq
			})
		})
	}
}

// A COPY IS WEIGHED BY THE STREAM ITS POSITION IS ON, as one reading had both. A reanchor
// moves a runner to another stream at any moment, and a position on the old one beside the
// new one's instant is held to a trim that never touched its history.
//
// Mutation: weigh by the instant the position is on now.
func TestAHealthIsWeighedByTheStreamItsPositionIsOn(t *testing.T) {
	t.Parallel()
	days, made := usage.Domain{}, time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	fleet := coordmem.NewFleet()
	if err := fleet.PutFloor(t.Context(), coord.TrimFloor{Domain: days.Name(), At: made,
		Floor: 40, Removed: 40, RemovedFrom: made}); err != nil {
		t.Fatalf("publish the row: %v", err)
	}
	read := (&stateLog{fleet: fleet}).readFloors(t.Context())
	for name, tc := range map[string]struct {
		keyed time.Time
		want  statelog.FloorState
	}{
		"the stream trimmed": {keyed: made, want: statelog.FloorReplaying},
		"another stream":     {keyed: made.Add(-time.Hour), want: statelog.FloorOK},
	} {
		first, last := uint64(1), uint64(100)
		got, err := floored(statelog.Health{Position: statelog.Position{Stream: days.Stream().Name, Seq: 10},
			KeyedTo: tc.keyed, FirstSeq: &first, LastSeq: &last}, days, read)
		if err != nil || got.Floor.State != tc.want {
			t.Errorf("on %s the copy reads %v (%v), want %v", name, got.Floor.State, err, tc.want)
		}
	}
}

// WHAT A TRIM REMOVED OF A STREAM is what its row says of that very stream, never the
// row's floor: that also follows the log's start past a replaced record, and a log brought
// back shorter would refuse every copy by it. A row nobody can read answers nothing.
//
// Mutations: answer the floor, and a copy that can read every record is refused; believe
// a number past the log's end, and one of a log that came back shorter is.
func TestWhatATrimRemovedIsSaidOfItsOwnStreamAlone(t *testing.T) {
	t.Parallel()
	days, made := usage.Domain{}, time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		row   *coord.TrimFloor
		last  uint64
		below uint64
	}{
		"no tick has run":             {last: 100},
		"it removed some":             {row: &coord.TrimFloor{Floor: 90, Removed: 40, RemovedFrom: made}, last: 100, below: 40},
		"it removed all":              {row: &coord.TrimFloor{Floor: 90, Removed: 90, RemovedFrom: made}, last: 89, below: 90},
		"it removed none":             {row: &coord.TrimFloor{Floor: 90, RemovedFrom: made}, last: 100},
		"it removed another stream's": {row: &coord.TrimFloor{Floor: 90, Removed: 40, RemovedFrom: made.Add(-time.Hour)}, last: 100},
		"the log came back shorter":   {row: &coord.TrimFloor{Floor: 90, Removed: 40, RemovedFrom: made}, last: 30},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmem.NewFleet()
			if tc.row != nil {
				tc.row.Domain, tc.row.At = days.Name(), made
				if err := fleet.PutFloor(t.Context(), *tc.row); err != nil {
					t.Fatalf("publish the row: %v", err)
				}
			}
			read := (&stateLog{fleet: fleet}).readFloors(t.Context())
			if gone, err := read.removed(days.Name(), made, tc.last); err != nil || gone.Below != tc.below {
				t.Errorf("removed below %d (%v), want %d", gone.Below, err, tc.below)
			}
			if reach, err := read.reach(days, 0, made, tc.last); err != nil || reach != tc.below {
				t.Errorf("a copy is held to %d (%v), want %d", reach, err, tc.below)
			}
		})
	}
	unread := (&stateLog{fleet: &oneFloorUnread{fleetRegister: coordmem.NewFleet(), domain: days.Name()}}).readFloors(t.Context())
	// WHO COMPARES ROWS WITH THE LOG goes on without it, or an applier applied nothing
	// until somebody removed the row.
	s := &stateLog{fleet: &oneFloorUnread{fleetRegister: coordmem.NewFleet(), domain: days.Name()}}
	if gone, err := s.removedOf(days)(t.Context(), made, 100); err != nil || gone != (statelog.Removed{}) {
		t.Errorf("under a row nobody could read the rows are compared with %+v (%v), want nothing", gone, err)
	}
	if s.removedOf(worklet.Domain{}) != nil {
		t.Error("a log that claims an identity is compared by what the trim removed")
	}
	if _, err := unread.reach(days, 0, made, 100); !errors.Is(err, coord.ErrFloorUnreadable) {
		t.Errorf("a copy was weighed against a row nobody could read (%v)", err)
	}
}

// A RECORD THAT LANDS BETWEEN A BEAT'S TWO READS IS NO RESTORE. The checkpoint is held to
// the log's end as it was read before it, so a busy log costs no beat a search for what its
// rows lack. A context that has ended lets no read answer, which would keep the old finding.
//
// Mutation: hold the end to the checkpoint as it is now.
func TestARecordLandingWithinABeatIsNoRestore(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	running := s.Domain(usage.Domain{}.Name())
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the usage log: %v", err)
	}
	usageCheckpoint(t, e, 1)
	waitUntil(t, 10*time.Second, "the checkpoint to pass the end as it was read", func() bool {
		return running.runner.Committed().Seq > stats.LastSeq
	})
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	at := running.runner.Committed()
	running.lacksSince.Store(true)
	if !s.observeLacking(ended, running, at, stats) {
		t.Fatal("a checkpoint past the end asked nothing: the premise fails")
	}
	at.Seq = stats.LastSeq
	if s.observeLacking(ended, running, at, stats) {
		t.Error("a log that ends at the checkpoint as it was read is taken for another history")
	}
}
