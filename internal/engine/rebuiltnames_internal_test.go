package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// rowsOfLog is the records 1 to seq of one log, by when it was created: all that rows at seq of it were made of.
type rowsOfLog struct {
	created time.Time
	seq     uint64
}

// WHOEVER WOULD LOSE WHAT NOBODY ELSE HOLDS IS NAMED BEFORE A REANCHOR GIVES IT UP, AND IN ITS ANSWER, and while they run no flag does.
// Whoever holds nothing of the kind isn't asked about. WHAT EACH HOLDS IS WHAT THIS TABLE GAVE IT, never what the plan says: a plan
// that misses somebody would agree with a refusal that misses them too.
//
// Mutations: take the peers on the live log from those beside these rows alone; name them where the log still has its first record;
// count one that had read nothing; open a generation for a node without rows beside one that serves the log; take a snapshot of rows
// that the table made up.
func TestAReanchorNamesEverybodyWhoHoldsMore(t *testing.T) {
	t.Parallel()
	e, _, _ := engineWithRecords(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	for i := range 8 {
		mustEvict(t, e, "a record more", fmt.Sprintf("more-%d", i), fmt.Sprintf("gone-%d", i))
	}
	waitApplied(t, running)
	quietHeartbeat(s)
	holdHeartbeat(t, s)
	s.haltAppliers()
	stats, err := running.log.Stats(t.Context())
	if err != nil || stats.FirstSeq != 1 || stats.LastSeq < 8 {
		t.Fatalf("the log is %+v (%v), want eight records from the first on", stats, err)
	}
	live, last := stats.CreatedAt, stats.LastSeq
	older, deleted, newer := live.Add(-3*time.Hour), live.Add(-2*time.Hour), live.Add(-time.Hour)
	stored := map[uint64]time.Time{}
	for seq := uint64(1); seq <= last; seq++ {
		if _, _, stored[seq], _, err = running.log.At(t.Context(), seq); err != nil {
			t.Fatal(err)
		}
	}
	at := func(rows rowsOfLog) time.Time {
		if rows.created.Equal(live) && rows.seq <= last {
			return stored[rows.seq]
		}
		return rows.created.Add(time.Hour/2 + time.Duration(rows.seq)*time.Second) // of a log that is gone, or what a restore took
	}
	here := map[string]rowsOfLog{"of the deleted log": {deleted, 6}, "past the log's end": {live, last + 3}, "behind the trim": {live, 2}, "none": {}}
	peers := map[string]rowsOfLog{
		"none":                        {live, 0},
		"live, behind the trim":       {live, 2},
		"live, on the log":            {live, last - 1},
		"live, from before a restore": {live, last + 9},
		"the deleted log, behind":     {deleted, 3},
		"the deleted log, alike":      {deleted, 6},
		"the deleted log, further":    {deleted, 20},
		"a log deleted before it":     {older, 5},
		"a log deleted after it":      {newer, 5},
	}
	named := regexp.MustCompile(`\bother-node\b`).MatchString
	force := statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(live), Discard: true, Force: true}
	// beside is what a reanchor is decided from while the other node's rows are held.
	beside := func(cell string, held rowsOfLog) statelog.ReanchorInputs {
		t.Helper()
		no := false
		if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "other-node", At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{running.domain.Name(): {Seq: held.seq, AppliedThrough: held.seq, StreamCreatedAt: held.created,
				CheckpointStoredAt: at(held), Asks: &no, Stood: coord.StoodIn{StreamCreatedAt: held.created, Seq: held.seq, StoredAt: at(held)}}}}); err != nil {
			t.Fatal(err)
		}
		in, err := e.reanchorFacts(t.Context(), running, time.Now().Add(time.Minute))
		if err != nil {
			t.Fatalf("%s: %v", cell, err)
		}
		if e.runningPast(t.Context(), &in, time.Minute); in.RunningUnread != nil {
			t.Fatal(in.RunningUnread)
		}
		return in
	}
	// ITS SNAPSHOT IS OF ROWS THAT IT HAD: one of rows that the table made up would say from then on that this node had read them.
	beside("its snapshot", rowsOfLog{live, last})
	taken := snapshotOfItsRows(t, s)
	// WHO SERVES THE LOG IS DECIDED FROM A COPY that follows the leases, so nothing is asked until that one shows it. The bar reads the store.
	shows := func(runs bool) {
		t.Helper()
		waitUntil(t, 10*time.Second, fmt.Sprintf("the node to see that the other one runs: %v", runs), func() bool {
			live, err := s.live(t.Context())
			return err == nil && runs == slices.ContainsFunc(live, func(p statelog.Presence) bool { return p.NodeID == "other-node" })
		})
	}
	// A LEASE MAY STAND NO LONGER THAN THE BUCKET LETS IT, so what it held for is checked once it has been gone by.
	whileItRuns := func(ask func()) {
		t.Helper()
		lease, _, err := e.backends.Coord.TryAcquire(t.Context(), coord.NodeResource("other-node"), coord.AcquireOptions{Owner: "other-node:1", TTL: 30 * time.Second})
		if err != nil || lease == nil {
			t.Fatalf("its presence: %v (%v)", lease, err)
		}
		shows(true)
		ask()
		if held, err := e.backends.Coord.Release(t.Context(), lease.Resource, lease.Owner, lease.Epoch); err != nil || !held {
			t.Fatalf("its presence lapsed meanwhile (%v, %v)", held, err)
		}
	}
	type stopped struct {
		kind, before string
		bars         bool // no flag goes past it while it runs
		free         bool // it has nothing to lose, so no reanchor waits for it
	}
	counted := map[string]int{}
	table := func(log string, first uint64) {
		for mine, own := range here {
			setCheckpoint(t, e, running, own, at(own))
			cell := func(theirs string) string {
				return fmt.Sprintf("the log %s, these rows %s, the peer's %s", log, mine, theirs)
			}
			cells := map[string]stopped{}
			shows(false)
			for theirs, held := range peers {
				if own.created.Equal(deleted) && held.created.Equal(deleted) && held.seq < own.seq {
					continue // these rows are the live log's under another checkpoint, so they'd rightly say that they read another record there
				}
				// A RECORD OF PEER'S ROWS that is neither on the log nor among these: they hold each log from its first record on.
				alone, onLive := false, held.created.Equal(live) && held.seq <= last
				for seq := uint64(1); seq <= held.seq; seq++ {
					alone = alone || (!held.created.Equal(own.created) || seq > own.seq) && (!held.created.Equal(live) || seq < first || seq > last)
				}
				in := beside(cell(theirs), held)
				forcing, barred := in.Asked()
				before := fmt.Sprint(forcing, barred, in.Discarding())
				plan, err := statelog.PermitReanchor(in, force)
				past := slices.Contains(plan.Unread, "other-node") || slices.ContainsFunc(plan.GivenUp, func(g statelog.GivenUp) bool { return g.Node == "other-node" })
				// ONE THAT FOLLOWS THE LIVE LOG TAKES THE SNAPSHOT OF WHOEVER RE-ANCHORED IT, so it has to be named, or it loses that unasked. Any
				// other keeps its rows unless it's named ([TestANodeThatNobodyNamedKeepsItsRows]): it's in the answer only if it was named before.
				was := stopped{before: before, bars: err == nil && alone && (onLive || past), free: err == nil && !alone}
				switch {
				case err != nil && alone:
					was.kind = "kept, since nothing is re-anchored"
				case err != nil:
					was.kind = "nothing is re-anchored"
				case alone && named(before) && past:
					was.kind = "named before and after"
				case alone && !onLive && !past && !named(before):
					was.kind = "not named, so it keeps its rows"
				case alone:
					was.kind = fmt.Sprintf("WRONG: named before: %v, and in the answer: %v", named(before), past)
				case past || slices.Contains(in.Passes(), "other-node"):
					was.kind = "WRONG: asked about for nothing"
				default:
					was.kind = "not asked about"
				}
				cells[theirs] = was
				counted[was.kind]++
			}

			whileItRuns(func() {
				for theirs, was := range cells {
					_, runs := statelog.PermitReanchor(beside(cell(theirs), peers[theirs]), force)
					refused := errors.Is(runs, statelog.ErrReanchorRefused)
					if was.bars && (!refused || !named(runs.Error())) {
						was.kind += "; WRONG: gone past while it runs"
					}
					if was.free && refused && strings.Contains(runs.Error(), "is running") {
						was.kind += "; WRONG: waited for while it runs"
					}
					t.Logf("%s: %s", cell(theirs), was.kind)
					if strings.Contains(was.kind, "WRONG") {
						t.Errorf("%s: %s. Before the flag it says\n%s\nand while it runs\n%v", cell(theirs), was.kind, was.before, runs)
					}
				}
			})
		}
	}
	table("whole", 1)
	trimsTo(t, s.fleet, running, 4)
	if stats, err = running.log.Stats(t.Context()); err != nil || stats.FirstSeq != 4 {
		t.Fatalf("the trimmed log is %+v (%v), want it from 4 on", stats, err)
	}
	table("trimmed", stats.FirstSeq)
	if newest, _ := newestSnapshot(s.snapshotDir); newest.Artifact != taken {
		t.Errorf("its newest snapshot is %s, want %s: one of rows that the table made up says that it had read them", newest.Artifact, taken)
	}

	// A NODE WITHOUT ROWS THAT ASKS ABOUT THE DELETED LOG, by its own snapshot, is answered beside one that runs and serves the live log: that
	// opens no generation and goes past nobody, so there's nothing to refuse.
	read := rowsOfLog{deleted, 6}
	setCheckpoint(t, e, running, read, at(read))
	snapshotOfItsRows(t, s)
	setCheckpoint(t, e, running, rowsOfLog{}, time.Time{})
	whileItRuns(func() {
		in := beside("it had read the deleted log", peers["live, on the log"])
		plan, err := statelog.PermitReanchor(in, force)
		if err != nil || plan.Case != statelog.ReanchorServed || plan.Generation != 0 || !slices.Equal(plan.ServedBy, []string{"other-node"}) ||
			len(plan.GivenUp)+len(plan.Unread) > 0 || plan.ReadBefore == nil || !statelog.SameRecord(plan.ReadBefore.StreamCreatedAt, deleted) {
			t.Errorf("asking about the deleted log beside one that serves this one, it is answered %+v (%v), by %+v, want case %s, which opens and gives up nothing",
				plan, err, in.ReadBefore, statelog.ReanchorServed)
		}
	})
	t.Logf("%v", counted)
	if counted["named before and after"] < 20 || counted["not named, so it keeps its rows"] < 15 || counted["not asked about"] < 15 {
		t.Errorf("the cells are %v, so the table shows little", counted)
	}
}

// snapshotOfItsRows has s's loop take a snapshot of the rows it has now, in place of any before, and names it. The loop takes none until
// another node is there, and no second one within its interval.
func snapshotOfItsRows(t *testing.T, s *stateLog) (artefact string) {
	t.Helper()
	before, had := newestSnapshot(s.snapshotDir)
	if had {
		if err := os.RemoveAll(s.snapshotDir); err != nil {
			t.Fatal(err)
		}
	}
	s.nudgeSnapshot()
	waitUntil(t, snapshotSkipRetry+30*time.Second, "a snapshot of the node's rows", func() bool {
		newest, have := newestSnapshot(s.snapshotDir)
		artefact = newest.Artifact
		return have && artefact != before.Artifact
	})
	return artefact
}

// setCheckpoint puts e's rows of running's log at rows, none at 0.
func setCheckpoint(t *testing.T, e *Engine, running *runningLog, rows rowsOfLog, stored time.Time) {
	t.Helper()
	if err := e.core.Load().log.db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(t.Context(), `DELETE FROM statelog_cursor WHERE stream = ?`, running.spec.Name); err != nil || rows.seq == 0 {
			return err
		}
		_, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, stored_at, newest_stored_at, updated_at)
			VALUES (?, 0, ?, ?, ?, ?, 0)`, running.spec.Name, rows.seq, store.EncodeTime(rows.created), store.EncodeTime(stored), store.EncodeTime(stored))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A NODE LEFT ON A DELETED LOG HAS TWO WAYS ON BESIDE ONE THAT FOLLOWS THE LOG BUILT AFTER IT, whose first records only that one had
// read, and each ends where the answer says: on its rows, once this node's are moved aside, or on this node's, once it was stopped and
// named. No flag goes past it while it runs.
//
// Mutations: say that this node takes the snapshot by itself; leave the other one out of the answer, so that it waits for a word.
func TestANodeOnADeletedLogGoesOnEitherWayBesideOneOnTheNext(t *testing.T) {
	t.Parallel()
	for name, aside := range map[string]bool{"on the other's rows": true, "on its own": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const other = "node-e"
			tracker, stream := worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
			b, cfg := leftOnARebuiltLog(t)
			n := &lostRead{node: b, cfg: cfg, aged: b}
			n.aged.Node.ID, n.aged.Store.Path = other, filepath.Join(t.TempDir(), "e", "crewlet.db")
			SeedStore(t, &n.aged)
			n.together(t)
			e, eBack := bootPresent(t, &n.aged, n.cfg)
			quietRetention(t, e)
			waitUntil(t, 30*time.Second, "the other node to admit seats", hydrated(t, e))
			for i := range 4 {
				mustEvict(t, e, "a write to the log built again", fmt.Sprintf("op-e-%d", i), fmt.Sprintf("gone-e-%d", i))
			}
			e.core.Load().log.publishPositions(t.Context())
			offersItsRows(t, e)
			trimsTo(t, e.core.Load().log.fleet, e.core.Load().log.Domain(tracker), 2)

			a, aBack := bootPresent(t, &n.node, n.cfg)
			quietRetention(t, a)
			running := a.core.Load().log.Domain(tracker)
			waitUntil(t, 20*time.Second, "the node to refuse the log built again", func() bool {
				a.core.Load().log.publishPositions(t.Context())
				return errors.Is(running.runner.StreamIdentity(), statelog.ErrStreamRecreated)
			})
			view, err := a.ReanchorStatus(t.Context(), stream)
			if err != nil || view.Forcing != "" {
				t.Fatalf("the status is %+v (%v), want no flag offered", view, err)
			}
			for _, want := range []string{`"node-e" had read more of them than this node`, statelog.MoveAside, `stop "node-e" first`} {
				if !strings.Contains(view.Barred, want) {
					t.Errorf("the status says no %q in\n%s", want, view.Barred)
				}
			}
			ask := ReanchorRequest{Stream: stream, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt), Force: true, Discard: true}
			if plan, err := a.Reanchor(t.Context(), ask); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), `would go past "node-e"`) ||
				!strings.Contains(err.Error(), "No flag does that while it runs") {
				t.Fatalf("with both flags it answers %+v, %v, want it refused beside %s, which runs", plan, err, other)
			} else {
				t.Logf("while it runs the status says\n%s\nand the verb\n%v", view.Barred, err)
			}

			if aside {
				stopNode(a, aBack)
				n.drops(t, false)
				a, _ = bootPresent(t, &n.node, n.cfg)
				quietRetention(t, a)
				for _, running := range a.core.Load().log.running() {
					if running.runner.LostRead() != nil {
						answersBeside(t, a, other, running.spec.Name)
					}
				}
				servesEveryLog(t, "the node", a)
				servesEveryLog(t, "the other node", e)
				holdsEvictions(t, a, "gone-e-0", "gone-e-3")
				if gen := generations(a)[stream]; gen != 0 {
					t.Errorf("it stands in generation %d, want the one the other node is in", gen)
				}
				return
			}

			stopNode(e, eBack)
			leaves(t, aBack, other)
			if view, err = a.ReanchorStatus(t.Context(), stream); err != nil || view.Barred != "" || !strings.Contains(view.Forcing, `"node-e" had read more`) {
				t.Fatalf("once it's stopped the status is %+v (%v), want the flag asked for over %s", view, err, other)
			}
			t.Logf("once it's stopped the status says\n%s", view.Forcing)
			plan, err := a.Reanchor(t.Context(), ask)
			if err != nil || len(plan.GivenUp) != 1 || plan.GivenUp[0].Node != other || plan.Generation != 1 {
				t.Fatalf("the reanchor is %+v (%v), want it into generation 1, past %s", plan, err, other)
			}
			servesEveryLog(t, "the node", a)
			a.core.Load().log.publishPositions(t.Context())
			offersItsRows(t, a)
			e, _ = bootPresent(t, &n.aged, n.cfg)
			quietRetention(t, e)
			servesEveryLog(t, "the other node, started again,", e)
			holdsEvictions(t, e, "node-before")
			if gen := generations(e)[stream]; gen != 1 {
				t.Errorf("the other node stands in generation %d, want the one opened past it", gen)
			}
		})
	}
}

// A NODE THAT A REANCHOR DOESN'T NAME LOSES NOTHING BY IT where its rows are of a log deleted since: it keeps them, takes no snapshot and
// says so until an operator decides, whether it ran all the while or is started again after it. BEING NAMED is what gives rows up, on the
// generation record as in the answer, so naming it would take that decision from whoever runs it.
//
// Mutation: let a node adopt over a reanchor that neither named it nor went through its rows.
func TestANodeThatNobodyNamedKeepsItsRows(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ live, runs bool }{
		"each on a log of its own that was deleted, and it's started again":     {},
		"each on a log of its own that was deleted, and it runs":                {runs: true},
		"this one behind a trim of the log built again, and it's started again": {live: true},
		"this one behind a trim of the log built again, and it runs":            {live: true, runs: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			domain, stream := worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
			b, cfg := leftOnARebuiltLog(t)
			n := &lostRead{node: b, cfg: cfg, aged: b}
			n.aged.Node.ID, n.aged.Store.Path = "node-f", filepath.Join(t.TempDir(), "f", "crewlet.db")
			SeedStore(t, &n.aged)
			n.together(t)
			f, fBack := bootPresent(t, &n.aged, n.cfg)
			quietRetention(t, f)
			waitUntil(t, 30*time.Second, "the node on the log built again to admit seats", hydrated(t, f))
			mustEvict(t, f, "a write to the log built again", "op-f", "gone-f")
			fs := f.core.Load().log
			fs.publishPositions(t.Context())

			mine, others, holds := &n.node, &n.aged, "gone-f"
			if tc.live {
				mine, others, holds = &n.aged, &n.node, "node-before"
				fs.haltAppliers()
				var past uint64
				for i := range 6 {
					past = appendEviction(t, fs.Domain(domain), fmt.Sprintf("op-past-%d", i), fmt.Sprintf("past-%d", i))
				}
				trimsTo(t, fs.fleet, fs.Domain(domain), past-1) // so four of them are gone that these rows never read
				stopNode(f, fBack)
			} else {
				js := jetStreamOn(t, fBack)
				f.StopInstead()
				f.Stop(context.Background())
				if err := js.DeleteStream(t.Context(), stream); err != nil { // the second of them
					t.Fatalf("delete the log built again: %v", err)
				}
				fBack.Close(context.Background())
			}

			starts := func(node *config.Bootstrap) (*Engine, *Backends) {
				t.Helper()
				e, back := bootPresent(t, node, n.cfg)
				quietRetention(t, e)
				return e, back
			}
			var e *Engine
			if tc.runs {
				e, _ = starts(others)
				waitUntil(t, 20*time.Second, "the other node to refuse the log that is there", func() bool {
					e.core.Load().log.publishPositions(t.Context())
					return errors.Is(e.core.Load().log.Domain(domain).runner.StreamIdentity(), statelog.ErrStreamRecreated)
				})
			}
			a, aBack := starts(mine)
			if !tc.runs && !tc.live {
				leaves(t, aBack, others.Node.ID)
			}
			var view ReanchorView
			waitUntil(t, 20*time.Second, "the node to stop at the log", func() bool {
				a.core.Load().log.publishPositions(t.Context())
				var err error
				view, err = a.ReanchorStatus(t.Context(), stream)
				return err == nil && view.Case != ""
			})
			if want := map[bool]statelog.ReanchorCase{true: statelog.ReanchorPassed, false: statelog.ReanchorRecreated}[tc.live]; view.Case != want ||
				view.Barred != "" || strings.Contains(view.Forcing+view.Discarding, others.Node.ID) {
				t.Fatalf("the status is %+v, want case %s and %s not named", view, want, others.Node.ID)
			}
			plan, err := a.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt),
				Force: true, Discard: true})
			if err != nil || plan.Generation != 1 || len(plan.GivenUp)+len(plan.Unread) > 0 {
				t.Fatalf("the reanchor is %+v (%v), want it into generation 1, giving up nobody's rows", plan, err)
			}
			servesEveryLog(t, "the node", a)
			a.core.Load().log.publishPositions(t.Context())
			offersItsRows(t, a)

			if !tc.runs {
				e, _ = starts(others)
			}
			es := e.core.Load().log
			saysItIsKeptOut(t, es, statelog.StopUndecidedRebuilt, "the other node to say what keeps it from adopting", func(kept string) bool {
				return strings.Contains(kept, stream)
			})
			if err := e.rejoin(t.Context(), es); !errors.Is(err, errKeptOut) { // asked once more, now that a snapshot of generation 1 is there
				t.Errorf("the other node asks for the snapshot and ends with %v, want it kept out", err)
			}
			holdsEvictions(t, e, holds)
			if gen := generations(e)[stream]; gen != 0 {
				t.Errorf("the other node stands in generation %d, want its own rows' still", gen)
			}
		})
	}
}

// holdsEvictions fails where e's tracker rows don't hold an eviction of each of nodes.
func holdsEvictions(t *testing.T, e *Engine, nodes ...string) {
	t.Helper()
	rows, err := worklet.Domain{}.Evictions(t.Context(), e.domainEstate())
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes {
		if !slices.ContainsFunc(rows, func(row statelog.EvictionRow) bool { return row.NodeID == node }) {
			t.Errorf("its rows hold %+v, want the eviction of %s among them", rows, node)
		}
	}
}
