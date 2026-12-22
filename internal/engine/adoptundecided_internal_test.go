package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A NODE WHOSE ROWS HOLD WHAT ONE LOG LOST KEEPS THEM WHEN A PEER RE-ANCHORS
// ANOTHER LOG.
//
// A restored broker rewinds every log, and here A is ahead on the tracker's and
// B on the knowledge base's. A re-anchors the tracker, so B's tracker rows are
// passed and it needs a snapshot; but a snapshot is adopted whole, and nobody has
// decided yet about the pages only B holds.
func TestAPeersReanchorOfOneLogKeepsWhatOnlyThisNodeHoldsOfAnother(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	pages, tracker := doclet.Domain{}.Name(), worklet.Domain{}.Name()
	const onlyOnB = "written before the restore, on B alone"
	held := func(e *Engine) int {
		return countRows(t, e, `SELECT COUNT(*) FROM pages_containers WHERE purpose = ?`, onlyOnB)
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
	eb.Stop(context.Background())
	backB.Close(context.Background())

	// A RE-ANCHORS every log it is ahead on, the tracker among them, and takes the
	// snapshot its peers adopt.
	ea, backA := bootNode(t, &d.a, d.cfg)
	a := ea.core.Load().log
	var reanchored []string
	for _, running := range a.running() {
		name := running.domain.Name()
		if err := running.runner.StreamIdentity(); err == nil {
			continue
		}
		view, err := ea.ReanchorStatus(t.Context(), running.spec.Name)
		if err != nil {
			t.Fatalf("ReanchorStatus of %s: %v", name, err)
		}
		plan, err := ea.Reanchor(t.Context(), ReanchorRequest{
			Stream: running.spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
		})
		if err != nil {
			t.Fatalf("Reanchor of %s: %v", name, err)
		}
		reanchored = append(reanchored, name)
		waitUntil(t, 10*time.Second, name+"'s applier to resume", func() bool {
			at := running.runner.Committed()
			return running.runner.StreamIdentity() == nil && at.Generation == plan.Generation && at.Seq > plan.Cursor
		})
	}
	if at := a.Domain(tracker).runner.Committed(); at.Generation != 1 {
		t.Fatalf("A re-anchored %v and its tracker stands at %s, want generation 1", reanchored, at)
	}
	if at := a.Domain(pages).runner.Committed(); at.Generation != 0 {
		t.Fatalf("A re-anchored the knowledge base too (%s), so somebody decided about B's pages", at)
	}
	a.publishPositions(t.Context())
	dir := filepath.Join(t.TempDir(), "snapshots")
	lag := uint64(0)
	var logs []statelog.Registered
	for _, domain := range registeredDomains() {
		logs = append(logs, statelog.Registered{Domain: domain, Spec: domain.Stream(),
			Health: func() statelog.Health { return statelog.Health{Drained: true, Lag: &lag} }})
	}
	snapper, err := statelog.NewSnapshotter(statelog.SnapshotDeps{
		Domains: logs, File: a.estate(), Dir: dir, NodeID: d.a.Node.ID, EngineVersion: "v0.0.0-test",
		Recipients: func(context.Context) (int, error) { return 1, nil }, Interval: 24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("NewSnapshotter: %v", err)
	}
	manifest, err := snapper.Take(t.Context())
	if err != nil {
		t.Fatalf("A's snapshot: %v", err)
	}
	ea.Stop(context.Background())
	backA.Close(context.Background())

	// B BOOTS on the restored broker with A's snapshot on offer.
	eb, back := bootNodeWith(t, &d.b, d.cfg, func(back *Backends) {
		q := back.Queue.(*jetstream.Queue)
		claimPresences(t, back.Coord, map[string][]string{d.a.Node.ID: {"data"}})
		serveDonor(t, nil, q.Conn(), statelog.DonorDeps{
			NodeID: d.a.Node.ID,
			Dial:   func(context.Context) (*nats.Conn, error) { return q.DialOwned() },
			Newest: func() (statelog.Manifest, bool) { return manifest, true },
			Path:   func(m statelog.Manifest) string { return filepath.Join(dir, m.Artifact) },
		})
	})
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
	waitUntil(t, 20*time.Second, "B to say why it adopts nothing", func() bool {
		halt, stands := on.Halted(time.Now())
		return stands && halt.Cause == statelog.StopUndecided &&
			strings.Contains(halt.Kept, doclet.Domain{}.Stream().Name)
	})
	if n := held(eb); n != written {
		t.Fatalf("B holds %d of its %d pages once its heartbeat asked", n, written)
	}

	// A REANCHOR OF THAT LOG TOO IS THE DECISION: nothing keeps B out any more.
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
	if err != nil || len(need.kept) != 1 || need.kept[0].Stream != (doclet.Domain{}).Stream().Name || need.kept[0].From == 0 {
		t.Fatalf("replayable keeps %+v, %v, want B's tail of the knowledge base alone", need.kept, err)
	}
	pos := rows[i].Domains[pages]
	pos.Generation++
	rows[i].Domains[pages] = pos
	if err := back.Fleet.PutPositions(t.Context(), rows[i]); err != nil {
		t.Fatalf("publish A's row: %v", err)
	}
	if need, err = b.replayable(t.Context(), b.openLogs()); err != nil || len(need.kept) != 0 ||
		!slices.Contains(need.passed, pages) {
		t.Fatalf("replayable = %+v, %v once A re-anchored the knowledge base too, want nothing kept", need, err)
	}
}
