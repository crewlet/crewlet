package store_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// lifeFile is a node's file at path, whose starts and rows a case writes.
type lifeFile struct {
	*store.DB
	t    *testing.T
	path string
}

func openLifeFile(t *testing.T, path string) *lifeFile {
	t.Helper()
	return openLifeFileWith(t, path, store.Options{})
}

func openLifeFileWith(t *testing.T, path string, opts store.Options) *lifeFile {
	t.Helper()
	db := storetest.OpenNode(t, path, opts)
	t.Cleanup(func() { _ = db.Close() })
	return &lifeFile{DB: db, t: t, path: path}
}

func (f *lifeFile) start(node string, at time.Time) {
	f.t.Helper()
	if err := f.TakeUsageStart(f.t.Context(), node, at); err != nil {
		f.t.Fatal(err)
	}
}

func (f *lifeFile) decide(life string) {
	f.t.Helper()
	if err := f.DecideUsageStarts(f.t.Context(), life); err != nil {
		f.t.Fatal(err)
	}
}

func (f *lifeFile) lives() []store.UsageLife {
	f.t.Helper()
	file, err := f.UsageFile(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return file.Lives
}

// from are the starts the file's lives begin at.
func (f *lifeFile) from() []int64 {
	f.t.Helper()
	var from []int64
	for _, l := range f.lives() {
		from = append(from, l.From)
	}
	return from
}

func (f *lifeFile) wantFrom(when string, want ...int64) {
	f.t.Helper()
	if got := f.from(); !slices.Equal(got, want) {
		f.t.Errorf("%s: the lives begin at starts %v, want %v", when, got, want)
	}
}

// row writes one row of each table that names its start, both dated at.
func (f *lifeFile) row(id string, at time.Time) {
	f.t.Helper()
	if err := f.Events().Append(f.t.Context(), readRecord(f.t, id, at, "seat-1", "p")); err != nil {
		f.t.Fatal(err)
	}
	f.fire(id, at)
}

func (f *lifeFile) fire(label string, at time.Time) {
	f.t.Helper()
	if _, err := f.SQL().ExecContext(f.t.Context(), `INSERT INTO scheduled_runs (scope_type, scope_id,
		schedule_name, fire_label, target_handle, scheduled_at, fired_at, outcome, trace_id, usage_id)
		VALUES ('role', 'Dev', 'digest', ?, 'dev', ?, ?, 'fired', '', `+store.UsageStartNow+`)`,
		label, store.EncodeTime(at), store.EncodeTime(at)); err != nil {
		f.t.Fatal(err)
	}
}

// A LIFE GOES ON WHERE THE FILE RAN LAST, under one node id, and begins at the start itself
// anywhere else. Whichever start the log's check decides last begins one where none did.
func TestALifeGoesOnOnlyWhereTheFileRanLast(t *testing.T) {
	t.Parallel()
	d := openLifeFile(t, filepath.Join(t.TempDir(), "node.db"))
	at := time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)
	proof := d.path + ".start"
	d.row("before", at)

	if err := d.DecideUsageStarts(t.Context(), "node-a~0"); err == nil {
		t.Error("a life began in a file no start was taken in: no row would count in it")
	}
	d.start("node-a", at) // 1
	got := d.lives()
	if len(got) != 1 || got[0].From != 1 || got[0].Node() != "node-a" || got[0].Key == "node-a" || !got[0].Since.Equal(at) {
		t.Fatalf("a new file's lives are %+v, want one from its first start on, under a name of its own", got)
	}
	d.decide("")
	d.start("node-a", at.Add(time.Hour)) // 2, which dies undecided
	d.start("node-a", at.Add(2*time.Hour))
	d.wantFrom("started again", 1)
	d.decide("node-a~1")
	if got = d.lives(); len(got) != 2 || got[1] != (store.UsageLife{From: 2, Key: "node-a~1", Since: at.Add(time.Hour)}) {
		t.Fatalf("the lives are %+v, want the second from start 2 on, when it began", got)
	}

	d.start("node-b", at) // 4
	d.start("node-b", at)
	d.wantFrom("under another id, and again", 1, 2, 4)

	for i, spoil := range []func() error{
		func() error { return os.Remove(proof) },
		func() error { return os.Truncate(proof, 0) },
		func() error { return os.WriteFile(proof, []byte("another start's"), 0o600) },
		func() error { return errors.Join(os.Remove(proof), os.Mkdir(proof, 0o700)) },
	} {
		if err := spoil(); err != nil {
			t.Fatal(err)
		}
		before := len(d.from())
		if err := d.TakeUsageStart(t.Context(), "node-b", at); err != nil && i < 3 {
			t.Fatal(err)
		} else if i == 3 {
			// WHAT CAN'T BE WRITTEN beside it stops the start: the file there could be an older proof.
			if err == nil || !strings.Contains(err.Error(), proof) {
				t.Errorf("a start whose proof can't be written answered %v, want one naming %s", err, proof)
			}
			continue
		}
		if got := len(d.from()); got != before+1 {
			t.Errorf("spoiled %d: the file has %d lives after %d, want one more", i, got, before)
		}
		d.start("node-b", at)
		if got := len(d.from()); got != before+1 {
			t.Errorf("spoiled %d: another life began at the start after", i)
		}
	}
}

// NO COPY OF THE FILE PASSES FOR IT, though no start came between: the copy is made with the
// proof of a start that ends with it. The file itself goes on in its life.
//
// Mutation: no new start after a copy, and the copy put back in the file's place goes on in
// a life whose later days the fleet holds.
func TestACopyNeverPassesForTheFileThatRanLast(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)
	for name, decided := range map[string]bool{"its start was decided": true, "its start was not": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			d := openLifeFile(t, filepath.Join(dir, "node.db"))
			d.start("node-a", at)
			if decided {
				d.decide("")
			}
			d.row("before the copy", at)
			copied := filepath.Join(dir, "copy.db")
			if _, err := d.Backup(t.Context(), copied); err != nil {
				t.Fatal(err)
			}
			d.row("after the copy", at)
			if !decided {
				// THE COPY DECIDED ITS START: what the check finds counts from the next one on.
				d.decide("node-a~1")
				d.wantFrom("decided after the copy", 1, 2)
			}
			d.start("node-a", at)
			if want := map[bool]int{true: 1, false: 2}[decided]; len(d.from()) != want {
				t.Errorf("the file copied has %d lives at its next start, want %d", len(d.from()), want)
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			if err := store.RemoveCopy(d.path); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(copied, d.path); err != nil {
				t.Fatal(err)
			}
			back := openLifeFile(t, d.path)
			back.start("node-a", at)
			back.wantFrom("the copy in its place", 1, 2)
		})
	}
}

// A BACKUP COUNTS ITS ROWS WHERE THE FILE DOES, so one a life began under is made again, once:
// a start begins no second one. One that a life begins under each time is no backup, and
// leaves the file's start as it was.
//
// Mutations: take the copy as it is; make it again for ever.
func TestABackupIsMadeAgainWhereALifeBeganUnderIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		begin, copies int
		refused       bool
	}{
		"none begins": {0, 1, false}, "one begins": {1, 2, false}, "one begins under each": {5, 2, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			copies, begin := 0, 0
			var d *lifeFile
			hold := storetest.DuringCopies(func() {
				if copies++; copies <= begin {
					d.start("node-a", at)
					d.decide(fmt.Sprintf("node-a~%d", copies))
				}
			})
			dir := t.TempDir()
			d = openLifeFileWith(t, filepath.Join(dir, "node.db"), store.Options{WrapDriver: hold.Wrap})
			d.start("node-a", at)
			d.row("before the copy", at)
			copies, begin = 0, tc.begin
			copied := filepath.Join(dir, "copy.db")
			_, err := d.Backup(t.Context(), copied)
			if refused := err != nil; refused != tc.refused || copies != tc.copies {
				t.Fatalf("Backup made %d copies and answered %v, want %d and refused %v", copies, err, tc.copies, tc.refused)
			}
			if tc.refused {
				if left, _ := filepath.Glob(copied + "*"); len(left) != 0 {
					t.Errorf("the backup refused left %v", left)
				}
				return
			}
			back := openLifeFile(t, copied)
			if got, want := back.lives(), d.lives(); !slices.Equal(got, want) {
				t.Errorf("the backup holds the lives %v, want the file's %v", got, want)
			}
		})
	}
}

// AN EARLIER LIFE GOES WITH THE LAST ROW OF ITS STARTS, in either table, whatever the rows'
// dates or the clock of a start say, and in a copy of the file as in the file.
//
// Mutations: only the events are asked; the oldest by its date is taken for the oldest.
func TestALifeGoesWithItsLastRow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := openLifeFile(t, filepath.Join(dir, "node.db"))
	at := time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)
	remove := func(f *lifeFile, table, where string) {
		t.Helper()
		if _, err := f.SQL().ExecContext(t.Context(), `DELETE FROM `+table+` WHERE `+where); err != nil {
			t.Fatal(err)
		}
	}
	d.start("node-a", at)
	d.row("a-1", at.Add(48*time.Hour))
	d.row("a-2", at)
	d.start("node-b", at.Add(-time.Hour)) // 2
	d.row("b", at.Add(-time.Hour))
	d.start("node-c", at) // 3
	d.row("c", at.Add(-2*time.Hour))
	d.start("node-c", at.AddDate(1, 0, 0))
	d.wantFrom("a year ahead, every row there", 1, 2, 3)

	copied := filepath.Join(dir, "copy.db")
	if _, err := d.Backup(t.Context(), copied); err != nil {
		t.Fatal(err)
	}
	for _, f := range []*lifeFile{d, openLifeFile(t, copied)} {
		remove(f, "crewlet_events", "usage_id = 1")
		f.start("node-c", at)
		if got := f.from(); len(got) < 3 || got[0] != 1 {
			t.Errorf("a fire of the first life's is left, and the lives begin at %v", got)
		}
		remove(f, "scheduled_runs", "usage_id = 1")
		f.start("node-c", at)
		if got := f.from(); len(got) < 2 || got[0] != 2 {
			t.Errorf("none of the first life's rows is left, and the lives begin at %v", got)
		}
		remove(f, "crewlet_events", "1 = 1")
		remove(f, "scheduled_runs", "1 = 1")
		f.start("node-c", at)
		if got := f.from(); len(got) != 1 || got[0] < 3 {
			t.Errorf("no row is left, and the lives begin at %v, want the current one alone", got)
		}
	}
}

// WHEN A LIFE BEGAN IS ONLY EVER SET BACK, and the current one's alone.
func TestWhenALifeBeganIsOnlySetBack(t *testing.T) {
	t.Parallel()
	d := openLifeFile(t, filepath.Join(t.TempDir(), "node.db"))
	at := time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)
	d.start("node-a", at)
	d.row("a", at)
	d.start("node-b", at)
	for _, tc := range []struct{ to, want time.Time }{
		{at.Add(time.Hour), at}, {at.Add(-time.Hour), at.Add(-time.Hour)}, {at, at.Add(-time.Hour)},
	} {
		if err := d.LowerUsageSince(t.Context(), tc.to); err != nil {
			t.Fatal(err)
		}
		if got := d.lives(); len(got) != 2 || !got[0].Since.Equal(at) || !got[1].Since.Equal(tc.want) {
			t.Errorf("set back to %s the lives are %+v, want the second since %s", tc.to, got, tc.want)
		}
	}
}

// AN EDITION NEVER GOES DOWN, the clock set back included, and is at least the clock's.
func TestAFilesEditionOnlyRises(t *testing.T) {
	t.Parallel()
	d := open(t)
	at := time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)
	if _, err := d.RaiseUsageEdition(t.Context(), at); err == nil {
		t.Error("a file no start was taken in gave an edition: nothing says whose days it is of")
	}
	if err := d.TakeUsageStart(t.Context(), "node-a", at); err != nil {
		t.Fatal(err)
	}
	last := int64(0)
	for _, now := range []time.Time{at, at, at.Add(-time.Hour), at.Add(time.Minute)} {
		got, err := d.RaiseUsageEdition(t.Context(), now)
		if err != nil {
			t.Fatal(err)
		}
		if got <= last || got < store.EncodeTime(now) {
			t.Errorf("at %s the edition is %d after %d", now, got, last)
		}
		last = got
	}
	if file, err := d.UsageFile(t.Context()); err != nil || file.Edition != last {
		t.Errorf("the file reads back edition %d (%v), want %d", file.Edition, err, last)
	}
}

// EACH LIFE OF A FILE HAS ITS OWN ROWS OF A DAY, the two together the whole day's, and
// what is counted by its length is cut where the second began: the first's days have the
// part before.
func TestADayIsSplitByTheLifeThatWroteItsRows(t *testing.T) {
	t.Parallel()
	d := open(t)
	day := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }
	begun := at(10, 30)
	write := func(recs ...store.EventRecord) {
		t.Helper()
		for _, rec := range recs {
			if err := d.Events().Append(t.Context(), rec); err != nil {
				t.Fatalf("append %s: %v", rec.ID, err)
			}
		}
	}
	fire := (&lifeFile{DB: d, t: t}).fire
	if err := d.TakeUsageStart(t.Context(), "node-a", at(0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := d.DecideUsageStarts(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	write(phaseRecord(t, "a-exec", at(1, 0), "seat-1", "t-a", "execute", "", 100),
		readRecord(t, "a-read", at(2, 0), "seat-1", "p-a"),
		personRecord(t, "a-person", at(2, 0), "maya", 7),
		fetchRecord(t, "a-fetch", at(2, 0), unitFetch("pat:maya", "maya")),
		endedTurn(t, "a-end", at(3, 0), "seat-1", "t-a", types.TurnTally{DurationMS: 60_000, Reviews: 1}))
	fire("a", at(4, 0))
	if err := d.TakeUsageStart(t.Context(), "node-b", begun); err != nil {
		t.Fatal(err)
	}
	// ONE RECORD OF AN HOUR BEFORE the life began, by its writer's clock, and a segment
	// that ran across it.
	write(phaseRecord(t, "b-exec", at(9, 30), "seat-1", "t-b", "execute", "", 1000),
		readRecord(t, "b-read", at(11, 0), "seat-1", "p-b"),
		personRecord(t, "b-person", at(11, 0), "maya", 70),
		fetchRecord(t, "b-fetch", at(11, 0), unitFetch("token:ci", "")),
		segmentEnd(t, "b-end", at(11, 0), "seat-1", "t-b", at(10, 0), time.Hour,
			&types.TurnTally{DurationMS: int(time.Hour.Milliseconds())}))
	fire("b", at(12, 0))

	file, err := d.UsageFile(t.Context())
	if err != nil || len(file.Lives) != 2 {
		t.Fatalf("the file's lives are %+v (%v), want two", file.Lives, err)
	}
	whole := usageDayOf(day, day.Add(24*time.Hour))
	first, second := whole, whole
	first.Rows = &store.UsageRows{Until: file.Lives[1].From}
	second.Rows = &store.UsageRows{From: file.Lives[1].From, Since: file.Lives[1].Since}
	for _, tc := range []struct {
		name string
		w    store.UsageWindow
		want usageTally
		busy time.Duration
		fire string
	}{
		{"the first life", first, usageTally{spend: 100, turns: 1, reviewed: 1, firstPass: 1, reads: 1, person: 7,
			repo: 1, duration: time.Minute}, 0, "a"},
		{"the second", second, usageTally{spend: 1000, turns: 1, reads: 1, person: 70, repo: 1,
			duration: time.Hour}, 30 * time.Minute, "b"},
	} {
		if got, _ := tallyOf(t, d, tc.w); got != tc.want {
			t.Errorf("%s has %+v of the day, want %+v", tc.name, got, tc.want)
		}
		if busy, working := busyOn(t, d, tc.w, "seat-1"), workingOn(t, d, tc.w, "seat-1"); busy != tc.busy || working != tc.busy {
			t.Errorf("%s is busy %s and works %s, want %s", tc.name, busy, working, tc.busy)
		}
		derived, err := d.UsageForDay(t.Context(), tc.w)
		if err != nil {
			t.Fatal(err)
		}
		if len(derived.Schedules) != 1 || len(derived.Schedules[0].Fires) != 1 ||
			derived.Schedules[0].Fires[0].FireLabel != tc.fire {
			t.Errorf("%s has the fires %+v, want %s alone", tc.name, derived.Schedules, tc.fire)
		}
	}
}
