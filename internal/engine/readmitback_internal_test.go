package engine

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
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

// A READMISSION THAT WOULD HELP NOTHING IS REFUSED WITH THE FLAG TOO, AND WHAT IS NAMED IN ITS PLACE LEADS ON. The broker is restored
// twice, so the log lost A's reanchor and B goes on past it: over A's rows no readmission would stand. B says before it does that what
// it gives up, and afterwards both name the one way on: without A's rows, which are kept aside. THAT COSTS THE USAGE DAYS that only they
// held and A's event log doesn't. Started with its rows, an evicted A takes B's snapshot too, and puts those days back on the log.
//
// WHERE B IS GONE FOR GOOD the way with A's rows is open again: a new node with an empty database evicts B and readmits A by the flag,
// and A goes on, giving up what B wrote. [TestANodeWhoseGenerationARestoreTookGoesOnWithItsRows] is the way before B re-anchors.
//
// Mutations: permit it by force; leave out of B's first refusal what its reanchor gives up; send A to a readmission; ask nobody
// whether B is evicted, or take it for evicted; save no usage day before a snapshot replaces the rows.
func TestNothingReadmitsANodeWhoseGenerationARestoreTook(t *testing.T) {
	t.Parallel()
	for _, way := range []wayBack{rowsAside, rowsInPlace, wentPastGone} {
		t.Run(string(way), func(t *testing.T) {
			t.Parallel()
			readmitsNobodyPassed(t, way)
		})
	}
}

// wayBack is how A comes back in [TestNothingReadmitsANodeWhoseGenerationARestoreTook].
type wayBack string

const (
	rowsAside    wayBack = "B stays, and A's rows are moved aside"
	rowsInPlace  wayBack = "B stays, and A starts with its rows"
	wentPastGone wayBack = "B is gone for good"
)

func readmitsNobodyPassed(t *testing.T, way wayBack) {
	t.Helper()
	// Further back than any event log reaches, so that A can't derive it again.
	day := time.Now().UTC().AddDate(0, 0, -60).Format(time.DateOnly)
	holdsDay := func(e *Engine) bool {
		return countRows(t, e, `SELECT COUNT(*) FROM usage_turns WHERE day = ?`, day) > 0
	}
	g := openGenerationBack(t)
	a, b := g.d.a, g.d.b
	restoreBroker(t, g.d.a.Stream.StoreDir, &a, &b)
	g.c = a // whom [generationBack.readmits] is of
	tracker := worklet.Domain{}.Name()
	g.run(t, &g.d.a, func(e *Engine) {
		reanchorWhatItIsAheadOn(t, e)
		g.opens(t, e, "t-since-a", sinceOnA)
		if way != wentPastGone {
			days := e.core.Load().log.Domain(usage.Domain{}.Name())
			publishTurns(t, days, a.Node.ID, day, 1)
			if waitApplied(t, days); !holdsDay(e) {
				t.Fatal("the premise: A's rows don't hold the usage day")
			}
		}
	})
	g.run(t, &a, func(*Engine) {}) // the register of the broker restored once more learns where it stands
	asks := func(e *Engine, force bool) error {
		_, err := e.core.Load().gate.Readmit(t.Context(), GateRequest{Node: a.Node.ID, OpID: statelog.NewOpID(time.Now(), "asks"), By: gateOperator, Force: force})
		return err
	}
	var offered func(*Backends)
	g.run(t, &b, func(e *Engine) {
		if _, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: a.Node.ID, OpID: statelog.NewOpID(time.Now(), "out"), By: gateOperator,
			Force: true}); err != nil {
			t.Fatalf("B evicts A: %v", err)
		}
		lost, is := errors.AsType[*statelog.ReadmissionRefusal](asks(e, false))
		if !is || !lost.Lost() || !lost.Forceable() || !strings.Contains(lost.Remedy().Detail, "Don't do that before the readmission") {
			t.Fatalf("before it re-anchors, B answers A's readmission with %v, want the flag and what re-anchoring first gives up", lost)
		}
		for _, on := range e.core.Load().log.running() {
			if on.domain.ClaimsIdentity() {
				_, err := g.reanchors(t, e, on, false, false)
				if err != nil && (on.domain.Name() == tracker || !strings.Contains(toldOrError(err), "nothing to re-anchor")) {
					t.Fatalf("B's reanchor of %s: %s", on.domain.Name(), toldOrError(err))
				}
			}
		}
		waitUntil(t, 60*time.Second, "B to admit seats", hydrated(t, e))
		for _, force := range []bool{false, true} {
			refused, is := errors.AsType[*statelog.ReadmissionRefusal](asks(e, force))
			if !is || !refused.Left() || refused.Forceable() || !strings.Contains(refused.Remedy().Detail, "gives up the usage days that only its rows hold") {
				t.Fatalf("B's readmission of A, force %v, answers %v, want it refused for good and the way on without its rows", force, refused)
			}
			t.Logf("B is told, force %v: %s. %s", force, refused.Tell(), refused.Remedy().Detail)
		}
		g.opens(t, e, "t-on-b", onlyOnC)
		offered = snapshotOf(t, e, b.Node.ID)
	})
	g.run(t, &a, func(e *Engine) {
		_, err := g.reanchors(t, e, e.core.Load().log.Domain(tracker), true, true)
		if said := toldOrError(err); err == nil || !strings.Contains(said, "It can't go on from its rows") || !strings.Contains(said, "gives up the usage days that only its rows hold") {
			t.Fatalf("A re-anchors with %v, want it refused and the way on without its rows", err)
		}
	})

	if way == wentPastGone {
		wentPastIsGone(t, g, a, b)
		return
	}

	if way == rowsAside { // THE WAY THAT BOTH NAME.
		losesItsRows(t, &a)
	}
	e, back := adoptsAtBoot(t, &a, g.d.cfg, offered)
	e.core.Load().log.publishPositions(t.Context())
	stopNode(e, back)
	g.run(t, &b, func(e *Engine) { g.readmits(t, e, false) })
	g.run(t, &a, func(e *Engine) {
		waitUntil(t, 60*time.Second, "A to admit seats", hydrated(t, e))
		if own, theirs := titled(t, e, sinceOnA), titled(t, e, onlyOnC); own != 0 || theirs != 1 {
			t.Errorf("A holds %d of what its rows alone held and %d of what B wrote, want 0 and 1", own, theirs)
		}
		g.opens(t, e, "t-back", "written by A once it was back")
		if way == rowsInPlace {
			waitUntil(t, 60*time.Second, "A to put the usage day back that only its rows held", func() bool { return holdsDay(e) })
			return
		}
		copyAnswered(t, e) // by then it has published all it can
		if waitApplied(t, e.core.Load().log.Domain(usage.Domain{}.Name())); holdsDay(e) {
			t.Error("A holds the usage day that only the rows moved aside had: what moving them aside is said to cost is wrong")
		}
	})
}

// wentPastIsGone is the way with A's rows once B, which went past them, is evicted: on a new node, since nobody else is left.
func wentPastIsGone(t *testing.T, g *generationBack, a, b config.Bootstrap) {
	t.Helper()
	tracker := worklet.Domain{}.Name()
	empty := b
	empty.Node.ID, empty.Store.Path = "node-e", filepath.Join(t.TempDir(), "e", filepath.Base(b.Store.Path))
	g.run(t, &empty, func(e *Engine) {
		gate := e.core.Load().gate
		asks := func(when string) *statelog.ReadmissionRefusal {
			_, err := gate.Readmit(t.Context(), GateRequest{Node: a.Node.ID, OpID: statelog.NewOpID(time.Now(), "asks"), By: gateOperator})
			refused, is := errors.AsType[*statelog.ReadmissionRefusal](err)
			if !is {
				t.Fatalf("%s, the new node's readmission of A answers %v, want it refused", when, err)
			}
			t.Logf("%s, the new node is told: %s. %s", when, refused.Tell(), refused.Remedy().Detail)
			return refused
		}
		if refused := asks("B counting"); !refused.Left() || !strings.Contains(refused.Remedy().Detail, `If "node-b" is gone for good, evict it first`) {
			t.Fatalf("beside B, which counts, the readmission is refused as %+v, want B's eviction named", refused)
		}
		if _, err := gate.Evict(t.Context(), GateRequest{Node: b.Node.ID, OpID: statelog.NewOpID(time.Now(), "gone"), By: gateOperator, Force: true}); err != nil {
			t.Fatalf("the new node evicts B: %v", err)
		}
		if refused := asks("B evicted"); !refused.Alone() || !refused.Forceable() {
			t.Fatalf("once B is evicted, the readmission is refused as %+v, want the flag offered", refused)
		}
		if _, err := gate.Readmit(t.Context(), GateRequest{Node: a.Node.ID, OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator,
			Force: true}); err != nil {
			t.Fatalf("the new node readmits A by the flag: %v", err)
		}
	})
	g.run(t, &a, func(e *Engine) {
		for _, on := range e.core.Load().log.running() {
			if on.runner.StreamIdentity() == nil && on.domain.Name() != tracker {
				continue
			}
			if _, err := g.reanchors(t, e, on, false, true); err != nil {
				t.Fatalf("A's reanchor of %s, told to discard: %s", on.domain.Name(), toldOrError(err))
			}
		}
		waitUntil(t, 60*time.Second, "A to admit seats", hydrated(t, e))
		if own, theirs := titled(t, e, sinceOnA), titled(t, e, onlyOnC); own != 1 || theirs != 0 {
			t.Errorf("A holds %d of its own and %d of what B wrote, want 1 and 0", own, theirs)
		}
		g.opens(t, e, "t-back", "written by A once it was back")
	})
}

// A NODE WHOSE GENERATION A RESTORE TOOK GOES ON WITH ITS ROWS where it's readmitted before anybody re-anchors past it, by the flag, and
// THE PRICE IS WHAT THE REFUSAL SAYS IT IS: B, healthy until then, stops until A has gone on, and what was written since the restore is
// given up only as A's operator discards it. Where A doesn't come back, B evicts it again, re-anchors, and has lost nothing of its own.
//
// Mutations: call A's generation one that B hasn't applied yet; leave a part of the price out; have A ask nothing about B's task.
func TestANodeWhoseGenerationARestoreTookGoesOnWithItsRows(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ writes, gone bool }{
		"nothing was written since":                 {},
		"B wrote since":                             {writes: true},
		"A never comes back, and B had written too": {writes: true, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := openGenerationBack(t)
			a, b := g.d.a, g.d.b
			restoreBroker(t, g.d.a.Stream.StoreDir, &a, &b)
			g.c = a
			tracker := worklet.Domain{}.Name()
			g.run(t, &g.d.a, func(e *Engine) {
				reanchorWhatItIsAheadOn(t, e)
				g.opens(t, e, "t-since-a", sinceOnA)
			})
			g.run(t, &a, func(*Engine) {}) // the register learns where it stands
			evicts := func(e *Engine) {
				if _, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: a.Node.ID, OpID: statelog.NewOpID(time.Now(), "out"),
					By: gateOperator, Force: true}); err != nil {
					t.Fatalf("B evicts A: %v", err)
				}
			}
			g.run(t, &b, evicts)
			g.run(t, &b, func(e *Engine) {
				waitUntil(t, 60*time.Second, "B to admit seats once A is evicted", hydrated(t, e))
				if tc.writes {
					g.opens(t, e, "t-on-b", onlyOnC)
				}
				_, err := e.core.Load().gate.Readmit(t.Context(), GateRequest{Node: a.Node.ID, OpID: statelog.NewOpID(time.Now(), "plain"), By: gateOperator})
				refused, is := errors.AsType[*statelog.ReadmissionRefusal](err)
				if !is || !refused.Lost() {
					t.Fatalf("a plain readmission of A answers %v, want it refused for the generation that the log lost", err)
				}
				t.Logf("B is told: %s. %s", refused.Tell(), refused.Remedy().Detail)
				for _, says := range []string{"stop on it and take no work until node-a has gone on", "written on it since the restore is given up",
					"evict it again and re-anchor the tracker log here"} {
					if !strings.Contains(refused.Remedy().Detail, says) {
						t.Errorf("the refusal doesn't say %q", says)
					}
				}
				g.readmits(t, e, true)
				waitUntil(t, 60*time.Second, "B to stop once A counts again", func() bool {
					e.core.Load().log.publishPositions(t.Context())
					return !hydrated(t, e)()
				})
				if !tc.gone {
					return
				}
				evicts(e)
				for _, on := range e.core.Load().log.running() {
					if on.runner.StreamIdentity() == nil {
						continue
					}
					if _, err := g.reanchors(t, e, on, false, false); err != nil {
						t.Fatalf("B's reanchor of %s: %s", on.domain.Name(), toldOrError(err))
					}
				}
				waitUntil(t, 60*time.Second, "B to admit seats again", hydrated(t, e))
				if own := titled(t, e, onlyOnC); own != 1 {
					t.Errorf("B holds %d of what it wrote, want 1", own)
				}
				g.opens(t, e, "t-later-b", "written by B once it went on")
			})
			if tc.gone {
				return
			}
			var offered func(*Backends)
			var generation uint32
			g.run(t, &a, func(e *Engine) {
				for _, on := range e.core.Load().log.running() {
					if on.runner.StreamIdentity() == nil {
						continue
					}
					_, err := g.reanchors(t, e, on, false, false)
					if asks := tc.writes && on.domain.Name() == tracker; asks != (err != nil) {
						t.Fatalf("A's reanchor of %s without a flag: %v, want it to ask %v", on.domain.Name(), err, asks)
					} else if !asks {
						continue
					}
					if said := toldOrError(err); !strings.Contains(said, "task.t-on-b") || !strings.Contains(said, "node-b") {
						t.Errorf("A asks without naming what B wrote: %s", said)
					}
					if _, err := g.reanchors(t, e, on, false, true); err != nil {
						t.Fatalf("A's reanchor of %s, told to discard: %s", on.domain.Name(), toldOrError(err))
					}
				}
				waitUntil(t, 60*time.Second, "A to admit seats", hydrated(t, e))
				if own := titled(t, e, sinceOnA); own != 1 {
					t.Errorf("A holds %d of what it alone held, want 1", own)
				}
				generation, offered = trackerStands(e).Generation, snapshotOf(t, e, a.Node.ID)
			})
			e, back := bootNodeWith(t, &b, g.d.cfg, offered)
			defer stopNode(e, back)
			waitUntil(t, 60*time.Second, "B to take A's snapshot and admit seats", func() bool {
				e.core.Load().log.publishPositions(t.Context())
				return trackerStands(e).Generation == generation && hydrated(t, e)()
			})
			if own, theirs := titled(t, e, sinceOnA), titled(t, e, onlyOnC); own != 1 || theirs != 0 {
				t.Errorf("B holds %d of A's and %d of what A discarded, want 1 and 0", own, theirs)
			}
		})
	}
}

// AN EVICTED HOLDER THAT ONLY THE LOG SHOWS IS JUDGED AS ANY OTHER, AND ITS READMISSION IS NAMED. B opens a generation over what the
// log lost, C takes its snapshot and writes, and B evicts C. A restore takes that eviction from the log, and B's next reanchor brings it
// along, which doesn't show whether it came before the loss. A would make void what both hold, and the register has lost C's row.
//
// Mutation: judge the readmission of the evicted nodes of the register alone, and A is told a command that nobody judged.
//
// internal/chatlet's TestAnEvictedHolderWithoutARowIsNamedItsWay follows that command.
func TestAnEvictedHolderWithoutARowIsJudgedAsAnyOther(t *testing.T) {
	t.Parallel()
	g := openGenerationBack(t)
	a, b, c, tracker := g.d.a, g.d.b, g.c, worklet.Domain{}.Name()
	ownA, ownB := g.d.left(), b
	ownB.Stream = ownA.Stream
	restoreBroker(t, ownA.Stream.StoreDir, &ownA) // each writes a tail on a log of its own, which the other never reads
	for id, node := range map[string]*config.Bootstrap{"t-only-a": &ownA, "t-only-b": &ownB} {
		g.run(t, node, func(e *Engine) {
			waitUntil(t, 20*time.Second, node.Node.ID+" to admit seats before the restore", hydrated(t, e))
			g.opens(t, e, id, "accepted before the restore, on "+node.Node.ID)
		})
	}
	var offered func(*Backends)
	g.run(t, &b, func(e *Engine) {
		reanchorWhatItIsAheadOn(t, e)
		offered = snapshotOf(t, e, b.Node.ID)
	})
	c.Store.Path = filepath.Join(t.TempDir(), "empty", filepath.Base(c.Store.Path))
	e, back := adoptsAtBoot(t, &c, g.d.cfg, offered)
	waitUntil(t, 60*time.Second, "C to admit seats on B's snapshot", hydrated(t, e))
	g.opens(t, e, "t-by-c", "written by C in B's generation")
	stopNode(e, back)
	before := filepath.Join(brokertest.TempDir(t), "before-the-eviction")
	copyStoppedBroker(t, before, c.Stream.StoreDir)
	g.run(t, &b, func(e *Engine) {
		waitUntil(t, 60*time.Second, "B to admit seats", hydrated(t, e))
		g.evicts(t, e, c.Node.ID)
	})
	restoreBroker(t, before, &a, &b)
	g.run(t, &b, func(e *Engine) {
		// THIS LOG ALONE: each other one lost C's eviction too, and A is asked about none of them.
		if _, err := g.reanchors(t, e, e.core.Load().log.Domain(tracker), false, true); err != nil {
			t.Fatalf("B's reanchor of the log that lost C's eviction: %s", toldOrError(err))
		}
	})
	g.run(t, &a, func(e *Engine) {
		bucket, err := jetStreamOf(t, e.backends).KeyValue(t.Context(), "crewlet_statelog_positions")
		if err == nil {
			err = bucket.Purge(t.Context(), coord.PositionKey(c.Node.ID))
		}
		if err != nil {
			t.Fatalf("take C's row from the register: %v", err)
		}
		_, err = g.reanchors(t, e, e.core.Load().log.Domain(tracker), false, false)
		said := toldOrError(err)
		t.Logf("A is told: %s", said)
		if err == nil || !strings.Contains(said, `"node-c" is evicted, but nothing shows that this covers all it has read`) ||
			!strings.Contains(said, "readmit it FIRST (`crewlet retention readmit node-c -confirm node-c`).") {
			t.Error("A isn't asked about what C may hold, or not told the readmission of C as its rule takes it")
		}
	})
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
