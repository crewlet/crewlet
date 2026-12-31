package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A DONOR WHOSE ROWS END RIGHT BELOW A TRIM ON ANOTHER RECORD IS NOT TAKEN: the log holds nothing there any more, so
// by the log alone its snapshot fits, and this node would go on without what a restore had put in that place. Where it
// is the only one, the join ends and says why, and this node keeps its rows. One that fits is taken beside it.
//
// Mutations: weigh the artefact by the log alone; refuse one whose record is the one the trim took.
func TestADonorRightBelowATrimOnAnotherRecordIsNotTaken(t *testing.T) {
	logs := captureLogs(t)
	for name, parted := range map[string]bool{"another record": true, "the record the trim took": false} {
		t.Run(name, func(t *testing.T) {
			e, back, q := bootRejoinNode(t)
			quietRetention(t, e)
			s := e.core.Load().log
			quietHeartbeat(s)
			running, at, log, last := appendPastTheNode(t, e, q)
			_, _, took, held, err := log.At(t.Context(), last-1)
			if err != nil || !held {
				t.Fatalf("read the record the trim is to take: %v (%v)", held, err)
			}
			_, _, left, held, err := log.At(t.Context(), last)
			if err != nil || !held {
				t.Fatalf("read the record the trim is to leave: %v (%v)", held, err)
			}
			serveDonorNamed(t, "right-below", e, back, q, running, at, last-1, nil)
			if err := log.Purge(t.Context(), last); err != nil {
				t.Fatalf("purge: %v", err)
			}
			if parted {
				took = took.Add(time.Second) // what stood there once the log was restored
			}
			if err := coordtest.SetFloor(t.Context(), back.Fleet, coord.TrimFloor{Domain: running.domain.Name(), TrimTo: last, Floor: last,
				Removed: last, RemovedFrom: running.runner.StreamCreatedAt(), RemovedAt: took, LeftAt: left,
				At: time.Now().UTC(), By: "right-below"}); err != nil {
				t.Fatalf("publish what the trim removed: %v", err)
			}

			err = e.rejoin(s.run, s)
			if !parted {
				if err != nil {
					t.Fatalf("the donor that stands on the record the trim took is not taken: %v", err)
				}
				waitUntil(t, 20*time.Second, "the node to go on from the donor's rows", func() bool {
					return running.runner.Committed().Seq == last
				})
				return
			}
			if !errors.Is(err, errNoDonor) {
				t.Fatalf("the join over the only donor ends with %v, want %v", err, errNoDonor)
			}
			if !slices.ContainsFunc(logs.records(t), func(line map[string]any) bool {
				said, _ := line["error"].(string)
				return line["donor"] == "right-below" && strings.Contains(said, "or held one until it was trimmed")
			}) {
				t.Error("no log line says of the only donor why its rows don't fit")
			}
			if stands := trackerCheckpoint(t, e); stands.Seq != at.Seq {
				t.Fatalf("the node stands at %v after it, want its own rows at %v", stands, at)
			}
			serveDonorNamed(t, "level", e, back, q, running, at, last, nil)
			if err := e.rejoin(s.run, s); err != nil {
				t.Fatalf("with a donor that fits beside it the join ends with %v", err)
			}
			if stands := trackerCheckpoint(t, e); stands.Seq != last {
				t.Errorf("the node stands at %v, want the rows of the donor that fits, at %d", stands, last)
			}
		})
	}
}

// A NODE THAT ENDS RIGHT BELOW A TRIM ON ANOTHER RECORD STOPS THERE, IS OFFERED A REANCHOR AND ASKS FOR NO SNAPSHOT
// OVER ITS ROWS: each of the three compares them with the log by itself, and the log alone says that nothing is wrong.
// Where the trim's row doesn't say what stood there the node goes on, and says once that it couldn't tell.
//
// Mutations: leave the trim's word out of the applier, of the reanchor's facts, or of what an adoption would lose; go
// on without a word where the row says nothing, or say it on every heartbeat.
func TestANodeRightBelowATrimIsHeldToWhatItTook(t *testing.T) {
	logs := captureLogs(t)
	for name, tc := range map[string]struct{ parted, silent bool }{
		"another record": {parted: true}, "its own": {}, "a row that says nothing": {silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			parted := tc.parted
			e, back, q := bootRejoinNode(t)
			quietRetention(t, e)
			s := e.core.Load().log
			quietHeartbeat(s)
			holdHeartbeat(t, s)
			running, at, log, _ := appendPastTheNode(t, e, q)
			cp, _, err := statelog.CheckpointOf(t.Context(), s.estate().Reader(), running.spec.Name)
			if err != nil || cp.At.Seq != at.Seq || cp.StoredAt.IsZero() {
				t.Fatalf("the node's checkpoint is %+v (%v), want it to name the record at %d", cp, err, at.Seq)
			}
			took := cp.StoredAt
			if parted {
				took = took.Add(time.Second)
			}
			if tc.silent {
				took = time.Time{}
			}
			_, _, left, held, err := log.At(t.Context(), at.Seq+1)
			if err != nil || !held {
				t.Fatalf("read the record the trim is to leave: %v (%v)", held, err)
			}
			if err := log.Purge(t.Context(), at.Seq+1); err != nil {
				t.Fatalf("purge: %v", err)
			}
			if err := coordtest.SetFloor(t.Context(), back.Fleet, coord.TrimFloor{Domain: running.domain.Name(), TrimTo: at.Seq + 1,
				Floor: at.Seq + 1, Removed: at.Seq + 1, RemovedFrom: running.runner.StreamCreatedAt(), RemovedAt: took,
				LeftAt: left, At: time.Now().UTC(), By: "node-gone"}); err != nil {
				t.Fatalf("publish what the trim removed: %v", err)
			}

			view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
			if err != nil || (view.Case == statelog.ReanchorRestored) != parted {
				t.Errorf("a reanchor would be the %q case (%v), want the restored one: %v", view.Case, err, parted)
			}
			stats, err := running.log.Stats(t.Context())
			if err != nil {
				t.Fatalf("read the log: %v", err)
			}
			lost, err := s.lostRows(t.Context(), running.domain, running.log, stats, cp)
			if err != nil || (lost != nil) != parted {
				t.Errorf("an adoption would lose %+v of these rows (%v), want something: %v", lost, err, parted)
			}
			from := len(logs.records(t))
			for range 3 {
				if _, err := running.runner.VerifyCheckpoint(t.Context()); err != nil {
					t.Fatalf("verify the checkpoint: %v", err)
				}
			}
			said := 0
			for _, line := range logs.records(t)[from:] {
				if line["msg"] == "statelog_checkpoint_unverified" && line["stream"] == running.spec.Name {
					said++
					if detail, _ := line["detail"].(string); !strings.Contains(detail, "If another data node was up throughout, "+
						"take its snapshot to be sure: stop this node, "+statelog.MoveAside) {
						t.Errorf("it says %q, want what settles it", detail)
					}
				}
			}
			if want := map[bool]int{true: 1}[tc.silent]; said != want {
				t.Errorf("it says %d times that it couldn't tell, want %d", said, want)
			}
			if got := running.runner.Diverged(); got != parted {
				t.Errorf("the applier holds the log for another history: %v, want %v", got, parted)
			}
		})
	}
}

// AN EVICTED NODE READS ON ONCE A TRIM'S ROW THAT WAS DAMAGED IS REMOVED, and doesn't start before, so a reanchor's answer sends
// people to do both ([statelog.ReadsOn]). Away while its peer wrote and trimmed, it ends right below the log's first record, where
// the row alone would tell whether the record that is gone was its own. It says that it can't tell, and reads what was written
// since its eviction.
//
// Mutations: start beside the damaged row; stop where no row says what the trim took.
func TestAnEvictedNodeReadsOnOnceADamagedTrimRowIsRemoved(t *testing.T) {
	logs := captureLogs(t)
	base := brokertest.TempDir(t)
	fleet := testBootstrap(t) // one keyring
	brokertest.StoreIn(&fleet.Stream, filepath.Join(base, "stream"))
	node := func(id string) *config.Bootstrap {
		b := fleet
		b.Node.ID, b.Store.Path = id, filepath.Join(base, id, "crewlet.db")
		SeedStore(t, &b)
		return &b
	}
	a, b := node("node-a"), node("node-b")
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	tracker, spec := worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
	evicted := func(e *Engine) bool {
		return countRows(t, e, `SELECT COUNT(*) FROM tracker_evictions WHERE node_id = ?`, b.Node.ID) == 1
	}

	e, back := bootNode(t, a, cfg)
	waitUntil(t, 20*time.Second, "node A to admit seats", hydrated(t, e))
	mustApply(t, e, "the project", func() (worklet.WriteResult, error) { return writesProject(t, e, "op-project", "ENG") })
	mustApply(t, e, "the task", func() (worklet.WriteResult, error) {
		at := time.Now().UTC()
		return e.native.Load().writer.CreateTask(t.Context(), "op-create", worklet.Task{V: worklet.DocumentVersion, ID: "t-1",
			Project: "ENG", Type: "task", Title: "before the eviction", Status: worklet.StatusTodo,
			StatusGroup: worklet.GroupNotStarted, Priority: worklet.PriorityNormal, CreatedAt: at, UpdatedAt: at}, nil)
	})
	mustEvict(t, e, "the eviction of node B", "op-evict", b.Node.ID)
	stopNode(e, back)

	e, back = bootNode(t, b, cfg)
	waitUntil(t, 20*time.Second, "node B to read its own eviction", func() bool { return evicted(e) })
	stopNode(e, back)
	ends := stoppedCheckpoint(t, b, spec).Seq

	const since = "after the eviction"
	e, back = bootNode(t, a, cfg)
	waitUntil(t, 20*time.Second, "node A to admit seats again", hydrated(t, e))
	quietRetention(t, e)
	retitle(t, e, "op-since", "t-1", since)
	running := e.core.Load().log.Domain(tracker)
	trimBelow(t, back, running, ends+1)
	stats, err := running.log.Stats(t.Context())
	if err != nil || stats.FirstSeq != ends+1 {
		t.Fatalf("the premise: the log starts at %d (%v), want right above node B's rows, which end at %d", stats.FirstSeq, err, ends)
	}
	stopNode(e, back)

	from := len(logs.records(t))
	back, err = OpenBackends(t.Context(), b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	rows, err := jetStreamOn(t, back).KeyValue(t.Context(), "crewlet_statelog_positions")
	if err != nil {
		t.Fatalf("open the bucket of the trim's rows: %v", err)
	}
	key := coord.FloorKey(tracker)
	if _, err = rows.Put(t.Context(), key, []byte("not a floor")); err != nil {
		t.Fatalf("damage the trim's row: %v", err)
	}
	if e, err = New(t.Context(), Options{Bootstrap: b, Company: cfg, Backends: back}); !errors.Is(err, coord.ErrFloorUnreadable) ||
		!strings.Contains(err.Error(), key) {
		if err == nil {
			e.Stop(context.Background())
		}
		t.Fatalf("node B starts beside the damaged row with %v, want a refusal that names %s", err, key)
	}
	if err = rows.Purge(t.Context(), key); err != nil {
		t.Fatalf("remove the damaged row: %v", err)
	}
	back.Close(context.Background())

	e, back = bootNode(t, b, cfg)
	running = e.core.Load().log.Domain(tracker)
	waitUntil(t, 20*time.Second, "node B to read what was written since its eviction", func() bool {
		return running.runner.Committed().Seq >= stats.LastSeq
	})
	if title := taskState(t, e, "t-1").title; title != since || !evicted(e) {
		t.Errorf("node B reads the task as %q, evicted: %v, want %q, and evicted", title, evicted(e), since)
	}
	if n, refusal := adoptions(t, back), running.runner.StreamIdentity(); n != 0 || refusal != nil {
		t.Errorf("node B took %d snapshots, and is held to %v, want it to read the log on by itself", n, refusal)
	}
	if !slices.ContainsFunc(logs.records(t)[from:], func(line map[string]any) bool {
		return line["msg"] == "statelog_checkpoint_unverified" && line["stream"] == spec
	}) {
		t.Error("node B doesn't say that it couldn't tell whether the record below the log was its own")
	}
}
