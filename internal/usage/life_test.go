package usage_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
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

// nodeFile is a node's own database file, in a directory of its own.
type nodeFile struct {
	*store.DB
	path string
}

func (f *lifeFleet) open(path string) *nodeFile {
	f.t.Helper()
	return f.openWith(path, store.Options{})
}

func (f *lifeFleet) openWith(path string, opts store.Options) *nodeFile {
	f.t.Helper()
	db := storetest.OpenNode(f.t, path, opts)
	f.t.Cleanup(func() { _ = db.Close() })
	return &nodeFile{DB: db, path: path}
}

func (f *lifeFleet) newFile() *nodeFile { return f.open(filepath.Join(f.t.TempDir(), "node.db")) }

// backup is a copy of file as the engine makes one.
func (f *lifeFleet) backup(file *nodeFile) string {
	f.t.Helper()
	dest := filepath.Join(f.t.TempDir(), "copy.db")
	if _, err := file.Backup(f.t.Context(), dest); err != nil {
		f.t.Fatal(err)
	}
	return dest
}

// restored is a node's file from a backup, in a directory no node ran in.
func (f *lifeFleet) restored(backup string) *nodeFile {
	f.t.Helper()
	path := filepath.Join(f.t.TempDir(), "node.db")
	f.copy(backup, path)
	return f.open(path)
}

// putBack is backup in the place of file, whatever else lies there left as it is.
func (f *lifeFleet) putBack(file *nodeFile, backup string) *nodeFile {
	f.t.Helper()
	if err := file.Close(); err != nil {
		f.t.Fatal(err)
	}
	if err := store.RemoveCopy(file.path); err != nil {
		f.t.Fatal(err)
	}
	f.copy(backup, file.path)
	return f.open(file.path)
}

// volume is a copy of everything in file's directory, taken while the node is down.
func (f *lifeFleet) volume(file *nodeFile) (copied, again *nodeFile) {
	f.t.Helper()
	if err := file.Close(); err != nil {
		f.t.Fatal(err)
	}
	dir := f.t.TempDir()
	entries, err := os.ReadDir(filepath.Dir(file.path))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, e := range entries {
		f.copy(filepath.Join(filepath.Dir(file.path), e.Name()), filepath.Join(dir, e.Name()))
	}
	return f.open(filepath.Join(dir, filepath.Base(file.path))), f.open(file.path)
}

func (f *lifeFleet) copy(from, to string) {
	f.t.Helper()
	body, err := os.ReadFile(from)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(to, body, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *lifeFleet) start(node string, file *nodeFile, at time.Time) {
	f.t.Helper()
	if err := file.TakeUsageStart(f.t.Context(), node, at); err != nil {
		f.t.Fatal(err)
	}
}

// spend is ten tokens in each of the hours.
func (f *lifeFleet) spend(file *nodeFile, hours ...int) {
	for _, hour := range hours {
		(&events{t: f.t, db: file.DB}).phase(onLifeDay(hour), "seat-1", "t"+onLifeDay(hour).Format("15"), "execute", "", 10, 0)
	}
}

// over is node's publisher over db, whose start was taken.
func (f *lifeFleet) over(node string, db usage.Store, hour int) *usage.Publisher {
	f.t.Helper()
	return f.overBy(node, db, func() time.Time { return onLifeDay(hour) })
}

func (f *lifeFleet) overBy(node string, db usage.Store, now func() time.Time) *usage.Publisher {
	f.t.Helper()
	f.log.writer = node
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(now, nil),
		Store: db, Log: f.log, Records: f.log, Estate: f.log.own.Replicated(), NodeID: node,
		Caught: caught, Generations: unseen,
		Zone:        func() *time.Location { return santiago },
		Now:         now,
		FireHistory: fireHistory,
		Segments:    f.running,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *lifeFleet) flush(node string, file *nodeFile, hour int) {
	f.t.Helper()
	if err := f.over(node, file.DB, hour).Flush(f.t.Context()); err != nil {
		f.t.Fatalf("%s at %d: %v", node, hour, err)
	}
}

// run is node starting on file at an hour, spending ten there where it works, and publishing.
func (f *lifeFleet) run(node string, file *nodeFile, hour int, works bool) {
	f.t.Helper()
	f.start(node, file, onLifeDay(hour))
	if works {
		f.spend(file, hour)
	}
	f.flush(node, file, hour+1)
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
// has published fourteen hours of ten tokens, and was backed up after two of them and ten.
func TestWhatANodeDoesCountsOnceWhateverBecameOfItsFile(t *testing.T) {
	t.Parallel()
	type copies struct{ early, late string }
	for name, tc := range map[string]struct {
		then   func(f *lifeFleet, own *nodeFile, had copies)
		tokens int64
		lives  int
	}{
		"the same file starts again": {tokens: 150, lives: 1,
			then: func(f *lifeFleet, own *nodeFile, _ copies) { f.run("node-a", own, 15, true) }},
		"its file comes back from a backup": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, _ *nodeFile, had copies) { f.run("node-a", f.restored(had.early), 15, true) }},
		// NO START BETWEEN the backup and its return: only the copying itself tells them apart.
		"the backup is put back where it was taken": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, own *nodeFile, had copies) { f.run("node-a", f.putBack(own, had.late), 15, true) }},
		"its file is gone": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, _ *nodeFile, _ copies) { f.run("node-a", f.newFile(), 15, true) }},
		"its file comes up under another id": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, own *nodeFile, _ copies) { f.run("node-b", own, 15, true) }},
		"and then under its own again": {tokens: 160, lives: 3,
			then: func(f *lifeFleet, own *nodeFile, _ copies) {
				f.run("node-b", own, 15, true)
				f.run("node-a", own, 16, true)
			}},
		"a backup comes up under another id": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, _ *nodeFile, had copies) { f.run("node-b", f.restored(had.early), 15, true) }},
		// WHAT THE OLD ID HAD NOT PUBLISHED is in this file alone.
		"with work the old id never published": {tokens: 160, lives: 2,
			then: func(f *lifeFleet, own *nodeFile, _ copies) {
				f.spend(own, 14)
				f.run("node-b", own, 15, true)
			}},
		"a restored start dies before it published": {tokens: 160, lives: 2,
			then: func(f *lifeFleet, _ *nodeFile, had copies) {
				restored := f.restored(had.early)
				f.start("node-a", restored, onLifeDay(15))
				f.spend(restored, 15)
				f.run("node-a", restored, 16, true)
			}},
		"it starts again after a restore": {tokens: 160, lives: 2,
			then: func(f *lifeFleet, _ *nodeFile, had copies) {
				restored := f.restored(had.early)
				f.run("node-a", restored, 15, true)
				f.run("node-a", restored, 16, true)
			}},
		"a second restore is from a newer backup": {tokens: 160, lives: 3,
			then: func(f *lifeFleet, own *nodeFile, had copies) {
				own = f.putBack(own, had.early)
				f.run("node-a", own, 15, true)
				f.run("node-a", f.putBack(own, had.late), 17, true)
			}},
		"and that backup's clock was forty days ahead": {tokens: 160, lives: 3,
			then: func(f *lifeFleet, own *nodeFile, had copies) {
				f.run("node-a", f.restored(had.early), 15, true)
				newer := f.restored(had.late)
				if _, err := newer.RaiseUsageEdition(f.t.Context(), onLifeDay(40*24)); err != nil {
					f.t.Fatal(err)
				}
				f.run("node-a", newer, 17, true)
			}},
		"another node put its day back": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, own *nodeFile, _ copies) {
				for seq, rec := range f.log.at {
					rec.body = []byte(strings.Replace(string(rec.body), `"writer":"node-a"`, `"writer":"node-b"`, 1))
					f.log.at[seq] = rec
				}
				f.run("node-a", own, 15, true)
			}},
		"its newest record was trimmed": {tokens: 150, lives: 1,
			then: func(f *lifeFleet, own *nodeFile, _ copies) {
				f.log.at = map[uint64]heldRecord{}
				f.log.seq++
				f.log.first = f.log.seq
				f.run("node-a", own, 15, true)
			}},
		"nothing beside its file says it ran last": {tokens: 150, lives: 2,
			then: func(f *lifeFleet, own *nodeFile, _ copies) {
				if err := os.Remove(own.path + ".start"); err != nil {
					f.t.Fatal(err)
				}
				f.run("node-a", own, 15, true)
			}},
		"its volume comes back, and what it published since was trimmed": {tokens: 160, lives: 1,
			then: func(f *lifeFleet, own *nodeFile, _ copies) {
				volume, own := f.volume(own)
				f.run("node-a", own, 14, true)
				f.log.at = map[uint64]heldRecord{}
				f.log.seq++
				f.log.first = f.log.seq
				f.run("node-a", volume, 15, true)
			}},
		// THE RECORD THAT SAYS SO is of an earlier life of the file that published it.
		"its volume comes back once a backup published the rest": {tokens: 170, lives: 3,
			then: func(f *lifeFleet, own *nodeFile, _ copies) {
				volume, own := f.volume(own)
				f.spend(own, 14)
				f.run("node-a", f.restored(f.backup(own)), 15, true)
				f.run("node-a", volume, 17, true)
			}},
		// THE WHOLE VOLUME COMES BACK, the proof with it: its record on the log says so.
		"its volume comes back as it was": {tokens: 160, lives: 2,
			then: func(f *lifeFleet, own *nodeFile, _ copies) {
				volume, own := f.volume(own)
				f.run("node-a", own, 14, true)
				f.run("node-a", volume, 15, true)
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLifeFleet(t)
			own := f.newFile()
			// ONE FROM BEFORE ANY START, as each is that the build before starts were numbered wrote.
			f.spend(own, 0)
			f.start("node-a", own, onLifeDay(0))
			var had copies
			f.spend(own, 1)
			f.flush("node-a", own, 2)
			had.early = f.backup(own)
			f.spend(own, 2, 3, 4, 5, 6, 7, 8, 9)
			f.flush("node-a", own, 10)
			had.late = f.backup(own)
			f.spend(own, 10, 11, 12, 13)
			f.flush("node-a", own, 14)
			f.want(140, 1, "the premise")
			tc.then(f, own, had)
			f.want(tc.tokens, tc.lives, "after")
		})
	}
}

// A NODE AND WHAT A BACKUP OF IT BECAME COUNT THE COPY'S ROWS IN ONE PLACE, though the start
// the copy was made in was decided by the one alone, after it: each publishes what it did
// before and since over the same log.
//
// Mutations: the copy decides nothing, and the original's start counts in another life than
// the copy's rows of it (170 where its volume came back); no new proof after a copy.
func TestANodeAndItsBackupCountTheRowsTheyShareOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		node string

		// volume has the original be a volume put back, so its own check begins a life.
		volume bool
		tokens int64
		lives  int
	}{
		"the backup takes the node's place": {node: "node-a", tokens: 170, lives: 2},
		"the backup is another node":        {node: "node-b", tokens: 170, lives: 2},
		// The hour before the copy was made stays hidden behind what the volume had lost.
		"the backup is of a volume put back": {node: "node-a", volume: true, tokens: 170, lives: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLifeFleet(t)
			own := f.newFile()
			f.start("node-a", own, onLifeDay(0))
			f.spend(own, 0, 1)
			f.flush("node-a", own, 2)
			volume, own := f.volume(own)
			f.start("node-a", own, onLifeDay(2))
			f.spend(own, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13)
			f.flush("node-a", own, 14)
			f.want(140, 1, "the premise")
			if tc.volume {
				own = volume
			}
			f.start("node-a", own, onLifeDay(14))
			f.spend(own, 14)
			copied := f.backup(own)
			f.spend(own, 15)
			// TWO THAT GO ON, neither started again: the original is not down for good.
			first := f.over("node-a", own.DB, 18)
			if err := first.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
			restored := f.restored(copied)
			f.run(tc.node, restored, 16, true)
			f.spend(own, 17)
			f.log.writer = "node-a"
			if err := first.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := tc.tokens + 10
			if tc.volume {
				want -= 10
			}
			f.want(want, tc.lives, "after")
			f.flush(tc.node, restored, 19)
			f.want(want, tc.lives, "after both published again")
		})
	}
}

// A LIFE THAT BEGINS WHILE A BACKUP RUNS COUNTS THE START'S WORK ONCE: the backup counts it in
// that life too, not in the one its first copy still knew.
//
// Mutation: keep the first copy, and the start's work counts in both lives.
func TestALifeThatBeginsWhileABackupRunsCountsOnce(t *testing.T) {
	t.Parallel()
	for _, restoredAs := range []string{"node-a", "node-b"} {
		t.Run("restored as "+restoredAs, func(t *testing.T) {
			t.Parallel()
			f := newLifeFleet(t)
			var during func()
			hold := storetest.DuringCopies(func() {
				if run := during; run != nil {
					during = nil
					run()
				}
			})
			own := f.openWith(filepath.Join(t.TempDir(), "node.db"), store.Options{WrapDriver: hold.Wrap})
			f.start("node-a", own, onLifeDay(0))
			f.spend(own, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13)
			f.flush("node-a", own, 14)
			// ANOTHER NODE PUT ITS DAY BACK, so the start's check begins a life.
			for seq, rec := range f.log.at {
				rec.body = []byte(strings.Replace(string(rec.body), `"writer":"node-a"`, `"writer":"node-c"`, 1))
				f.log.at[seq] = rec
			}
			f.start("node-a", own, onLifeDay(14))
			f.spend(own, 14)
			during = func() { f.flush("node-a", own, 15) }
			copied := f.backup(own)
			f.want(150, 2, "the check ran while the backup did")
			f.run(restoredAs, f.restored(copied), 16, true)
			f.want(160, 3, "after the backup came back")
		})
	}
}

// A BACKUP REOPENS NO START THAT WAS DECIDED: a whole volume of a later moment put back begins
// its life where it came back, not where the backup was taken. One publisher, as a process
// has: a second would decide its start again.
//
// Mutation: have every start after a copy be undecided.
func TestABackupLeavesADecidedStartDecided(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.newFile()
	c := &clock{t: onLifeDay(3)}
	f.start("node-a", own, onLifeDay(0))
	f.spend(own, 0, 1, 2)
	p := f.overBy("node-a", own.DB, c.now)
	flush := func(hour int) {
		c.set(onLifeDay(hour))
		if err := p.Flush(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	flush(3)
	f.backup(own)
	f.spend(own, 3, 4, 5)
	flush(6)
	copied, own := f.volume(own)
	f.run("node-a", own, 6, true)
	f.run("node-a", copied, 8, true)
	f.want(80, 2, "after the volume came back")
}

// AN EARLIER LIFE'S DAY COUNTS WHERE ALL IT HOLDS IS A SCHEDULE'S FIRE, never published before
// the file was restored.
//
// Mutation: take a day with no event for one with no row.
func TestAnEarlierLifesFireAloneIsPublished(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.newFile()
	f.start("node-a", own, onLifeDay(0))
	fire(t, own.DB, onLifeDay(1))
	f.run("node-a", f.restored(f.backup(own)), 3, true)
	var fires int
	if err := f.log.own.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM usage_schedule_runs WHERE day = ?`, lifeDay).Scan(&fires)
	}); err != nil {
		t.Fatal(err)
	}
	if fires != 1 {
		t.Errorf("the fleet holds %d fires of the day, want the one before the restore", fires)
	}
	f.want(10, 2, "beside it")
}

// A TURN THAT RAN ACROSS A RESTORE COUNTS THE TIME IT RAN, where the backup held a start nobody
// had decided: the life the restored file begins has a beginning of its own.
//
// Mutation: keep the beginning the backup's start had, and the turn's first hours count twice.
func TestATurnAcrossARestoreCountsOnce(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.newFile()
	f.start("node-a", own, onLifeDay(0))
	copied := f.backup(own)
	f.running = segmentsRunning{{TurnID: "t-1", AgentID: "seat-1", Handle: "dev", StartedAt: onLifeDay(9)}}
	f.flush("node-a", own, 14)
	f.running = nil
	restored := f.restored(copied)
	f.start("node-a", restored, onLifeDay(15))
	(&events{t: t, db: restored.DB}).turn(onLifeDay(16), "seat-1", "dev", "t-1", false, 7*time.Hour)
	f.flush("node-a", restored, 17)
	if got, want := f.busy(), 6*time.Hour; got != want {
		t.Errorf("the turn counts for %s, want %s: 9 to 14 and 15 to 16", got, want)
	}
}

// WHAT A PEER PUTS BACK HIDES NOTHING: the log and node-a come back from one moment, a peer
// still holds node-a's later day, and node-a works on.
func TestADayAPeerPutsBackHidesNothingTheRestoredNodeDoes(t *testing.T) {
	t.Parallel()
	before := newLifeFleet(t)
	own := before.newFile()
	before.start("node-a", own, onLifeDay(0))
	before.spend(own, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9)
	before.flush("node-a", own, 10)
	copied, restoredTo := before.backup(own), before.log.seq
	before.spend(own, 10, 11, 12, 13)
	before.flush("node-a", own, 14)

	f := newLifeFleet(t)
	f.replay(before.log, 1, restoredTo)
	f.want(100, 1, "the premise")
	restored := f.putBack(own, copied)
	f.start("node-a", restored, onLifeDay(14))
	p := f.over("node-a", restored.DB, 15)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.replay(before.log, restoredTo+1, before.log.seq)
	f.want(140, 1, "the peer's day is back")
	f.spend(restored, 15, 16, 17, 18, 19, 20)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.want(200, 2, "after")
}

// replay has the log hold what from held at first through last, and the fleet apply it.
func (f *lifeFleet) replay(from *fleetLog, first, last uint64) {
	f.t.Helper()
	for seq := first; seq <= last; seq++ {
		held, ok := from.at[seq]
		if !ok {
			continue
		}
		env, err := usage.Domain{}.Envelope(held.body)
		if err != nil {
			f.t.Fatal(err)
		}
		f.log.seq++
		if f.log.at == nil {
			f.log.at = map[uint64]heldRecord{}
		}
		f.log.at[f.log.seq] = held
		if err := applyRecord(f.t.Context(), f.log.own, statelog.Record{Envelope: env, Payload: held.body,
			Position: statelog.Position{Stream: usage.Domain{}.Stream().Name, Generation: 1, Seq: f.log.seq}}); err != nil {
			f.t.Fatal(err)
		}
	}
}

// NO TOTAL DEPENDS ON A CLOCK, at whichever start it was wrong: which rows are a life's is
// said by the rows.
func TestNoTotalDependsOnTheClockAStartWasTakenBy(t *testing.T) {
	t.Parallel()
	for name, starts := range map[string][]time.Time{
		"two days behind as the life began":    {onLifeDay(15 - 48)},
		"forty days ahead as the life began":   {onLifeDay(15 + 40*24)},
		"forty days ahead at the start after":  {onLifeDay(15), onLifeDay(16 + 40*24)},
		"forty days behind at the start after": {onLifeDay(15), onLifeDay(16 - 40*24)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLifeFleet(t)
			own := f.newFile()
			f.start("node-a", own, onLifeDay(0))
			f.spend(own, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13)
			f.flush("node-a", own, 14)
			want := int64(140)
			for i, at := range starts {
				f.start("node-b", own, at)
				f.spend(own, 15+i)
				f.flush("node-b", own, 16+i)
				want += 10
			}
			f.want(want, 2, "after")
		})
	}
}

// NOR DOES THE WHOLE HISTORY, derived again after the life began by a clock a year off.
func TestAHistoryDerivedAgainAfterALifeBeganCountsOnce(t *testing.T) {
	t.Parallel()
	for name, off := range map[string]int{"right": 0, "a year behind": -365 * 24, "forty days ahead": 40 * 24} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLifeFleet(t)
			own := f.newFile()
			f.start("node-a", own, onLifeDay(-21*24))
			for day := range 20 {
				f.spend(own, 10-24*day)
			}
			owed := func() {
				if err := own.SetUsageWatermark(t.Context(), onLifeDay(-21*24)); err != nil {
					t.Fatal(err)
				}
			}
			total := func() (input int64) {
				rows, err := usage.Spend(t.Context(), f.log.own.Replicated(), usage.SpendQuery{From: "2026-08-20", To: lifeDay})
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range rows {
					input += r.Input
				}
				return input
			}
			owed()
			f.flush("node-a", own, 11)
			if got := total(); got != 200 {
				t.Fatalf("the premise: the fleet holds %d of twenty days, want 200", got)
			}
			owed()
			f.start("node-b", own, onLifeDay(12+off))
			f.spend(own, 12)
			f.flush("node-b", own, 13)
			if got := total(); got != 210 {
				t.Errorf("the fleet holds %d, want 210", got)
			}
		})
	}
}

// beforeCode is the usage log as a build reads it that doesn't know [usage.Record.Code].
type beforeCode struct{ usage.Domain }

func (beforeCode) RecordFields() statelog.RecordFields {
	return slices.DeleteFunc(usage.Domain{}.RecordFields(), func(f statelog.VersionedField) bool {
		return strings.HasPrefix(f.Name, "Record.Code")
	})
}

// A NODE ROLLED BACK TO THE BUILD BEFORE is not stuck behind the days the newer one
// published: its whole volume came back, so its file is the one that ran last. AND BACK ON
// THE NEWER BUILD it reads those days again, and nothing counts twice or not at all.
//
// Mutation: ask the rows alone, which hold the last record this build could read.
func TestADayOnlyANewerBuildReadsHidesNothingAfterARollback(t *testing.T) {
	t.Parallel()
	q, log := openUsageLog(t)
	at := func(m int) time.Time { return putBackNow.Add(-6*time.Hour + time.Duration(m)*time.Minute) }
	db := openStore(t)
	ev := &events{t: t, db: db}
	older := fleetSeams{db: db, domain: beforeCode{}}
	n := joinFleetWith(t, q, "node-a", putBackNow, older)
	ev.turn(at(0), "seat-1", "alice", "t0", false, time.Second)
	if err := n.publisher.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	n.halt()

	upgraded := joinFleet(t, q, "node-a", putBackNow)
	putRecord(t, upgraded, usage.Record{RecordEnvelope: usage.RecordEnvelope{
		Subject: usage.Subject{Kind: usage.KindSeat, Node: "node-a", Day: lifeDay, Seat: "seat-1"}},
		Handle: "alice", Role: "Dev", Turns: &usage.Turns{Count: 14}, Code: &usage.CodeDay{ChangesOpened: 1},
		FileEdition: 1 << 60})
	upgraded.halt()

	works := func(n *fleetNode, turns ...int) {
		t.Helper()
		reachEnd(t, log, n)
		for _, i := range turns {
			ev.turn(at(i), "seat-1", "alice", fmt.Sprintf("t%d", i), false, time.Second)
			if err := n.publisher.Flush(t.Context()); err != nil {
				t.Errorf("turn %d: %v", i, err)
			}
		}
		reachEnd(t, log, n)
	}
	holds := func(n *fleetNode, lives int, want int64, when string) {
		t.Helper()
		file, err := db.UsageFile(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var turns int64
		if err := n.db.Replicated().Reader().Read(t.Context(), func(tx *sql.Tx) error {
			return tx.QueryRowContext(t.Context(), `SELECT COALESCE(SUM(turns), 0) FROM usage_turns`).Scan(&turns)
		}); err != nil {
			t.Fatal(err)
		}
		if len(file.Lives) != lives || turns != want {
			t.Errorf("%s: the file has %d lives and %d turns are read, want %d and %d", when, len(file.Lives),
				turns, lives, want)
		}
	}
	n = joinFleetWith(t, q, "node-a", putBackNow, older)
	works(n, 10, 11, 12)
	holds(n, 2, 4, "rolled back, which reads the one turn from before")
	n.halt()

	n = joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{db: db})
	works(n, 20)
	holds(n, 2, 18, "on the newer build again")
	peer := joinFleet(t, q, "node-b", putBackNow)
	reachEnd(t, log, peer)
	holds(peer, 2, 18, "on a peer that reads the whole log")
}

// A ROW DATED A DAY OR TWO AHEAD COUNTS ONCE, in the life that wrote it: a clock that ran
// ahead dated it and was set back.
func TestARowOfAClockAheadCountsOnce(t *testing.T) {
	t.Parallel()
	for name, hour := range map[string]int{"2026-09-24": 25, "2026-09-25": 50} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLifeFleet(t)
			own := f.newFile()
			f.run("node-a", own, hour, true)
			if got := f.holdsOf(name); got != 10 {
				t.Fatalf("the premise: node-a published %d of the day, want 10", got)
			}
			f.run("node-b", own, 22, true)
			f.run("node-b", own, hour+1, true)
			if got := f.holdsOf(name); got != 20 {
				t.Errorf("the fleet holds %d of the day, want node-a's 10 and node-b's 10", got)
			}
		})
	}
}

// THE BUSY TIME OF A LIFE BEGUN BY A CLOCK AHEAD counts from when the clock was right again.
//
// Mutation: when a life began is never set back, and nothing counts until that date.
func TestALifeBegunByAClockAheadCountsItsBusyTime(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.newFile()
	f.start("node-a", own, onLifeDay(15+40*24))
	f.running = segmentsRunning{{TurnID: "t-1", AgentID: "seat-1", Handle: "dev", StartedAt: onLifeDay(15)}}
	f.flush("node-a", own, 15)
	f.flush("node-a", own, 17)
	if got, want := f.busy(), 2*time.Hour; got != want {
		t.Errorf("the turn counts for %s, want %s", got, want)
	}
}

// SET RIGHT ONLY AFTER A DAY WAS PUBLISHED, the clock has that day derived again.
//
// Mutation: keep the day's fingerprint, and it stays short until a row of it moves.
func TestAClockSetBackHasItsDaysDerivedAgain(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.newFile()
	f.start("node-a", own, onLifeDay(17))
	(&events{t: t, db: own.DB}).turn(onLifeDay(16), "seat-1", "dev", "t-1", false, time.Hour)
	c := &clock{t: onLifeDay(18)}
	p := f.overBy("node-a", own.DB, c.now)
	for _, flush := range []struct {
		hour int
		want time.Duration
	}{{18, 0}, {14, time.Hour}} {
		c.set(onLifeDay(flush.hour))
		if err := p.Flush(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := f.busy(); got != flush.want {
			t.Errorf("published at %d, the turn counts for %s, want %s", flush.hour, got, flush.want)
		}
	}
}

// AN EARLIER LIFE'S PART OF A DAY IS DERIVED ONCE, and again where a batch in custody that
// settles has more of its rows count.
//
// Mutations: no fingerprint of its own, and each tick derives it; one kept whatever settles,
// and the batch counts nowhere.
func TestAnEarlierLifesPartIsDerivedOnlyWhenItMoved(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.newFile()
	f.run("node-a", own, 1, true)
	batch := store.CustodyBatch{ID: "b-1", Origin: "stateless-1",
		Records: []store.EventRecord{custodyPhase(t, "late", onLifeDay(2), santiago, "seat-1", 5)}}
	if err := own.Events().WriteCustody(t.Context(), batch, onLifeDay(2)); err != nil {
		t.Fatal(err)
	}
	f.start("node-b", own, onLifeDay(3))
	st := &derivations{DB: own.DB}
	p := f.over("node-b", st, 9)
	for hour := 3; hour < 6; hour++ {
		f.spend(own, hour)
		if err := p.Flush(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if st.earlier != 1 || st.current < 3 {
		t.Errorf("three ticks derived the earlier life's part %d times and the current one's %d, want 1 and 3",
			st.earlier, st.current)
	}
	f.want(40, 2, "before the batch settles")
	if err := own.Events().SettleCustody(t.Context(), batch.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.want(45, 2, "after")
}

// derivations is a node's store counting the derivations of the case's day by its life.
type derivations struct {
	*store.DB
	earlier, current int
}

func (s *derivations) UsageForDay(ctx context.Context, w store.UsageWindow) (store.UsageDay, error) {
	switch {
	case w.Label != lifeDay:
	case w.Rows.Until != 0:
		s.earlier++
	default:
		s.current++
	}
	return s.DB.UsageForDay(ctx, w)
}

// WHAT A NODE RUNS NOW COUNTS IN ITS CURRENT LIFE ALONE.
func TestARunningTurnCountsInOneLife(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.newFile()
	f.run("node-a", own, 13, true)
	f.start("node-b", own, onLifeDay(15))
	f.running = segmentsRunning{{TurnID: "t-1", AgentID: "seat-1", Handle: "dev", StartedAt: onLifeDay(15)}}
	f.flush("node-b", own, 16)
	if got := f.busy(); got != time.Hour {
		t.Errorf("the turn's hour counts for %s", got)
	}
}

// busy is the busy time the fleet holds, over every node and day.
func (f *lifeFleet) busy() time.Duration {
	f.t.Helper()
	var busy int64
	if err := f.log.own.Replicated().Read(f.t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(f.t.Context(), `SELECT COALESCE(SUM(busy_ms), 0) FROM usage_turns`).Scan(&busy)
	}); err != nil {
		f.t.Fatal(err)
	}
	return time.Duration(busy) * time.Millisecond
}

// EVERY RECORD OF THIS NODE'S DAYS CARRIES AN EDITION ITS FILE HOLDS, one raised after the
// rows it says were read: a backup taken in between holds the lower one and not those rows.
func TestARecordsEditionIsRaisedAfterItsRowsWereRead(t *testing.T) {
	t.Parallel()
	f := newLifeFleet(t)
	own := f.newFile()
	f.start("node-a", own, onLifeDay(0))
	(&events{t: t, db: own.DB}).phase(onLifeDay(9).AddDate(0, 0, -1), "seat-1", "t-before", "execute", "", 10, 0)
	f.spend(own, 13)
	st := &editionsRead{DB: own.DB, at: map[string]int64{}}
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
	own := f.newFile()
	f.start("node-a", own, onLifeDay(0))
	f.spend(own, 13)
	full := errors.New("the volume is full")
	if err := f.over("node-a", noEdition{own.DB, full}, 15).Flush(t.Context()); !errors.Is(err, full) {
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
	own := openStore(t)
	started(t, own, "node-a", onLifeDay(14))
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

// A LIFE'S SUBJECT IS ITS OWN: neither the node's id alone nor another node's name takes it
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
