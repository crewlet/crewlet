package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A REANCHOR'S INPUTS NAME THE STREAM THEY WERE READ FROM, and its instant is
// the LIVE one: the creation instant, first sequence, this node's position and
// the fleet's high-water mark are each a fact about the ONE log the operator
// named. Every domain is checked, since the operator may name any.
func TestAReanchorsInputsNameTheStreamTheyWereReadFrom(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	if len(s.held().order) == 0 {
		t.Fatal("the node runs no domain, so nothing below is checked")
	}
	for _, running := range s.running() {
		name := running.domain.Name()
		want := running.spec.Name
		in, err := e.reanchorInputs(t.Context(), running)
		if err != nil {
			t.Fatalf("read %s's inputs: %v", name, err)
		}
		if in.Stream != want {
			t.Errorf("a reanchor of %s reads its inputs naming stream %q, want %q",
				name, in.Stream, want)
		}
		stats, err := running.log.Stats(t.Context())
		if err != nil {
			t.Fatalf("read %s's stream: %v", name, err)
		}
		if !in.StreamCreatedAt.Equal(stats.CreatedAt.UTC()) {
			t.Errorf("%s's inputs carry %s and the broker reports %s", name,
				in.StreamCreatedAt, stats.CreatedAt)
		}
		if in.ClaimsIdentity != running.domain.ClaimsIdentity() {
			t.Errorf("%s's inputs say ClaimsIdentity=%v, and the domain says %v",
				name, in.ClaimsIdentity, running.domain.ClaimsIdentity())
		}
	}
}

// THE FLEET'S HIGH-WATER MARK IS READ IN THIS DOMAIN'S OWN GENERATION.
//
// "Only the most caught-up node may reanchor" compares this node's position
// against it, and a sequence at another generation (a peer that re-anchored
// reports the adopted stream's, one behind a reanchor a dead stream's) or at
// this generation on ANOTHER stream (any node that came up on a rebuilt log
// with no rows) is a number in another space: counted, it makes the most
// caught-up node look behind or hides one genuinely further along.
func TestAReanchorsHighWaterMarkIsReadInItsOwnGeneration(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	// A CHECKPOINT, so this node's rows are keyed to a stream at all.
	mustEvict(t, e, "a write", "op-1", "node-x")
	own := running.runner.Committed()
	name := running.domain.Name()
	for _, row := range []struct {
		node string
		at   coord.DomainPosition
	}{
		// ANOTHER GENERATION of this node's own stream, so its number alone tells.
		{"elsewhere", coord.DomainPosition{Generation: own.Generation + 1, Seq: 99_999,
			StreamCreatedAt: running.runner.KeyedTo()}},
		// THIS GENERATION ON ANOTHER STREAM: a node that came up with no
		// rows on a rebuilt log counts it from 1 at the same generation
		// number, so its sequence says nothing about this node's stream.
		{"another-stream", coord.DomainPosition{
			Generation: own.Generation, Seq: own.Seq + 900,
			StreamCreatedAt: running.runner.KeyedTo().Add(time.Hour),
		}},
		// THIS GENERATION, further along than this node, on this node's
		// own stream. Its checkpoint names no record, so it holds history
		// the log may not.
		{"ahead", coord.DomainPosition{
			Generation: own.Generation, Seq: own.Seq + 50,
			StreamCreatedAt: running.runner.KeyedTo(),
		}},
		// A ROW PLACED ON NO STREAM is on none, however far along: every
		// row this build publishes names its instant.
		{"unplaced", coord.DomainPosition{Generation: own.Generation, Seq: own.Seq + 700}},
	} {
		if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{
			NodeID: row.node, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{name: row.at},
		}); err != nil {
			t.Fatalf("publish %s's row: %v", row.node, err)
		}
	}
	in, err := e.reanchorInputs(t.Context(), running)
	if err != nil {
		t.Fatalf("reanchorInputs: %v", err)
	}
	if in.Highest != own.Seq+50 {
		t.Fatalf("the high-water mark is %d, want %d — the peer at generation %d, "+
			"the one on another stream at this generation and the one on no stream "+
			"report sequences in another number space", in.Highest, own.Seq+50,
			own.Generation+1)
	}
}

// A PEER IS ON THIS NODE'S STREAM ONLY WHERE ITS ROW SAYS SO — and a node whose
// own rows name no stream (a domain with no checkpoint) counts every peer as on
// it, because it cannot place itself and the comparison feeds a refusal.
func TestAPeerIsOnThisStreamOnlyWhereItsRowSaysSo(t *testing.T) {
	t.Parallel()
	keyed := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		peer, keyed time.Time
		want        bool
	}{
		"the same instant":              {keyed, keyed, true},
		"within the stamp's resolution": {keyed.Add(400 * time.Nanosecond), keyed, true},
		"another stream":                {keyed.Add(time.Hour), keyed, false},
		"a row placed on no stream":     {time.Time{}, keyed, false},
		"this node keyed to no stream":  {keyed, time.Time{}, true},
		"neither placed on any stream":  {time.Time{}, time.Time{}, true},
	} {
		if got := sameStream(tc.peer, tc.keyed); got != tc.want {
			t.Errorf("%s: sameStream(%v, %v) = %v, want %v", name, tc.peer, tc.keyed, got, tc.want)
		}
	}
}

// THE NUMBER A TRIM'S FLOOR STANDS AT IS USED, whoever published it: the trim may have removed the
// record that opened it. A floor at this node's own generation or of a deleted log uses none, and
// one that can't be read says so.
//
// Mutations: count it only where its publisher is evicted; take an unreadable one for none; leave out up to where it
// goes, by which an eviction is judged.
func TestAReanchorOpensNoGenerationAFloorStandsAt(t *testing.T) {
	t.Parallel()
	// THERE FROM THE START: the node's own background reads ask the same register.
	fleet := &floorlessFleet{}
	e, _ := aRunningNodeOver(t, nativeCleanupCompany, Options{}, func(b *Backends) {
		fleet.wrappedFleet = b.Fleet
		b.Fleet = fleet
	})
	quietRetention(t, e)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	mustEvict(t, e, "a write", "op-1", "node-x")
	own, live := running.runner.Committed().Generation, running.runner.StreamCreatedAt()
	for _, tc := range []struct {
		name, by string
		gen      uint32
		of       time.Time
		next     uint32
	}{
		{"this node's own generation", e.core.Load().nodeID, own, live, own + 1},
		{"a later one, published by this node before", e.core.Load().nodeID, own + 1, live, own + 2},
		{"a later one of a peer that isn't evicted", "node-gone", own + 3, live, own + 4},
		{"a later one of a deleted log", "node-gone", own + 3, live.Add(-time.Hour), own + 1},
	} {
		if err := coordtest.SetFloor(t.Context(), e.backends.Fleet, coord.TrimFloor{Domain: running.domain.Name(), Generation: tc.gen,
			TrimTo: 1, Floor: 1, RemovedFrom: tc.of, At: time.Now().UTC(), By: tc.by}); err != nil {
			t.Fatalf("%s: publish the floor: %v", tc.name, err)
		}
		in, err := e.reanchorInputs(t.Context(), running)
		if err != nil || in.Next() != tc.next || in.FloorUnread != nil {
			t.Errorf("over a floor at %s the next generation is %d (%v, unread %v), want %d", tc.name, in.Next(), err,
				in.FloorUnread, tc.next)
		}
		if on := tc.of.Equal(live); in.Trim.Known != on || on && (in.Trim.Floor != 1 || in.Trim.Generation != tc.gen) {
			t.Errorf("over a floor at %s the trim is taken for %+v, want record 1 of generation %d: %v", tc.name, in.Trim,
				tc.gen, on)
		}
	}
	fleet.failing.Store(true)
	if in, err := e.reanchorInputs(t.Context(), running); err != nil || in.FloorUnread == nil {
		t.Errorf("a floor that can't be read is said to be one that isn't there (%v)", err)
	}
}

// A NODE KNOWS THAT IT IS EVICTED, by the log and, once that was built again and holds no word of it, by its own rows. Its status says so
// where a reanchor is due, and not of a log that it follows. So it knows of another that counts all the same.
//
// Mutations: read the others' evictions alone; go by the log alone; say it whatever is due; take one that counts for one that isn't evicted.
func TestAReanchorKnowsThatItsOwnNodeIsEvicted(t *testing.T) {
	t.Parallel()
	e, js := aRunningNodeOver(t, nativeCleanupCompany, Options{}, func(*Backends) {})
	quietRetention(t, e)
	tracker, self := e.core.Load().log.Domain(worklet.Domain{}.Name()), e.core.Load().nodeID
	reads := func() (statelog.ReanchorInputs, ReanchorView) {
		t.Helper()
		in, err := e.reanchorInputs(t.Context(), tracker)
		if err != nil {
			t.Fatalf("read what a reanchor is decided from: %v", err)
		}
		view, err := e.ReanchorStatus(t.Context(), tracker.spec.Name)
		if err != nil {
			t.Fatalf("ReanchorStatus: %v", err)
		}
		return in, view
	}
	if in, view := reads(); in.OwnEvicted || view.Evicted != "" {
		t.Errorf("a node that counts is said to be evicted: %v, %q", in.OwnEvicted, view.Evicted)
	}
	evictedAt(t, e, "node-b", "out-b", tracker.domain)
	evictedAt(t, e, self, "out", tracker.domain)
	before, _ := reads()
	if in, view := reads(); !in.OwnEvicted || view.Evicted != "" {
		t.Errorf("a node that follows the log and was evicted on it: evicted %v, and it says %q, want nothing", in.OwnEvicted, view.Evicted)
	}
	waitUntil(t, 20*time.Second, "its rows to hold the eviction", func() bool { return len(unevictedOn(t, e, self)) == 0 })
	if err := e.Backends().Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-b", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{tracker.domain.Name(): {StreamCreatedAt: before.StreamCreatedAt,
			Generation: before.Generation, Seq: before.LastSeq + 5, CheckpointStoredAt: time.Now().UTC()}}}); err != nil {
		t.Fatalf("publish the row of a node that read on after its eviction: %v", err)
	}
	rebuildLog(t, js, tracker.spec)
	if in, _ := reads(); len(in.Peers) != 1 || in.Peers[0].Node != "node-b" || !in.Peers[0].Evicted || in.Peers[0].Evicts {
		t.Errorf("beside one that read on after its eviction the peers that count are %+v, want it, and that it is evicted", in.Peers)
	}
	if in, view := reads(); !in.OwnEvicted || view.Case != statelog.ReanchorRecreated ||
		!strings.HasPrefix(view.Evicted, "This node is evicted, so no node applies what it writes") {
		t.Errorf("over a log built again: evicted %v, case %q, and it says %q", in.OwnEvicted, view.Case, view.Evicted)
	}
}

// WHERE AN EVICTED NODE STOOD IS GIVEN UP ONLY IF NOBODY ELSE OPENED IT: a peer that isn't evicted opened that
// generation, so it is the fleet's, whether the evicted node's row shows it or a floor that node published.
//
// Mutations: give up whatever generation an evicted node's row shows; the same for its floor.
func TestAnEvictedNodeLeavesTheGenerationAPeerOpened(t *testing.T) {
	t.Parallel()
	for name, stands := range map[string]func(*testing.T, *Engine, coord.DomainPosition, string) error{
		"by its row": func(t *testing.T, e *Engine, at coord.DomainPosition, domain string) error {
			return e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-gone", At: time.Now().UTC(),
				Domains: map[string]coord.DomainPosition{domain: at}})
		},
		"by its floor": func(t *testing.T, e *Engine, at coord.DomainPosition, domain string) error {
			return coordtest.SetFloor(t.Context(), e.backends.Fleet, coord.TrimFloor{Domain: domain, Generation: at.Generation,
				TrimTo: 1, Floor: 1, RemovedFrom: at.StreamCreatedAt, At: time.Now().UTC(), By: "node-gone"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := aRunningNode(t)
			quietRetention(t, e)
			running := e.core.Load().log.Domain(worklet.Domain{}.Name())
			mustEvict(t, e, "a write", "op-1", "node-x")
			own := running.runner.Committed().Generation
			if err := stands(t, e, coord.DomainPosition{Generation: own + 1, Seq: 1,
				StreamCreatedAt: running.runner.StreamCreatedAt()}, running.domain.Name()); err != nil {
				t.Fatal(err)
			}
			if res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: "node-gone",
				OpID: statelog.NewOpID(time.Now(), "gone-for-good"), By: gateOperator, Force: true}); err != nil || !res.Complete() {
				t.Fatalf("the eviction = %+v, %v, want every log to hold it", res, err)
			}
			givesUp := func(when string, want uint32) {
				t.Helper()
				if in, err := e.reanchorInputs(t.Context(), running); err != nil || in.Abandoned != want {
					t.Errorf("%s generation %d is given up (%v), want %d", when, in.Abandoned, err, want)
				}
			}
			givesUp("with no record that opens it,", own+1)
			appendGeneration(t, running, own+1, []uint32{own}, "node-live", nil)
			givesUp("opened by a peer that isn't evicted,", 0)
		})
	}
}

// ONLY A PEER HOLDING HISTORY THE LOG DOES NOT COUNTS AS AHEAD.
//
// "Only the most caught-up node may reanchor" protects history a peer applied
// that the log no longer holds. A peer whose checkpoint record the log DOES
// hold is on the log, and counting it would refuse every reanchor of a node
// the log diverged from (the nodes that wrote the log past it stand further
// along), leaving only force, which waives the rule where it does apply. So
// the record a peer's checkpoint names is asked of the log, and only a peer
// past the log's end, with another record at its sequence, or naming no record
// counts, the highest of them named.
func TestOnlyAPeerHoldingHistoryTheLogDoesNotCountsAsAhead(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	for _, op := range []string{"op-1", "op-2"} {
		mustEvict(t, e, "a write", op, "node-"+op)
	}
	stance := running.runner.Stance()
	own, record := stance.At, stance.StoredAt
	_, _, below, held, err := running.log.At(t.Context(), own.Seq-1)
	if err != nil || !held || record.IsZero() {
		t.Fatalf("the log's record below the checkpoint = (%v, %v), the checkpoint's "+
			"own instant %s — the case needs two records it holds", held, err, record)
	}
	keyed, name := running.runner.KeyedTo(), running.domain.Name()
	publish := func(node string, at coord.DomainPosition) {
		t.Helper()
		at.Generation, at.StreamCreatedAt = own.Generation, keyed
		if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{
			NodeID: node, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{name: at},
		}); err != nil {
			t.Fatalf("publish %s's row: %v", node, err)
		}
	}
	read := func() statelog.ReanchorInputs {
		t.Helper()
		in, err := e.reanchorInputs(t.Context(), running)
		if err != nil {
			t.Fatalf("reanchorInputs: %v", err)
		}
		return in
	}

	// ON THE LOG, at this node's own checkpoint and below it: not ahead.
	publish("on-the-log", coord.DomainPosition{Seq: own.Seq, CheckpointStoredAt: record})
	publish("behind-on-the-log", coord.DomainPosition{Seq: own.Seq - 1, CheckpointStoredAt: below})
	if in := read(); in.Highest != 0 || len(in.Ahead) != 0 {
		t.Fatalf("peers whose checkpoint records the log holds count as ahead: "+
			"highest %d from %+v, want none", in.Highest, in.Ahead)
	}
	// ANOTHER RECORD AT ITS SEQUENCE: history the log lost.
	publish("another-record", coord.DomainPosition{Seq: own.Seq - 1,
		CheckpointStoredAt: below.Add(time.Hour)})
	if in := read(); in.Highest != own.Seq-1 || len(in.Ahead) != 1 || in.Ahead[0].Node != "another-record" ||
		in.Ahead[0].Held != statelog.HeldAnother {
		t.Fatalf("a peer with another record at its checkpoint reads as highest %d from %+v, want %d from "+
			"another-record, which these rows went past by another one", in.Highest, in.Ahead, own.Seq-1)
	}
	// PAST THE END, naming no record: counted, and named as the highest.
	publish("past-the-end", coord.DomainPosition{Seq: own.Seq + 50})
	if in := read(); in.Highest != own.Seq+50 || !slices.ContainsFunc(in.Ahead, func(p statelog.AheadPeer) bool {
		return p.Node == "past-the-end" && p.Held == statelog.HeldUntold
	}) {
		t.Fatalf("a peer past the log's end reads as highest %d from %+v, want %d from past-the-end, of whose "+
			"record these rows can't tell", in.Highest, in.Ahead, own.Seq+50)
	}
}

// A STREAM THAT CANNOT BE READ REFUSES THE REANCHOR, rather than keying the
// checkpoint to an instant nobody read at a first sequence of zero.
func TestAReanchorOfAStreamThatCannotBeReadRefuses(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	stream := usage.Domain{}.Stream().Name
	if err := js.DeleteStream(t.Context(), stream); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	_, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: stream, Confirm: statelog.ConfirmationOf(time.Now()), By: reanchorOperator,
	})
	said, told := statelog.Tell(err)
	if !errors.Is(err, statelog.ErrReanchorRefused) || !told ||
		!strings.Contains(said, "couldn't be read") || strings.Contains(said, "nats:") {
		t.Fatalf("Reanchor over a stream that cannot be read = %v (told %q), want a "+
			"refusal saying so in words of its own", err, said)
	}
	if _, err := e.ReanchorStatus(t.Context(), stream); err == nil {
		t.Fatal("ReanchorStatus answered an instant for a stream it could not read")
	}
}

// A LOG RECREATED BETWEEN BOOTS IS RE-ANCHORED WITHOUT A RESTART, and the
// other domains never notice: only the named stream's checkpoint moves (keyed
// to its own instant), the version reset runs, the record goes around the
// publisher whose fence refuses while a stream is recreated, and the verdict
// clears and the loop starts again.
func TestALogRecreatedBetweenBootsIsReanchoredWithoutARestart(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	trackerStream := worklet.Domain{}.Stream().Name

	// FIRST BOOT: history on the tracker's log.
	e, back := bootNode(t, &b, cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	mustEvict(t, e, "a write before the rebuild", "op-before", "node-x")
	lost := readCursorRow(t, e, worklet.Domain{}.Name()).created
	// EVERY OTHER DOMAIN'S CHECKPOINT, as its applier left it — and a
	// checkpoint at all on every other log a barrier can be put on, so a
	// reanchor that rewrote the rows it found has rows to rewrite: the
	// company boots with no activation, so nothing else would write them.
	untouched := map[string]cursorRow{}
	for _, name := range e.core.Load().log.held().order {
		if name == (worklet.Domain{}).Name() {
			continue
		}
		other := e.core.Load().log.Domain(name)
		if barrierEncoder(other.domain) != nil {
			seq := barrierOn(t, other)
			waitUntil(t, 10*time.Second, name+"'s applier to apply a barrier", func() bool {
				return other.runner.Committed().Seq >= seq
			})
		}
		untouched[name] = readCursorRow(t, e, name)
	}
	js := jetStreamOn(t, back)
	e.Stop(context.Background())
	if err := js.DeleteStream(t.Context(), trackerStream); err != nil {
		t.Fatalf("delete the tracker's log: %v", err)
	}
	back.Close(context.Background())
	time.Sleep(2 * time.Millisecond)

	// SECOND BOOT: the tracker stops on the recreated log.
	e2, back2 := bootNode(t, &b, cfg)
	running := e2.core.Load().log.Domain(worklet.Domain{}.Name())
	waitUntil(t, 10*time.Second, "the tracker to stop on its recreated log", func() bool {
		return errors.Is(running.runner.Stopped(), statelog.ErrStreamRecreated)
	})
	// A FLOOR OF THE LOST STREAM NUMBERS NOTHING ON THIS ONE, which starts at 1 again.
	quietRetention(t, e2)
	if err := coordtest.SetFloor(t.Context(), e2.backends.Fleet, coord.TrimFloor{Domain: running.domain.Name(), Generation: 5,
		TrimTo: 1, Floor: 1, RemovedFrom: lost, At: time.Now().UTC(), By: "node-gone"}); err != nil {
		t.Fatalf("publish the lost stream's floor: %v", err)
	}
	if in, err := e2.reanchorInputs(t.Context(), running); err != nil || in.Next() != 1 {
		t.Fatalf("beside a floor of the lost stream at 5 the next generation is %d (%v), want 1", in.Next(), err)
	}
	// THE POSITION THIS NODE PUBLISHES NAMES THE LOST STREAM, which its rows
	// came from — not the rebuilt one this runner was built against at boot
	// — or a peer would compare this node's sequences with the new stream's.
	e2.core.Load().log.publishPositions(t.Context())
	published, _, err := e2.backends.Fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatalf("read the register: %v", err)
	}
	for _, row := range published {
		if row.NodeID != e2.core.Load().nodeID {
			continue
		}
		if got := row.Domains[worklet.Domain{}.Name()].StreamCreatedAt; statelog.IdentityOf(lost, got, true) != statelog.StreamSame {
			t.Fatalf("after a boot onto the rebuilt log this node publishes its "+
				"tracker position as keyed to %s, want the lost stream's %s", got, lost)
		}
	}

	// A RECORD THE REBUILT LOG ALREADY HOLDS, which the rows have never seen:
	// the recreated case follows the log from its FIRST record, so this is
	// applied — where the restored case's end would skip it for good.
	onRebuilt := appendEviction(t, running, "op-on-rebuilt", "node-z")

	// THE STATUS NAMES THE LIVE INSTANT, which is what the operator confirms.
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the recreated log: %v", err)
	}
	view, err := e2.ReanchorStatus(t.Context(), trackerStream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	live, generation := view.CreatedAt, view.Generation
	if view.Case != statelog.ReanchorRecreated || view.Cursor != onRebuilt-1 {
		t.Fatalf("ReanchorStatus names the %q case at %d, want the recreated case "+
			"at %d — the log was deleted and made again", view.Case, view.Cursor,
			onRebuilt-1)
	}
	if !live.Equal(stats.CreatedAt.UTC()) || generation != 0 {
		t.Fatalf("ReanchorStatus = %s at generation %d, want the live %s at 0",
			live, generation, stats.CreatedAt)
	}

	plan, err := e2.Reanchor(t.Context(), ReanchorRequest{
		Stream: trackerStream, Confirm: statelog.ConfirmationOf(live), By: reanchorOperator,
	})
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	gen := plan.Generation
	if gen != 1 || plan.Case != statelog.ReanchorRecreated || plan.Cursor != onRebuilt-1 {
		t.Fatalf("reanchored as %+v, want generation 1 in the recreated case, one "+
			"below the log's first record", plan)
	}

	// WITHOUT A RESTART: the same runner resumes, the node admits seats, and
	// a write lands on the adopted log.
	waitUntil(t, 10*time.Second, "the tracker's applier to resume", func() bool {
		return running.runner.Stopped() == nil && running.runner.StreamIdentity() == nil &&
			running.runner.Committed().Generation == gen
	})
	waitUntil(t, 20*time.Second, "the node to admit seats again", hydrated(t, e2))
	res := mustEvict(t, e2, "a write on the re-anchored domain", "op-after", "node-y")
	if res.Position.Generation != gen {
		t.Fatalf("the write landed at %s, want generation %d", res.Position, gen)
	}
	// AND THE RECORD OF IT, applied from the adopted log by the resumed loop,
	// saying which case it was.
	waitUntil(t, 10*time.Second, "the generation record to apply", func() bool {
		return countRows(t, e2, `SELECT COUNT(*) FROM tracker_log_generations
			WHERE generation = 1 AND by = 'ops-1' AND reason LIKE '%recreated%'`) == 1
	})
	// AND WHAT THE REBUILT LOG HELD BEFORE IT, from its first record.
	if n := countRows(t, e2, `SELECT COUNT(*) FROM tracker_evictions
		WHERE node_id = 'node-z'`); n != 1 {
		t.Fatalf("the record the rebuilt log held before the reanchor applied %d "+
			"time(s), want once — a recreated log is followed from its first "+
			"record, and nothing else will ever deliver this one", n)
	}

	// NO OTHER DOMAIN MOVED — judged by what a reanchor of ANOTHER log could
	// break, never by its sequence alone: each of these logs goes on taking
	// framework records of its own meanwhile ([notReanchored]).
	for name, before := range untouched {
		notReanchored(t, e2, name, before, "a reanchor of the tracker's log")
		other := e2.core.Load().log.Domain(name).runner
		if err := other.StreamIdentity(); err != nil {
			t.Errorf("%s refuses after a reanchor of another log: %v", name, err)
		}
		if err := other.Stopped(); err != nil {
			t.Errorf("%s's applier stopped after a reanchor of another log: %v", name, err)
		}
	}
	e2.Stop(context.Background())
	back2.Close(context.Background())

	// THIRD BOOT: every applier comes up on its own stream.
	e3, _ := bootNode(t, &b, cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats after a restart", hydrated(t, e3))
	for _, name := range e3.core.Load().log.held().order {
		runner := e3.core.Load().log.Domain(name).runner
		// THE CHECKPOINT ITS OWN ROW HOLDS: the barrier the first boot put
		// on each log that takes one, plus any framework records after it,
		// and zero for a log nothing was written to (the usage log: the
		// company boots with no activation).
		//
		// The row is READ AGAIN AT EVERY LOOK: this node's collector pins the
		// tracker's and the code log at boot ([notReanchored]), so a row read
		// once can fall behind the runner and the wait is never met. Each look
		// reads the runner before its row, and the row commits before the
		// runner moves, so the two agree only once nothing is mid-apply.
		waitUntil(t, 10*time.Second, name+"'s applier to load its checkpoint", func() bool {
			if runner.Stopped() != nil {
				return true
			}
			at := runner.Committed()
			return at == readCursorRow(t, e3, name).at
		})
		if err := runner.Stopped(); err != nil {
			t.Errorf("%s's applier stopped after the restart: %v", name, err)
		}
		if err := runner.StreamIdentity(); err != nil {
			t.Errorf("%s refuses after the restart: %v", name, err)
		}
	}
	if got := e3.core.Load().log.Domain(worklet.Domain{}.Name()).runner.Committed().Generation; got != gen {
		t.Fatalf("the tracker came back at generation %d, want %d", got, gen)
	}
}

// A BROKER RESTORED FROM AN OLDER COPY IS RE-ANCHORED AT ITS END, AND NOTHING
// THE ROWS ALREADY HOLD IS APPLIED AGAIN.
//
// A store directory restored from a copy keeps the stream, creation instant and
// all, so every identity check passes and the log merely ENDS below this node's
// checkpoint, its records a prefix of the rows' history. Replayed in a new
// generation that outranks every row, they would roll each object back to the
// copy and overwrite the tail the rows gained since. The history and the inbox
// are keyed on the record and cannot double; the objects can roll back, so
// they are what is checked.
func TestARestoredBrokerIsReanchoredAtItsEndReplayingNothing(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	copyDir := filepath.Join(t.TempDir(), "copy")
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	trackerStream := worklet.Domain{}.Stream().Name
	watched := &worklet.Notify{
		Kind:     worklet.ChangeStatus,
		Snapshot: worklet.Snapshot{Key: "ENG-1", Assignee: "ceo", Watchers: []string{"cfo"}},
	}

	// FIRST BOOT: a project and a task — and then the copy is taken.
	e, back := bootNode(t, &b, cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	at := time.Now().UTC()
	mustApply(t, e, "the project", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.WriteDocument(t.Context(), "op-project",
			worklet.ProjectSubject("ENG"), "", worklet.Project{
				V: worklet.DocumentVersion, Key: "ENG", Name: "Engineering",
				CreatedAt: at, UpdatedAt: at,
			}, worklet.ChangeProjectCreated, nil)
	})
	mustApply(t, e, "the task", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.CreateTask(t.Context(), "op-create", worklet.Task{
			V: worklet.DocumentVersion, ID: "t-1", Project: "ENG", Type: "task",
			Title: "copied", Status: worklet.StatusTodo,
			StatusGroup: worklet.GroupNotStarted, Priority: worklet.PriorityNormal,
			CreatedAt: at, UpdatedAt: at,
		}, nil)
	})
	mustApply(t, e, "the first edit", func() (worklet.WriteResult, error) {
		title, doing := "in the copy", worklet.StatusInProgress
		return e.native.Load().writer.UpdateTask(t.Context(), "op-edit-1", "t-1", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Title: &title, Status: &doing},
			worklet.ChangeStatus, watched)
	})
	e.Stop(context.Background())
	back.Close(context.Background())
	copyStoppedBroker(t, copyDir, b.Stream.StoreDir)

	// SECOND BOOT: the tail the copy never had.
	e2, back2 := bootNode(t, &b, cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats again", hydrated(t, e2))
	mustApply(t, e2, "the edit after the copy", func() (worklet.WriteResult, error) {
		title, done := "after the copy", worklet.StatusDone
		return e2.native.Load().writer.UpdateTask(t.Context(), "op-edit-2", "t-1", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Title: &title, Status: &done},
			worklet.ChangeStatus, watched)
	})
	before := taskState(t, e2, "t-1")
	history := countRows(t, e2, `SELECT COUNT(*) FROM tracker_history`)
	inbox := countRows(t, e2, `SELECT COUNT(*) FROM tracker_notifications`)
	checkpoint := readCursorRow(t, e2, worklet.Domain{}.Name())
	e2.Stop(context.Background())
	back2.Close(context.Background())

	// THE RESTORE: the broker's store directory brought back from the copy.
	restoreBroker(t, copyDir, &b)

	// THIRD BOOT: the same stream, ending below this node's checkpoint.
	published := &firstOfGeneration{domain: worklet.Domain{}.Name(), generation: 1}
	e3, _ := bootNodeWith(t, &b, cfg, func(back *Backends) {
		published.fleetRegister, back.Fleet = back.Fleet, published
	})
	running := e3.core.Load().log.Domain(worklet.Domain{}.Name())
	waitUntil(t, 10*time.Second, "the tracker to find its checkpoint past the log", func() bool {
		return errors.Is(running.runner.StreamIdentity(), statelog.ErrAheadOfLog)
	})
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the restored log: %v", err)
	}
	if stats.LastSeq >= checkpoint.at.Seq {
		t.Fatalf("the restored log ends at %d and the checkpoint is %d — the copy "+
			"was not older than the rows, so nothing below is checked",
			stats.LastSeq, checkpoint.at.Seq)
	}
	view, err := e3.ReanchorStatus(t.Context(), trackerStream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	if view.Case != statelog.ReanchorRestored || view.Cursor != stats.LastSeq {
		t.Fatalf("ReanchorStatus names the %q case at %d, want the restored case at "+
			"the log's end, %d", view.Case, view.Cursor, stats.LastSeq)
	}
	// WHAT IT LAST TOOK NO SNAPSHOT OVER is what this reanchor ends, so the row that
	// tells the peers of the new generation may not say it: it would tell each of
	// them that this node has none to come.
	e3.core.Load().log.snapshot.Store(&snapshotHeld{Skip: statelog.SkipAheadOfLog})
	plan, err := e3.Reanchor(t.Context(), ReanchorRequest{
		Stream: trackerStream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
	})
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	if row := published.row.Load(); row == nil || row.SnapshotSkip == string(statelog.SkipAheadOfLog) {
		t.Errorf("the row that published the new generation is %+v, want one with no reason from before it", row)
	}
	if plan.Generation != 1 || plan.Case != statelog.ReanchorRestored ||
		plan.Cursor != stats.LastSeq {
		t.Fatalf("reanchored as %+v, want generation 1 in the restored case at %d",
			plan, stats.LastSeq)
	}
	waitUntil(t, 10*time.Second, "the tracker's applier to resume", func() bool {
		return running.runner.StreamIdentity() == nil &&
			running.runner.Committed().Generation == plan.Generation &&
			running.runner.Committed().Seq > plan.Cursor
	})
	waitUntil(t, 10*time.Second, "the generation record to apply", func() bool {
		return countRows(t, e3, `SELECT COUNT(*) FROM tracker_log_generations
			WHERE generation = 1 AND reason LIKE '%restored%'`) == 1
	})

	// NOTHING ROLLED BACK: the task is the one the rows held, not the copy's.
	if got := taskState(t, e3, "t-1"); got != before {
		t.Fatalf("the task is %+v after the reanchor and was %+v before it — the "+
			"restored copy was replayed over the rows it is a prefix of", got, before)
	}
	// NOTHING DOUBLED.
	if n := countRows(t, e3, `SELECT COUNT(*) FROM tracker_tasks`); n != 1 {
		t.Fatalf("%d task rows after the reanchor, want the one", n)
	}
	if n := countRows(t, e3, `SELECT COUNT(*) FROM tracker_history`); n != history {
		t.Fatalf("%d history rows after the reanchor, want the %d before it", n, history)
	}
	if n := countRows(t, e3, `SELECT COUNT(*) FROM tracker_notifications`); n != inbox {
		t.Fatalf("%d inbox rows after the reanchor, want the %d before it", n, inbox)
	}

	// AND THE TASK IS WRITABLE: its last record on the log is the copy's, below
	// the checkpoint, and the rows already hold it.
	res := mustApply(t, e3, "an edit after the reanchor", func() (worklet.WriteResult, error) {
		title := "after the reanchor"
		return e3.native.Load().writer.UpdateTask(t.Context(), "op-edit-3", "t-1", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	})
	if res.Position.Generation != plan.Generation {
		t.Fatalf("the edit landed at %s, want generation %d", res.Position, plan.Generation)
	}
	if got := taskState(t, e3, "t-1"); got.title != "after the reanchor" ||
		got.status != string(worklet.StatusDone) {
		t.Fatalf("the task is %+v after the edit, want the new title over the "+
			"status the rows held", got)
	}
}

// taskFields is what a rollback would change about a task.
type taskFields struct {
	title, status string
}

func taskState(t *testing.T, e *Engine, id string) taskFields {
	t.Helper()
	var got taskFields
	if err := e.backends.Store.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(),
			`SELECT title, status FROM tracker_tasks WHERE id = ?`, id).
			Scan(&got.title, &got.status)
	}); err != nil {
		t.Fatalf("read task %s: %v", id, err)
	}
	return got
}

// A FLEET'S MOST CAUGHT-UP NODE CAN RE-ANCHOR A LOG EVERY NODE LOST.
//
// A stream rebuilt under a fleet leaves every node at the same generation on
// the lost stream. A generation cannot say which stream a sequence is on, so
// counting every such peer as ahead would let no node of a fleet of two or
// more run it. Only what the identity claim is about refuses: a peer that has
// already re-anchored the stream (a later generation), and a peer further along
// the stream THIS node's rows came from. A peer at the same generation on
// another stream (a node that came up with no rows, counting the new stream
// from 1) is further along nothing this node discards.
func TestAFleetsMostCaughtUpNodeCanReanchorALogEveryNodeLost(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	name := running.domain.Name()
	stream := running.spec.Name
	addsAProject(t, e, "OLD")
	for _, id := range []string{"t-1", "t-2"} {
		addsATask(t, e, id, "OLD", id+" before the rebuild")
	}
	lost := running.runner.StreamCreatedAt()
	own := running.runner.Committed()
	_, _, below, held, err := running.log.At(t.Context(), own.Seq-1)
	if err != nil || !held {
		t.Fatalf("the record below this node's checkpoint: %v (%v)", held, err)
	}

	rebuildLog(t, js, worklet.Domain{}.Stream())
	s.publishPositions(t.Context())
	if err := running.runner.StreamIdentity(); !errors.Is(err, statelog.ErrStreamRecreated) {
		t.Fatalf("after the rebuild the tracker's identity is %v, want the rebuild", err)
	}
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	live := view.CreatedAt

	// THIS NODE'S OWN ROW NAMES THE STREAM ITS ROWS CAME FROM — the lost one,
	// not the one the broker now serves — which is what lets a peer compare.
	rows, _, err := e.backends.Fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatalf("read the register: %v", err)
	}
	for _, row := range rows {
		if row.NodeID != e.core.Load().nodeID {
			continue
		}
		if got := row.Domains[name].StreamCreatedAt; statelog.IdentityOf(lost, got, true) != statelog.StreamSame {
			t.Fatalf("this node publishes its tracker position as keyed to %s, want "+
				"the lost stream's %s", got, lost)
		}
	}

	put := func(node string, at coord.DomainPosition) {
		t.Helper()
		if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{
			NodeID: node, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{name: at},
		}); err != nil {
			t.Fatalf("publish %s's row: %v", node, err)
		}
	}
	// moveOn leaves a peer's row naming nothing of this log, as a node that
	// has since gone its own way does: no row ever leaves the register, and
	// a row replaced whole is how one stops speaking for a log.
	moveOn := func(node string) {
		t.Helper()
		if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{
			NodeID: node, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{},
		}); err != nil {
			t.Fatalf("move %s on: %v", node, err)
		}
	}
	reanchor := func() (Reanchored, error) {
		return e.Reanchor(t.Context(), ReanchorRequest{
			Stream: stream, Confirm: statelog.ConfirmationOf(live), By: reanchorOperator,
		})
	}

	// A PEER THAT HAS ALREADY RE-ANCHORED IT refuses, named.
	put("reanchored", coord.DomainPosition{
		Generation: own.Generation + 1, Seq: 3, AppliedThrough: 3, StreamCreatedAt: live,
	})
	if _, err := reanchor(); !errors.Is(err, statelog.ErrReanchorRefused) ||
		!strings.Contains(toldOrError(err), `"reanchored" has already re-anchored`) {
		t.Fatalf("a reanchor with a peer at a later generation = %v, want a refusal "+
			"naming it in the sentence its operator reads", err)
	}
	moveOn("reanchored")

	// A PEER FURTHER ALONG THE LOST STREAM refuses: it holds what this
	// node's reanchor would discard.
	put("ahead-on-the-lost-stream", coord.DomainPosition{
		Generation: own.Generation, Seq: own.Seq + 5, AppliedThrough: own.Seq + 5,
		StreamCreatedAt: lost,
	})
	if _, err := reanchor(); !errors.Is(err, statelog.ErrReanchorRefused) ||
		!strings.Contains(err.Error(), "what the reanchor discards") {
		t.Fatalf("a reanchor behind a peer on the lost stream = %v, want the "+
			"most-caught-up refusal", err)
	}
	moveOn("ahead-on-the-lost-stream")

	// AND THE FLEET AS A REBUILD REALLY LEAVES IT: a peer behind this node on
	// the lost stream, one that had read nothing of it, and one that came up after the rebuild with no rows,
	// far along the NEW stream at the same generation number. Neither holds
	// anything this node's reanchor discards.
	put("behind-on-the-lost-stream", coord.DomainPosition{
		Generation: own.Generation, Seq: own.Seq - 1, AppliedThrough: own.Seq - 1,
		StreamCreatedAt: lost, CheckpointStoredAt: below,
	})
	put("nothing-read-of-the-lost-stream", coord.DomainPosition{Generation: own.Generation, StreamCreatedAt: lost})
	put("fresh-on-the-new-stream", coord.DomainPosition{
		Generation: own.Generation, Seq: own.Seq + 500, AppliedThrough: own.Seq + 500,
		StreamCreatedAt: live,
	})
	saysItReads(t, e, e.core.Load().log.Domain(name), "behind-on-the-lost-stream", "nothing-read-of-the-lost-stream",
		"fresh-on-the-new-stream")
	plan, err := reanchor()
	if err != nil {
		t.Fatalf("the most caught-up node on the lost stream could not re-anchor it: "+
			"%v — every peer still on that stream, and one on the new stream, was "+
			"read as holding history it would discard", err)
	}
	// AND THE FLEET IS TOLD AT ONCE: every peer still in the old generation
	// adopts from a node in the new one, and learns of it from this row.
	rows, _, err = e.backends.Fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatalf("read the register: %v", err)
	}
	for _, row := range rows {
		if row.NodeID == e.core.Load().nodeID && row.Domains[name].Generation != plan.Generation {
			t.Fatalf("right after the reanchor this node's row says generation %d, "+
				"want %d — the peers it left behind would not hear of it until the "+
				"next heartbeat", row.Domains[name].Generation, plan.Generation)
		}
	}
	waitUntil(t, 10*time.Second, "the tracker to resume", func() bool {
		return running.runner.StreamIdentity() == nil &&
			running.runner.Committed().Generation == plan.Generation
	})
}

// A LOG REBUILT UNDER A RUNNING NODE IS RE-ANCHORED WITH THE INSTANT ITS
// REFUSAL NAMES: every read's and write's refusal names the LIVE instant, and
// the checkpoint is keyed to it; the instant sampled at boot names a stream
// that no longer exists, which the next boot would find recreated again.
func TestALogRebuiltUnderARunningNodeIsReanchoredWithTheInstantItsRefusalNames(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	mustEvict(t, e, "a write before the rebuild", "op-before", "node-x")

	rebuildLog(t, js, worklet.Domain{}.Stream())
	s.publishPositions(t.Context())
	_, err := writesProject(t, e, "op-refused", "ENG")
	requireRebuiltLogRefusal(t, err)
	named := regexp.MustCompile(`was created at (\S+), so`).FindStringSubmatch(err.Error())
	if named == nil {
		t.Fatalf("the refusal names no live instant: %v", err)
	}
	view, err := e.ReanchorStatus(t.Context(), worklet.Domain{}.Stream().Name)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	live := view.CreatedAt
	if statelog.ConfirmationOf(live) != named[1] {
		t.Fatalf("ReanchorStatus names %s and the refusal %s — the operator would "+
			"be asked to confirm a stream the refusal does not name",
			statelog.ConfirmationOf(live), named[1])
	}

	plan, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: worklet.Domain{}.Stream().Name, Confirm: named[1], By: reanchorOperator,
	})
	if err != nil {
		t.Fatalf("Reanchor confirming the instant the refusal named: %v", err)
	}
	gen := plan.Generation
	waitUntil(t, 10*time.Second, "the tracker to resume", func() bool {
		return running.runner.StreamIdentity() == nil &&
			running.runner.Committed().Generation == gen
	})
	mustEvict(t, e, "a write after the reanchor", "op-after", "node-y")
	if got := running.runner.StreamCreatedAt(); statelog.IdentityOf(got, live, true) != statelog.StreamSame {
		t.Fatalf("the runner is keyed to %s, want the rebuilt stream's %s", got, live)
	}
	// AND THE CHECKPOINT IS KEYED TO IT, which is what the next boot compares.
	row := readCursorRow(t, e, worklet.Domain{}.Name())
	if statelog.IdentityOf(row.created, live, true) != statelog.StreamSame {
		t.Fatalf("the checkpoint is keyed to %s, want the rebuilt stream's %s — the "+
			"next boot would find it recreated again", row.created, live)
	}
}

// A REANCHOR OF THE KNOWLEDGE BASE'S LOG IS THE KNOWLEDGE BASE'S: the pages
// log gets the pages record and audit row, the tracker's checkpoint, audit and
// rows are untouched, and a page written before the reanchor is written again
// after it, at an expectation of zero, from an anchor in the generation the
// log left.
func TestAReanchorOfThePagesLogIsThePagesOwn(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	s := e.core.Load().log
	store := e.native.Load().pages
	if store == nil {
		t.Fatal("the node runs no knowledge base")
	}
	if _, _, err := store.EnsureContainer(t.Context(), testActivation, "ENG", "Engineering", "before"); err != nil {
		t.Fatalf("a page write before the rebuild: %v", err)
	}
	mustEvict(t, e, "a tracker write", "op-tracker", "node-x")
	trackerBefore := readCursorRow(t, e, worklet.Domain{}.Name())

	rebuildLog(t, js, doclet.Domain{}.Stream())
	s.publishPositions(t.Context())
	stream := doclet.Domain{}.Stream().Name
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	live := view.CreatedAt
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: stream, Confirm: statelog.ConfirmationOf(live), By: reanchorOperator,
	})
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	gen := plan.Generation

	// THE PAGES LOG CARRIES THE PAGES RECORD, applied as the pages audit row.
	waitUntil(t, 10*time.Second, "the pages generation record to apply", func() bool {
		return countRows(t, e, `SELECT COUNT(*) FROM pages_log_generations
			WHERE generation = 1 AND by = 'ops-1'`) == 1
	})
	// AND THE TRACKER NEVER HEARD OF IT.
	if n := countRows(t, e, `SELECT COUNT(*) FROM tracker_log_generations`); n != 0 {
		t.Fatalf("a reanchor of the pages log wrote %d tracker audit row(s)", n)
	}
	notReanchored(t, e, worklet.Domain{}.Name(), trackerBefore, "a reanchor of the pages log")
	trackerRunner := s.Domain(worklet.Domain{}.Name()).runner
	if err := trackerRunner.StreamIdentity(); err != nil {
		t.Fatalf("the tracker refuses after a reanchor of the pages log: %v", err)
	}
	if res := mustEvict(t, e, "a tracker write after a pages reanchor", "op-tracker-after", "node-y"); res.Position.Generation != 0 {
		t.Fatalf("the tracker write after a pages reanchor landed at %s, want the tracker's own generation 0", res.Position)
	}

	// A PAGE ROW FROM BEFORE IS WRITTEN AGAIN, in the new generation.
	waitUntil(t, 10*time.Second, "the pages applier to resume", func() bool {
		r := s.Domain(doclet.Domain{}.Name()).runner
		return r.StreamIdentity() == nil && r.Committed().Generation == gen
	})
	if _, changed, err := store.EnsureContainer(t.Context(), testActivation, "ENG", "Engineering", "after"); err != nil || !changed {
		t.Fatalf("a page write after the reanchor: changed %v, %v", changed, err)
	}
	waitUntil(t, 10*time.Second, "the page write to apply in the new generation", func() bool {
		return countRows(t, e, `SELECT COUNT(*) FROM pages_containers
			WHERE key = 'ENG' AND purpose = 'after' AND version >= ?`,
			int64(gen)*statelog.GenerationStride) == 1
	})
}

// EVERY REGISTERED DOMAIN CAN BE RE-ANCHORED: a reanchor asks the domain for
// its generation record before it reads anything else, so a registered domain
// with no answer could never be recovered from a recreated log, and the build
// finds that rather than an operator mid-incident.
func TestEveryRegisteredDomainCanBeReanchored(t *testing.T) {
	t.Parallel()
	for _, domain := range registeredDomains() {
		if _, err := generationEncoder(domain); err != nil {
			t.Errorf("%s: %v", domain.Name(), err)
		}
	}
}

// A REANCHOR OF CHAT'S LOG IS CHAT'S, on the knowledge base's terms: the chat
// log gets chat's generation record and chat's audit row, the tracker's
// checkpoint, audit and rows are untouched, and a record on chat's log after
// the reanchor lands in the generation the log moved to — which is the whole of
// what the reanchor is for on a domain whose rows a position guards.
//
// THROUGH THE NODE GATE'S OWN WRITER, which is the one chat write that needs
// neither a room nor a roster: what is under test is the log and its
// generation, and an eviction is a record on it like any other.
func TestAReanchorOfTheChatLogIsChatsOwn(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(chatlet.Domain{}.Name())
	if running == nil {
		t.Fatal("the node runs no chat log")
	}
	gate, err := chatlet.NewGateWriter(chatlet.GateOptions{Publisher: running.publisher})
	if err != nil {
		t.Fatal(err)
	}
	operator := chatlet.Actor{Handle: "ops-1", Kind: chatlet.AuthorOperator, OperatorID: "ops-1"}
	res, err := gate.EvictNode(t.Context(), operator, statelog.NewOpID(time.Now(), ""), "node-x")
	requireApplied(t, running, "a chat write before the rebuild", res, err)
	trackerBefore := readCursorRow(t, e, worklet.Domain{}.Name())

	rebuildLog(t, js, chatlet.Domain{}.Stream())
	s.publishPositions(t.Context())
	stream := chatlet.Domain{}.Stream().Name
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
	})
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	gen := plan.Generation

	// THE CHAT LOG CARRIES CHAT'S RECORD, applied as chat's audit row.
	waitUntil(t, 10*time.Second, "chat's generation record to apply", func() bool {
		return countRows(t, e, `SELECT COUNT(*) FROM chat_log_generations
			WHERE generation = ? AND by = 'ops-1'`, gen) == 1
	})
	// AND THE TRACKER NEVER HEARD OF IT.
	if n := countRows(t, e, `SELECT COUNT(*) FROM tracker_log_generations`); n != 0 {
		t.Fatalf("a reanchor of the chat log wrote %d tracker audit row(s)", n)
	}
	notReanchored(t, e, worklet.Domain{}.Name(), trackerBefore, "a reanchor of the chat log")

	// A CHAT RECORD AFTER IT LANDS IN THE NEW GENERATION.
	waitUntil(t, 10*time.Second, "the chat applier to resume", func() bool {
		r := running.runner
		return r.StreamIdentity() == nil && r.Committed().Generation == gen
	})
	res, err = gate.EvictNode(t.Context(), operator, statelog.NewOpID(time.Now(), ""), "node-y")
	if res = requireApplied(t, running, "a chat write after the reanchor", res, err); res.Position.Generation != gen {
		t.Fatalf("the chat write after the reanchor landed at %s, want generation %d", res.Position, gen)
	}
	waitUntil(t, 10*time.Second, "the chat write to apply in the new generation", func() bool {
		return countRows(t, e, `SELECT COUNT(*) FROM chat_evictions
			WHERE node_id = 'node-y' AND from_position >= ?`,
			int64(gen)*statelog.GenerationStride) == 1
	})
}

// A REANCHOR OF THE EXECUTOR LOG IS THE EXECUTOR LOG'S, on chat's terms: the
// log gets its own generation record and audit row, the tracker's checkpoint,
// audit and rows are untouched, and a record after the reanchor lands in the
// generation the log moved to — which is what keeps every session row's
// version guard, and every end's position a later absorption compares, above
// what the rebuilt stream counts from.
//
// THROUGH THE NODE GATE'S OWN WRITER, the one executor write that needs no turn
// and no object: what is under test is the log and its generation.
//
// Mutation: hand the executor's register entry another domain's generation
// encoder and its audit row is written to that domain's table.
func TestAReanchorOfTheExecutorLogIsItsOwn(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(executordomain.Domain{}.Name())
	if running == nil {
		t.Fatal("the node runs no executor log")
	}
	gate, err := executordomain.NewGateWriter(running.publisher)
	if err != nil {
		t.Fatal(err)
	}
	res, err := gate.EvictNode(t.Context(), reanchorOperator, statelog.NewOpID(time.Now(), ""), "node-x")
	requireApplied(t, running, "an executor write before the rebuild", res, err)
	trackerBefore := readCursorRow(t, e, worklet.Domain{}.Name())

	rebuildLog(t, js, executordomain.Domain{}.Stream())
	s.publishPositions(t.Context())
	stream := executordomain.Domain{}.Stream().Name
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
	})
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	gen := plan.Generation

	waitUntil(t, 10*time.Second, "the executor log's generation record to apply", func() bool {
		return countRows(t, e, `SELECT COUNT(*) FROM executor_log_generations
			WHERE generation = ? AND by = 'ops-1'`, gen) == 1
	})
	if n := countRows(t, e, `SELECT COUNT(*) FROM tracker_log_generations`); n != 0 {
		t.Fatalf("a reanchor of the executor log wrote %d tracker audit row(s)", n)
	}
	notReanchored(t, e, worklet.Domain{}.Name(), trackerBefore, "a reanchor of the executor log")

	waitUntil(t, 10*time.Second, "the executor applier to resume", func() bool {
		r := running.runner
		return r.StreamIdentity() == nil && r.Committed().Generation == gen
	})
	res, err = gate.EvictNode(t.Context(), reanchorOperator, statelog.NewOpID(time.Now(), ""), "node-y")
	if res = requireApplied(t, running, "an executor write after the reanchor", res, err); res.Position.Generation != gen {
		t.Fatalf("the executor write after the reanchor landed at %s, want generation %d", res.Position, gen)
	}
	waitUntil(t, 10*time.Second, "the executor write to apply in the new generation", func() bool {
		return countRows(t, e, `SELECT COUNT(*) FROM executor_evictions
			WHERE node_id = 'node-y' AND from_position >= ?`,
			int64(gen)*statelog.GenerationStride) == 1
	})
}

// A REANCHOR OF THE CODE LOG IS GITLET'S, on chat's terms: the code log
// gets Gitlet's generation record and its audit row, the tracker's
// checkpoint, audit and rows are untouched, and a record on the code log after
// the reanchor lands in the generation the log moved to.
//
// THROUGH THE NODE GATE'S EVICTION, the one code write that needs no
// repository and no grant: what is under test is the log and its generation,
// and an eviction is a record on it like any other.
func TestAReanchorOfTheCodeLogIsGitletsOwn(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	rt := e.core.Load()
	s := rt.log
	running := s.Domain(gitlet.Domain{}.Name())
	if running == nil {
		t.Fatal("the node runs no code log")
	}
	store, err := gitlet.NewStore(gitlet.StoreOptions{Publisher: running.publisher,
		DB: s.estate().Reader(), NodeID: rt.nodeID})
	if err != nil {
		t.Fatal(err)
	}
	operator := gitlet.Actor{ID: "ops-1", Kind: gitlet.ActorOperator, OperatorID: "ops-1"}
	res, err := store.EvictNode(t.Context(), operator, statelog.NewOpID(time.Now(), ""), "node-x")
	requireApplied(t, running, "a code write before the rebuild", res, err)
	trackerBefore := readCursorRow(t, e, worklet.Domain{}.Name())

	rebuildLog(t, js, gitlet.Domain{}.Stream())
	s.publishPositions(t.Context())
	stream := gitlet.Domain{}.Stream().Name
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
	})
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	gen := plan.Generation

	// THE CODE LOG CARRIES GITLET'S RECORD, applied as its audit row.
	waitUntil(t, 10*time.Second, "Gitlet's generation record to apply", func() bool {
		return countRows(t, e, `SELECT COUNT(*) FROM code_log_generations
			WHERE generation = ? AND by = 'ops-1'`, gen) == 1
	})
	// AND THE TRACKER NEVER HEARD OF IT.
	if n := countRows(t, e, `SELECT COUNT(*) FROM tracker_log_generations`); n != 0 {
		t.Fatalf("a reanchor of the code log wrote %d tracker audit row(s)", n)
	}
	notReanchored(t, e, worklet.Domain{}.Name(), trackerBefore, "a reanchor of the code log")

	// A CODE RECORD AFTER IT LANDS IN THE NEW GENERATION.
	waitUntil(t, 10*time.Second, "the code applier to resume", func() bool {
		r := running.runner
		return r.StreamIdentity() == nil && r.Committed().Generation == gen
	})
	res, err = store.EvictNode(t.Context(), operator, statelog.NewOpID(time.Now(), ""), "node-y")
	if res = requireApplied(t, running, "a code write after the reanchor", res, err); res.Position.Generation != gen {
		t.Fatalf("the code write after the reanchor landed at %s, want generation %d", res.Position, gen)
	}
	waitUntil(t, 10*time.Second, "the code write to apply in the new generation", func() bool {
		return countRows(t, e, `SELECT COUNT(*) FROM code_evictions
			WHERE node_id = 'node-y' AND from_position >= ?`,
			int64(gen)*statelog.GenerationStride) == 1
	})
}

// publishTurns publishes seat-1's day on node, at turns, on the running usage log.
//
// THROUGH THE LOG'S OWN PUBLISHER, the request shape the usage publisher forms, so the
// frame is signed and stamped as every record on this log is.
func publishTurns(t *testing.T, running *runningLog, node, day string, turns int) statelog.Result {
	t.Helper()
	res, err := askTurns(t.Context(), running, node, day, turns)
	return requireApplied(t, running, fmt.Sprintf("publish the seat-day at %d turn(s)", turns), res, err)
}

// askTurns is [publishTurns] answering whatever the publisher did.
func askTurns(ctx context.Context, running *runningLog, node, day string, turns int) (statelog.Result, error) {
	opID := fmt.Sprintf("usage-test-%s-%s-%d", node, day, turns)
	rec := usage.Record{
		RecordEnvelope: usage.RecordEnvelope{OpID: opID, Writer: node,
			Subject: usage.Subject{Kind: usage.KindSeat, Node: node, Day: day, Seat: "seat-1"}},
		Handle: "alice",
		Turns:  &usage.Turns{Count: int64(turns)},
	}
	body, err := rec.Encode()
	if err != nil {
		return statelog.Result{}, fmt.Errorf("encode the seat-day: %w", err)
	}
	env, err := usage.Domain{}.Envelope(body)
	if err != nil {
		return statelog.Result{}, fmt.Errorf("read the seat-day's envelope: %w", err)
	}
	return running.publisher.Publish(ctx, statelog.Request{
		Subject: env.Subject, Scope: env.Scope,
		OpID:    opID,
		Pattern: statelog.PatternAdditive,
		Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			stamped := rec
			stamped.Gen, stamped.Writer = stamp.Gen, stamp.Writer
			payload, err := stamped.Encode()
			return statelog.Decision{Payload: payload}, err
		},
	})
}

// A REANCHOR OF THE USAGE LOG LETS TODAY'S SPEND MOVE AGAIN.
//
// The usage applier's guard is a position: a seat-day moves only for a record
// above the version its row holds. A log rebuilt at the same generation counts
// from one again, so every later publish of a day the estate holds is dropped
// and today's spend silently freezes until the day turns over; the reanchor
// moves the domain to a generation every new record sits above. The domain
// keeps no generation RECORD (it claims no identity, so has no
// first-writer-wins to protect), so this case asserts that outcome rather than
// an audit row.
func TestAReanchorOfTheUsageLogLetsTodaysSpendMoveAgain(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	c := e.core.Load()
	s := c.log
	running := s.Domain(usage.Domain{}.Name())
	if running == nil {
		t.Fatal("the node runs no usage log")
	}
	day := time.Now().UTC().Format(time.DateOnly)
	turnsHeld := func(turns int) func() bool {
		return func() bool {
			return countRows(t, e, `SELECT COUNT(*) FROM usage_turns
				WHERE day = ? AND node = ? AND agent_id = ? AND turns = ?`,
				day, c.nodeID, "seat-1", turns) == 1
		}
	}

	publishTurns(t, running, c.nodeID, day, 1)
	waitUntil(t, 10*time.Second, "the first seat-day to apply", turnsHeld(1))

	rebuildLog(t, js, usage.Domain{}.Stream())
	s.publishPositions(t.Context())
	stream := usage.Domain{}.Stream().Name
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v — a recreated usage log no operator can "+
			"recover freezes today's spend on every node", err)
	}
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
	})
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	gen := plan.Generation
	waitUntil(t, 10*time.Second, "the usage applier to resume", func() bool {
		r := running.runner
		return r.StreamIdentity() == nil && r.Committed().Generation == gen
	})

	// THE SAME DAY, PUBLISHED AGAIN ON THE ADOPTED LOG, MOVES: its position
	// is in the new generation, above the row the old log left.
	if res := publishTurns(t, running, c.nodeID, day, 2); res.Position.Generation != gen {
		t.Fatalf("the seat-day after the reanchor landed in generation %d, want %d",
			res.Position.Generation, gen)
	}
	waitUntil(t, 10*time.Second, "the seat-day to move after the reanchor", turnsHeld(2))
}

// A REANCHOR OF THE USAGE LOG ENDS BY PUBLISHING EVERY DAY AGAIN.
//
// What a node published into the records a restored usage log lost is in its own rows alone, and a day unmoved after
// stays stale on every other node. Its reanchor is a rise in its generation, which every data node's publisher answers by
// republishing every day its event log holds (internal/usage's republish.go). The heartbeat hands the publisher each data
// node's generation off the positions register, this node's own off its runner, so its own reanchor is a rise at once; the
// relaunched applier wakes the publisher on its first drain. The publisher here ticks hourly, so only that wake can run the
// pass. Mutations, each red: this node's generation off its row, not its runner; no wake in the usage applier's drain; no
// heartbeat observation; a damaged peer's generation off the zeros in its row; a place that the log has to have a
// generation record for.
func TestAReanchorOfTheUsageLogEndsByPublishingEveryDayAgain(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	e, err := New(t.Context(), Options{Bootstrap: &b, Company: cfg, Backends: back,
		usageEvery: time.Hour})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	q, ok := back.Queue.(interface{ Conn() *nats.Conn })
	if !ok {
		t.Fatalf("the stream is %T, not the JetStream backend", back.Queue)
	}
	js, err := natsjs.New(q.Conn())
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	c := e.core.Load()
	s := c.log
	name := usage.Domain{}.Name()
	if s.usagePublisher.Load() == nil {
		t.Fatal("this data node armed no usage publisher for a reanchor to wake")
	}

	// A PEER'S GENERATION IS READ OFF ITS ROW.
	if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{
		NodeID: "node-peer", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{name: {Generation: 3, Seq: 1, AppliedThrough: 1,
			StreamCreatedAt: s.Domain(name).runner.KeyedTo()}},
	}); err != nil {
		t.Fatalf("publish the peer's row: %v", err)
	}
	s.publishPositions(t.Context())
	seen, read := s.usageGenerations()
	if !read || seen["node-peer"] != 3 || seen[c.nodeID] != 0 {
		t.Fatalf("the heartbeat hands the publisher %v (read %v), want the peer at 3 "+
			"and this node at 0", seen, read)
	}

	rebuildLog(t, js, usage.Domain{}.Stream())
	s.publishPositions(t.Context())
	stream := usage.Domain{}.Stream().Name
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
	})
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	want := usage.Generations{"node-peer": 3, c.nodeID: plan.Generation}.String()
	waitUntil(t, 20*time.Second, "the reanchor's pass over every day to be answered", func() bool {
		got, ok, err := e.backends.Store.UsageRepublished(t.Context())
		return err == nil && ok && got.Generations == want
	})

	// ITS ROW KEEPS THAT GENERATION ONCE THE ROWS CAN'T SAY WHERE THEY ARE, for a peer that goes by it, from the first
	// record on that it reads in it.
	publishTurns(t, s.Domain(name), c.nodeID, time.Now().UTC().Format(time.DateOnly), 1)
	var own coord.DomainPosition
	waitUntil(t, 20*time.Second, "this node's row to say that it read on in its new generation", func() bool {
		s.publishPositions(t.Context())
		row, _, err := e.backends.Fleet.PositionsOf(t.Context(), c.nodeID)
		own = row.Domains[name]
		return err == nil && own.Generation == plan.Generation && own.Stood.Seq > 0 && own.Stood.Generation == plan.Generation
	})
	s.observeUsageGenerations([]coord.NodePositions{{NodeID: "node-damaged", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{name: {Unplaced: true, Stood: own.Stood}}}})
	if seen, _ := s.usageGenerations(); seen["node-damaged"] != plan.Generation {
		t.Errorf("a peer that re-anchored its usage log and has a damaged row since is seen at %v, want generation %d: "+
			"with its rows back it would look like a rise, and every node would publish its days once more", seen, plan.Generation)
	}
}

// ONE DOMAIN'S LOOP HALTS AND RESUMES WITHOUT THE OTHERS.
//
// A reanchor moves one domain's checkpoint, whose only other writer is that
// domain's loop, so only that loop is ended for the transition: a batch it
// committed after the transition's transaction would write the old generation
// back, and halting the whole set would pause the node for one log.
func TestHaltingOneApplierLeavesTheOthersRunning(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	halted := s.Domain(worklet.Domain{}.Name())
	other := s.Domain(doclet.Domain{}.Name())

	if !s.haltApplier(halted.domain.Name()) {
		t.Fatal("halting a running loop reported that none was running")
	}
	if s.haltApplier(halted.domain.Name()) {
		t.Fatal("halting it again reported a loop still running")
	}
	stalled := barrierOn(t, halted)
	moved := barrierOn(t, other)
	waitUntil(t, 10*time.Second, "the other domain to apply", func() bool {
		return other.runner.Committed().Seq >= moved
	})
	// A LOOP THAT IS RUNNING APPLIES A BARRIER IN MILLISECONDS, so a second
	// with nothing applied is a loop that is not running.
	time.Sleep(time.Second)
	if got := halted.runner.Committed().Seq; got >= stalled {
		t.Fatalf("the halted domain applied through %d, past the %d appended "+
			"while it was halted — its loop never stopped", got, stalled)
	}

	s.resumeApplier(t.Context(), halted.domain.Name())
	waitUntil(t, 10*time.Second, "the halted domain to resume", func() bool {
		return halted.runner.Committed().Seq >= stalled
	})
}

// A REFUSED REANCHOR LEAVES THE DOMAIN SERVING, as promptly as before it.
//
// The transition halts the domain's loop before it reads anything, so a
// refusal — a mistyped confirmation is the common one — has to put the loop
// back: not merely start it, but start it on a consumer with no pull left
// pending from the fetch the halt ended, or the next record goes to a reader
// that is gone and the domain waits out the acknowledgement window for it.
func TestARefusedReanchorLeavesTheDomainServing(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	_, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: worklet.Domain{}.Stream().Name, Confirm: "2020-01-01T00:00:00Z",
		By: reanchorOperator,
	})
	if !errors.Is(err, statelog.ErrReanchorRefused) {
		t.Fatalf("a reanchor confirming the wrong instant = %v, want a refusal", err)
	}
	// The publisher's budget is the claim: [mustEvict] would sit out that window.
	res, err := e.native.Load().writer.EvictNode(t.Context(), "op-after-refusal", "node-x")
	if err != nil || res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("a write after a refused reanchor: %+v, %v — the domain's loop "+
			"was not put back as it was", res, err)
	}
}

// ---- helpers -------------------------------------------------------- //

// appendEviction puts one tracker eviction record straight onto the domain's
// live log — around this node's own publisher, which refuses while the log is
// not the one its rows are keyed to — and answers the sequence it landed at.
func appendEviction(t *testing.T, running *runningLog, opID, node string) uint64 {
	t.Helper()
	return appendEvictionAs(t, running, opID, node, 0, "")
}

// appendReadmission appends the record that takes node's eviction back.
func appendReadmission(t *testing.T, running *runningLog, opID, node string) uint64 {
	t.Helper()
	return appendStanding(t, running, opID, 0, "", worklet.Eviction{NodeID: node, Readmitted: true})
}

// appendEvictionOf is [appendEviction] saying where the register has node, as the engine's
// own record does; the others say it has no row.
func appendEvictionOf(t *testing.T, s *stateLog, running *runningLog, opID, node string) uint64 {
	t.Helper()
	stands, err := s.standsOn(running.domain)(t.Context(), node)
	if err != nil {
		t.Fatalf("read where %s stands: %v", node, err)
	}
	return appendStanding(t, running, opID, 0, "", worklet.Eviction{NodeID: node, Stands: &stands})
}

// appendEvictionAs is [appendEviction] as a named writer standing in a given
// generation publishes it: the two stamps a peer's record carries.
func appendEvictionAs(t *testing.T, running *runningLog, opID, node string,
	gen uint32, writer string) uint64 {

	t.Helper()
	return appendStanding(t, running, opID, gen, writer, worklet.Eviction{NodeID: node, Stands: &statelog.PeerStands{}})
}

// appendStanding appends one record on a node's standing, an eviction or a readmission.
func appendStanding(t *testing.T, running *runningLog, opID string, gen uint32, writer string,
	standing worklet.Eviction) uint64 {

	t.Helper()
	subject := worklet.EvictionSubject(standing.NodeID)
	standing.EvictedBy, standing.EvictedAt = "ops-1", time.Now().UTC()
	body, err := json.Marshal(standing)
	if err != nil {
		t.Fatalf("encode the standing: %v", err)
	}
	record, err := worklet.MutationRecord{
		RecordEnvelope: worklet.RecordEnvelope{
			OpID: opID, Subject: subject,
			Op: worklet.OpEviction, CreatedAt: time.Now().UTC(),
			Scope: worklet.ScopeSet{Subject: true}, Gen: gen, Writer: writer,
		},
		Mutation: body, Actor: "ops-1", ActorKind: worklet.AuthorOperator,
		OperatorID: "ops-1",
	}.Encode()
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	spec := running.spec
	wire := statelog.Subject{Kind: string(subject.Kind), ID: subject.ID}
	seq, _, err := running.log.Append(t.Context(), spec.SubjectPrefix+"."+wire.String(),
		opID, nil, running.signer.Seal(record))
	if err != nil {
		t.Fatalf("append the standing of %s: %v", standing.NodeID, err)
	}
	return seq
}

// cursorRow is one domain's checkpoint row, whole.
type cursorRow struct {
	at      statelog.Position
	created time.Time
}

func readCursorRow(t *testing.T, e *Engine, domain string) cursorRow {
	t.Helper()
	stream := e.core.Load().log.Domain(domain).spec.Name
	at, created, _, err := statelog.CursorFor(t.Context(), e.backends.Store.Replicated(), stream)
	if err != nil {
		t.Fatalf("read %s's checkpoint: %v", domain, err)
	}
	return cursorRow{at: at, created: created}
}

// notReanchored fails the test where a domain's checkpoint moved the way only a
// reanchor moves one: into another GENERATION, onto another stream, keyed to a
// stream other than before (or, where keyed to none, other than the domain's
// own live log), BACKWARDS, or forward across any record but a FRAMEWORK one
// ([statelog.FrameworkScope]: a barrier, a trimmed record), which writes no row.
//
// THE SEQUENCE IS NOT HELD EQUAL: a running log's checkpoint advances on
// records no test writes, as the object collector's pin appends a barrier to
// every log a declared table names objects on (the tracker's, the code log's
// code_packs) and the trim and other linearizable reads append their own. A
// reanchor writes a generation and its keyed instant ([statelog.Reanchor]), so
// those are held exactly and the sequence only forward within a generation.
func notReanchored(t *testing.T, e *Engine, domain string, before cursorRow, during string) {
	t.Helper()
	got := readCursorRow(t, e, domain)
	running := e.core.Load().log.Domain(domain)
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read %s's log: %v", domain, err)
	}
	switch {
	case got.at.Generation != before.at.Generation:
		t.Errorf("%s's checkpoint moved from generation %d to %d during %s",
			domain, before.at.Generation, got.at.Generation, during)
	case got.at.Seq < before.at.Seq:
		t.Errorf("%s's checkpoint went back from %s to %s during %s", domain,
			before.at, got.at, during)
	case before.at.Stream != "" && got.at.Stream != before.at.Stream:
		t.Errorf("%s's checkpoint named stream %q and now names %q, after %s",
			domain, before.at.Stream, got.at.Stream, during)
	case !before.created.IsZero() &&
		statelog.IdentityOf(before.created, got.created, true) != statelog.StreamSame:
		t.Errorf("%s's checkpoint was keyed to the stream created at %s and is now "+
			"keyed to %s, after %s", domain, before.created, got.created, during)
	case !got.created.IsZero() &&
		statelog.IdentityOf(got.created, stats.CreatedAt, true) != statelog.StreamSame:
		t.Errorf("%s's checkpoint is keyed to the stream created at %s, and its own "+
			"log was created at %s, after %s", domain, got.created,
			stats.CreatedAt, during)
	}
	for seq := before.at.Seq + 1; seq <= got.at.Seq; seq++ {
		subject, payload, _, ok, err := statelog.VerifiedLog{Log: running.log,
			Verifier: running.verifier}.At(t.Context(), seq)
		if err != nil || !ok {
			t.Errorf("%s's record %d, applied since the checkpoint was read, cannot be "+
				"read back (found %v): %v", domain, seq, ok, err)
			continue
		}
		env, err := running.domain.Envelope(payload)
		if err != nil {
			t.Errorf("%s's record %d on %s does not decode: %v", domain, seq, subject, err)
			continue
		}
		if !slices.Equal(env.Scope.Paths, []string{statelog.FrameworkScope}) && !takenOfItsOwn(domain, env) {
			t.Errorf("%s's checkpoint moved across record %d, a %q on %s — not a "+
				"framework record, so something wrote the log during %s",
				domain, seq, env.Kind, subject, during)
		}
	}
}

// takenOfItsOwn reports a record a log takes on a booting node whatever a
// reanchor does: every alarm the node raises is kept as an episode on the
// Advisor's log ([advisordomain.KindAlarm]), and so is each minute of its machine
// ([advisordomain.KindMachines]), writes no reanchor of another log makes.
func takenOfItsOwn(domain string, env statelog.Envelope) bool {
	own := []string{string(advisordomain.KindAlarm), string(advisordomain.KindMachines)}
	return domain == (advisordomain.Domain{}).Name() && slices.Contains(own, env.Kind)
}

// testActivation is the activation an internal test's direct container writes
// are stamped with. Any non-zero instant: what these cases are about is not the
// chart, and the containers they write start at none.
var testActivation = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

// reanchorOperator is who runs a reanchor in these cases: the author, the kind
// of party and the credential every generation record carries.
var reanchorOperator = iam.Actor{Name: "ops-1", Kind: iam.ActorOperator, OperatorID: "ops-1"}

func countRows(t *testing.T, e *Engine, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.backends.Store.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), query, args...).Scan(&n)
	}); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// bootNode starts one engine over a bootstrap, closing it with the test.
func bootNode(t *testing.T, b *config.Bootstrap, cfg *config.Company) (*Engine, *Backends) {
	t.Helper()
	return bootNodeWith(t, b, cfg, func(*Backends) {})
}

// firstOfGeneration is a register that keeps the first position row naming
// generation of domain, which the next heartbeat replaces.
type firstOfGeneration struct {
	fleetRegister
	domain     string
	generation uint32
	row        atomic.Pointer[coord.NodePositions]
}

func (f *firstOfGeneration) PutPositions(ctx context.Context, row coord.NodePositions) error {
	if row.Domains[f.domain].Generation == f.generation {
		f.row.CompareAndSwap(nil, &row)
	}
	return f.fleetRegister.PutPositions(ctx, row)
}

// bootNodeWith is [bootNode] over backends adjust has wrapped.
func bootNodeWith(t *testing.T, b *config.Bootstrap, cfg *config.Company,
	adjust func(*Backends)) (*Engine, *Backends) {

	t.Helper()
	keepsStandIns(b)
	back, err := OpenBackends(t.Context(), b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	if !clusteredStream(b) {
		standInsLeave(t, back.Coord)
	}
	adjust(back)
	e, err := New(t.Context(), Options{Bootstrap: b, Company: cfg, Backends: back})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	return e, back
}

// adoptsAtBoot is [bootNodeWith] for a node that has to take the snapshot offered, and
// returns once it has. A boot waits one [statelog.OfferWindow] for an offer, which a busy
// machine can outlast, and without one the node comes up on the rows it has and asks again
// as it runs: a case that looks as the boot returns meets those rows.
func adoptsAtBoot(t *testing.T, b *config.Bootstrap, cfg *config.Company, offered func(*Backends)) (*Engine, *Backends) {
	t.Helper()
	var before int
	e, back := bootNodeWith(t, b, cfg, func(back *Backends) {
		before = adoptions(t, back)
		offered(back)
	})
	adoptsAfter(t, e, before)
	return e, back
}

// adoptions is how many snapshots a node has installed, by its own record.
func adoptions(t *testing.T, back *Backends) (n int) {
	t.Helper()
	if err := back.Store.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(),
			`SELECT COUNT(*) FROM statelog_adoption WHERE completed_at IS NOT NULL`).Scan(&n)
	}); err != nil {
		t.Fatalf("read what the node adopted: %v", err)
	}
	return n
}

// adoptsAfter returns once e, a beat at a time, has installed one more snapshot than before.
func adoptsAfter(t *testing.T, e *Engine, before int) {
	t.Helper()
	s := e.core.Load().log
	defer func() {
		if t.Failed() {
			t.Logf("%s: %s", s.nodeID, howItJoined(t, e))
		}
	}()
	installed := func() bool {
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		return !s.rejoining && adoptions(t, e.backends) > before
	}
	waitUntil(t, 60*time.Second, s.nodeID+" to adopt the snapshot on offer", func() bool {
		if installed() {
			return true
		}
		s.publishPositions(t.Context())
		return false
	})
}

// jetStreamOn is a JetStream handle on a node's own embedded broker.
func jetStreamOn(t *testing.T, back *Backends) natsjs.JetStream {
	t.Helper()
	q, ok := back.Queue.(interface{ Conn() *nats.Conn })
	if !ok {
		t.Fatalf("the stream is %T, not the JetStream backend", back.Queue)
	}
	js, err := natsjs.New(q.Conn())
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return js
}

// TWO NODES CANNOT OPEN ONE GENERATION.
//
// A peer that re-anchored the same rebuilt log a moment earlier, before its
// position row said so (leaving this node's guard nothing to refuse on), has
// its generation record on the subject this node's append contends for. The
// append loses, and the taken subject must not read as this node's own earlier
// attempt: through the real log, the record that landed is read back, the peer
// named, and nothing moves.
func TestTwoNodesCannotOpenOneGeneration(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	spec := running.spec
	mustEvict(t, e, "a write before the rebuild", "op-before", "node-x")
	own := running.runner.Committed()
	rebuildLog(t, js, spec)
	s.publishPositions(t.Context())
	view, err := e.ReanchorStatus(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}

	// THE PEER'S OPENING, on the subject this node's reanchor contends for.
	rec, _, err := worklet.GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{
		Generation: own.Generation + 1, Case: statelog.ReanchorRecreated,
		Inputs: statelog.ReanchorInputs{Stream: spec.Name, StreamCreatedAt: view.CreatedAt},
		By:     "ops-2", Writer: "node-b", At: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the peer's generation record: %v", err)
	}
	zero := uint64(0)
	if _, _, err := running.log.Append(t.Context(), spec.SubjectPrefix+"."+rec.Subject.String(),
		rec.OpID, &zero, running.signer.Seal(rec.Payload)); err != nil {
		t.Fatalf("land the peer's generation record: %v", err)
	}

	_, err = e.Reanchor(t.Context(), ReanchorRequest{
		Stream: spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt),
		By: reanchorOperator, Force: true,
	})
	if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), "node-b") {
		t.Fatalf("a forced reanchor onto the generation node-b opened = %v, want a "+
			"refusal naming node-b", err)
	}
	if row := readCursorRow(t, e, running.domain.Name()); row.at.Generation != own.Generation {
		t.Fatalf("the checkpoint moved to generation %d over node-b's opening of it",
			row.at.Generation)
	}
	if err := running.runner.StreamIdentity(); !errors.Is(err, statelog.ErrStreamRecreated) {
		t.Fatalf("after the refusal the tracker's identity is %v, want the rebuild "+
			"still — the runner was re-keyed over another node's generation", err)
	}
}

// TestOnlyAPeerAtALaterGenerationHasReanchoredTheStream: ONE DEFINITION, as the
// permission check counts these and the refusal names them; disagreeing, a
// reanchor would refuse naming nobody, or permit while naming someone.
func TestOnlyAPeerAtALaterGenerationHasReanchoredTheStream(t *testing.T) {
	t.Parallel()
	rows := []coord.NodePositions{
		{NodeID: "self", Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: 4, AppliedThrough: 900},
		}},
		// A PEER STILL AT THIS NODE'S GENERATION is on the stream this
		// node's rows came from, however much it applied, and is the
		// most-caught-up rule's to weigh, never a refusal: counted here,
		// every peer on a lost stream would refuse every reanchor.
		{NodeID: "on-the-lost-stream", Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: 3, AppliedThrough: 900},
		}},
		{NodeID: "behind-a-reanchor", Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: 2, AppliedThrough: 900},
		}},
		// A PEER THAT HAS ALREADY RE-ANCHORED this stream holds the fleet's
		// history in that generation, whatever it has applied since.
		{NodeID: "already-reanchored", Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: 4, AppliedThrough: 12},
		}},
		{NodeID: "reanchored-onto-an-empty-log", Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: 4, AppliedThrough: 0},
		}},
		{NodeID: "runs-another-domain", Domains: map[string]coord.DomainPosition{
			"usage": {Generation: 9, AppliedThrough: 900},
		}},
	}
	got, _ := reanchoredPeers(rows, "tracker", pastRows{own: 3}, nil, "self", nil)
	want := []string{"already-reanchored", "reanchored-onto-an-empty-log"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("re-anchored peers = %v, want exactly %v: this node is not its own "+
			"peer, a peer at this node's generation or an earlier one has not "+
			"re-anchored the stream, and one at a LATER generation has — a second "+
			"independent reanchor would keep a different prefix under the same "+
			"number", got, want)
	}
}

// ON A LOG BUILT AGAIN THE NUMBERS START AGAIN. A peer at 1 of the new stream is past rows
// that stood at 3 of the old one, and so is one whose opener the log holds. A node that
// came up on the new stream with no rows re-anchored nothing, and one at 1 of the old
// stream isn't past them either. An evicted peer counts as neither.
//
// Mutations: compare the new stream's numbers with the rows' own; count a node at 0; take
// a peer on the old stream for one on the new; leave out who only opened; count an evicted.
func TestOnALogBuiltAgainAnyOfItsNumbersIsPastTheRows(t *testing.T) {
	t.Parallel()
	old := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	anew := old.Add(time.Hour)
	row := func(node string, gen uint32, stream time.Time) coord.NodePositions {
		return coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: gen, StreamCreatedAt: stream}}}
	}
	rows := []coord.NodePositions{row("self", 3, old), row("on-the-new", 1, anew), row("fresh", 0, anew),
		row("below-on-the-old", 1, old), row("above-on-the-old", 4, old), row("evicted", 1, anew)}
	openers := map[uint32]string{1: "opened-alone", 2: "self", 3: "evicted"}
	past := pastOf(3, old, anew)
	if past.after() != 0 {
		t.Errorf("its openers are read after %d, want all of them", past.after())
	}
	got, further := reanchoredPeers(rows, "tracker", past, openers, "self", map[string]bool{"evicted": true})
	if want := []string{"on-the-new", "opened-alone"}; !slices.Equal(got, want) {
		t.Errorf("over a rebuilt log the peers past these rows are %v, want %v", got, want)
	}
	if want := []statelog.FurtherPeer{{Node: "above-on-the-old"}}; !slices.Equal(further, want) {
		t.Errorf("further on the deleted log are %v, want %v", further, want)
	}
	if same := pastOf(3, old, old); same.after() != 3 || same.passed(rows[1].Domains["tracker"]) {
		t.Errorf("over the stream the rows came from a peer at 1 is past rows at 3, or its openers read after %d", same.after())
	}
	// FROM ROWS ON THE NEW STREAM a higher number of the deleted one is past nothing.
	// Mutation: compare the numbers whatever the stream.
	got, further = reanchoredPeers(append(rows, row("later-on-the-new", 2, anew)), "tracker", pastOf(1, anew, anew), nil, "self", nil)
	if want := []string{"later-on-the-new"}; !slices.Equal(got, want) || len(further) != 0 {
		t.Errorf("past rows at 1 of the new stream are %v, want %v", got, want)
	}
}

// A NODE THAT CAN'T SAY WHERE ITS ROWS ARE IS WEIGHED BY WHERE IT LAST STOOD, as if its row still read: who is past these rows, by which
// number, on which log, whether an eviction still names its place, and what its rows may hold.
//
// Mutations: go by the zeros on its row in any of them; leave out that it can't say.
func TestAPeerThatCantSayWhereItIsIsWeighedByWhereItLastStood(t *testing.T) {
	t.Parallel()
	old := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	live, domain := old.Add(time.Hour), worklet.Domain{}
	rowsOf := func(at coord.DomainPosition) []coord.NodePositions {
		return []coord.NodePositions{{NodeID: "peer", Domains: map[string]coord.DomainPosition{domain.Name(): at}}}
	}
	for name, stood := range map[string]coord.StoodIn{
		"past these rows": {StreamCreatedAt: live, Generation: 4, Seq: 9, StoredAt: live}, "level with them": {StreamCreatedAt: live, Generation: 3, Seq: 9, StoredAt: live},
		"on a deleted log": {StreamCreatedAt: old, Generation: 4, Seq: 9, StoredAt: old}} {
		read := coord.DomainPosition{Generation: stood.Generation, Seq: stood.Seq, StreamCreatedAt: stood.StreamCreatedAt, CheckpointStoredAt: stood.StoredAt, Stood: stood}
		damaged := coord.DomainPosition{Unplaced: true, Stood: stood}
		for of, past := range map[string]pastRows{"on the live log": pastOf(3, live, live), "on the deleted one": pastOf(3, old, live)} {
			if past.passed(damaged) != past.passed(read) || past.overtakenBy(damaged) != past.overtakenBy(read) {
				t.Errorf("%s, over rows %s: it's past them by its number: %v, and as a peer: %v; want %v and %v, as before its damage", name, of,
					past.passed(damaged), past.overtakenBy(damaged), past.passed(read), past.overtakenBy(read))
			}
			got, further := reanchoredPeers(rowsOf(damaged), domain.Name(), past, nil, "self", nil)
			want, wantFurther := reanchoredPeers(rowsOf(read), domain.Name(), past, nil, "self", nil)
			if !slices.Equal(got, want) || !slices.Equal(further, wantFurther) {
				t.Errorf("%s, over rows %s: the peers past them are %v and %v, want %v and %v", name, of, got, further, want, wantFurther)
			}
		}
		passed := func(at coord.DomainPosition) statelog.ReanchorInputs {
			in := statelog.ReanchorInputs{StreamCreatedAt: live, ReanchoredPeers: []string{"peer"}}
			if err := passedAt(t.Context(), &in, rowsOf(at), domain.Name(), nil, nil); err != nil {
				t.Fatal(err)
			}
			return in
		}
		if got, want := passed(damaged), passed(read); got.PassedAt != want.PassedAt || !slices.Equal(got.Passed, want.Passed) {
			t.Errorf("%s: it passed these rows at %d with %+v, want %d with %+v", name, got.PassedAt, got.Passed, want.PassedAt, want.Passed)
		}
		if at := standingIn(rowsOf(damaged)[0], domain); !at.Same(standingIn(rowsOf(read)[0], domain)) || !at.LastRead {
			t.Errorf("%s: it stands at %+v, want its last place, as what it had last read", name, at)
		}
		weighed := func(at coord.DomainPosition) statelog.PeerStanding {
			return standingPeers(rowsOf(at), domain.Name(), "self", live, func(coord.NodePositions) bool { return true }, nil, nil)[0]
		}
		if got, want := weighed(damaged), weighed(read); !got.Unplaced || got.GivenUp != want.GivenUp || got.Live != want.Live {
			t.Errorf("%s: its rows are weighed as %+v, want them where they last stood, as %+v, and that it can't say", name, got, want)
		}
	}
}

// NOR DOES ITS DAMAGE CHANGE WHAT A REANCHOR TAKES FROM THE GENERATION IT STOOD IN: that it was seen there, that evicting it gave that
// generation up, that it was gone past by its eviction, and that it opened one above these rows.
//
// Mutations: go by the zeros on its row in each of them.
func TestTheGenerationADamagedPeerStoodInCountsForAReanchor(t *testing.T) {
	t.Parallel()
	e, _, _ := engineWithRecords(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	name, own := running.domain.Name(), statelog.Checkpoint{At: running.runner.Committed(), KeyedTo: running.runner.KeyedTo()}
	live, next := running.runner.StreamCreatedAt(), own.At.Generation+1
	stood := coord.StoodIn{StreamCreatedAt: live, Generation: next, Seq: own.At.Seq + 1, StoredAt: time.Now().UTC()}
	past, gone := pastOf(own.At.Generation, own.KeyedTo, live), map[string]bool{"peer": true}
	for of, at := range map[string]coord.DomainPosition{"whose rows read": {StreamCreatedAt: live, Generation: next, Seq: stood.Seq, CheckpointStoredAt: stood.StoredAt,
		Stood: stood}, "that is damaged": {Unplaced: true, Stood: stood}} {
		rows := []coord.NodePositions{{NodeID: "peer", At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{name: at}}}
		for what, ok := range map[string]func() (any, bool){
			"is seen in its generation": func() (any, bool) {
				seen := stoodIn(rows, name, next, live)
				return seen, slices.Equal(seen, []string{"peer"}) && len(stoodIn(rows, name, 0, live)) == 0
			},
			"gives it up once evicted": func() (any, bool) {
				in := statelog.ReanchorInputs{Generation: own.At.Generation}
				abandonsStood(&in, rows, name, past, nil, gone)
				return in.Abandoned, in.Abandoned == next
			},
			"is gone past by its eviction": func() (any, bool) {
				var in statelog.ReanchorInputs
				err := s.weighEvictions(t.Context(), running, &in, rows, past, nil, gone)
				return in.GonePeers, err == nil && slices.Equal(in.GonePeers, []string{"peer"})
			},
			"stands above these rows": func() (any, bool) {
				out, err := s.reanchorersOf(t.Context(), running, own, rows, live, nil)
				at, there := out["peer"]
				return fmt.Sprintf("%+v (%v)", out, err), err == nil && there && !at.level && !at.deleted
			},
		} {
			if got, right := ok(); !right {
				t.Errorf("a peer %s %s: no, %v", of, what, got)
			}
		}
	}
}

// OF TWO DELETED STREAMS THE LATER ONE'S ROWS ARE FURTHER, whatever their numbers, which
// start again on each; and whichever of two nodes asks, both name the same one, or each
// would send an operator to the other. At 0 a node re-anchored nothing. The furthest is
// named first, and one whose next number is none above the rows' own says so.
//
// Mutations: compare the numbers across the streams; let 0 on the later stream be further;
// name them in node order; leave the level out.
func TestOfTwoDeletedLogsTheRowsOfTheLaterAreFurther(t *testing.T) {
	t.Parallel()
	first := time.Date(2031, 4, 1, 0, 0, 0, 0, time.UTC)
	second, third, live := first.Add(24*time.Hour), first.Add(48*time.Hour), first.Add(72*time.Hour)
	type rows struct {
		gen uint32
		of  time.Time
	}
	row := func(node string, r rows) coord.NodePositions {
		return coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: r.gen, StreamCreatedAt: r.of}}}
	}
	ask := func(self string, own rows, all ...coord.NodePositions) []statelog.FurtherPeer {
		passed, further := reanchoredPeers(all, "tracker", pastOf(own.gen, own.of, live), nil, self, nil)
		if len(passed) != 0 {
			t.Errorf("asked on %s, %v re-anchored the live log, want nobody", self, passed)
		}
		return further
	}
	for name, tc := range map[string]struct {
		a, b  rows
		level bool // of whichever is further, as the other reads it
		none  bool
	}{
		"b higher on the earlier": {a: rows{1, second}, b: rows{3, first}, level: true},
		"b level on the earlier":  {a: rows{3, second}, b: rows{3, first}},
		"b lower on the same":     {a: rows{2, first}, b: rows{1, first}},
		"b at 0 of the later":     {a: rows{1, first}, b: rows{0, second}},
		"b at 0 of the earlier":   {a: rows{1, second}, b: rows{0, first}},
		"b states no stream":      {a: rows{2, first}, b: rows{1, time.Time{}}},
		"both at 0":               {a: rows{0, second}, b: rows{0, first}, none: true},
	} {
		both := []coord.NodePositions{row("a", tc.a), row("b", tc.b)}
		if got := ask("a", tc.a, both...); len(got) != 0 {
			t.Errorf("%s: a is sent to %v, want a's rows to go on", name, got)
		}
		want := []statelog.FurtherPeer{{Node: "a", Level: tc.level}}
		if tc.none {
			want = nil
		}
		if got := ask("b", tc.b, both...); !slices.Equal(got, want) {
			t.Errorf("%s: b is sent to %v, want %v", name, got, want)
		}
	}
	got := ask("self", rows{2, first}, row("a", rows{5, first}), row("b", rows{1, third}), row("c", rows{4, second}),
		row("d", rows{2, third}))
	want := []statelog.FurtherPeer{{Node: "d"}, {Node: "b", Level: true}, {Node: "c"}, {Node: "a"}}
	if !slices.Equal(got, want) {
		t.Errorf("of four further peers it names %v, want the furthest first: %v", got, want)
	}
}
