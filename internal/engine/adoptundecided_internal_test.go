package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A NODE WHOSE ROWS HOLD WHAT ONE LOG LOST KEEPS THEM WHEN A PEER RE-ANCHORS
// ANOTHER LOG.
//
// A restored broker rewinds every log, and here A is ahead on the tracker's and
// B on the knowledge base's. A re-anchors the tracker, so B's tracker rows are
// passed and it needs a snapshot; but a snapshot is adopted whole, and nobody has
// decided yet about the pages only B holds.
//
// NOR ABOUT THE ALARMS IT KEPT: a node writes each one it raises to the advisor's log
// by itself, so B is ahead there as well. Every log that keeps B out is named, and it
// adopts once each is decided. A may be ahead there too, whose reanchor decides it, or
// have lost nothing and leave B's alarm kept: both are staged, neither left to timing.
func TestAPeersReanchorOfOneLogKeepsWhatOnlyThisNodeHoldsOfAnother(t *testing.T) {
	t.Parallel()
	for name, alarmKept := range map[string]bool{"the peer decided about the alarms": false, "the peer lost no alarm": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			keepsWhatOnlyThisNodeHolds(t, alarmKept)
		})
	}
}

// keepsWhatOnlyThisNodeHolds is the case above, with B's alarm kept as alarmKept says.
func keepsWhatOnlyThisNodeHolds(t *testing.T, alarmKept bool) {
	t.Helper()
	d := stageRestoredBroker(t)
	pages, tracker := doclet.Domain{}.Name(), worklet.Domain{}.Name()
	pagesLog, advisorLog := doclet.Domain{}.Stream().Name, advisordomain.Domain{}.Stream().Name
	const onlyOnB = "written before the restore, on B alone"
	held := func(e *Engine) int {
		return countRows(t, e, `SELECT COUNT(*) FROM pages_containers WHERE purpose = ?`, onlyOnB)
	}

	// THE ADVISOR'S LOG: A raises an alarm on the broker it left, which the copy lacks,
	// or the restored broker has that log as A left it.
	left := d.a
	left.Stream.StoreDir = filepath.Join(filepath.Dir(filepath.Dir(d.a.Store.Path)), "stream")
	if alarmKept {
		restored := streamDir(t, d.a.Stream.StoreDir, advisorLog)
		if err := os.RemoveAll(restored); err != nil {
			t.Fatalf("remove the restored advisor's log: %v", err)
		}
		copyStoppedBroker(t, restored, streamDir(t, left.Stream.StoreDir, advisorLog))
	} else {
		e, back := bootNode(t, &left, d.cfg)
		raiseAlarmOn(t, e, d.a.Node.ID)
		e.Stop(context.Background())
		back.Close(context.Background())
	}

	// B'S TAIL of the knowledge base, on a broker of its own that starts from the
	// same copy: against the restored log it is what a tail the copy missed is.
	alone := d.b
	restoreBroker(t, d.a.Stream.StoreDir, &alone)
	eb, backB := bootNode(t, &alone, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, eb))
	const written = 5
	for i := range written {
		if _, _, err := eb.native.Load().pages.EnsureContainer(t.Context(), testActivation,
			fmt.Sprintf("ONLY%d", i), "Only on B", onlyOnB); err != nil {
			t.Fatalf("a page write on B: %v", err)
		}
	}
	waitUntil(t, 10*time.Second, "node B to hold its pages", func() bool { return held(eb) == written })
	raiseAlarmOn(t, eb, d.b.Node.ID)
	eb.Stop(context.Background())
	backB.Close(context.Background())

	// A RE-ANCHORS every log it is ahead on, the tracker among them, and takes the
	// snapshot its peers adopt.
	ea, backA := bootNode(t, &d.a, d.cfg)
	a := ea.core.Load().log
	reanchored := reanchorWhatItIsAheadOn(t, ea)
	if at := a.Domain(tracker).runner.Committed(); at.Generation != 1 {
		t.Fatalf("A re-anchored %v and its tracker stands at %s, want generation 1", reanchored, at)
	}
	if at := a.Domain(pages).runner.Committed(); at.Generation != 0 {
		t.Fatalf("A re-anchored the knowledge base too (%s), so somebody decided about B's pages", at)
	}
	if slices.Contains(reanchored, advisordomain.Domain{}.Name()) == alarmKept {
		t.Fatalf("A re-anchored %v, want the advisor's log among them: %v", reanchored, !alarmKept)
	}
	a.publishPositions(t.Context())
	offered := snapshotOf(t, ea, d.a.Node.ID)
	ea.Stop(context.Background())
	backA.Close(context.Background())

	// B BOOTS on the restored broker with A's snapshot on offer.
	eb, back := bootNodeWith(t, &d.b, d.cfg, offered)
	b := eb.core.Load().log
	if n := held(eb); n != written {
		t.Fatalf("B holds %d of the %d pages only it held, its tracker at %s and its knowledge base at %s (A "+
			"re-anchored %v): the snapshot it adopted for the tracker replaced them, and nobody decided that",
			n, written, b.Domain(tracker).runner.Committed(), b.Domain(pages).runner.Committed(), reanchored)
	}
	if err := b.Domain(pages).runner.StreamIdentity(); !errors.Is(err, statelog.ErrAheadOfLog) &&
		!errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("B's knowledge base is %v, want its rows past the log or on another record: it kept nothing "+
			"that had to be decided", err)
	}

	// SOMEBODY IS TOLD, on the log the peer re-anchored, and which records keep it out.
	b.publishPositions(t.Context())
	on := b.Domain(tracker).runner
	var halt statelog.Halt
	var stands bool
	defer func() {
		if t.Failed() {
			t.Logf("B last said %+v (%v) of why it adopts nothing; A re-anchored %v", halt, stands, reanchored)
		}
	}()
	waitUntil(t, 20*time.Second, fmt.Sprintf("B to adopt nothing over its rows of %s, and of %s %v", pagesLog, advisorLog, alarmKept),
		func() bool {
			halt, stands = on.Halted(time.Now())
			return stands && halt.Cause == statelog.StopUndecided &&
				strings.Contains(halt.Kept, pagesLog) && strings.Contains(halt.Kept, advisorLog) == alarmKept
		})
	if n := held(eb); n != written {
		t.Fatalf("B holds %d of its %d pages once its heartbeat asked", n, written)
	}

	// A REANCHOR OF EACH SUCH LOG IS THE DECISION: one lifts that log alone, and after
	// the last nothing keeps B out.
	rows, err := back.Fleet.Positions(t.Context())
	if err != nil {
		t.Fatalf("read the register: %v", err)
	}
	i := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == d.a.Node.ID })
	if i < 0 {
		t.Fatalf("A has no row in %+v", rows)
	}
	quietHeartbeat(b)
	need, err := b.replayable(t.Context(), b.openLogs())
	names := func(stream string) func(statelog.LostRows) bool {
		return func(l statelog.LostRows) bool { return l.Stream == stream }
	}
	tail := slices.IndexFunc(need.kept, names(pagesLog))
	if err != nil || tail < 0 || need.kept[tail].From == 0 || slices.ContainsFunc(need.kept, names(advisorLog)) != alarmKept {
		t.Fatalf("replayable keeps %+v, %v, want B's tail of the knowledge base, and its alarm %v", need.kept, err, alarmKept)
	}
	for len(need.kept) > 0 {
		was, stream := len(need.kept), need.kept[0].Stream
		domain := b.running()[slices.IndexFunc(b.running(), func(r *runningLog) bool { return r.spec.Name == stream })].domain.Name()
		pos := rows[i].Domains[domain]
		pos.Generation++
		rows[i].Domains[domain] = pos
		if err := back.Fleet.PutPositions(t.Context(), rows[i]); err != nil {
			t.Fatalf("publish A's row: %v", err)
		}
		if need, err = b.replayable(t.Context(), b.openLogs()); err != nil || len(need.kept) != was-1 ||
			slices.ContainsFunc(need.kept, names(stream)) || !slices.Contains(need.passed, domain) {
			t.Fatalf("replayable = %+v, %v once A re-anchored %s too, want that log no longer kept", need, err, stream)
		}
	}
}

// raiseAlarmOn has e write an alarm of node's to the advisor's log.
func raiseAlarmOn(t *testing.T, e *Engine, node string) {
	t.Helper()
	alarms, ok := e.AdvisorWrites()
	if !ok {
		t.Fatalf("%s reaches no advisor log", node)
	}
	if res, err := alarms.RaiseAlarm(t.Context(), advisordomain.Call{By: duty.Engine, OpID: statelog.NewOpID(time.Now(), "alarm-on-"+node)},
		advisordomain.AlarmRaise{Node: node, Kind: string(statelog.KindPoolStarved), Instance: "raised-on-" + node + "-alone",
			RaisedAt: time.Now().UTC()}); err != nil || res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("an alarm of %s: %+v, %v", node, res, err)
	}
}

// streamDir is where the stopped broker whose store is under root keeps stream.
func streamDir(t *testing.T, root, stream string) string {
	t.Helper()
	var found []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() && entry.Name() == stream {
			found = append(found, path)
		}
		return err
	}); err != nil || len(found) != 1 {
		t.Fatalf("%s is kept at %v under %s (%v), want one directory", stream, found, root, err)
	}
	return found[0]
}

// reanchorWhatItIsAheadOn re-anchors on e every log that refuses its rows, giving up
// what was written on one since the restore, and answers which.
func reanchorWhatItIsAheadOn(t *testing.T, e *Engine) []string {
	t.Helper()
	var reanchored []string
	for _, running := range e.core.Load().log.running() {
		name := running.domain.Name()
		if err := running.runner.StreamIdentity(); err == nil {
			continue
		}
		view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
		if err != nil {
			t.Fatalf("ReanchorStatus of %s: %v", name, err)
		}
		plan, err := e.Reanchor(t.Context(), ReanchorRequest{
			Stream: running.spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
			Discard: true,
		})
		if err != nil {
			t.Fatalf("Reanchor of %s: %v", name, err)
		}
		reanchored = append(reanchored, name)
		waitUntil(t, 10*time.Second, name+"'s applier to resume", func() bool {
			at := running.runner.Committed()
			return running.runner.StreamIdentity() == nil && at.Generation == plan.Generation && at.Seq >= plan.Cursor
		})
	}
	return reanchored
}

// snapshotOf takes a snapshot of e's rows as node, and answers what puts it on offer
// to a node that boots ([bootNodeWith]).
func snapshotOf(t *testing.T, e *Engine, node string) func(*Backends) {
	t.Helper()
	dir, s := filepath.Join(t.TempDir(), "snapshots"), e.core.Load().log
	snapper, err := statelog.NewSnapshotter(statelog.SnapshotDeps{
		Domains: slices.Collect(maps.Values(s.registered())), File: s.estate(), Dir: dir, NodeID: node, EngineVersion: "v0.0.0-test",
		Recipients: func(context.Context) (int, error) { return 1, nil }, Interval: 24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("NewSnapshotter: %v", err)
	}
	// THE GATE PRODUCTION USES, which reads every log's health and published floor.
	var manifest statelog.Manifest
	defer func() {
		if t.Failed() {
			t.Logf("%s's snapshot: %v", node, err)
		}
	}()
	waitUntil(t, 20*time.Second, node+" to take a snapshot", func() bool {
		manifest, err = snapper.Take(t.Context())
		return err == nil
	})
	return func(back *Backends) {
		q := back.Queue.(*jetstream.Queue)
		claimPresences(t, back.Coord, map[string][]string{node: {"data"}})
		serveDonor(t, nil, q.Conn(), statelog.DonorDeps{
			NodeID: node,
			Dial:   func(context.Context) (*nats.Conn, error) { return q.DialOwned() },
			Newest: func() (statelog.Manifest, bool) { return manifest, true },
			Path:   func(m statelog.Manifest) string { return filepath.Join(dir, m.Artifact) },
		})
	}
}

// pastTheUsageLog puts e's usage checkpoint past the log's end, as days it published
// after the copy leave it, and waits for the node to find it so.
func pastTheUsageLog(t *testing.T, e *Engine) {
	t.Helper()
	usageCheckpoint(t, e, 1_000)
	s := e.core.Load().log
	waitUntil(t, 10*time.Second, "the node to find its usage rows past the log", func() bool {
		s.publishPositions(t.Context())
		return errors.Is(s.Domain(usage.Domain{}.Name()).runner.StreamIdentity(), statelog.ErrAheadOfLog)
	})
}

// usageCheckpoint puts e's usage checkpoint past records beyond the log's end, or,
// at 0, where a node that applied the whole log stands.
func usageCheckpoint(t *testing.T, e *Engine, past uint64) {
	t.Helper()
	s := e.core.Load().log
	running := s.Domain(usage.Domain{}.Name())
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the usage log: %v", err)
	}
	s.haltApplier(running.domain.Name())
	if err := e.backends.Store.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, updated_at, applied_version)
			VALUES (?, 0, ?, ?, ?, 0)
			ON CONFLICT (stream) DO UPDATE SET seq = excluded.seq`,
			running.spec.Name, int64(stats.LastSeq+past),
			store.EncodeTime(stats.CreatedAt), store.EncodeTime(time.Now().UTC()))
		return err
	}); err != nil {
		t.Fatalf("move the usage checkpoint: %v", err)
	}
	s.resumeApplier(t.Context(), running.domain.Name())
}

// trimPublishes ticks e's trim until node has published the usage floor at generation
// 1. A tick publishes nothing for two reasons, each named in the log: another node
// still holds the duty, or it declines, while a log whose evictions it counts is out
// of service, as one still reads right after its reanchor. A silent tick with neither
// is a failure.
func trimPublishes(t *testing.T, e *Engine, back *Backends, node string) {
	t.Helper()
	r := e.retention.Load()
	waitUntil(t, 20*time.Second, node+"'s trim to publish its usage floor at generation 1", func() bool {
		if mine, err := r.claim(t.Context()); err != nil || !mine {
			t.Logf("%s's trim does not hold the duty: another node does (%v)", node, err)
			return false
		}
		r.tick(t.Context())
		floor, _, err := back.Fleet.Floor(t.Context(), usage.Domain{}.Name())
		if err == nil && floor.Generation == 1 && floor.By == node {
			return true
		}
		r.declines.mu.Lock()
		declined := r.declines.out.key
		r.declines.mu.Unlock()
		if declined == "" {
			t.Fatalf("%s's trim holds the duty, declined nothing and left the usage floor at %+v (%v)",
				node, floor, err)
		}
		t.Logf("%s's trim declined over %s", node, declined)
		return false
	})
}

// A NODE ADOPTS WHICHEVER OF THE TWO RE-ANCHORED ITS USAGE DAYS.
//
// After a restore each data node re-anchors its own copy of them where its rows are
// past the log, so donor and joiner stand at two generations of one stream. Asking
// at its OWN generation, a node refused every snapshot from the other side of that
// reanchor for good, whichever side it was on. And once a trim on the newer side has
// published its floor, a node on the older one still serves, donates and trims.
func TestANodeAdoptsWhicheverOfTheTwoReanchoredItsUsageDays(t *testing.T) {
	t.Parallel()
	days, tracker := usage.Domain{}.Name(), worklet.Domain{}.Name()
	for name, donorDid := range map[string]bool{"the donor did": true, "the node itself did": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredBroker(t)
			if !donorDid {
				eb, backB := bootNode(t, &d.b, d.cfg)
				quietHeartbeat(eb.core.Load().log)
				pastTheUsageLog(t, eb)
				if did := reanchorWhatItIsAheadOn(t, eb); !slices.Equal(did, []string{days}) {
					t.Fatalf("B re-anchored %v, want its usage days alone", did)
				}
				trimPublishes(t, eb, backB, d.b.Node.ID)
				eb.Stop(context.Background())
				backB.Close(context.Background())
			}

			ea, backA := bootNode(t, &d.a, d.cfg)
			a := ea.core.Load().log
			quietHeartbeat(a)
			if donorDid {
				pastTheUsageLog(t, ea)
			} else {
				usageCheckpoint(t, ea, 0)
			}
			did := reanchorWhatItIsAheadOn(t, ea)
			if slices.Contains(did, days) != donorDid || !slices.Contains(did, tracker) {
				t.Fatalf("A re-anchored %v, want the tracker, and the usage days: %v", did, donorDid)
			}
			// A IS PAST B ON THE TRACKER, which claims identity; never by its usage days.
			for log, past := range map[string]bool{tracker: true, days: false} {
				row := coord.NodePositions{NodeID: d.b.Node.ID, Domains: map[string]coord.DomainPosition{log: {}}}
				if got := a.aheadOf([]coord.NodePositions{row}, d.b.Node.ID); got != past {
					t.Errorf("A reads as past B's rows of %s: %v, want %v", log, got, past)
				}
			}
			a.publishPositions(t.Context())
			offered := snapshotOf(t, ea, d.a.Node.ID)
			// A TRIM ON EITHER SIDE keeps the floor both read, at the newer generation.
			trimPublishes(t, ea, backA, d.a.Node.ID)
			ea.Stop(context.Background())
			backA.Close(context.Background())

			eb, backB := bootNodeWith(t, &d.b, d.cfg, offered)
			b := eb.core.Load().log
			want := map[string]uint32{tracker: 1, days: 0}
			if donorDid {
				want[days] = 1
			}
			for log, generation := range want {
				if at := b.Domain(log).runner.Committed(); at.Generation != generation {
					t.Errorf("B's %s stands at %s, want A's generation %d (A re-anchored %v)", log, at, generation, did)
				}
			}
			if got := taskState(t, eb, "t-1"); got != d.before {
				t.Errorf("B holds the task as %+v, want A's %+v", got, d.before)
			}

			// THE ADOPTED COPY OWES EVERY DAY, and a restart leaves it that copy.
			adopted := copyAnswered(t, eb)
			if adopted == "" {
				t.Error("B's usage publisher answered for a file nothing has named, not the adopted one")
			}
			eb.Stop(context.Background())
			backB.Close(context.Background())
			eb, _ = bootNode(t, &d.b, d.cfg)
			if again := copyAnswered(t, eb); again != adopted {
				t.Errorf("a restart took B from the copy %q to %q, want the same: "+
					"every start would publish every day", adopted, again)
			}
		})
	}
}

// A NODE WHOSE REPLICATED DATABASE WAS MOVED ASIDE OWES EVERY USAGE DAY.
//
// It replays the log, and one that came back from a copy lacks the days this node
// published after the copy, which its event log still holds. The migrations name
// every file they make alike, so unless the engine names each one the new file reads
// as the old, whose days were all answered for. A restart opens a named file.
//
// Mutation: open the estate without naming it.
func TestADatabaseMovedAsideOwesEveryUsageDay(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	base := brokertest.TempDir(t)
	b.Store.Path = filepath.Join(base, "node", "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(base, "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	stop := func(e *Engine, back *Backends) {
		e.Stop(context.Background())
		back.Close(context.Background())
	}
	e, back := bootNode(t, &b, cfg)
	first := copyAnswered(t, e)
	stop(e, back)
	copied := filepath.Join(base, "copy")
	copyStoppedBroker(t, copied, b.Stream.StoreDir)

	// A DAY FIVE DAYS BACK that no ordinary tick sends and the restored log lacks.
	e, back = bootNode(t, &b, cfg)
	at := time.Now().UTC().Add(-5 * 24 * time.Hour)
	day := period.At(period.Day, at, e.Zone()).Label
	payload, err := json.Marshal(map[string]any{
		"agent_id": "seat-1", "turn_id": "turn-1", "phase": "execute", "model": "m-1", "provider_key": "primary",
		"input_tokens": 321, "output_tokens": 12, "total_tokens": 333,
		"spend_days": []any{map[string]any{"day": day, "input_tokens": 321, "output_tokens": 12, "total_tokens": 333}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.backends.Store.Events().Append(t.Context(), store.EventRecord{
		ID: "phase-1", Type: "agent_phase_completed", Category: "agent", Time: at,
		Tags: map[string]string{"agent_id": "seat-1", "turn_id": "turn-1"}, Payload: payload,
	}); err != nil {
		t.Fatalf("append a phase: %v", err)
	}
	if again := copyAnswered(t, e); again != first {
		t.Fatalf("a restart took the file from %q to %q, want its name kept: every start would publish every day",
			first, again)
	}
	stop(e, back)

	restoreBroker(t, copied, &b)
	for _, file := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(store.ReplicatedPath(b.Store.Path, "") + file); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("move the database aside: %v", err)
		}
	}
	e, _ = bootNode(t, &b, cfg)
	if anew := copyAnswered(t, e); anew == "" || anew == first {
		t.Errorf("the new file is named %q and the old one was %q, want a name of its own", anew, first)
	}
	waitUntil(t, 30*time.Second, "the day five days back to be published again", func() bool {
		rows, err := usage.Spend(t.Context(), e.backends.Store.Replicated(), usage.SpendQuery{From: day, To: day})
		return err == nil && len(rows) == 1 && rows[0].Input == 321
	})
}

// copyAnswered waits until e's usage publisher has published every day for the copy
// of the replicated estate e holds, and answers that copy's name.
func copyAnswered(t *testing.T, e *Engine) string {
	t.Helper()
	s, db := e.core.Load().log, e.backends.Store
	var instance string
	if err := db.Replicated().Read(t.Context(), func(tx *sql.Tx) (err error) {
		instance, err = statelog.EstateInstance(t.Context(), tx)
		return err
	}); err != nil {
		t.Fatalf("read which copy the node holds: %v", err)
	}
	waitUntil(t, 30*time.Second, "the usage publisher to answer for the node's copy", func() bool {
		s.publishPositions(t.Context())
		if p := s.usagePublisher.Load(); p != nil {
			p.Nudge()
		}
		answered, ok, err := db.UsageRepublished(t.Context())
		return err == nil && ok && answered.EstateInstance == instance
	})
	return instance
}
