package usage_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// putBackNow is the instant every case here is at, on the day [wholeRecords] is of.
var putBackNow = time.Date(2026, 9, 23, 17, 0, 0, 0, santiago)

// openUsageLog is a broker of one member with an empty usage log on it.
func openUsageLog(t *testing.T) (*js.Queue, *js.DomainLog) {
	t.Helper()
	q, err := js.Open(t.Context(), js.Config{StoreDir: brokertest.TempDir(t), StoreMaxBytes: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("open a broker: %v", err)
	}
	t.Cleanup(func() {
		if err := q.Stop(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("stop the broker: %v", err)
		}
	})
	spec := usage.Domain{}.Stream()
	if err := q.EnsureDomainStream(t.Context(), js.DomainStream{
		Name: spec.Name, Subjects: spec.Subjects, MaxBytes: 16 << 20, MaxMessageBytes: spec.MaxAppendBytes(),
		MaxPerSubject: spec.MaxPerSubject, MaxAge: spec.MaxAge, Duplicates: spec.Duplicates,
	}); err != nil {
		t.Fatalf("provision the log: %v", err)
	}
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	return q, log
}

// restoredRows is a node's store on a log that lost everything it was applied from: the
// records are its rows' at generation 1, from sequence first, and its checkpoint opened
// generation 2 before the log's first record.
func restoredRows(t *testing.T, log *js.DomainLog, first uint64, records ...usage.Record) *store.DB {
	t.Helper()
	db := openStore(t)
	for i, rec := range records {
		if err := applyRecord(t.Context(), db, recordAt(t, rec, first+uint64(i))); err != nil {
			t.Fatalf("apply %s: %v", rec.Subject, err)
		}
	}
	reanchorRows(t, db, log, 2)
	return db
}

// reanchorRows opens generation on db's rows, before the log's first record.
func reanchorRows(t *testing.T, db *store.DB, log *js.DomainLog, generation uint32) {
	t.Helper()
	stats, err := log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, updated_at)
			VALUES (?1, ?2, 0, ?3, ?3)
			ON CONFLICT (stream) DO UPDATE SET generation = ?2, seq = 0, stored_at = 0, stream_created_at = ?3`,
			usage.Domain{}.Stream().Name, generation, store.EncodeTime(stats.CreatedAt.UTC()))
		return err
	}); err != nil {
		t.Fatalf("open generation %d: %v", generation, err)
	}
}

// reanchored is the fleet's generations once every node opened its second.
func reanchored() (usage.Generations, bool) {
	return usage.Generations{"node-a": 2, "node-b": 2, "node-c": 2}, true
}

// settlePutBack flushes n until it keeps nothing for the log.
func settlePutBack(t *testing.T, n *fleetNode) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err := n.publisher.Flush(t.Context()); err != nil {
			t.Fatalf("%s: flush: %v", n.id, err)
		}
		left := owedOf(t, n.db)
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) { //fixedwait:measure the poll's own deadline: what the node still keeps decides
			t.Fatalf("%s still keeps %v for the log", n.id, left)
		}
	}
}

// reachEnd waits until every node applied the log's last record, and answers its sequence.
func reachEnd(t *testing.T, log *js.DomainLog, nodes ...*fleetNode) uint64 {
	t.Helper()
	_, last, err := log.Bounds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		at := n.runner.Committed()
		at.Seq = last
		if err := n.runner.WaitReached(t.Context(), at); err != nil {
			t.Fatalf("%s: reach %s: %v", n.id, at, err)
		}
	}
	return last
}

// turnsOf is what a node's rows hold of [goneDay].
func turnsOf(t *testing.T, db *store.DB, s usage.Subject) (turns, failed int64) {
	t.Helper()
	rec, held, err := usage.Applied(t.Context(), db.Replicated().Reader(), s)
	if err != nil {
		t.Fatal(err)
	}
	if !held {
		return 0, 0
	}
	return rec.Turns.Count, rec.Turns.Failed
}

// onUsageLog reports whether the log holds a record of an object.
func onUsageLog(t *testing.T, log *js.DomainLog, s usage.Subject) bool {
	t.Helper()
	_, found, err := log.LastSeq(t.Context(), topics.LogSubject(topics.UsageLogPrefix, string(s.Kind), s.ID()))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// WHAT THE LOG LOST IS ON IT AGAIN, whole and of every kind, for a node that never held
// it, though the node whose day it is will not publish it.
//
// Mutations: save nothing before the applier runs; put back this node's own days alone;
// leave one kind out of the tables a save lists; and the peer lacks a day.
func TestADayTheLogLostReachesANodeThatNeverHeldIt(t *testing.T) {
	t.Parallel()
	q, log := openUsageLog(t)
	db := restoredRows(t, log, 1000, wholeRecords()...)
	holder := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{db: db, generations: reanchored})
	peer := joinFleet(t, q, "node-b", putBackNow)
	settlePutBack(t, holder)
	last := reachEnd(t, log, holder, peer)
	if want := uint64(len(wholeRecords())); last != want {
		t.Errorf("the log took %d records for %d days", last, want)
	}
	held, there := dump(t, holder.db), dump(t, peer.db)
	for table, rows := range held {
		if !slices.Equal(rows, there[table]) {
			t.Errorf("%s:\n  the node that held it %v\n  its peer %v", table, rows, there[table])
		}
	}
}

// NODES THAT HOLD ONE HISTORY WRITE IT ONCE BETWEEN THEM, at the same moment included:
// each looks at the log's last record of a day before it sends, and one that lost the
// race finds the day there.
//
// Each read the fleet's generations at another moment, so their operation ids differ and
// the broker drops none of their records as a repeat.
//
// Mutation: send without looking at the log's last record, and the log takes a day more
// than once.
func TestThreeNodesPutOneHistoryBackOnce(t *testing.T) {
	t.Parallel()
	q, log := openUsageLog(t)
	var nodes []*fleetNode
	for _, id := range []string{"node-a", "node-b", "node-c"} {
		db := restoredRows(t, log, 1000, wholeRecords()...)
		nodes = append(nodes, joinFleetWith(t, q, id, putBackNow, fleetSeams{db: db,
			generations: func() (usage.Generations, bool) { return usage.Generations{id: 2}, true }}))
	}
	var all sync.WaitGroup
	for _, n := range nodes {
		all.Go(func() { _ = n.publisher.Flush(t.Context()) })
	}
	all.Wait()
	for _, n := range nodes {
		settlePutBack(t, n)
	}
	if last, want := reachEnd(t, log, nodes...), uint64(len(wholeRecords())); last != want {
		t.Errorf("three nodes sent %d records for a history of %d", last, want)
	}
}

// A DAY A PEER PUTS BACK BESIDE THIS NODE'S LOOK AT THE LOG is found, not sent again,
// whether its record is applied here just before the look or just after.
//
// Mutations: read the log before the rows, and the one applied after is sent twice; take
// the rows the join was made over as standing, and it is too.
func TestADayAPeerPutsBackBesideTheLookIsNotSentAgain(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]bool{"applied before the look": false, "applied after it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openUsageLog(t)
			join := func(id string, with fleetSeams) *fleetNode {
				// Each its own generations, so the broker drops neither's as a repeat.
				with.generations = func() (usage.Generations, bool) { return usage.Generations{id: 2}, true }
				with.db = restoredRows(t, log, 1000, goneDay(9, 0))
				return joinFleetWith(t, q, id, putBackNow, with)
			}
			peer := join("node-b", fleetSeams{})
			var n *fleetNode
			looked := false
			n = join("node-a", fleetSeams{records: func(r logRecords) usage.Records {
				return lookedAt{r, goneDay(0, 0).Subject, late, func() {
					if looked {
						return
					}
					looked = true
					settlePutBack(t, peer)
					reachEnd(t, log, n)
				}}
			}})
			settlePutBack(t, n)
			if !looked {
				t.Fatal("the premise: the node never looked at the log's last record of the day")
			}
			if last := reachEnd(t, log, n, peer); last != 1 {
				t.Errorf("two nodes sent %d records of one day", last)
			}
		})
	}
}

// lookedAt runs beside each look at the log's last record of one object: before it, or late,
// once it answered.
type lookedAt struct {
	usage.Records
	about  usage.Subject
	late   bool
	beside func()
}

func (l lookedAt) LastSeq(ctx context.Context, subject string) (uint64, bool, error) {
	if subject != topics.LogSubject(topics.UsageLogPrefix, string(l.about.Kind), l.about.ID()) {
		return l.Records.LastSeq(ctx, subject)
	}
	if !l.late {
		l.beside()
		return l.Records.LastSeq(ctx, subject)
	}
	seq, found, err := l.Records.LastSeq(ctx, subject)
	l.beside()
	return seq, found, err
}

// A DAY ITS OWNER HAS PUBLISHED AGAIN is found, not sent: its record gives an instant more
// finely than any row keeps it, so what a peer kept off its rows is a little older.
//
// Mutation: compare the log's last record with the rows alone, and it is replaced by the
// coarser one.
func TestADayItsOwnerPublishedAgainIsNotSentTwice(t *testing.T) {
	t.Parallel()
	q, log := openUsageLog(t)
	day := goneDay(9, 0)
	day.Tools = []usage.ToolCalls{{Server: "github", Tool: "a", Calls: 1, LastAt: putBackNow.Add(-time.Hour + time.Nanosecond)}}
	owner := joinFleet(t, q, "node-c", putBackNow)
	putRecord(t, owner, day)
	was := reachEnd(t, log, owner)
	holder := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{generations: reanchored,
		db: restoredRows(t, log, 1000, day)})
	settlePutBack(t, holder)
	if last := reachEnd(t, log, holder); last != was {
		t.Errorf("the log took %d more record(s) of a day it holds", last-was)
	}
}

// TWO NODES THAT KEEP ONE DAY WITH DIFFERENT FIGURES END AT THE LARGER OF EACH, whichever
// puts it back first, and so does a node that held neither.
//
// Mutation: send what is kept without joining the log's last record, and the second one
// takes the first one's figure away.
func TestTwoNodesFiguresOfOneDayMeetInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, order := range [][]int{{0, 1}, {1, 0}} {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			t.Parallel()
			q, log := openUsageLog(t)
			nodes := []*fleetNode{
				joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{generations: reanchored,
					db: restoredRows(t, log, 1000, goneDay(9, 0))}),
				joinFleetWith(t, q, "node-b", putBackNow, fleetSeams{generations: reanchored,
					db: restoredRows(t, log, 1000, goneDay(4, 3))}),
				joinFleet(t, q, "node-c", putBackNow),
			}
			for _, i := range order {
				settlePutBack(t, nodes[i])
			}
			reachEnd(t, log, nodes...)
			for _, n := range nodes {
				if turns, failed := turnsOf(t, n.db, goneDay(0, 0).Subject); turns != 9 || failed != 3 {
					t.Errorf("%s holds %d turns and %d failed, want 9 and 3", n.id, turns, failed)
				}
			}
		})
	}
}

// A SEQUENCE GIVEN OUT TWICE names two records. The log restored from an older copy counts
// through the same numbers again, so a row of the generation before can carry the very
// number the log's own record of that day has now.
//
// Mutation: put back what was kept as it is, its number being the log's, and what the log
// was given since is replaced.
func TestARowOfAnOlderGenerationIsNotTheLogsRecordAtItsNumber(t *testing.T) {
	t.Parallel()
	q, log := openUsageLog(t)
	writer := joinFleet(t, q, "node-c", putBackNow)
	putRecord(t, writer, goneDay(4, 3))
	seq := reachEnd(t, log, writer)
	n := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{generations: reanchored,
		db: restoredRows(t, log, seq, goneDay(9, 0))})
	settlePutBack(t, n)
	reachEnd(t, log, n, writer)
	for _, n := range []*fleetNode{n, writer} {
		if turns, failed := turnsOf(t, n.db, goneDay(0, 0).Subject); turns != 9 || failed != 3 {
			t.Errorf("%s holds %d turns and %d failed, want 9 and 3", n.id, turns, failed)
		}
	}
}

// putRecord writes rec on the log by n's own write authority, over whatever is there.
func putRecord(t *testing.T, n *fleetNode, rec usage.Record) {
	t.Helper()
	rec.OpID = fmt.Sprintf("usage-case-%s-%d-%d", rec.Subject, rec.Turns.Count, rec.Turns.Failed)
	body, err := rec.Encode()
	if err != nil {
		t.Fatal(err)
	}
	env, err := usage.Domain{}.Envelope(body)
	if err != nil {
		t.Fatal(err)
	}
	res, err := n.authority.Publish(t.Context(), statelog.Request{Subject: env.Subject, Scope: env.Scope, OpID: rec.OpID,
		Pattern: statelog.PatternArbitrated,
		Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			stamped := rec
			stamped.Gen, stamped.Writer = stamp.Gen, stamp.Writer
			payload, err := stamped.Encode()
			return statelog.Decision{Payload: payload}, err
		}})
	if err != nil || res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("write %s: %+v, %v", rec.Subject, res, err)
	}
}

// THE OWNER BACK IN THE MIDDLE OF A PUT-BACK keeps its figures and the put-back's, whether
// it publishes in the middle of the other node's append or the put-back lands in the
// middle of the owner's: before the rows the join was made over are compared, or after.
//
// Mutations: append a put-back with no condition; append the owner's record with none; do
// not compare the rows the join was made over; and one side's figure is gone.
func TestTheOwnerAndAPutBackNeverReplaceEachOther(t *testing.T) {
	t.Parallel()
	day := usage.Subject{Kind: usage.KindSeat, Node: "node-a", Day: "2026-09-23", Seat: "seat-1"}
	lost := goneDay(9, 0)
	lost.Subject = day
	for _, c := range []struct {
		name             string
		ownerFirst, late bool
	}{
		{"the owner's lands before the rows are compared", true, false},
		{"the owner's lands after", true, true},
		{"the put-back lands before the rows are compared", false, false},
		{"the put-back lands after", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q, log := openUsageLog(t)
			var owner, holder *fleetNode
			var during sync.Once
			between := func(ctx context.Context, other **fleetNode) {
				during.Do(func() {
					if err := (*other).publisher.Flush(ctx); err != nil {
						t.Errorf("%s: flush in the middle: %v", (*other).id, err)
					}
				})
			}
			with := fleetSeams{generations: reanchored, db: restoredRows(t, log, 1000, lost)}
			ownerWith := fleetSeams{generations: reanchored}
			if c.ownerFirst {
				with.log = func(l usage.Log) usage.Log {
					return hookedLog{l, day, c.late, func(ctx context.Context) { between(ctx, &owner) }}
				}
			} else {
				ownerWith.log = func(l usage.Log) usage.Log {
					return hookedLog{l, day, c.late, func(ctx context.Context) { between(ctx, &holder) }}
				}
			}
			holder = joinFleetWith(t, q, "node-b", putBackNow, with)
			owner = joinFleetWith(t, q, "node-a", putBackNow, ownerWith)
			// A TURN THE LOST RECORD DID NOT HOLD, and which failed.
			ev := &events{t: t, db: owner.db}
			ev.turn(putBackNow.Add(-time.Hour), "seat-1", "alice", "t1", true, time.Minute)
			first := owner
			if c.ownerFirst {
				first = holder
			}
			if err := first.publisher.Flush(t.Context()); err != nil {
				t.Fatalf("%s: flush: %v", first.id, err)
			}
			settlePutBack(t, holder)
			reachEnd(t, log, owner, holder)
			for _, n := range []*fleetNode{owner, holder} {
				if turns, failed := turnsOf(t, n.db, day); turns != 9 || failed != 1 {
					t.Errorf("%s holds %d turns and %d failed, want the put-back's 9 and the owner's 1", n.id, turns, failed)
				}
			}
		})
	}
}

// ROWS REPLACED UNDER ONE VERSION ARE SEEN, as a snapshot installed in the middle of a
// publish leaves them: after a restore two files can hold two records of a day under one.
//
// Mutation: compare the versions alone, and the figure the publish never saw is replaced.
func TestAPublishSeesRowsReplacedUnderOneVersion(t *testing.T) {
	t.Parallel()
	q, log := openUsageLog(t)
	day := usage.Subject{Kind: usage.KindSeat, Node: "node-a", Day: "2026-09-23", Seat: "seat-1"}
	db, replace := openStore(t), false
	n := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{db: db, log: func(l usage.Log) usage.Log {
		return hookedLog{l, day, false, func(ctx context.Context) {
			if !replace {
				return
			}
			replace = false
			if err := db.Replicated().Tx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE usage_turns SET turns = 9, failed = 3`)
				return err
			}); err != nil {
				t.Errorf("replace the rows: %v", err)
			}
		}}
	}})
	ev := &events{t: t, db: db}
	for _, turn := range []string{"t1", "t2"} {
		ev.turn(putBackNow.Add(-time.Hour), "seat-1", "alice", turn, false, time.Minute)
		if err := n.publisher.Flush(t.Context()); err != nil {
			t.Fatal(err)
		}
		reachEnd(t, log, n)
		replace = true
	}
	if turns, failed := turnsOf(t, db, day); turns != 9 || failed != 3 {
		t.Errorf("the day stands at %d turns and %d failed, want the 9 and 3 of the rows that came", turns, failed)
	}
}

// hookedLog runs in the middle of each append about one object: before its decision, or
// late, between the decision and the broker's answer.
type hookedLog struct {
	usage.Log
	about  usage.Subject
	late   bool
	middle func(context.Context)
}

func (l hookedLog) Publish(ctx context.Context, req statelog.Request) (statelog.Result, error) {
	if req.Subject.Kind != string(l.about.Kind) || req.Subject.ID != l.about.ID() {
		return l.Log.Publish(ctx, req)
	}
	if !l.late {
		l.middle(ctx)
		return l.Log.Publish(ctx, req)
	}
	decide := req.Decide
	req.Decide = func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
		decided, err := decide(tx, stamp)
		l.middle(ctx)
		return decided, err
	}
	return l.Log.Publish(ctx, req)
}

// A NODE KILLED ON THE WAY GOES ON WITH WHAT IT KEPT: a later record that replaced its row
// takes nothing from what it saved before, and a day whose append landed before the kill
// is found on the log, not sent again.
//
// Mutations: read what to put back off the rows; settle a record before it is sent, or
// send without a look at the log.
func TestAKilledNodeGoesOnWithWhatItKept(t *testing.T) {
	t.Parallel()
	q, log := openUsageLog(t)
	db := restoredRows(t, log, 1000, goneDay(9, 0))
	killed := errors.New("killed on the way")
	before := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{db: db, generations: reanchored,
		log: func(usage.Log) usage.Log { return deadLog{killed} }})
	if err := before.publisher.Flush(t.Context()); !errors.Is(err, killed) {
		t.Fatalf("the flush answered %v, want the kill before the append", err)
	}
	before.halt()
	settling := &stuckStore{DB: db, err: killed}
	first := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{db: db, generations: reanchored,
		store: func(*store.DB) usage.Store { return settling }})
	if got := owedOf(t, db); len(got) != 1 {
		t.Fatalf("saved %v, want the one day the log lost", got)
	}
	// A PEER'S LOWER RECORD of the day replaces the row, after the save.
	putRecord(t, first, goneDay(4, 3))
	if turns, _ := turnsOf(t, db, goneDay(0, 0).Subject); turns != 4 {
		t.Fatalf("the premise: the row holds %d turns, want the later record's 4", turns)
	}
	if err := first.publisher.Flush(t.Context()); !errors.Is(err, killed) {
		t.Fatalf("the flush answered %v, want the kill", err)
	}
	landed := reachEnd(t, log, first)
	first.halt()

	// A PEER RE-ANCHORED MEANWHILE, so the restart's operation id is another.
	again := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{db: db,
		generations: func() (usage.Generations, bool) { return usage.Generations{"node-a": 2, "node-b": 3}, true }})
	settlePutBack(t, again)
	if last := reachEnd(t, log, again); last != landed {
		t.Errorf("the restart sent %d more record(s) of a day already on the log", last-landed)
	}
	if turns, failed := turnsOf(t, db, goneDay(0, 0).Subject); turns != 9 || failed != 3 {
		t.Errorf("the day stands at %d turns and %d failed, want 9 and 3", turns, failed)
	}
}

// deadLog takes nothing.
type deadLog struct{ err error }

func (l deadLog) Publish(context.Context, statelog.Request) (statelog.Result, error) {
	return statelog.Result{}, l.err
}

// stuckStore is a node's store that can not forget what it kept.
type stuckStore struct {
	*store.DB
	err error
}

func (s *stuckStore) SettleUsageOwed(context.Context, []store.UsageOwed) error { return s.err }

// A DAY WHOSE RECORD THE LOG AGED OUT IS PUBLISHED OVER NOTHING, once: its row's version
// still names a record, and the log holds none of the subject any more.
//
// Mutation: expect the row's version, and the append is refused for good.
func TestADayWhoseRecordIsTrimmedIsPublishedAgain(t *testing.T) {
	t.Parallel()
	q, log := openUsageLog(t)
	n := joinFleet(t, q, "node-a", putBackNow)
	ev := &events{t: t, db: n.db}
	ev.turn(putBackNow.Add(-time.Hour), "seat-1", "alice", "t1", false, time.Minute)
	if err := n.publisher.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	was := reachEnd(t, log, n)
	if err := log.Purge(t.Context(), was+1); err != nil {
		t.Fatalf("trim the log: %v", err)
	}
	ev.turn(putBackNow.Add(-time.Minute), "seat-1", "alice", "t2", false, time.Minute)
	if err := n.publisher.Flush(t.Context()); err != nil {
		t.Fatalf("publish a day whose record is gone: %v", err)
	}
	day := usage.Subject{Kind: usage.KindSeat, Node: "node-a", Day: "2026-09-23", Seat: "seat-1"}
	if turns, _ := turnsOf(t, n.db, day); turns != 2 {
		t.Errorf("the day stands at %d turns, want 2", turns)
	}
	// The seat's day and the node's meters, once each.
	if last := reachEnd(t, log, n); last != was+2 {
		t.Errorf("the log took %d records for two objects that moved", last-was)
	}
}

// A RECORD THIS BUILD CANNOT READ IS KEPT WHOLE and holds back no other, and a day past
// the history goes unsent, but for its meters, which are kept for ever.
//
// Mutations: stop at the first record that cannot be read; send a day past the horizon;
// drop its meters with it.
func TestWhatCannotBePutBackHoldsNothingBack(t *testing.T) {
	t.Parallel()
	q, log := openUsageLog(t)
	db := restoredRows(t, log, 1000, goneDay(9, 0))
	unread, err := encodeSuiteRecord(string(usage.KindSeat), "a-first", "usage-newer", []string{"a field of a newer build"})
	if err != nil {
		t.Fatal(err)
	}
	old := goneDay(5, 0)
	old.Subject.Day = "2026-01-02"
	meters := usage.Record{Meters: &usage.Meters{AgentRuns: 7}, RecordEnvelope: usage.RecordEnvelope{
		Subject: usage.Subject{Kind: usage.KindMeters, Node: "node-gone", Day: "2026-01-02"}}}
	kept := []store.UsageOwed{{Object: "0-unread", Framed: true, Body: testSigner(t).Seal(unread)}}
	for _, rec := range []usage.Record{old, meters} {
		body, err := rec.Encode()
		if err != nil {
			t.Fatal(err)
		}
		kept = append(kept, store.UsageOwed{Object: rec.Subject.String(), Body: body})
	}
	if err := db.KeepUsageOwed(t.Context(), kept, nil); err != nil {
		t.Fatal(err)
	}
	n := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{db: db, generations: reanchored})
	if err := n.publisher.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := owedOf(t, db); !slices.Equal(got, []string{"0-unread"}) {
		t.Errorf("the node still keeps %v, want the record it can't read alone", got)
	}
	for _, c := range []struct {
		what    string
		subject usage.Subject
		want    bool
	}{
		{"the lost day", goneDay(0, 0).Subject, true}, {"a day past the history", old.Subject, false},
		{"its meters", meters.Subject, true},
	} {
		if onLog := onUsageLog(t, log, c.subject); onLog != c.want {
			t.Errorf("%s is on the log: %v, want %v", c.what, onLog, c.want)
		}
	}
}

// keptBodies is what a node keeps for the log, in the order it is put back.
func keptBodies(t *testing.T, db *store.DB) []string {
	t.Helper()
	kept, err := db.UsageOwed(t.Context(), store.UsageOwed{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(kept))
	for _, rec := range kept {
		out = append(out, string(rec.Body))
	}
	return out
}

// A KEPT RECORD ONLY A NEWER BUILD READS STAYS BESIDE THE NEXT SAVE of its day, as after a
// rollback: the save goes through, the readable one is put back, and the other waits.
//
// Mutations: refuse the save; write the readable record over the other; key what is left
// for another build by its object alone, and the readable one waits with it.
func TestAKeptRecordOfANewerBuildStaysBesideTheNextSave(t *testing.T) {
	t.Parallel()
	newer, err := encodeSuiteRecord(string(usage.KindSeat), "a-first", "usage-newer", []string{"a field of a newer build"})
	if err != nil {
		t.Fatal(err)
	}
	for name, kept := range map[string]store.UsageOwed{
		"kept readable by the newer build": {Body: newer},
		"kept unread, as signed":           {Framed: true, Body: testSigner(t).Seal(newer)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openUsageLog(t)
			db := restoredRows(t, log, 1000)
			kept.Object = goneDay(0, 0).Subject.String()
			if err := db.KeepUsageOwed(t.Context(), []store.UsageOwed{kept}, nil); err != nil {
				t.Fatal(err)
			}
			n := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{db: db, generations: reanchored})
			// IT IS LEFT FIRST, so the day saved next meets one of its object already left.
			if err := n.publisher.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
			for i, turns := range []int64{4, 9} {
				from := openStore(t)
				applyAt(t, from, goneDay(turns, 0), 1, 1000)
				if err := (usage.Saver{Estate: from.Replicated().Reader(), Owed: db}).
					Unheld(t.Context(), openStore(t).Replicated().Reader()); err != nil {
					t.Fatalf("save %d over the newer build's record: %v", i+1, err)
				}
				// THE TWO SAVES THIS BUILD READS are one record.
				if got := keptBodies(t, db); len(got) != 2 || !slices.Contains(got, string(kept.Body)) {
					t.Fatalf("after save %d the node keeps %q, want the newer build's and one of its own", i+1, got)
				}
			}
			if err := n.publisher.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
			reachEnd(t, log, n)
			if turns, _ := turnsOf(t, db, goneDay(0, 0).Subject); turns != 9 || !onUsageLog(t, log, goneDay(0, 0).Subject) {
				t.Errorf("the day stands at %d turns, want the 9 saved, from the log", turns)
			}
			if got := keptBodies(t, db); !slices.Equal(got, []string{string(kept.Body)}) {
				t.Errorf("the node still keeps %q, want the newer build's record alone", got)
			}
		})
	}
}

// countedStore counts the writes that settle what a node kept.
type countedStore struct {
	*store.DB
	settled []int
}

func (s *countedStore) SettleUsageOwed(ctx context.Context, records []store.UsageOwed) error {
	s.settled = append(s.settled, len(records))
	return s.DB.SettleUsageOwed(ctx, records)
}

// WHAT WAS PUT BACK LEAVES THE FILE IN ONE WRITE, not one a record: a whole history is some
// 30,000 of them, and each write waits for the disk.
//
// Mutation: settle each record as it is sent.
func TestWhatIsPutBackIsSettledTogether(t *testing.T) {
	t.Parallel()
	q, log := openUsageLog(t)
	db := restoredRows(t, log, 1000, goneDay(9, 0), dayOn("node-other", 3, 0), dayOn("node-third", 2, 0))
	counted := &countedStore{DB: db}
	n := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{db: db, generations: reanchored,
		store: func(*store.DB) usage.Store { return counted }})
	if err := n.publisher.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(counted.settled, []int{3}) || len(owedOf(t, db)) != 0 {
		t.Errorf("three records were settled in writes of %v, want one of 3", counted.settled)
	}
}
