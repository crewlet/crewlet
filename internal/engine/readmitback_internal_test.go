package engine

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// AN EVICTED NODE A GENERATION BACK KEEPS WHAT IT ALONE HOLDS. Evicted before A re-anchored, it re-anchors nothing until it counts
// again, and only the flag has it counted: the refusals of both say so. The trim waits for it from then on, until it has gone on, or
// was evicted once more. Evicted after that, it goes on by itself, and the answer names the logs that go on refusing it.
//
// Mutations: refuse the forced readmission; leave the flag out of either refusal; count it nowhere until it goes on; leave the
// second eviction's word out; answer the reanchor without the logs that still refuse it.
func TestAnEvictedNodeAGenerationBackKeepsWhatItAloneHolds(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]bool{"evicted before A re-anchors": true, "evicted after that": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := openGenerationBack(t)
			g.run(t, &g.left, func(e *Engine) {
				waitUntil(t, 20*time.Second, "C to admit seats before the restore", hydrated(t, e))
				g.opens(t, e, "t-only-c", onlyOnC)
			})
			if before {
				g.run(t, &g.d.b, func(e *Engine) {
					waitUntil(t, 20*time.Second, "B to admit seats on the restored log", hydrated(t, e))
					g.evicts(t, e, g.c.Node.ID)
				})
			}
			g.run(t, &g.d.a, func(e *Engine) {
				reanchorWhatItIsAheadOn(t, e)
				g.opens(t, e, "t-since-a", sinceOnA)
				if !before {
					g.evicts(t, e, g.c.Node.ID)
				}
			})
			if before {
				g.readmitted(t)
			}
			var offered func(*Backends)
			generation := uint32(0)
			g.run(t, &g.c, func(e *Engine) {
				still := g.goesOn(t, e)
				if before != (still == nil) {
					t.Fatalf("evicted before A re-anchored: %v, and C's reanchor says that it is still evicted: %+v", before, still)
				}
				if still != nil && (!slices.Contains(still.Logs, "pages") || slices.Contains(still.Logs, worklet.Domain{}.Name()) || len(still.Unread) > 0 ||
					!strings.Contains(still.Back, "`crewlet retention readmit node-c -confirm node-c`") || strings.Contains(still.Back, "-force")) {
					t.Errorf("C goes on by itself, and its answer says %+v, want the logs that still refuse it and the plain readmission", still)
				}
				t.Logf("C is told: %+v", still)
				if own := titled(t, e, onlyOnC); own != 1 {
					t.Errorf("C's own rows hold %d of what it alone held once it went on, want 1", own)
				}
				generation, offered = trackerStands(e).Generation, snapshotOf(t, e, g.c.Node.ID)
			})
			a, back := bootNodeWith(t, &g.d.a, g.d.cfg, offered)
			defer stopNode(a, back)
			waitUntil(t, 60*time.Second, "A to take C's snapshot", func() bool {
				a.core.Load().log.publishPositions(t.Context())
				return trackerStands(a).Generation == generation
			})
			if own := titled(t, a, onlyOnC); own != 1 {
				t.Errorf("A holds %d of what C alone held once it took C's snapshot, want 1", own)
			}
			if !before {
				g.readmits(t, a, false)
			}
			if term := g.trims(t, a); !term.Known {
				t.Errorf("the trim still waits once C went on and A took its snapshot: %s", term.Detail)
			}
		})
	}
}

// A NODE THAT WAS READMITTED WITH ROWS OF A DELETED LOG KEEPS WHAT IT ALONE HOLDS, beside a snapshot of the one that re-anchored
// the new log, AND ITS ANSWER SAYS SO: told that the snapshot holds all of it, and that it takes that by itself, whoever runs it waits
// for what never comes.
//
// Mutations: judge only a record of the live log as this node's own tail; compare the two logs' generations by number.
func TestANodeReadmittedWithRowsOfADeletedLogSaysWhatItKeeps(t *testing.T) {
	t.Parallel()
	g := openGenerationBack(t)
	g.run(t, &g.left, func(e *Engine) {
		waitUntil(t, 20*time.Second, "C to admit seats before the restore", hydrated(t, e))
		g.opens(t, e, "t-only-c", onlyOnC)
	})
	g.run(t, &g.d.b, func(e *Engine) {
		waitUntil(t, 20*time.Second, "B to admit seats on the restored log", hydrated(t, e))
		g.evicts(t, e, g.c.Node.ID)
	})
	b, c := g.d.b, g.c
	b.Stream.StoreDir = filepath.Join(brokertest.TempDir(t), "built-again")
	c.Stream.StoreDir = b.Stream.StoreDir
	g.run(t, &b, func(e *Engine) { reanchorWhatItIsAheadOn(t, e) })
	g.run(t, &c, func(*Engine) {}) // the new broker's register learns where it stands
	var offered func(*Backends)
	g.run(t, &b, func(e *Engine) {
		g.readmits(t, e, true)
		offered = snapshotOf(t, e, b.Node.ID)
	})
	e, back := bootNodeWith(t, &c, g.d.cfg, offered)
	defer stopNode(e, back)
	s, tracker := e.core.Load().log, worklet.Domain{}.Name()
	saysItIsKeptOut(t, s, statelog.StopUndecidedRebuilt, "C to say that it keeps its rows", func(kept string) bool {
		return strings.Contains(kept, "records of "+worklet.Domain{}.Stream().Name+" up to ")
	})
	if own := titled(t, e, onlyOnC); own != 1 {
		t.Errorf("C holds %d of what it alone held, want 1", own)
	}
	for _, force := range []bool{false, true} {
		_, err := g.reanchors(t, e, s.Domain(tracker), force, false)
		said := toldOrError(err)
		t.Logf("C is told, force %v: %s", force, said)
		if err == nil || !strings.Contains(said, "This node's rows hold ") || strings.Contains(said, "holds all of it") ||
			strings.Contains(said, "This node takes a snapshot of") || strings.Contains(said, "this node does so by itself") {
			t.Errorf("C keeps its rows, and answers (force %v) %v, want what they hold and that it takes no snapshot by itself", force, err)
		}
	}
}

const onlyOnC, sinceOnA = "accepted before the restore, on C alone", "written since, in A's generation"

// generationBack is [stageRestoredBroker] with C, A as it was before the restore under an id of its own; left is C on the log from before.
type generationBack struct {
	d       divergedBroker
	c, left config.Bootstrap
}

func openGenerationBack(t *testing.T) *generationBack {
	t.Helper()
	g := &generationBack{d: stageRestoredBroker(t)}
	loseAlarmsOfA(t, g.d)
	g.c = g.d.a
	g.c.Node.ID = "node-c"
	g.c.Store.Path = filepath.Join(t.TempDir(), "c", filepath.Base(g.d.a.Store.Path))
	becomes(t, &g.c, &g.d.a)
	g.left = g.c
	g.left.Stream = g.d.left().Stream
	return g
}

// run has node up for do, and the register know where it stands before and after.
func (g *generationBack) run(t *testing.T, node *config.Bootstrap, do func(e *Engine)) {
	t.Helper()
	e, back := bootNode(t, node, g.d.cfg)
	defer stopNode(e, back)
	e.core.Load().log.publishPositions(t.Context())
	do(e)
	e.core.Load().log.publishPositions(t.Context())
}

func (g *generationBack) opens(t *testing.T, e *Engine, id, title string) {
	t.Helper()
	mustApply(t, e, title, func() (worklet.WriteResult, error) {
		at := time.Now().UTC()
		return e.native.Load().writer.CreateTask(t.Context(), "op-"+id, worklet.Task{V: worklet.DocumentVersion, ID: id, Project: "ENG",
			Type: "task", Title: title, Status: worklet.StatusTodo, StatusGroup: worklet.GroupNotStarted,
			Priority: worklet.PriorityNormal, CreatedAt: at, UpdatedAt: at}, nil)
	})
}

func titled(t *testing.T, e *Engine, title string) int {
	t.Helper()
	return countRows(t, e, `SELECT COUNT(*) FROM tracker_tasks WHERE title = ?`, title)
}

func (g *generationBack) evicts(t *testing.T, e *Engine, node string) {
	t.Helper()
	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: node, OpID: statelog.NewOpID(time.Now(), "out"), By: gateOperator, Force: true})
	if err != nil || !res.Complete() {
		t.Fatalf("evict %s: %v (%+v)", node, err, res)
	}
	waitUntil(t, 20*time.Second, "every log's rows to hold the eviction", func() bool { return len(unevictedOn(t, e, node)) == 0 })
}

func (g *generationBack) readmits(t *testing.T, e *Engine, force bool) {
	t.Helper()
	res, err := e.core.Load().gate.Readmit(t.Context(), GateRequest{Node: g.c.Node.ID, OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator,
		Force: force})
	if err != nil || !res.Complete() {
		t.Fatalf("readmit C, forced %v: %v (%+v)", force, err, res)
	}
}

// readmitted is the way to C's readmission: its own answer, A's, and whom A's trim waits for at each step.
func (g *generationBack) readmitted(t *testing.T) {
	t.Helper()
	tracker := worklet.Domain{}.Name()
	g.run(t, &g.c, func(e *Engine) {
		for _, flags := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
			_, err := g.reanchors(t, e, e.core.Load().log.Domain(tracker), flags[0], flags[1])
			said := toldOrError(err)
			if err == nil || flags[0] && flags[1] && (!strings.Contains(said, "take the snapshot") ||
				!strings.Contains(said, "`crewlet retention readmit node-c -confirm node-c -force`")) {
				t.Fatalf("evicted a generation back, C re-anchors (force %v, discard %v) with %v, want both ways named", flags[0], flags[1], err)
			}
		}
	})
	g.run(t, &g.d.a, func(e *Engine) {
		g.evicts(t, e, g.d.b.Node.ID) // gone too, so that C alone can hold the trim up
		waits := func(when string, want bool) {
			t.Helper()
			term := g.trims(t, e)
			t.Logf("%s, the trim: %s", when, term.Detail)
			if term.Known == want || want && !strings.HasPrefix(term.Detail, "node-c's last reported position") {
				t.Errorf("%s the trim waits for C: want %v, got %+v", when, want, term)
			}
		}
		waits("evicted", false)
		_, err := e.core.Load().gate.Readmit(t.Context(), GateRequest{Node: g.c.Node.ID, OpID: statelog.NewOpID(time.Now(), "plain"), By: gateOperator})
		if err == nil || !strings.Contains(toldOrError(err), "may not be readmitted") {
			t.Fatalf("a plain readmission of C answered %v, want it refused", err)
		}
		waits("refused", false)
		g.readmits(t, e, true)
		waits("readmitted by force", true)
		g.evicts(t, e, g.c.Node.ID)
		waits("evicted once more", false)
		g.readmits(t, e, true)
		waits("readmitted again", true)
	})
}

// trims runs e's trim, once every eviction's window has passed, and answers what it says of the nodes that count on the tracker's log.
func (g *generationBack) trims(t *testing.T, e *Engine) statelog.Term {
	t.Helper()
	r := e.retention.Load()
	agesEvictions(t, e, statelog.EvictionFenceWindow+time.Minute)
	e.core.Load().log.publishPositions(t.Context())
	waitUntil(t, 20*time.Second, "the trim's duty to be free", func() bool {
		mine, err := r.claim(t.Context())
		return err == nil && mine
	})
	r.tick(t.Context())
	report, ok := e.RetentionReport(t.Context())
	if !ok {
		t.Fatal("no retention report")
	}
	for _, on := range report.Domains {
		for _, term := range on.Terms {
			if on.Domain == (worklet.Domain{}).Name() && term.Name == statelog.TermApplied {
				return statelog.Term{Name: term.Name, Known: term.State == statelog.TermKnown, Detail: term.Detail}
			}
		}
	}
	t.Fatalf("the report has no such term: %+v", report.Domains)
	return statelog.Term{}
}

func (g *generationBack) reanchors(t *testing.T, e *Engine, running *runningLog, force, discard bool) (Reanchored, error) {
	t.Helper()
	view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	return e.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name, By: reanchorOperator, Force: force, Discard: discard,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
}

// goesOn re-anchors each log that e's rows are past, over both flags, and is what the last one says of the logs that still refuse it.
func (g *generationBack) goesOn(t *testing.T, e *Engine) (still *StillEvicted) {
	t.Helper()
	for _, running := range e.core.Load().log.running() {
		if running.runner.StreamIdentity() == nil {
			continue
		}
		done, err := g.reanchors(t, e, running, true, true)
		if err != nil {
			t.Fatalf("C's reanchor of %s: %s", running.domain.Name(), toldOrError(err))
		}
		still = done.StillEvicted
		waitUntil(t, 10*time.Second, running.domain.Name()+"'s applier to resume", func() bool {
			at := running.runner.Committed()
			return running.runner.StreamIdentity() == nil && at.Generation == done.Generation && at.Seq >= done.Cursor
		})
	}
	return still
}
