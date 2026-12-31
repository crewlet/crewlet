package engine

import (
	"cmp"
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
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// restoredUsage is a fleet whose usage log came back from an older copy, every other log
// untouched: the one log each node follows from its own rows.
type restoredUsage struct {
	// a holds the tail the copy missed, b was the copy's age and wrote the restored
	// log since, and c is a node with no rows yet. One broker directory.
	a, b, c config.Bootstrap
	cfg     *config.Company

	// checkpoint is where a's rows stood on the log when it stopped, and since the
	// first sequence b was given on it after the restore.
	checkpoint, since uint64

	// untouched is the turns of the day the copy held and no node lost.
	untouched int

	// offered puts the snapshot a took of the tail on offer to a node that boots.
	offered func(*Backends)
}

// The turns a restored log's days hold, by what wrote them.
const (
	turnsOfCopy = iota + 1
	turnsOfTail
	turnsSince
	turnsAgain
)

// restoredDay is the day every record of these cases is of: each names a node of its own,
// none of them in the fleet, whose days no node derives again. Inside the usage history,
// past which no node puts a lost day back either.
var restoredDay = time.Now().UTC().AddDate(0, 0, -40).Format(time.DateOnly)

// putDay publishes node's day at turns on e's usage log, and answers its sequence.
func putDay(t *testing.T, e *Engine, node string, turns int) uint64 {
	t.Helper()
	return publishTurns(t, e.core.Load().log.Domain(usageName), node, restoredDay, turns).Position.Seq
}

// stageRestoredUsage stages it for real: a writes, the broker is copied, a writes the
// tail, the usage log's own directory is brought back from the copy (not where restored
// is false), and b writes it since, times over so that the log ends above a's checkpoint
// where past is set. With replaced it does, and holds nothing at a's checkpoint any more:
// a later record of the same subject took its place, as on any log that keeps one record
// a subject, and the log starts at the first one since. The tracker then loses its start,
// so a node with no rows has to adopt.
func stageRestoredUsage(t *testing.T, restored, past, replaced bool) restoredUsage {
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
	d := restoredUsage{a: node("node-a"), b: node("node-b"), c: node("node-c"), untouched: turnsOfCopy}
	brokertest.StoreIn(&d.a.Stream, filepath.Join(base, "stream"))
	d.b.Stream, d.c.Stream = d.a.Stream, d.a.Stream
	SeedStore(t, &d.a)
	SeedStore(t, &d.c)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	d.cfg = cfg
	stop := func(e *Engine, back *Backends) {
		e.Stop(context.Background())
		back.Close(context.Background())
	}

	// WHAT THE COPY HOLDS.
	e, back := bootNode(t, &d.a, cfg)
	waitUntil(t, 20*time.Second, "node A to admit seats", hydrated(t, e))
	putDay(t, e, "untouched", turnsOfCopy)
	putDay(t, e, "both-sides", turnsOfCopy)
	stop(e, back)
	copyDir := filepath.Join(base, "copy")
	copyStoppedBroker(t, copyDir, d.a.Stream.StoreDir)
	if err := os.CopyFS(filepath.Dir(d.b.Store.Path), os.DirFS(filepath.Dir(d.a.Store.Path))); err != nil {
		t.Fatalf("copy node A's store as node B's: %v", err)
	}

	// THE TAIL, and the snapshot A takes of it. Its last record is "tail-last"'s, which a
	// later one of the same day replaces.
	e, back = bootNode(t, &d.a, cfg)
	waitUntil(t, 20*time.Second, "node A to admit seats again", hydrated(t, e))
	putDay(t, e, "both-sides", turnsOfTail)
	const tail = 6
	for i := range tail {
		putDay(t, e, fmt.Sprintf("tail-%d", i), turnsOfTail)
	}
	putDay(t, e, d.a.Node.ID, turnsOfTail)
	putDay(t, e, "tail-last", turnsOfTail)
	// AND THE TRACKER'S FIRST RECORD, which that log loses below: nothing else is sure to have put one there by now.
	const trackerStart = 2
	trackerName := worklet.Domain{}.Name()
	aTracker := e.core.Load().log.Domain(trackerName)
	first := barrierOn(t, aTracker)
	waitUntil(t, 20*time.Second, "node A to hold the tracker's first record", func() bool {
		return aTracker.runner.Committed().Seq >= first
	})
	d.offered = snapshotOf(t, e, d.a.Node.ID)
	stop(e, back)
	// READ OFF THE STOPPED FILE: the node's own publisher writes until then.
	d.checkpoint = stoppedCheckpoint(t, &d.a, streamNamed(t, usageName)).Seq
	covers := stoppedCheckpoint(t, &d.a, streamNamed(t, trackerName)).Seq

	// THE RESTORE, into a directory of its own ([restoreBroker]).
	from := d.a.Stream.StoreDir
	now := filepath.Join(base, "now")
	copyStoppedBroker(t, now, from)
	if restored {
		bringBack(t, now, copyDir, streamNamed(t, usageName))
	}
	restoreBroker(t, now, &d.a, &d.b, &d.c)

	// WRITTEN SINCE, by a node whose rows are the copy's age.
	e, back = bootNode(t, &d.b, cfg)
	b := e.core.Load().log
	days := b.Domain(usageName)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, e))
	d.since = putDay(t, e, "both-sides", turnsSince)
	putDay(t, e, "since-only", turnsSince)
	putDay(t, e, d.b.Node.ID, turnsSince)
	if past {
		for i := range 3 * tail {
			putDay(t, e, fmt.Sprintf("since-%d", i), turnsSince)
		}
	}
	if replaced {
		// THE DAY THE COPY HELD TOO, so the log starts at the first record since.
		d.untouched = turnsAgain
		putDay(t, e, "untouched", d.untouched)
		for turns, seq := turnsAgain, uint64(0); seq <= d.checkpoint; turns++ {
			seq = putDay(t, e, "tail-last", turns)
		}
		if _, _, _, held, err := days.log.At(t.Context(), d.checkpoint); err != nil || held {
			t.Fatalf("the log still holds a record at node A's checkpoint %d (%v), %v, so nothing is staged",
				d.checkpoint, held, err)
		}
		if first, _, err := days.log.Bounds(t.Context()); restored && (err != nil || first != d.since || first <= 1) {
			t.Fatalf("the log starts at %d (%v), want the first record since at %d, past 1", first, err, d.since)
		}
	}
	if restored {
		// NODE B'S TRIM IS STOPPED FIRST, whose tick would put back the row it had read.
		quietRetention(t, e)
		// THE FLOOR OF THE TAIL OUTLIVES IT: a tick publishes where the log starts,
		// which rises with every replaced record, and lowers it only past the log's end.
		row, _, err := b.fleet.Floor(t.Context(), usageName)
		if err != nil {
			t.Fatalf("read the usage log's floor: %v", err)
		}
		stats, err := days.log.Stats(t.Context())
		if err != nil {
			t.Fatalf("read the usage log: %v", err)
		}
		row.Domain, row.Floor, row.At = usageName, max(row.Floor, d.since+1), time.Now().UTC()
		row.RemovedFrom = stats.CreatedAt.UTC()
		if err := coordtest.SetFloor(t.Context(), b.fleet, row); err != nil {
			t.Fatalf("leave the tail's floor on the usage log: %v", err)
		}
	}
	// THE TRACKER LOSES ITS START, which A's snapshot covers.
	if covers+1 < trackerStart {
		t.Fatalf("the premise: node A's rows end at %d of the tracker's log, so they don't cover what it loses below %d",
			covers, trackerStart)
	}
	tracker := b.Domain(trackerName)
	barrierOn(t, tracker)
	if err := tracker.log.Purge(t.Context(), trackerStart); err != nil {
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

// holdsSince waits for e to hold what was written since the restore beside its own rows
// of what nobody touched, and says what it holds when it does not.
func (d *restoredUsage) holdsSince(t *testing.T, e *Engine) {
	t.Helper()
	for node, turns := range map[string]int{"both-sides": turnsSince, "since-only": turnsSince,
		"untouched": d.untouched, "tail-0": turnsOfTail} {
		waitUntil(t, 10*time.Second, fmt.Sprintf("%s's day to be at %d turn(s)", node, turns), func() bool {
			return countRows(t, e, `SELECT COUNT(*) FROM usage_turns WHERE day = ? AND node = ? AND turns = ?`,
				restoredDay, node, turns) == 1
		})
	}
}

// howItJoined is what e decided about a snapshot, as e itself has it: the ones it adopted, and which logs its rows can't be
// read on from now. The process's log can't say, since a case beside this one may be capturing it.
func howItJoined(t *testing.T, e *Engine) string {
	t.Helper()
	var adopted []string
	if err := e.backends.Store.Read(t.Context(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(t.Context(),
			`SELECT donor, completed_at IS NOT NULL FROM statelog_adoption ORDER BY started_at`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var donor string
			var complete bool
			if err := rows.Scan(&donor, &complete); err != nil {
				return err
			}
			adopted = append(adopted, fmt.Sprintf("%s's (complete: %v)", donor, complete))
		}
		return rows.Err()
	}); err != nil {
		return fmt.Sprintf("what it adopted can't be read: %v", err)
	}
	s := e.core.Load().log
	need, err := s.replayable(t.Context(), s.openLogs())
	return fmt.Sprintf("it adopted the snapshots %q, its logs %q begin after its rows and %q were re-anchored past them (%v)",
		adopted, need.behind, need.passed, err)
}

// A NODE READS ITS OWN COPY OF A RESTORED LOG FROM THE FIRST RECORD WRITTEN SINCE, by
// whichever way it comes to it: re-anchoring its rows, or adopting a snapshot taken
// before the restore. Followed from the end, a day another node published since stays
// missing here, or as the log lost it.
//
// Mutations: the end in place of the first record since, in the reanchor and in the
// copy, and both cases lose what was written since; the copy left at its own
// checkpoint, and it stands past the end or skips what lies below it; the copy held to
// the floor the tail left, and no snapshot is usable.
func TestANodeReadsARestoredLogFromTheFirstRecordSince(t *testing.T) {
	t.Parallel()
	for name, past := range map[string]bool{"the log ends below its rows": false, "the log was written past them": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredUsage(t, true, past, false)

			// ADOPTED, by a node that has no rows.
			c, back := adoptsAtBoot(t, &d.c, d.cfg, d.offered)
			if at := c.core.Load().log.Domain(usageName).runner.Committed(); at.Generation != 1 {
				t.Errorf("the copy stands at %s, want the generation after its own: %s", at, howItJoined(t, c))
			}
			d.holdsSince(t, c)
			c.Stop(context.Background())
			back.Close(context.Background())

			// RE-ANCHORED, by the node whose rows hold the tail.
			a, _ := bootNode(t, &d.a, d.cfg)
			running := a.core.Load().log.Domain(usageName)
			waitUntil(t, 10*time.Second, "node A to find its usage days on another history", func() bool {
				a.core.Load().log.publishPositions(t.Context())
				return running.runner.StreamIdentity() != nil
			})
			view, err := a.ReanchorStatus(t.Context(), running.spec.Name)
			if err != nil || view.Case != statelog.ReanchorRestored || view.Cursor != d.since-1 {
				t.Fatalf("ReanchorStatus = %+v, %v, want the restored case at %d, below the first record since",
					view, err, d.since-1)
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
	d := stageRestoredUsage(t, false, false, false)
	c, _ := adoptsAtBoot(t, &d.c, d.cfg, d.offered)
	d.holdsSince(t, c)
	if at := c.core.Load().log.Domain(usageName).runner.Committed(); at.Generation != 0 || at.Seq < d.checkpoint {
		t.Errorf("the copy stands at %s, want generation 0 from %d", at, d.checkpoint)
	}
}

// A NODE WITH NO ROWS THAT WAS OFFERED NOTHING AT ITS BOOT ASKS AGAIN AS IT RUNS. It comes up
// meanwhile, reads alone what the logs still hold, and takes no seat: a log of its lost its start,
// so only a snapshot fills it. A peer that has one later is found without a restart, and what this
// node read alone is no reason against that peer's older copy of the same log.
//
// Mutations: only the boot asks, or a checkpoint at zero is no reason to, and the node stays without
// the tracker's rows for good; an answer of nobody ends the asking.
func TestANodeWithNoRowsAdoptsASnapshotOfferedAfterItsBoot(t *testing.T) {
	t.Parallel()
	d := stageRestoredUsage(t, true, true, false)
	c, back := bootNode(t, &d.c, d.cfg)
	s := c.core.Load().log
	days := s.Domain(usageName)
	waitUntil(t, 20*time.Second, "node C to read the usage log alone", func() bool {
		stats, err := days.log.Stats(t.Context())
		return err == nil && days.runner.Committed().Seq >= stats.LastSeq
	})
	const tail = `SELECT COUNT(*) FROM usage_turns WHERE day = ? AND node = 'tail-0'`
	if n, lacks := adoptions(t, back), countRows(t, c, tail, restoredDay) == 0; n != 0 || !lacks || c.StateLogHydrated(t.Context()) {
		t.Fatalf("node C adopted %d snapshots with none on offer, lacks what the restore took: %v, and admits seats: %v",
			n, lacks, c.StateLogHydrated(t.Context()))
	}

	waitUntil(t, 30*time.Second, "node C to ask as it runs, and hear of none", func() bool {
		s.publishPositions(t.Context())
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		return !s.rejoining && s.rejoinPause > 0
	})

	d.offered(back)
	adoptsAfter(t, c, 0)
	d.holdsSince(t, c)
	waitUntil(t, 20*time.Second, "node C to admit seats", hydrated(t, c))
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
	t.Run("restored", func(t *testing.T) {
		t.Parallel()
		d := stageRestoredUsage(t, true, false, true)
		a, _ := bootNode(t, &d.a, d.cfg)
		running := a.core.Load().log.Domain(usageName)
		waitUntil(t, 10*time.Second, "node A to find its usage days on another history", func() bool {
			a.core.Load().log.publishPositions(t.Context())
			return running.runner.StreamIdentity() != nil
		})
		reanchorWhatItIsAheadOn(t, a)
		d.holdsSince(t, a)
	})
	t.Run("never restored", func(t *testing.T) {
		t.Parallel()
		d := stageRestoredUsage(t, false, false, true)
		a, _ := bootNode(t, &d.a, d.cfg)
		d.holdsSince(t, a)
		running := a.core.Load().log.Domain(usageName)
		if _, err := running.runner.VerifyCheckpoint(t.Context()); err != nil {
			t.Fatalf("verify the checkpoint: %v", err)
		}
		if at := running.runner.Committed(); at.Generation != 0 || running.runner.StreamIdentity() != nil {
			t.Errorf("the rows stand at %s, identity %v, on a log nobody restored", at,
				running.runner.StreamIdentity())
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

// registered is where the register has the nodes, as a tick reads it: what the trim finds there again before its purge
// is never behind it, and a position that only a test holds would be.
func registered(t *testing.T, back *Backends) []coord.NodePositions {
	t.Helper()
	rows, _, err := back.Fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatalf("read where the nodes stand: %v", err)
	}
	return rows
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
	r := &retention{fleet: back.Fleet, nodeID: "node-trim", estate: func() statelog.ReadEstate { return back.Store.Replicated().Reader() }}
	edge, err := r.edgeOf(t.Context(), running, to)
	if err != nil {
		t.Fatalf("find the records of %s on both sides of %d: %v", name, to, err)
	}
	if first, err := r.apply(t.Context(), running.log, running.domain, at.Generation, statelog.TrimDecision{
		To: to, Terms: []statelog.Term{{Name: statelog.TermApplied, Seq: to, Known: true}},
	}, statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}, stats.CreatedAt, edge,
		fleetInputs{at: time.Now().UTC(), positions: registered(t, back), previous: map[string]coord.TrimFloor{name: was}}); err != nil || first != to {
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
	d := stageRestoredUsage(t, true, true, false)
	a, back := bootNode(t, &d.a, d.cfg)
	s := a.core.Load().log
	running := s.Domain(usageName)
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
	waitUntil(t, 10*time.Second, "node A to find its usage days on another history", func() bool {
		beat()
		return running.runner.StreamIdentity() != nil
	})
	if beat() {
		t.Fatal("a node whose log still holds every record since the restore says it lacks some")
	}

	// THE TRIM, its row before its purge, past the first two records since.
	// NOT BESIDE THE NODE'S OWN DUTY, whose tick would put back the row it had read.
	quietRetention(t, a)
	trimBelow(t, back, running, d.since+2)
	waitUntil(t, 10*time.Second, "node A to say what its rows lack", beat)
	select {
	case <-asked:
	case <-time.After(20 * time.Second): //fixedwait:liveness
		t.Fatal("node A lacks records only a peer holds, and asked for no snapshot")
	}
	need, err := s.replayable(t.Context(), s.openLogs())
	if err != nil || !slices.Contains(need.behind, usageName) {
		t.Fatalf("the join it asks for finds %v behind (%v), want %s among them", need.behind, err, usageName)
	}
	quietHeartbeat(s)
	reanchorForced(t, a, running)
}

// WITHOUT THE TRIM'S OWN WORD A RESTORED LOG COUNTS AS TRIMMED, where it starts at the first record since: what stood below
// may have been replaced or removed, and nobody can tell. A row that a trim wrote anew says no more: its number is the log's
// start and has no instant. So the node asks a peer for a snapshot, and a reanchor goes on only on the operator's word.
//
// Mutations: take no row, or one without an instant, for "nothing newer was removed"; keep the beat's last answer there.
func TestARestoredLogWithoutTheTrimsWordCountsAsTrimmed(t *testing.T) {
	t.Parallel()
	for name, loses := range map[string]func(t *testing.T, e *Engine, back *Backends, running *runningLog){
		"the key is removed": func(t *testing.T, _ *Engine, back *Backends, _ *runningLog) { removesRow(t, back, usageName) },
		"the row is damaged": func(t *testing.T, _ *Engine, back *Backends, _ *runningLog) {
			damagesRow(t, back, usageName, `{"domain":`)
		},
		"a trim wrote it anew": func(t *testing.T, e *Engine, back *Backends, running *runningLog) {
			removesRow(t, back, usageName)
			stats, err := running.log.Stats(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := trimsAs(e, "node-t").publish(t.Context(), running.domain, 0, statelog.TrimDecision{},
				statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}, stats.CreatedAt, trimEdge{},
				fleetInputs{at: time.Now().UTC(), previous: map[string]coord.TrimFloor{}}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredUsage(t, true, true, false)
			a, back := bootNode(t, &d.a, d.cfg)
			quietRetention(t, a)
			s := a.core.Load().log
			quietHeartbeat(s)
			running := s.Domain(usageName)
			trimBelow(t, back, running, d.since+2)
			loses(t, a, back, running)
			waitUntil(t, 10*time.Second, "node A to find its usage days on another history", func() bool {
				s.publishPositions(t.Context())
				return running.runner.StreamIdentity() != nil
			})
			s.publishPositions(t.Context())
			if !running.lacksSince.Load() {
				t.Error("the beat says that node A's rows lack nothing, so it asks for no snapshot")
			}
			if need, err := s.replayable(t.Context(), s.openLogs()); err != nil || !slices.Contains(need.behind, usageName) {
				t.Errorf("a join finds %v behind (%v), want %s among them", need.behind, err, usageName)
			}
			view, err := a.ReanchorStatus(t.Context(), running.spec.Name)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(view.Lacking, "isn't known") || strings.Contains(view.Lacking, "Ask again") {
				t.Errorf("the reanchor's status says %q, want that nobody knows, and no promise that asking again helps", view.Lacking)
			}
			ask := ReanchorRequest{Stream: running.spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator}
			if _, err = a.Reanchor(t.Context(), ask); err == nil {
				t.Errorf("a reanchor goes on without a word: of 3 turns on both-sides it holds %d rows, of since-only %d",
					countRows(t, a, `SELECT COUNT(*) FROM usage_turns WHERE day = ? AND node = 'both-sides' AND turns = ?`, restoredDay, turnsSince),
					countRows(t, a, `SELECT COUNT(*) FROM usage_turns WHERE day = ? AND node = 'since-only'`, restoredDay))
				return
			} else if !errors.Is(err, statelog.ErrReanchorRefused) {
				t.Fatal(err)
			}
			ask.Force = true
			if _, err = a.Reanchor(t.Context(), ask); err != nil {
				t.Fatalf("the reanchor the operator accepted: %v", err)
			}
			waitUntil(t, 10*time.Second, "node A to follow the log to its end", func() bool {
				s.publishPositions(t.Context())
				_, last, err := running.log.Bounds(t.Context())
				return err == nil && running.runner.StreamIdentity() == nil && running.runner.Committed().Seq >= last
			})
			if running.lacksSince.Load() {
				t.Error("re-anchored, it asks for a snapshot over the same records again")
			}
		})
	}
}

// A NODE ALONE GOES ON WITH ALL BUT ITS USAGE DAYS there: nobody has a snapshot for it and its own is no help, so it asks in
// vain, and neither that nor a start may cost it its seats or any other log's writes. The force flag ends it.
//
// Mutation: let the usage log gate the seats.
func TestANodeAloneServesBesideARestoredLogWithoutTheTrimsWord(t *testing.T) {
	t.Parallel()
	d := stageRestoredUsage(t, true, true, false)
	a, back := bootNode(t, &d.a, d.cfg)
	quietRetention(t, a)
	s := a.core.Load().log
	running := s.Domain(usageName)
	asked := make(chan error, 64)
	s.rejoinMu.Lock()
	asks := s.rejoin
	s.rejoin = func(ctx context.Context) error {
		err := asks(ctx)
		asked <- err
		return err
	}
	s.rejoinMu.Unlock()
	trimBelow(t, back, running, d.since+2)
	removesRow(t, back, usageName)
	at := time.Now().UTC()
	serves := func(e *Engine, op string) {
		t.Helper()
		waitUntil(t, 20*time.Second, "the node to admit seats "+op, hydrated(t, e))
		mustApply(t, e, "a task "+op, func() (worklet.WriteResult, error) {
			return e.native.Load().writer.CreateTask(t.Context(), "op-"+op, worklet.Task{V: worklet.DocumentVersion,
				ID: "t-" + op, Project: "ENG", Type: "task", Title: op, Status: worklet.StatusTodo,
				StatusGroup: worklet.GroupNotStarted, Priority: worklet.PriorityNormal, CreatedAt: at, UpdatedAt: at}, nil)
		})
		writesIdentity(t, e, op)
		for _, held := range e.core.Load().log.running() {
			name := held.domain.Name()
			if _, out := e.copyOutOfService(t.Context(), name); out != (name == usageName) {
				t.Errorf("%s: %s's copy is out of service: %v, want the usage days' alone", op, name, out)
			}
		}
	}
	waitUntil(t, 10*time.Second, "node A to say that its rows may lack some", func() bool {
		s.publishPositions(t.Context())
		return running.lacksSince.Load()
	})
	select {
	case err := <-asked:
		if !errors.Is(err, errNoDonor) || adoptions(t, back) != 0 {
			t.Fatalf("asking alone answers %v and it adopted %d, want no donor and nothing", err, adoptions(t, back))
		}
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("it asked for no snapshot")
	}
	waitUntil(t, 20*time.Second, "node A to admit seats", hydrated(t, a))
	mustApply(t, a, "the project", func() (worklet.WriteResult, error) {
		return a.native.Load().writer.WriteDocument(t.Context(), "op-project", worklet.ProjectSubject("ENG"), "",
			worklet.Project{V: worklet.DocumentVersion, Key: "ENG", Name: "Engineering", CreatedAt: at, UpdatedAt: at},
			worklet.ChangeProjectCreated, nil)
	})
	serves(a, "after-asking")
	stopNode(a, back)

	a, _ = bootNode(t, &d.a, d.cfg)
	serves(a, "after-a-start")
	s = a.core.Load().log
	quietHeartbeat(s)
	running = s.Domain(usageName)
	waitUntil(t, 10*time.Second, "node A to find again that its rows may lack some", func() bool {
		s.publishPositions(t.Context())
		return running.lacksSince.Load()
	})
	reanchorForced(t, a, running)
	waitUntil(t, 10*time.Second, "its usage days to be served again", func() bool {
		s.publishPositions(t.Context())
		_, out := a.copyOutOfService(t.Context(), usageName)
		return !out && !running.lacksSince.Load()
	})
}

// A LOG THAT NOBODY RESTORED IS READ ON WITHOUT A ROW, where age alone took its beginning and no trim ever wrote one: the
// rows hold all below its start, so they lack nothing, before a trim's first row and after it.
//
// Mutation: count every log without a row as one that lost records.
func TestALogThatLostItsStartWithoutARowIsReadOn(t *testing.T) {
	t.Parallel()
	d := stageRestoredUsage(t, false, true, false)
	a, back := bootNode(t, &d.a, d.cfg)
	quietRetention(t, a)
	s := a.core.Load().log
	quietHeartbeat(s)
	running := s.Domain(usageName)
	waitUntil(t, 10*time.Second, "node A to read the log to its end", func() bool {
		_, last, err := running.log.Bounds(t.Context())
		return err == nil && running.runner.Committed().Seq >= last
	})
	removesRow(t, back, usageName)
	// ALL OF IT, as in a company that wrote nothing for as long as the log keeps a record: the rows end right below its
	// start. Where they end further on, no row is asked.
	_, last, err := running.log.Bounds(t.Context())
	if err == nil {
		err = running.log.Purge(t.Context(), last+1)
	}
	if err != nil {
		t.Fatal(err)
	}
	readsOn := func(when string) {
		t.Helper()
		s.publishPositions(t.Context())
		need, err := s.replayable(t.Context(), s.openLogs())
		if err != nil || slices.Contains(need.behind, usageName) || running.lacksSince.Load() || running.runner.StreamIdentity() != nil {
			t.Errorf("%s: a join finds %v behind (%v), the beat says that the rows lack some: %v, their log is %v; want neither, and theirs",
				when, need.behind, err, running.lacksSince.Load(), running.runner.StreamIdentity())
		}
		seq := putDay(t, a, "after-"+when, turnsAgain)
		waitUntil(t, 10*time.Second, "node A to read a record written "+when, func() bool { return running.runner.Committed().Seq >= seq })
	}
	readsOn("without-a-row")
	if err := ticksOne(t, trimsAs(a, "node-t"), running); err != nil {
		t.Fatal(err)
	}
	readsOn("after-a-trim")
}

// A LOG RESTORED, WRITTEN PAST A NODE'S ROWS AND TRIMMED PAST THEM AGAIN IS STILL
// ANOTHER HISTORY, though it holds no record of it down there any more: it starts one past
// the checkpoint, as a log does whose trim removed only what the node had consumed. By the
// newest record removed the two are told apart, at the node and for a copy of its rows.
//
// Mutations: the runner asks nothing of the trim, and the node goes on serving without
// the records; the copy is not held to it, and a new node adopts the same hole; ask of its own snapshot only where the log
// starts, and it goes back at every beat.
func TestANodeARestoredLogWasTrimmedPastFindsItAnotherHistory(t *testing.T) {
	t.Parallel()
	for name, restored := range map[string]bool{"restored": true, "never restored": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredUsage(t, restored, true, false)
			b, back := bootNode(t, &d.b, d.cfg)
			quietRetention(t, b)
			trimBelow(t, back, b.core.Load().log.Domain(usageName), d.checkpoint+1)
			b.Stop(context.Background())
			back.Close(context.Background())

			a, _ := bootNode(t, &d.a, d.cfg)
			quietRetention(t, a)
			s := a.core.Load().log
			quietHeartbeat(s)
			running := s.Domain(usageName)
			stats, err := running.log.Stats(t.Context())
			if err != nil || stats.FirstSeq != d.checkpoint+1 {
				t.Fatalf("the premise: the log starts at %d (%v), want one past node A's checkpoint at %d",
					stats.FirstSeq, err, d.checkpoint)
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
				waitUntil(t, 10*time.Second, "node A to follow the log to its end", func() bool {
					at := running.runner.Committed()
					return at.Generation == 0 && at.Seq >= stats.LastSeq
				})
				if _, refused, unread := s.weighCopy(t.Context(), s.openLogs(), copied); refused != nil || unread != nil {
					t.Fatalf("a copy of its rows is refused: %v, %v", refused, unread)
				}
				asks := joinNeed{behind: []string{usageName}}
				if err := s.helps(t.Context(), copied, nil, asks); err != nil {
					t.Fatalf("its own snapshot is refused as no help: %v", err)
				}
				// BY WHERE ITS ROWS GO ON FROM, and what can't be read is no help, nor said to lose nothing.
				start := map[string]statelog.Placement{usageName: {KeyedTo: stats.CreatedAt}}
				if err := s.helps(t.Context(), copied, start, asks); err == nil {
					t.Fatal("a snapshot whose rows go on from the start of a trimmed log is taken for a help")
				}
				ended, cancel := context.WithCancel(t.Context())
				cancel()
				if err := s.helps(ended, copied, nil, asks); err == nil || !strings.Contains(err.Error(), "couldn't be read") {
					t.Fatalf("with nothing readable, whether its snapshot helps is answered as %v", err)
				}
				if err := s.losesNothing(ended, copied, ""); err == nil {
					t.Fatal("with nothing readable its snapshot is said to lose nothing")
				}
				return
			}
			waitUntil(t, 10*time.Second, "node A to say what its rows lack", func() bool {
				s.publishPositions(t.Context())
				return running.runner.StreamIdentity() != nil && running.lacksSince.Load()
			})
			if need, err := s.replayable(t.Context(), s.openLogs()); err != nil || !slices.Contains(need.behind, usageName) {
				t.Fatalf("a join finds %v behind (%v), want %s among them", need.behind, err, usageName)
			}
			if _, refused, unread := s.weighCopy(t.Context(), s.openLogs(), copied); unread != nil ||
				!errors.Is(refused, statelog.ErrCopyUnusable) || !strings.HasPrefix(refused.Error(), usageName) {
				t.Fatalf("a copy of its rows is weighed as %v (%v), want it refused by its usage days", refused, unread)
			}

			// NOR DOES A SNAPSHOT OF ITS OWN HELP that lacks the same records: put back, the next beat would find them
			// missing again. By its number alone it follows the log.
			none := s.helps(t.Context(), copied, nil, joinNeed{behind: []string{usageName}})
			if why, told := statelog.Tell(none); !told || !strings.Contains(why, running.spec.Name) {
				t.Fatalf("whether its own snapshot helps is answered as %v, want no, over %s", none, running.spec.Name)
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
			waitUntil(t, 10*time.Second, "node A to follow the log to its end", func() bool {
				at := running.runner.Committed()
				return running.runner.StreamIdentity() == nil && at.Generation == 1 && at.Seq >= stats.LastSeq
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
	days := usage.Domain{}
	// Past the log's age limit, so what was consumed as it was made has aged out.
	made := time.Now().UTC().Truncate(time.Second).Add(-days.Stream().MaxAge - 48*time.Hour)
	fleet := coordmem.NewFleet()
	if err := coordtest.SetFloor(t.Context(), fleet, coord.TrimFloor{Domain: days.Name(), At: made,
		Floor: 40, Removed: 40, RemovedFrom: made}); err != nil {
		t.Fatalf("publish the row: %v", err)
	}
	read := (&stateLog{fleet: fleet}).readFloors(t.Context())
	for name, tc := range map[string]struct {
		keyed, consumed time.Time
		first, at       uint64
		want            statelog.FloorState
	}{
		"the stream trimmed": {keyed: made, want: statelog.FloorReplaying},
		"another stream":     {keyed: made.Add(-time.Hour), want: statelog.FloorOK},
		// A REPLACED RECORD RAISES THE LOG'S START, and is no reason to refuse.
		"what was removed is gone":     {keyed: made, first: 50, want: statelog.FloorBelow},
		"past that, only replaced":     {keyed: made, first: 50, at: 39, want: statelog.FloorReplaying},
		"past that, by an aged record": {keyed: made, first: 50, at: 39, consumed: made, want: statelog.FloorBelow},
	} {
		first, last := max(tc.first, 1), uint64(100)
		got, err := floored(statelog.Health{Position: statelog.Position{Stream: days.Stream().Name, Seq: max(tc.at, 10)},
			KeyedTo: tc.keyed, ConsumedAt: cmp.Or(tc.consumed, time.Now()), FirstSeq: &first, LastSeq: &last}, days, read)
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
		// unsaid is a row that does not say, which is not one that removed nothing.
		unsaid bool
	}{
		"there is no row":             {last: 100, unsaid: true},
		"it names no stream":          {row: &coord.TrimFloor{Floor: 90}, last: 100, unsaid: true},
		"it removed some":             {row: &coord.TrimFloor{Floor: 90, Removed: 40, RemovedFrom: made}, last: 100, below: 40},
		"it removed all":              {row: &coord.TrimFloor{Floor: 90, Removed: 90, RemovedFrom: made}, last: 89, below: 90},
		"it removed none":             {row: &coord.TrimFloor{Floor: 90, RemovedFrom: made}, last: 100},
		"it removed another stream's": {row: &coord.TrimFloor{Floor: 90, Removed: 40, RemovedFrom: made.Add(-time.Hour)}, last: 100},
		"the log came back shorter":   {row: &coord.TrimFloor{Floor: 90, Removed: 40, RemovedFrom: made}, last: 30, unsaid: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmem.NewFleet()
			if tc.row != nil {
				tc.row.Domain, tc.row.At = days.Name(), made
				if err := coordtest.SetFloor(t.Context(), fleet, *tc.row); err != nil {
					t.Fatalf("publish the row: %v", err)
				}
			}
			read := (&stateLog{fleet: fleet}).readFloors(t.Context())
			if gone, err := read.removed(days.Name(), made, tc.last); err != nil || gone.Below != tc.below || gone.Unstated != tc.unsaid {
				t.Errorf("removed %+v (%v), want below %d, unsaid %v", gone, err, tc.below, tc.unsaid)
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
	if gone, err := s.removedOf(days)(t.Context(), made, 100); err != nil || gone != (statelog.Removed{Unstated: true}) {
		t.Errorf("under a row nobody could read the rows are compared with %+v (%v), want nothing", gone, err)
	}
	// ON A LOG THAT CLAIMS AN IDENTITY the row's instant is the last removed record's alone.
	if err := coordtest.SetFloor(t.Context(), s.fleet, coord.TrimFloor{Domain: worklet.Domain{}.Name(), TrimTo: 40, Floor: 40, Removed: 40,
		RemovedFrom: made, RemovedAt: made.Add(time.Minute), At: made.Add(time.Hour), By: "node-a"}); err != nil {
		t.Fatalf("publish the tracker's floor: %v", err)
	}
	if gone, err := s.removedOf(worklet.Domain{})(t.Context(), made, 100); err != nil || !gone.NewestAt.IsZero() ||
		gone.Below != 40 || !gone.LastAt.Equal(made.Add(time.Minute)) {
		t.Errorf("of a log that claims an identity the trim says %+v (%v), want the last record's instant below 40", gone, err)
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
	holdHeartbeat(t, s)
	running.lacksSince.Store(true)
	if !s.observeLacking(ended, running, at, stats) {
		t.Fatal("a checkpoint past the end asked nothing: the premise fails")
	}
	at.Seq = stats.LastSeq
	if s.observeLacking(ended, running, at, stats) {
		t.Error("a log that ends at the checkpoint as it was read is taken for another history")
	}
}
