package usage_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

const lifeDay = "2026-09-23"

func onLifeDay(hour int) time.Time { return time.Date(2026, 9, 23, hour, 30, 0, 0, santiago) }

// lifeFleet is a usage log and the rows a fleet holds of it, for the node files that come
// and go beside them.
type lifeFleet struct {
	t   *testing.T
	log *fleetLog

	// running is what a publisher over has running.
	running segmentsRunning
}

type segmentsRunning []store.RunningSegment

func (r segmentsRunning) Running() []store.RunningSegment           { return r }
func (r segmentsRunning) Counted([]store.RunningSegment, time.Time) {}

func newLifeFleet(t *testing.T) *lifeFleet {
	t.Helper()
	return &lifeFleet{t: t, log: &fleetLog{t: t, own: openStore(t), held: map[string]bool{}}}
}

// file is a node's own file holding ten tokens for each of the first hours, and nothing
// else; its edition is what a file that published until then has.
func (f *lifeFleet) file(node string, hours int) *store.DB {
	f.t.Helper()
	db := openStore(f.t)
	if hours == 0 {
		return db
	}
	started(f.t, db, node, onLifeDay(0))
	if err := db.DecideUsageStarts(f.t.Context(), ""); err != nil {
		f.t.Fatal(err)
	}
	for hour := range hours {
		f.spend(db, hour)
	}
	if _, err := db.RaiseUsageEdition(f.t.Context(), onLifeDay(hours)); err != nil {
		f.t.Fatal(err)
	}
	return db
}

func (f *lifeFleet) spend(db *store.DB, hour int) {
	(&events{t: f.t, db: db}).phase(onLifeDay(hour), "seat-1", "t"+onLifeDay(hour).Format("15"), "execute", "", 10, 0)
}

// over is node's publisher over db, whose start was taken.
func (f *lifeFleet) over(node string, db usage.Store, hour int) *usage.Publisher {
	f.t.Helper()
	f.log.writer = node
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(func() time.Time { return onLifeDay(hour) }, nil),
		Store: db, Log: f.log, Records: f.log, Estate: f.log.own.Replicated(), NodeID: node,
		Caught: caught, Generations: unseen,
		Zone:        func() *time.Location { return santiago },
		Now:         func() time.Time { return onLifeDay(hour) },
		FireHistory: fireHistory,
		Segments:    f.running,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// run is node starting on db at an hour, spending ten there where it works, and publishing.
func (f *lifeFleet) run(node string, db *store.DB, hour int, works bool) {
	f.t.Helper()
	started(f.t, db, node, onLifeDay(hour))
	if works {
		f.spend(db, hour)
	}
	if err := f.over(node, db, hour+1).Flush(f.t.Context()); err != nil {
		f.t.Fatalf("%s at %d: %v", node, hour, err)
	}
}

// holds is what the fleet holds of the day, over every node.
func (f *lifeFleet) holds() (input int64) { return f.holdsOf(lifeDay) }

func (f *lifeFleet) holdsOf(day string) (input int64) {
	f.t.Helper()
	rows, err := usage.Spend(f.t.Context(), f.log.own.Replicated(), usage.SpendQuery{From: day, To: day})
	if err != nil {
		f.t.Fatal(err)
	}
	for _, r := range rows {
		input += r.Input
	}
	return input
}

// lives are the nodes the log's records name.
func (f *lifeFleet) lives() map[string]bool {
	out := map[string]bool{}
	for _, rec := range f.log.at {
		env, err := usage.DecodeEnvelope(rec.body)
		if err != nil {
			f.t.Fatal(err)
		}
		out[env.Subject.Node] = true
	}
	return out
}

func (f *lifeFleet) want(tokens int64, lives int, when string) {
	f.t.Helper()
	if got := f.holds(); got != tokens {
		f.t.Errorf("%s: the fleet holds %d of the day, want %d", when, got, tokens)
	}
	if got := f.lives(); len(got) != lives {
		f.t.Errorf("%s: the log holds the days of %v, want %d", when, got, lives)
	}
}

// WHAT A NODE DOES COUNTS ONCE, whatever became of its file: each case starts where node-a
// has published fourteen hours of ten tokens.
func TestWhatANodeDoesCountsOnceWhateverBecameOfItsFile(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		then   func(f *lifeFleet, own *store.DB)
		tokens int64
		lives  int
	}{
		"the same file starts again": {tokens: 150, lives: 1,
			then: func(f *lifeFleet, own *store.DB) { f.run("node-a", own, 15, true) }},
		"its file comes back from a backup": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, _ *store.DB) { f.run("node-a", f.file("node-a", 2), 15, true) }},
		"its file is gone": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, _ *store.DB) { f.run("node-a", f.file("node-a", 0), 15, true) }},
		"its file comes up under another id": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, own *store.DB) { f.run("node-b", own, 15, true) }},
		"and then under its own again": {tokens: 160, lives: 3,
			then: func(f *lifeFleet, own *store.DB) {
				f.run("node-b", own, 15, true)
				f.run("node-a", own, 16, true)
			}},
		"a backup comes up under another id": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, _ *store.DB) { f.run("node-b", f.file("node-a", 2), 15, true) }},
		// WHAT THE OLD ID HAD NOT PUBLISHED is in this file alone.
		"with work the old id never published": {tokens: 160, lives: 2,
			then: func(f *lifeFleet, own *store.DB) {
				f.spend(own, 14)
				f.run("node-b", own, 15, true)
			}},
		// The first start after the restore dies before its check, and the next decides both.
		"a restored start dies before it looked": {tokens: 160, lives: 2,
			then: func(f *lifeFleet, _ *store.DB) {
				restored := f.file("node-a", 2)
				started(f.t, restored, "node-a", onLifeDay(15))
				f.spend(restored, 15)
				f.run("node-a", restored, 16, true)
			}},
		"it starts again after a restore": {tokens: 160, lives: 2,
			then: func(f *lifeFleet, _ *store.DB) {
				restored := f.file("node-a", 2)
				f.run("node-a", restored, 15, true)
				f.run("node-a", restored, 16, true)
			}},
		// The older backup's run sends node-a's own days again, past the broker's
		// duplicate window, so the newest record of that life is of its edition.
		"a second restore is from a newer backup": {tokens: 160, lives: 3,
			then: func(f *lifeFleet, _ *store.DB) {
				f.log.held = map[string]bool{}
				f.run("node-a", f.file("node-a", 2), 15, true)
				f.run("node-a", f.file("node-a", 10), 17, true)
			}},
		"another node put its day back": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, own *store.DB) {
				for seq, rec := range f.log.at {
					rec.body = []byte(strings.Replace(string(rec.body), `"writer":"node-a"`, `"writer":"node-b"`, 1))
					f.log.at[seq] = rec
				}
				f.run("node-a", own, 15, true)
			}},
		"its newest record was trimmed": {tokens: 150, lives: 1,
			then: func(f *lifeFleet, own *store.DB) {
				f.log.at = map[uint64]heldRecord{}
				f.log.seq++
				f.log.first = f.log.seq
				f.run("node-a", f.file("node-a", 0), 15, true)
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLifeFleet(t)
			own := f.file("node-a", 14)
			f.run("node-a", own, 14, false)
			f.want(140, 1, "the premise")
			tc.then(f, own)
			f.want(tc.tokens, tc.lives, "after")
		})
	}
}

// A DAY THAT STARTS SOON AFTER A LIFE BEGAN still counts the earlier one's rows apart: a row's
// time is its writer's clock, which ran ahead here and was set back.
func TestADayTheEarlierLifesClockRanIntoIsCountedOnce(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.file("node-a", 1)
	f.run("node-a", own, 25, true)
	if got := f.holdsOf("2026-09-24"); got != 10 {
		t.Fatalf("the premise: node-a published %d of the day after, want 10", got)
	}
	f.run("node-b", own, 22, true)
	f.spend(own, 26)
	if err := f.over("node-b", own, 27).Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.holdsOf("2026-09-24"); got != 20 {
		t.Errorf("the fleet holds %d of the day after, want node-a's 10 and node-b's 10", got)
	}
}

// A ROW NO LIFE STILL DERIVES ITS DAY FOR counts in the oldest that does: a clock days ahead
// wrote it.
func TestARowOfAClockDaysAheadCountsOnce(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.file("node-a", 1)
	f.spend(own, 50)
	f.run("node-b", own, 15, true)
	f.run("node-c", own, 44, false)
	if err := f.over("node-c", own, 51).Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.holdsOf("2026-09-25"); got != 10 {
		t.Errorf("the fleet holds %d of the day, want the row's 10", got)
	}
}

// WHAT A NODE RUNS NOW COUNTS IN ITS CURRENT LIFE ALONE.
func TestARunningTurnCountsInOneLife(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.file("node-a", 14)
	f.run("node-a", own, 14, false)
	started(t, own, "node-b", onLifeDay(15))
	f.running = []store.RunningSegment{{TurnID: "t-1", AgentID: "seat-1", Handle: "dev", StartedAt: onLifeDay(15)}}
	if err := f.over("node-b", own, 16).Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	var busy int64
	if err := f.log.own.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT COALESCE(SUM(busy_ms), 0) FROM usage_turns`).Scan(&busy)
	}); err != nil {
		t.Fatal(err)
	}
	if want := time.Hour.Milliseconds(); busy != want {
		t.Errorf("the turn's hour counts for %d ms, want %d", busy, want)
	}
}

// EVERY RECORD OF THIS NODE'S DAYS CARRIES AN EDITION ITS FILE HOLDS, one raised after the
// rows it says were read: a backup taken in between holds the lower one and not those rows.
func TestARecordsEditionIsRaisedAfterItsRowsWereRead(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.file("node-a", 14)
	(&events{t: t, db: own}).phase(onLifeDay(9).AddDate(0, 0, -1), "seat-1", "t-before", "execute", "", 10, 0)
	started(t, own, "node-a", onLifeDay(14))
	st := &editionsRead{DB: own, at: map[string]int64{}}
	if err := f.over("node-a", st, 15).Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	file, err := own.UsageFile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(st.at) != 2 || len(f.log.at) < 4 {
		t.Fatalf("the premise: %d days derived and %d records sent, want both days", len(st.at), len(f.log.at))
	}
	for seq, held := range f.log.at {
		rec, err := usage.Decode(held.body)
		if err != nil {
			t.Fatal(err)
		}
		if read := st.at[rec.Subject.Day]; rec.FileEdition <= read || rec.FileEdition > file.Edition {
			t.Errorf("record %d, %s, is of edition %d: want over the %d its rows were read at, and no more "+
				"than the file's %d", seq, rec.Subject, rec.FileEdition, read, file.Edition)
		}
	}
}

// editionsRead is a node's store noting the file's edition as each day is derived.
type editionsRead struct {
	*store.DB
	at map[string]int64
}

func (s *editionsRead) UsageForDay(ctx context.Context, w store.UsageWindow) (store.UsageDay, error) {
	file, err := s.UsageFile(ctx)
	if err != nil {
		return store.UsageDay{}, err
	}
	s.at[w.Label] = file.Edition
	return s.DB.UsageForDay(ctx, w)
}

// NOTHING GOES OUT where the file can't hold the edition it would go out under.
func TestADayIsNotPublishedWhereItsEditionCannotBeKept(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.file("node-a", 14)
	started(t, own, "node-a", onLifeDay(14))
	full := errors.New("the volume is full")
	if err := f.over("node-a", noEdition{own, full}, 15).Flush(t.Context()); !errors.Is(err, full) {
		t.Errorf("the flush answered %v, want what kept the edition from the file", err)
	}
	if n := len(f.log.at); n != 0 {
		t.Errorf("%d records went out", n)
	}
}

type noEdition struct {
	*store.DB
	err error
}

func (s noEdition) RaiseUsageEdition(context.Context, time.Time) (int64, error) { return 0, s.err }

// A DAY PUT BACK CARRIES AN EDITION ONLY WHERE IT IS THIS NODE'S: another's says nothing of
// that node's file.
func TestADayPutBackCarriesItsOwnNodesEditionAlone(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.file("node-a", 0)
	var owed []store.UsageOwed
	for _, node := range []string{"node-a", "node-c"} {
		rec := usage.Record{RecordEnvelope: usage.RecordEnvelope{Writer: node,
			Subject: usage.Subject{Kind: usage.KindSeat, Node: node, Day: "2026-09-20", Seat: "seat-1"}},
			Turns: &usage.Turns{Count: 1}, FileEdition: 5}
		body, err := rec.Encode()
		if err != nil {
			t.Fatal(err)
		}
		owed = append(owed, store.UsageOwed{Object: rec.Subject.String(), Body: body})
	}
	if err := own.KeepUsageOwed(t.Context(), owed, nil); err != nil {
		t.Fatal(err)
	}
	started(t, own, "node-a", onLifeDay(14))
	f.log.writer = "node-a"
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(func() time.Time { return onLifeDay(15) }, nil),
		Store: own, Log: f.log, Records: f.log, Estate: f.log.own.Replicated(), NodeID: "node-a",
		Caught:      caught,
		Generations: func() (usage.Generations, bool) { return usage.Generations{"node-a": 1}, true },
		Zone:        func() *time.Location { return santiago },
		Now:         func() time.Time { return onLifeDay(15) },
		FireHistory: fireHistory,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, held := range f.log.at {
		rec, err := usage.Decode(held.body)
		if err != nil {
			t.Fatal(err)
		}
		got[fmt.Sprintf("%s %t", rec.Subject.Node, rec.FileEdition > 5)] = true
		if rec.Subject.Node == "node-c" && rec.FileEdition != 0 {
			t.Errorf("node-c's day went out under edition %d of this node's file", rec.FileEdition)
		}
	}
	if len(got) != 2 || !got["node-a true"] || !got["node-c false"] {
		t.Errorf("the days put back are %v, want node-a's under this file's edition and node-c's under none", got)
	}
}

// A LIFE'S SUBJECT IS ITS OWN: neither the node's first life nor another node's name takes it
// in, though it begins with the one.
func TestALifesNameIsNoOtherNodes(t *testing.T) {
	t.Parallel()
	life := store.NewUsageLife("node-a")
	if other := store.NewUsageLife("node-a"); other == life {
		t.Fatalf("two lives are both named %s", life)
	}
	if got := (store.UsageLife{Key: life}).Node(); got != "node-a" {
		t.Errorf("%s is a life of %q, want node-a's", life, got)
	}
	s := usage.Subject{Kind: usage.KindSeat, Node: life, Day: lifeDay, Seat: "seat-1"}
	body, err := usage.Record{RecordEnvelope: usage.RecordEnvelope{Subject: s, Writer: "node-a"},
		Turns: &usage.Turns{Count: 1}}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if back, err := usage.Decode(body); err != nil || back.Subject != s {
		t.Errorf("%s comes back as %+v (%v)", life, back.Subject, err)
	}
	wire := topics.LogSubject(topics.UsageLogPrefix, string(usage.KindSeat), s.ID())
	if _, id, ok := topics.LogPath(topics.UsageLogPrefix, wire); !ok || id != s.ID() {
		t.Errorf("the log's subject %s reads back as %q, want %q", wire, id, s.ID())
	}
}
