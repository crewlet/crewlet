package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A JOIN PINS THE TAIL IN THE ARTEFACT'S GENERATION, NEVER ITS OWN.
//
// A sequence pins only in the log's number space, which is the artefact's
// generation (the join refuses any other). The joiner's own checkpoint is
// wrong for it: a node that never ran reads as generation 0, one a reanchor
// passed holds the old one, and the trim reads a hold below the log's
// generation as an UNKNOWN term — blocking every trim until it goes stale,
// then pinning nothing.
//
// The joiner has no estate open, as a node that never ran has none: the pin
// must not need one.
func TestAJoinPinsTheTailInTheArtefactsGeneration(t *testing.T) {
	t.Parallel()
	fleet := memory.NewFleet()
	s := &stateLog{nodeID: "node-join", fleet: fleet, tailHoldEvery: statelog.TrimHoldHeartbeat}
	at := map[string]statelog.DomainPosition{}
	for _, domain := range registeredDomains() {
		at[domain.Name()] = statelog.DomainPosition{
			Stream: domain.Stream().Name, Generation: 3, Seq: 2,
		}
	}
	release, err := s.holdTail(t.Context(), at)
	if err != nil {
		t.Fatalf("holdTail: %v", err)
	}
	defer release()

	holds, err := fleet.Holds(t.Context())
	if err != nil {
		t.Fatalf("read the holds: %v", err)
	}
	for _, domain := range registeredDomains() {
		in := statelog.TrimInputs{
			Generation:    3,
			HoldsReadable: true, HoldStale: statelog.TrimHoldStale,
			Holds: holdsFor(holds, nil, domain.Stream().Name),
		}
		var held statelog.Term
		for _, term := range in.Terms() {
			if term.Name == statelog.TermMinHold {
				held = term
			}
		}
		if !held.Known || held.Seq != 2 {
			t.Fatalf("on %s, a log at generation 3 reads the join's pin as %+v, "+
				"want it known at 2 — a pin in another number space blocks the "+
				"trim while it is fresh and pins nothing once it is stale",
				domain.Name(), held)
		}
	}
}

// joinHolds is the join pins the register holds for node.
func joinHolds(t *testing.T, register interface {
	Holds(context.Context) ([]coord.TrimHold, error)
}, node string) []coord.TrimHold {
	t.Helper()
	var out []coord.TrimHold
	for _, h := range askStore(t, "the trim holds", register.Holds) {
		if h.Owner == coord.HoldOwner(node, joinHoldPurpose) {
			out = append(out, h)
		}
	}
	return out
}

// THE JOIN'S PIN RENEWS ITSELF FOR AS LONG AS IT IS HELD, AND NOT AFTER.
//
// The trim ignores a hold whose one write it has watched stand unrenewed past
// its bound (so a crashed holder cannot pin the log for ever), so a pin put
// once pins nothing a tick or two into a transfer, and a boot's join, which
// nothing else counts, could lose the tail it is fetching. A watch lists the
// first put, then lists again past the bound: the first put alone is read
// past, and only a renewal, a write of its own, still holds.
func TestAJoinsPinRenewsItselfUntilReleased(t *testing.T) {
	t.Parallel()
	fleet := memory.NewFleet()
	s := &stateLog{nodeID: "node-join", fleet: fleet, tailHoldEvery: time.Millisecond}
	at := map[string]statelog.DomainPosition{}
	for _, domain := range registeredDomains() {
		at[domain.Name()] = statelog.DomainPosition{
			Stream: domain.Stream().Name, Generation: 1, Seq: 2,
		}
	}
	release, err := s.holdTail(t.Context(), at)
	if err != nil {
		t.Fatalf("holdTail: %v", err)
	}
	defer release()
	taken := joinHolds(t, fleet, "node-join")
	if len(taken) != 1 {
		t.Fatalf("%d join pin(s) in the register once taken, want one", len(taken))
	}

	var renewed coord.TrimHold
	waitUntil(t, 10*time.Second, "a renewal of the join's pin", func() bool {
		holds := joinHolds(t, fleet, "node-join")
		if len(holds) != 1 || holds[0].Revision <= taken[0].Revision {
			return false
		}
		renewed = holds[0]
		return true
	})
	for _, domain := range registeredDomains() {
		stream := domain.Stream().Name
		if held := watchedPastTheBound(t, taken[0], renewed, stream); !held.Known || held.Seq != 2 {
			t.Fatalf("on %s the trim reads the renewed join pin as %+v, want it "+
				"known at 2", domain.Name(), held)
		}
		if held := watchedPastTheBound(t, taken[0], taken[0], stream); held.Seq != statelog.SeqUnbounded {
			t.Fatalf("on %s the trim reads the first put, watched alone past the "+
				"bound, as %+v: the premise that an unrenewed pin is read past "+
				"does not hold, so this case shows nothing", domain.Name(), held)
		}
	}

	release()
	time.Sleep(20 * time.Millisecond)
	if n := len(joinHolds(t, fleet, "node-join")); n != 0 {
		t.Fatalf("%d join pin(s) in the register after the release — a renewal "+
			"that outlives its release puts the pin back for a whole stale window", n)
	}
}

// fixedHolds is a register whose listing is fixed.
type fixedHolds []coord.TrimHold

func (f fixedHolds) Holds(context.Context) ([]coord.TrimHold, error) { return f, nil }

// watchedPastTheBound is the min_hold term on stream of a trim whose watch
// listed first, then, past [statelog.TrimHoldStale] on its own clock, second.
func watchedPastTheBound(t *testing.T, first, second coord.TrimHold, stream string) statelog.Term {
	t.Helper()
	clock := time.Now()
	watch := &statelog.HoldWatch{Now: func() time.Time { return clock }}
	if _, _, err := watch.Read(t.Context(), fixedHolds{first}); err != nil {
		t.Fatalf("list the first put: %v", err)
	}
	clock = clock.Add(statelog.TrimHoldStale + time.Nanosecond)
	holds, silent, err := watch.Read(t.Context(), fixedHolds{second})
	if err != nil {
		t.Fatalf("list again: %v", err)
	}
	in := statelog.TrimInputs{
		Generation:    1,
		HoldsReadable: true, HoldStale: statelog.TrimHoldStale,
		Holds: holdsFor(holds, silent, stream),
	}
	for _, term := range in.Terms() {
		if term.Name == statelog.TermMinHold {
			return term
		}
	}
	t.Fatal("the trim evaluated no min_hold term")
	return statelog.Term{}
}

// AN INSTALLED ARTEFACT'S PIN IS KEPT UNTIL A ROW OF THIS NODE'S OWN COUNTS IT.
//
// The trim counts a node by its published position, and a boot's join runs
// before the node publishes one (or holds a presence lease), so until its first
// row lands only its own pin keeps the tail it will replay. A row releases the
// pin only when, on every log, it names a position no further than the rows
// this node holds. A row ahead of them (a runner still keyed to the checkpoint
// an artefact replaced reports that) or naming nothing for a log keeps it.
func TestAnInstalledArtefactsPinIsKeptUntilThisNodeIsCounted(t *testing.T) {
	t.Parallel()
	db, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	at := map[string]statelog.DomainPosition{}
	for _, domain := range registeredDomains() {
		at[domain.Name()] = statelog.DomainPosition{Stream: domain.Stream().Name, Generation: 1, Seq: 10}
		if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), `
				INSERT INTO statelog_cursor
					(stream, generation, seq, stream_created_at, updated_at, applied_fields)
				VALUES (?, 1, 10, 0, 0, '[]')`, domain.Stream().Name)
			return err
		}); err != nil {
			t.Fatalf("seed %s's checkpoint: %v", domain.Name(), err)
		}
	}
	fleet := memory.NewFleet()
	ctx, cancel := context.WithCancel(t.Context())
	s := &stateLog{nodeID: "node-join", db: db, fleet: fleet,
		tailHoldEvery: statelog.TrimHoldHeartbeat, run: ctx, stop: cancel}
	rowAt := func(seq uint64, generation uint32) coord.NodePositions {
		row := coord.NodePositions{NodeID: "node-join", Domains: map[string]coord.DomainPosition{}}
		for _, domain := range registeredDomains() {
			row.Domains[domain.Name()] = coord.DomainPosition{Generation: generation, Seq: seq}
		}
		return row
	}
	adopt := func() *heldTail {
		t.Helper()
		release, err := s.holdTail(t.Context(), at)
		if err != nil {
			t.Fatalf("holdTail: %v", err)
		}
		s.holdUntilCounted(release)
		return s.waitingTail()
	}

	pin := adopt()
	ahead := rowAt(10, 1)
	ahead.Domains[worklet.Domain{}.Name()] = coord.DomainPosition{Generation: 1, Seq: 11}
	missing := rowAt(10, 1)
	delete(missing.Domains, worklet.Domain{}.Name())
	newer := rowAt(1, 2)
	for name, row := range map[string]coord.NodePositions{
		"a row ahead of the rows on one log": ahead,
		"a row naming nothing for one log":   missing,
		"a row in a later generation":        newer,
	} {
		s.releaseCountedTail(t.Context(), pin, row)
		if len(joinHolds(t, fleet, "node-join")) != 1 || s.waitingTail() != pin {
			t.Fatalf("%s released the pin: the trim would count this node past "+
				"records it has still to replay", name)
		}
	}

	// A ROW AT THE ROWS — or behind them, or at an earlier generation,
	// which the trim reads as unknown and keeps everything for — COUNTS.
	behind := rowAt(10, 1)
	behind.Domains[worklet.Domain{}.Name()] = coord.DomainPosition{Generation: 1, Seq: 9}
	behind.Domains[usageName] = coord.DomainPosition{Generation: 0, Seq: 99}
	s.releaseCountedTail(t.Context(), pin, behind)
	if n := len(joinHolds(t, fleet, "node-join")); n != 0 || s.waitingTail() != nil {
		t.Fatalf("a row that counts the tail left %d join pin(s) standing — the "+
			"trim stays pinned at the artefact for as long as this node runs", n)
	}

	// A LATER JOIN REPLACES AN EARLIER PIN, and a publish that captured the
	// earlier one does not release the later: that join's installed file is
	// one this publish's reading may predate.
	first := adopt()
	second := adopt()
	s.releaseCountedTail(t.Context(), first, rowAt(10, 1))
	if len(joinHolds(t, fleet, "node-join")) != 1 || s.waitingTail() != second {
		t.Fatal("a publish that captured an earlier join's pin released the pin " +
			"a later join took")
	}

	// AND THE STOP RELEASES WHAT NO ROW WILL NOW COUNT.
	s.Stop()
	if n := len(joinHolds(t, fleet, "node-join")); n != 0 {
		t.Fatalf("%d join pin(s) survive the state log's stop — each goes on "+
			"renewing itself, and pins the trim for as long as the process runs", n)
	}
}

// A REJOIN KEEPS THE PIN ON ITS ARTEFACT'S TAIL UNTIL A PUBLISH COUNTS IT.
//
// The whole path on a real broker: a running node below the floor adopts a
// donor's snapshot; while the register refuses its row, its pin is there when
// the rejoin returns, and gone once a publish writes a row of its own.
func TestARejoinKeepsItsPinUntilAPublishCountsIt(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	own := &refusingRows{fleetRegister: n.back.Fleet}
	n.back.Fleet = own
	e, back, q := n.start(t), n.back, n.q
	presentAsDataNode(t, e, e.id)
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

	// NO BEAT WRITES A ROW, so whatever is in the register when the rejoin
	// returns is the join's own doing.
	own.armed.Store(true)
	err := e.rejoin(s.run, s)
	pinned := joinHolds(t, back.Fleet, e.id)
	if err != nil {
		t.Fatalf("rejoin: %v", err)
	}
	if len(pinned) != 1 {
		t.Fatalf("%d join pin(s) in the register once the adoption installed, "+
			"want its one — nothing counts this node at the artefact yet", len(pinned))
	}
	if pos := pinned[0].Streams[at.Stream]; pos.Seq != last || pos.Generation != at.Generation {
		t.Fatalf("the pin holds %+v, want the artefact's %d@%d", pos, last, at.Generation)
	}

	s.publishPositions(t.Context())
	if n := len(joinHolds(t, back.Fleet, e.id)); n != 1 {
		t.Fatalf("%d join pin(s) after a publish whose row was refused, want its one", n)
	}

	own.armed.Store(false)
	s.publishPositions(t.Context())
	if n := len(joinHolds(t, back.Fleet, e.id)); n != 0 {
		t.Fatalf("%d join pin(s) survive a publish that counts this node at the "+
			"artefact — the trim stays pinned there for as long as it runs", n)
	}
	row, found, err := back.Fleet.PositionsOf(t.Context(), e.id)
	if own := row.Domains[worklet.Domain{}.Name()]; err != nil || !found || own.Seq < last || own.Asks == nil || *own.Asks {
		t.Fatalf("the first row after an ordinary adoption says %+v (%v), want it at %d and asking nothing", own, err, last)
	}
}

// refusingRows is a register that refuses this node's row once armed.
type refusingRows struct {
	fleetRegister
	armed atomic.Bool
}

func (r *refusingRows) PutPositions(ctx context.Context, row coord.NodePositions) error {
	if r.armed.Load() {
		return errors.New("the coordination store refused the row")
	}
	return r.fleetRegister.PutPositions(ctx, row)
}

// ROWS THAT A RUNNING NODE ADOPTED ARE HELD TO WHAT IT HAD READ, or it serves the log without what its own rows held and
// nobody is asked. A beat under way holds up that question alone, never the appliers, and none in between takes the
// donor's place for what this node had read.
//
// Mutations: mark no rows as adopted; judge them in the rejoin, before the appliers run again; let a beat say where such
// rows stand, leave them unjudged, judge them while a recovery may be replacing them, or take an answer for settled that
// the applier refused.
func TestAnAdoptionIsHeldToWhatTheNodeHadRead(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	n.back.Fleet = readBetween{n.back.Fleet}
	e, back, q := n.start(t), n.back, n.q
	presentAsDataNode(t, e, e.id)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s, ctx := e.core.Load().log, t.Context()
	quietHeartbeat(s)
	running, at, last := pushBelowTheFloor(t, e, q)
	rows := filepath.Join(t.TempDir(), "crewlet-replicated.db")
	copyAdvancedTo(t, back, running, at, last, rows)
	keyed := running.runner.KeyedTo()
	standUpDonor(t, e, q, rows, statelog.Position{Stream: at.Stream, Generation: at.Generation, Seq: last}, keyed)

	name, stream := running.domain.Name(), running.spec.Name
	had := coord.StoodIn{StreamCreatedAt: keyed, Generation: at.Generation, Seq: last + 1000,
		StoredAt: keyed.Add(time.Millisecond)} // stored before the donor's newest, as another history's can be
	standsStill(t, s) // as in a beat that waits for the coordination store
	s.stood[name] = had
	s.setOwnRead(stream, statelog.KnownRead{By: statelog.WitnessNode, Stood: had})
	done := make(chan error, 1)
	go func() { done <- e.rejoin(s.run, s) }()
	launched := func() bool {
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		return s.applyStop != nil && running.runner.Committed().Seq >= last
	}
	waitUntil(t, 20*time.Second, "the appliers to run on the adopted rows while a beat is under way", launched)
	read := map[string]coord.StoodIn{}
	if stands := s.standsIn(ctx, running, keyed, nil, read); stands != had || len(read) != 0 {
		t.Errorf("a beat in between says this node stood in %+v and writes %+v, want what it had read, %+v", stands, read, had)
	}
	if err := <-done; err != nil {
		t.Fatalf("rejoin: %v", err)
	}
	// UNTIL A BEAT JUDGES THEM it writes, and reads what it wrote, as the donor does.
	writesIdentity(t, e, "before-the-first-beat")
	s.recovering.Lock() // by another recovery, once the loop has read its checkpoint: a beat leaves its rows alone
	s.judgesReadAgain(ctx, running, running.runner.Stance())
	s.recovering.Unlock()
	if !running.unjudged.Load() || running.runner.LostRead() != nil {
		t.Fatalf("with no beat since the adoption the node asks %+v, want nothing judged yet", running.runner.LostRead())
	}
	beatsUntilJudged(t, s, func() { s.publish(ctx) })
	if lost := running.runner.LostRead(); lost == nil || lost.Read.Seq != had.Seq || running.unjudged.Load() {
		t.Fatalf("a beat after the adoption asks about %+v, want the record at %d", lost, had.Seq)
	}

	// THE LOOP READS ITS CHECKPOINT AGAIN while a beat judges, as each start of it does.
	running.runner.GivesUpRead()
	running.unjudged.Store(true)
	starts := func() {
		if err := running.runner.Rejoined(running.runner.Committed(), keyed, keyed); err != nil {
			t.Error(err)
		}
	}
	s.judgesReadAgain(onRead(ctx, starts), running, running.runner.Stance())
	if !running.unjudged.Load() || running.runner.LostRead() != nil {
		t.Fatalf("a judgement that the applier's start overtook counts: the node asks %+v", running.runner.LostRead())
	}
	beatsUntilJudged(t, s, func() { s.publish(ctx) })
	if lost := running.runner.LostRead(); lost == nil || lost.Read.Seq != had.Seq || running.unjudged.Load() {
		t.Fatalf("the beat after that asks about %+v, want the record at %d", lost, had.Seq)
	}
}

// A QUESTION THAT WAS OPEN AS THE ROWS WERE REPLACED stands until the new ones are held to what the node had read, and a
// beat does that as soon as the swap is over, not at its next tick. Rows that lack the same record are asked about without
// a gap: no call gets through in between.
//
// Mutations: ask for no beat, or for one before the swap lets go of the lock; end the question with the old rows; leave a
// judgement that a loop's start overtook to the next tick.
func TestAnOpenQuestionIsJudgedAsSoonAsTheRowsAreReplaced(t *testing.T) {
	t.Parallel()
	for name, lacks := range map[string]bool{"the new rows hold it": false, "they lack it too": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := openRejoinNode(t)
			n.back.Fleet = readBetween{n.back.Fleet}
			e, back, q := n.start(t), n.back, n.q
			presentAsDataNode(t, e, e.id)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			s := e.core.Load().log
			quietHeartbeat(s)
			running, at, last := pushBelowTheFloor(t, e, q)
			rows := filepath.Join(t.TempDir(), "crewlet-replicated.db")
			copyAdvancedTo(t, back, running, at, last, rows)
			keyed := running.runner.KeyedTo()
			standUpDonor(t, e, q, rows, statelog.Position{Stream: at.Stream, Generation: at.Generation, Seq: last}, keyed)

			standsStill(t, s)
			had := coord.StoodIn{StreamCreatedAt: keyed, Generation: at.Generation, Seq: last + 1000,
				StoredAt: keyed.Add(time.Millisecond)}
			if lacks {
				s.stood[running.domain.Name()] = had
				s.setOwnRead(running.spec.Name, statelog.KnownRead{By: statelog.WitnessNode, Stood: had})
			}
			if _, _, err := running.runner.ObserveRead(running.runner.Stance(), &statelog.LostRead{By: statelog.WitnessNode,
				Read: statelog.HeldRecord{Generation: had.Generation, Seq: had.Seq, StoredAt: had.StoredAt}}); err != nil {
				t.Fatal(err)
			}
			var overtaken atomic.Bool
			starts := func() { // as the loop that starts beside the beat does, once
				if !overtaken.Swap(true) {
					if err := running.runner.Rejoined(running.runner.Committed(), keyed, keyed); err != nil {
						t.Error(err)
					}
				}
			}
			// One that never ticks in its place: it judges when it is asked to, and is held there until the test lets it.
			ctx, stop := context.WithCancel(t.Context())
			asked, judged, let, ended := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				defer close(ended)
				first := true
				s.beat(ctx, 24*time.Hour, func(ctx context.Context) {
					if first { // as it starts, before anything is replaced
						first = false
						close(asked)
						return
					}
					if !s.recovering.TryLock() {
						t.Error("a beat is asked for before the swap lets go of the lock, so it judges nothing")
					} else {
						s.recovering.Unlock()
					}
					select {
					case judged <- struct{}{}:
					case <-let: // the one that is asked for after a judgement that the loop's start overtook
					case <-ctx.Done():
						return
					}
					if lacks {
						ctx = onRead(ctx, starts)
					}
					s.judgesReadAgain(ctx, running, running.runner.Stance())
				})
			}()
			defer func() { stop(); <-ended }()
			<-asked
			refuses := func(when string) {
				t.Helper()
				if lost, err := running.runner.LostRead(), running.runner.StreamIdentity(); lost == nil || err == nil {
					t.Fatalf("%s it asks %+v and refuses with %v, want the question open", when, lost, err)
				}
			}
			refuses("before its rows are replaced")
			if err := e.rejoin(s.run, s); err != nil {
				t.Fatalf("rejoin: %v", err)
			}
			refuses("on the new rows, before a beat has judged them,")
			waitUntil(t, 20*time.Second, "the loop to have started", func() bool { return !running.runner.Stance().StoredAt.IsZero() })
			waitUntil(t, 20*time.Second, "a beat asked for once the rows are replaced", func() bool {
				select {
				case <-judged:
					close(let)
					return true
				default:
					return false
				}
			})
			waitUntil(t, 20*time.Second, "that beat to judge the new rows", func() bool { return !running.unjudged.Load() })
			if lacks {
				refuses("judged,")
				if !overtaken.Load() {
					t.Error("no start of the loop overtook the judgement, so this shows nothing of one")
				}
			} else if err := running.runner.StreamIdentity(); err != nil || running.runner.LostRead() != nil {
				t.Errorf("on rows that hold it, it asks %+v and refuses with %v", running.runner.LostRead(), err)
			} else {
				stop() // the beat of this test, which judges that one log alone
				<-ended
				beatsUntilJudged(t, s, func() { s.publish(t.Context()) })
				snap := donatesTo(t, s, t.TempDir())
				waitUntil(t, 20*time.Second, "a snapshot of the rows once they are judged", func() bool {
					_, err := snap.Take(t.Context())
					return err == nil
				})
			}
		})
	}
}

// A SWAP THAT BEGINS WHILE AN OPEN QUESTION IS JUDGED keeps its mark: that judgement was of the rows before. Ended by them,
// the question is asked again over the new ones, which lack what this node had read.
//
// Mutation: take the mark away after every judgement.
func TestASwapWithinAJudgementLeavesItsRowsToBeJudged(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	n.back.Fleet = readBetween{n.back.Fleet}
	e, back, q := n.start(t), n.back, n.q
	presentAsDataNode(t, e, e.id)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s, ctx := e.core.Load().log, t.Context()
	quietHeartbeat(s)
	running, at, last := pushBelowTheFloor(t, e, q)
	rows := filepath.Join(t.TempDir(), "crewlet-replicated.db")
	copyAdvancedTo(t, back, running, at, last, rows)
	keyed := running.runner.KeyedTo()
	standUpDonor(t, e, q, rows, statelog.Position{Stream: at.Stream, Generation: at.Generation, Seq: last}, keyed)
	standsStill(t, s)

	had := coord.StoodIn{StreamCreatedAt: keyed, Generation: at.Generation, Seq: last + 1000, StoredAt: keyed.Add(time.Millisecond)}
	s.stood[running.domain.Name()] = had
	s.setOwnRead(running.spec.Name, statelog.KnownRead{By: statelog.WitnessNode, Stood: had})
	if _, _, err := running.runner.ObserveRead(running.runner.Stance(), &statelog.LostRead{By: statelog.WitnessNode,
		Read: statelog.HeldRecord{Generation: had.Generation, Seq: had.Seq, StoredAt: had.StoredAt}}); err != nil {
		t.Fatal(err)
	}

	// The judgement reads the register once it has judged the rows. There the swap begins, and is held as it reads that too
	// with its rows marked, before it replaces them.
	joins, goesOn, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	holds := sync.OnceFunc(func() { close(joins); <-goesOn })
	held := func() {
		if running.unjudged.Load() {
			holds()
		}
	}
	swaps := sync.OnceFunc(func() {
		go func() { done <- e.rejoin(onRead(s.run, held), s) }()
		<-joins
	})
	s.judgesReadAgain(onRead(ctx, swaps), running, running.runner.Stance())
	began := running.unjudged.Load()
	running.runner.GivesUpRead() // as where the rows before held it after all
	close(goesOn)
	if err := <-done; err != nil {
		t.Fatalf("rejoin: %v", err)
	}
	if !began || !running.unjudged.Load() {
		t.Errorf("the rows of a swap that began within a judgement count as judged by it (before they are in: %v)", !began)
	}
	waitUntil(t, 20*time.Second, "the next beat to ask over the new rows", func() bool {
		s.judgesReadAgain(ctx, running, running.runner.Stance())
		lost := running.runner.LostRead()
		return lost != nil && lost.Read.Seq == had.Seq && !running.unjudged.Load()
	})
}

// A SWAP THAT COMES WHILE A BEAT JUDGES ROWS HAS ITS TURN NEXT: it waits for the judgement under way alone. The beat's others
// share the lock with that one, but not past a swap that waits, or one after another they could hold it up for good. They
// leave their rows, and the beat after the swap finds the new ones, or the one that it asks for where a loop starts as it judges.
//
// Mutations: judge adopted rows without the lock; ask for no other beat where the rows moved.
func TestASwapGoesBeforeABeatsNextJudgement(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	n.back.Fleet = readBetween{n.back.Fleet}
	e, back, q := n.start(t), n.back, n.q
	presentAsDataNode(t, e, e.id)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s, ctx := e.core.Load().log, t.Context()
	quietHeartbeat(s)
	running, at, last := pushBelowTheFloor(t, e, q)
	rows := filepath.Join(t.TempDir(), "crewlet-replicated.db")
	copyAdvancedTo(t, back, running, at, last, rows)
	keyed := running.runner.KeyedTo()
	standUpDonor(t, e, q, rows, statelog.Position{Stream: at.Stream, Generation: at.Generation, Seq: last}, keyed)
	other := s.running()[slices.IndexFunc(s.running(), func(r *runningLog) bool { return r != running && r.domain.ClaimsIdentity() })]

	standsStill(t, s) // The beats below are the only ones.
	had := coord.StoodIn{StreamCreatedAt: keyed, Generation: at.Generation, Seq: last + 1000, StoredAt: keyed.Add(time.Millisecond)}
	s.setStoodIn(running.domain.Name(), had)
	s.setOwnRead(running.spec.Name, statelog.KnownRead{By: statelog.WitnessNode, Stood: had})
	s.replacesRows()
	judging, goesOn, judged, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan error, 1)
	held := sync.OnceFunc(func() { close(judging); <-goesOn })
	go func() {
		defer close(judged)
		s.judgesReadAgain(onRead(ctx, held), running, running.runner.Stance())
	}()
	<-judging
	go func() { done <- e.rejoin(s.run, s) }()
	waitUntil(t, 20*time.Second, "the swap to wait for the judgement", func() bool {
		if s.recovering.TryRLock() {
			s.recovering.RUnlock()
			return false
		}
		return true
	})
	s.judgesReadAgain(ctx, other, other.runner.Stance())
	left := other.unjudged.Load()
	close(goesOn)
	<-judged
	if err := <-done; err != nil {
		t.Fatalf("rejoin: %v", err)
	}
	if !left {
		t.Errorf("the beat judges %s while a swap waits", other.domain.Name())
	}
	for _, on := range []*runningLog{running, other} {
		if !on.unjudged.Load() {
			t.Errorf("the rows that the swap put in place count as judged on %s", on.domain.Name())
		}
	}
	beats := 0
	beatsUntilJudged(t, s, func() {
		if beats++; beats > 1 {
			s.publish(ctx)
			return
		}
		s.publish(onRead(ctx, func() { // one of these reads comes between the beat's look at the log and its judgement
			if err := running.runner.Rejoined(running.runner.Committed(), keyed, keyed); err != nil {
				t.Error(err)
			}
		}))
	})
	if beats < 2 {
		t.Error("no start of a loop overtook the beat after the swap, so this shows nothing of one")
	}
	if lost := running.runner.LostRead(); lost == nil || lost.Read.Seq != had.Seq || running.unjudged.Load() || other.unjudged.Load() {
		t.Errorf("the beats after the swap ask about %+v and leave rows to judge: %v and %v, want the record at %d and none left", lost,
			running.unjudged.Load(), other.unjudged.Load(), had.Seq)
	}
}

// A NODE THAT STOPS BEFORE A BEAT HAS JUDGED ADOPTED ROWS still says in its own database what it had read itself, not where
// the donor stands, and its next start asks about that. The donor's newest record is stored later, so written down it would
// win over what the register says as well. Nor does a snapshot say it, whose manifest the start reads too.
//
// Mutations: write at the stop how far the rows reach, judged or not; take a snapshot of rows that nobody has judged.
func TestAStopBeforeAdoptedRowsAreJudgedKeepsWhatTheNodeHadRead(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e, back, q := n.start(t), n.back, n.q
	presentAsDataNode(t, e, e.id)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s, ctx := e.core.Load().log, t.Context()
	quietHeartbeat(s)
	quietRetention(t, e)
	running, at, last := pushBelowTheFloor(t, e, q)
	rows := filepath.Join(t.TempDir(), "crewlet-replicated.db")
	copyAdvancedTo(t, back, running, at, last, rows)
	keyed := running.runner.KeyedTo()
	standUpDonor(t, e, q, rows, statelog.Position{Stream: at.Stream, Generation: at.Generation, Seq: last}, keyed)

	name, stream := running.domain.Name(), running.spec.Name
	had := coord.StoodIn{StreamCreatedAt: keyed, Generation: at.Generation, Seq: last + 1000, StoredAt: keyed.Add(time.Millisecond)}
	own := statelog.KnownRead{By: statelog.WitnessNode, Stood: had}
	s.publishing.Lock() // no beat from here to the stop
	beatEnds := sync.OnceFunc(s.publishing.Unlock)
	defer beatEnds()
	s.stood[name] = had
	s.setOwnRead(stream, own)
	if err := statelog.WriteReadTo(ctx, s.db, map[string]statelog.KnownRead{stream: own}); err != nil {
		t.Fatal(err)
	}
	if err := e.rejoin(s.run, s); err != nil {
		t.Fatalf("rejoin: %v", err)
	}
	// On the donor's rows, as the node lets one through where nothing is asked.
	mustApply(t, e, "a write before the rows are judged", func() (worklet.WriteResult, error) {
		at := time.Now().UTC()
		return e.native.Load().writer.WriteDocument(ctx, "op-window", worklet.ProjectSubject("WIN"), "", worklet.Project{
			V: worklet.DocumentVersion, Key: "WIN", Name: "Window", CreatedAt: at, UpdatedAt: at}, worklet.ChangeProjectCreated, nil)
	})
	now, err := statelog.StoodIn(ctx, s.estate().Reader(), running.domain)
	later := now.StoredAt.After(had.StoredAt) //fixedwait:stated the broker's instants of two records
	if err != nil || !later || !running.unjudged.Load() || running.runner.LostRead() != nil {
		t.Fatalf("the rows reach %+v (%v) and nobody has judged them: %v, want a record stored after %s", now, err,
			running.unjudged.Load(), had.StoredAt)
	}
	_, err = donatesTo(t, s, t.TempDir()).Take(ctx)
	if why, _ := statelog.Skipped(err); why != statelog.SkipUnjudged {
		t.Errorf("a snapshot of the rows before they are judged ends in %v, want it skipped as %q", err, statelog.SkipUnjudged)
	}
	s.stop()
	beatEnds()
	e.Stop(context.Background())

	known, err := statelog.ReadTo(t.Context(), back.Store)
	if err != nil {
		t.Fatal(err)
	}
	if got := known[stream].Stood; !statelog.SameStood(got, had) {
		t.Errorf("stopped, its own database says that it had read %+v, want %+v", got, had)
	}
	if lost := n.start(t).core.Load().log.Domain(name).runner.LostRead(); lost == nil || lost.Read.Seq != had.Seq {
		t.Errorf("started again it asks about %+v, want the record at %d", lost, had.Seq)
	}
}

// A SWAP THAT BEGINS WHILE A BEAT READS THE ROWS leaves the beat's word as it was: those can be the donor's already.
//
// Mutation: go by the mark as it was before the rows were read.
func TestABeatThatMeetsASwapSaysNothingOfTheRows(t *testing.T) {
	t.Parallel()
	e, _, _ := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s, ctx := e.core.Load().log, t.Context()
	on := s.Domain("tracker")
	for name, begins := range map[string]bool{"no swap": false, "one begins": true} {
		running := &runningLog{spec: on.spec, runner: on.runner}
		running.domain = &readWithin{Domain: on.domain, happens: func() {
			if begins {
				running.unjudged.Store(true)
			}
		}}
		if now, own, err := s.readsNow(ctx, running); err != nil || own == begins {
			t.Errorf("%s: the rows' %+v counts as this node's own word: %v (%v), want %v", name, now, own, err, !begins)
		}
	}
}

// readWithin is a domain while whose rows are read something happens.
type readWithin struct {
	statelog.Domain
	happens func()
}

func (d *readWithin) Stream() statelog.StreamSpec {
	d.happens()
	return d.Domain.Stream()
}

// A JOIN THAT ADOPTS NOTHING asks for no beat, and leaves no rows to be judged: they are the node's own.
//
// Mutations: ask for one after every join; keep the mark.
func TestAJoinThatAdoptsNothingAsksForNoBeat(t *testing.T) {
	t.Parallel()
	e, _, _ := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	quietHeartbeat(s)
	standsStill(t, s)
	if err := e.rejoin(s.run, s); !errors.Is(err, errNothingTaken) {
		t.Fatalf("rejoin: %v, want %v", err, errNothingTaken)
	}
	if len(s.heartbeatNudge) != 0 {
		t.Error("a beat is asked for, though no rows were replaced")
	}
	for _, running := range s.running() {
		if running.unjudged.Load() {
			t.Errorf("%s's rows wait to be judged, though they are the node's own", running.domain.Name())
		}
	}
}

// AN ESTATE THAT WAS OPENED AGAIN asks for a beat too: the file may hold another node's rows.
//
// Mutation: leave them to the next tick.
func TestAnEstateOpenedAgainIsJudgedAtOnce(t *testing.T) {
	t.Parallel()
	e, back, _ := bootRejoinNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	standsStill(t, s)
	s.haltAppliers()
	if err := back.Store.CloseReplicated(); err != nil {
		t.Fatal(err)
	}
	if err := s.restoreEstate(s.run); err != nil {
		t.Fatal(err)
	}
	if len(s.heartbeatNudge) != 1 {
		t.Error("no beat is asked for, so its rows are judged at the next tick")
	}
}

// standsStill has the node's own heartbeat wait in a beat to the end of the test, where it takes no nudge.
func standsStill(t *testing.T, s *stateLog) {
	t.Helper()
	holdHeartbeat(t, s)
	s.nudgeHeartbeat()
	waitUntil(t, 20*time.Second, "the heartbeat to stand", func() bool {
		if len(s.heartbeatNudge) == 0 {
			return true // taken under this hold, so the beat it asks for waits for the lock
		}
		// ONE THAT STOOD ALREADY, in a beat asked for before the hold, takes this one once that beat is over.
		s.publishing.Unlock()
		s.publishing.Lock()
		s.nudgeHeartbeat()
		return false
	})
}

// beatsUntilJudged has beat run, and again for as long as one asks for another, until every log's rows are held to what the
// node had read. ONE IS NOT ENOUGH after a swap or a start: a loop that reads its checkpoint between a beat's look at the log
// and its judgement leaves the rows to the next ([stateLog.judgesReadAgain]). Rows that are left with no beat asked for would
// wait for a tick, and fail the case at once. The node's own heartbeat [standsStill], or it would take what is asked for.
func beatsUntilJudged(t *testing.T, s *stateLog, beat func()) {
	t.Helper()
	left := func() (names []string) {
		for _, running := range s.running() {
			if running.unjudged.Load() {
				names = append(names, running.domain.Name())
			}
		}
		return names
	}
	for range len(s.running()) + 2 { // each log's loop starts once, a case has one start more, and the last beat meets none
		select {
		case <-s.heartbeatNudge: // asked for before this beat, which answers it
		default:
		}
		beat()
		if len(left()) == 0 {
			return
		}
		if len(s.heartbeatNudge) == 0 {
			t.Fatalf("a beat leaves the rows of %v to be judged and asks for no other", left())
		}
	}
	t.Fatalf("the rows of %v are left to be judged after %d beats, each of which asked for another", left(), len(s.running())+2)
}

// readBetween is a register where a read under [onRead] has something else happen first.
//
// THE CONTEXT SAYS WHAT, not the register: the node's snapshots and its directory read it as well, whenever they are due.
// One that took what is meant for another read would run it at the wrong moment, or wait for itself.
type readBetween struct{ fleetRegister }

type onReadKey struct{}

// onRead is ctx for work where happens comes before each of its reads of a [readBetween].
func onRead(ctx context.Context, happens func()) context.Context {
	return context.WithValue(ctx, onReadKey{}, happens)
}

func (r readBetween) ReadablePositions(ctx context.Context) ([]coord.NodePositions, []string, error) {
	if happens, ok := ctx.Value(onReadKey{}).(func()); ok {
		happens()
	}
	return r.fleetRegister.ReadablePositions(ctx)
}

// handoverFleet hands a pin over to the row that replaces it — the row first,
// then the release, the order every holder follows — in the instant after the
// trim's FIRST read of the register, whichever read that is.
type handoverFleet struct {
	fleetRegister
	once     sync.Once
	handover func()
}

func (f *handoverFleet) ReadablePositions(ctx context.Context) ([]coord.NodePositions, []string, error) {
	rows, unread, err := f.fleetRegister.ReadablePositions(ctx)
	f.once.Do(f.handover)
	return rows, unread, err
}

func (f *handoverFleet) Holds(ctx context.Context) ([]coord.TrimHold, error) {
	holds, err := f.fleetRegister.Holds(ctx)
	f.once.Do(f.handover)
	return holds, err
}

// A HANDOVER BETWEEN THE TRIM'S TWO READS STILL KEEPS THE TAIL.
//
// A joiner writes the row that counts it, then releases its pin. Were positions
// read before holds, a handover between the reads would be in neither (and at
// boot no presence lease counts the joiner), so the tick could purge the tail
// the joiner just installed. With holds read first, a pin the tick misses was
// released before that read, so its replacing row is in the positions read.
func TestATrimTickSeesAJoinsPinOrTheRowThatReplacedIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	register := memory.NewFleet()
	name, stream := worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
	row := func(node string, seq uint64) coord.NodePositions {
		return coord.NodePositions{NodeID: node, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{name: {Generation: 1, Seq: seq}}}
	}
	if err := register.PutPositions(ctx, row("node-donor", 1000)); err != nil {
		t.Fatalf("publish the donor's row: %v", err)
	}
	owner := coord.HoldOwner("node-join", joinHoldPurpose)
	if err := register.PutHold(ctx, coord.TrimHold{Owner: owner,
		Streams: map[string]coord.Position{stream: {Stream: stream, Generation: 1, Seq: 100}},
	}); err != nil {
		t.Fatalf("pin the joiner's tail: %v", err)
	}
	fleet := &handoverFleet{fleetRegister: register, handover: func() {
		if err := register.PutPositions(ctx, row("node-join", 100)); err != nil {
			t.Errorf("publish the joiner's row: %v", err)
		}
		if err := register.ReleaseHold(ctx, owner); err != nil {
			t.Errorf("release the joiner's pin: %v", err)
		}
	}}

	in, err := (onDutysClock(&retention{fleet: fleet, nodeID: "node-a"})).read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	inputs := statelog.TrimInputs{
		Generation:      1,
		Counted:         statelog.CountedSet(coord.LogAt(in.at), reportedPositions(in.positions, name), nil, nil),
		CountedReadable: in.readable,
		Holds:           holdsFor(in.holds, in.silent, stream), HoldsReadable: true,
		HoldStale: statelog.TrimHoldStale,
	}
	kept := statelog.SeqUnbounded
	for _, term := range inputs.Terms() {
		if term.Name != statelog.TermApplied && term.Name != statelog.TermMinHold {
			continue
		}
		if !term.Known {
			t.Fatalf("the %s term is unknown: %s", term.Name, term.Detail)
		}
		kept = min(kept, term.Seq)
	}
	if kept > 100 {
		t.Fatalf("the tick's applied and min_hold terms let it remove through %d, "+
			"past the joiner's 100: it read the register on both sides of the "+
			"handover and saw neither the joiner's pin nor the row that replaced it",
			kept)
	}
}

// registerTape is the fleet's register with a tape, in the register's order,
// of what one node did there: its join's pin put, a positions row of its own,
// its join's pin released. A pin and a row are taped once taken, a release as
// it is asked for, so a row taped before a release was written before it began.
type registerTape struct {
	fleetRegister
	node string

	mu   sync.Mutex
	tape []tapeEntry
}

// tapeEntry is one step on a [registerTape]: "pin", "row" or "release", and
// the row a "row" wrote.
type tapeEntry struct {
	op  string
	row coord.NodePositions
}

// String names the step, and a row by where it puts the tracker — all a
// failure needs to show.
func (e tapeEntry) String() string {
	if e.op != "row" {
		return e.op
	}
	at := e.row.Domains[worklet.Domain{}.Name()]
	return fmt.Sprintf("row(tracker %d@%d)", at.Seq, at.Generation)
}

func (r *registerTape) note(e tapeEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tape = append(r.tape, e)
}

func (r *registerTape) entries() []tapeEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.tape)
}

func (r *registerTape) PutHold(ctx context.Context, h coord.TrimHold) error {
	err := r.fleetRegister.PutHold(ctx, h)
	if err == nil && h.Owner == coord.HoldOwner(r.node, joinHoldPurpose) {
		r.note(tapeEntry{op: "pin"})
	}
	return err
}

func (r *registerTape) ReleaseHold(ctx context.Context, owner string) error {
	if owner == coord.HoldOwner(r.node, joinHoldPurpose) {
		r.note(tapeEntry{op: "release"})
	}
	return r.fleetRegister.ReleaseHold(ctx, owner)
}

func (r *registerTape) PutPositions(ctx context.Context, p coord.NodePositions) error {
	err := r.fleetRegister.PutPositions(ctx, p)
	if err == nil && p.NodeID == r.node {
		r.note(tapeEntry{op: "row", row: p})
	}
	return err
}

// A BOOT'S JOIN KEEPS ITS PIN UNTIL THE NODE'S FIRST ROW COUNTS IT.
//
// A node booting below the floor adopts before it holds a presence lease or
// writes a row, so until that first row only its own pin keeps the tail it
// installed from a trim. The same node boots a second time below the floor,
// with a donor waiting, and the register's tape must show the pin put, then a
// row of its own naming the tracker at no more than the artefact, then the
// pin's release, which must come.
//
// The tape's order, not the register when New returns: the heartbeat publishes
// as the state log starts, before New returns, so a snapshot would race.
func TestABootJoinKeepsItsPinUntilItsFirstRowCountsIt(t *testing.T) {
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

	tape := &registerTape{fleetRegister: n.back.Fleet, node: e.id}
	n.back.Fleet = tape
	again := n.start(t)
	if got := trackerCheckpoint(t, again); got.Seq < last {
		t.Fatalf("the boot left the tracker at %d, want the artefact's %d — it "+
			"did not adopt, so there was no pin to keep", got.Seq, last)
	}
	waitUntil(t, 3*statelog.PositionHeartbeat, "the boot join's pin to be released",
		func() bool {
			return slices.ContainsFunc(tape.entries(),
				func(x tapeEntry) bool { return x.op == "release" })
		})

	entries := tape.entries()
	pinned := slices.IndexFunc(entries, func(x tapeEntry) bool { return x.op == "pin" })
	released := slices.IndexFunc(entries, func(x tapeEntry) bool { return x.op == "release" })
	if pinned < 0 || pinned > released {
		t.Fatalf("the tape reads %v: the boot's join released a pin it never put", entries)
	}
	name := worklet.Domain{}.Name()
	counted := slices.ContainsFunc(entries[pinned:released], func(x tapeEntry) bool {
		pos, named := x.row.Domains[name]
		return x.op == "row" && named && pos.Generation == at.Generation && pos.Seq <= last
	})
	if !counted {
		t.Fatalf("the tape reads %v: the join's pin was released before a row of "+
			"this node's own named the tracker at or below the artefact's %d — "+
			"between the two, nothing in the fleet counted the tail it replays",
			entries, last)
	}
	if held := len(joinHolds(t, n.back.Fleet, e.id)); held != 0 {
		t.Fatalf("%d join pin(s) still in the register after the release", held)
	}
}
