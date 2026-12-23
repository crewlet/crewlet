package backupschedule

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
)

// WHAT STAYS IS THE NEWEST FEW, AND THE LAST OF EACH OF THE NEWEST DAYS THAT HAVE
// ONE, whatever order they are read in and however long the node was off.
//
// Mutation: count calendar days rather than days with a backup, and the node
// that was off for a fortnight loses its history on its first day back.
func TestWhichBackupsStay(t *testing.T) {
	t.Parallel()
	at := func(day, hour int) time.Time { return time.Date(2026, 3, day, hour, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name  string
		keep  Keep
		held  []time.Time
		drops []time.Time
	}{
		{"nothing held", Keep{Last: 2, Daily: 3}, nil, nil},
		{"fewer than are kept", Keep{Last: 2, Daily: 3}, []time.Time{at(1, 0), at(1, 6)}, nil},
		{"two recent and three days'", Keep{Last: 2, Daily: 3},
			[]time.Time{at(1, 18), at(2, 12), at(2, 18), at(3, 12), at(3, 18), at(4, 0), at(4, 6), at(4, 12)},
			[]time.Time{at(4, 0), at(3, 12), at(2, 12), at(1, 18)}},
		{"no daily ones", Keep{Last: 1}, []time.Time{at(1, 0), at(2, 0), at(3, 0)},
			[]time.Time{at(2, 0), at(1, 0)}},
		{"a fortnight off", Keep{Last: 1, Daily: 3},
			[]time.Time{at(1, 0), at(2, 0), at(16, 0), at(16, 6)}, []time.Time{at(16, 0)}},
		{"a day's edge, in UTC wherever the clock is", Keep{Last: 1, Daily: 2},
			[]time.Time{at(1, 23), at(2, 0).In(time.FixedZone("west", -8*3600)), at(2, 1)},
			[]time.Time{at(2, 0)}},
		{"read in any order", Keep{Last: 1}, []time.Time{at(3, 0), at(1, 0), at(2, 0)},
			[]time.Time{at(2, 0), at(1, 0)}},
	} {
		if got := tc.keep.drops(tc.held); !slices.EqualFunc(got, tc.drops, time.Time.Equal) {
			t.Errorf("%s: %+v lets go of %v, want %v", tc.name, tc.keep, got, tc.drops)
		}
	}
}

// A FILE TWO BACKUPS SHARE IS GIVEN BACK WITH THE LAST OF THEM, and not at all
// while one that stays, or somebody's own, still names it.
//
// Mutation: count a file at its first name, and the shared kilobytes are
// promised twice, the second time by a backup that gives back nothing.
func TestOnlyWhatNothingElseNamesIsGivenBack(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := func(parts ...string) string { return filepath.Join(append([]string{root}, parts...)...) }
	write := func(size int, parts ...string) string {
		at := path(parts...)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		return at
	}
	link := func(from string, parts ...string) {
		at := path(parts...)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(from, at); err != nil {
			t.Fatal(err)
		}
	}
	write(1, "old", "store.db")
	link(write(1000, "old", "objects", "two"), "mid", "objects", "two")
	link(write(20000, "old", "objects", "kept"), "new", "objects", "kept")
	link(write(300000, "mid", "objects", "elsewhere"), "somebody", "elsewhere")
	write(4, "mid", "store.db")
	write(5000000, "new", "store.db")

	got, err := givesBack(t.Context(), []string{path("old"), path("mid")})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 1005}; !slices.Equal(got, want) {
		t.Errorf("removing the old one then the next gives back %v, want %v", got, want)
	}
	if _, err := givesBack(t.Context(), []string{path("gone")}); err == nil {
		t.Error("a directory that cannot be read gives back a figure")
	}
}

// A NODE'S BACKUPS HOLD WHAT THEIR DISK HAS AGAIN ONCE THEY HAVE GONE: each one's
// own files, what a stop left of one or of a test restore with them, and the
// company's files once, as the newest that is whole sums them, since the backups
// share them. Files on the broker are in every backup's own copy of its stream, so
// they are counted there.
// Nothing of somebody else's counts, and a node that never took one holds none.
//
// Mutations: sum the shared files too, and they count with every backup; take the
// oldest's sum, and what the company added since is missing; count every
// directory, and somebody else's is this node's to give back.
func TestTheBackupsHoldTheSharedFilesOnce(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	if got, err := Holds(n.opts.Dir); err != nil || got != 0 {
		t.Fatalf("a node that never took a backup holds %d bytes of them (%v), want none", got, err)
	}
	var manifests int64
	take := func(ago time.Duration, objects string) {
		t.Helper()
		dir := filepath.Join(n.opts.Dir, noon.Add(-ago).Format(Layout))
		n.write(filepath.Join(dir, "store.db"), 1000)
		n.write(filepath.Join(dir, "streams", "one"), 200)
		n.write(filepath.Join(dir, backup.ObjectsDirName, "files", "shared"), 30000)
		if objects == "" {
			return
		}
		body := []byte(`{"objects":` + objects + `}`)
		if err := os.WriteFile(filepath.Join(dir, backup.ManifestName), body, 0o600); err != nil {
			t.Fatal(err)
		}
		manifests += int64(len(body))
	}
	take(50*time.Hour, `{"dir":"objects/files","objects":1,"bytes":30000}`)
	take(8*time.Hour, `{"dir":"objects/files","objects":2,"bytes":700000}`)
	take(2*time.Hour, "")
	n.write(filepath.Join(n.opts.Dir, scratchDir, "store.db"), 40)
	n.write(filepath.Join(n.opts.Dir, "somebody-elses", "store.db"), 5000000)
	n.write(filepath.Join(n.opts.Dir, noon.Format(Layout)+".tar"), 5000000)

	if got, err := Holds(n.opts.Dir); err != nil || got != 3*1200+40+700000+manifests {
		t.Errorf("three backups hold %d bytes (%v), want each one's 1200, the test restore's 40, the two "+
			"manifests' %d and the newest whole one's 700000 of files", got, err, manifests)
	}
	take(time.Hour, `{"stream":"OBJ_crewlet_files","objects":2,"bytes":900000}`)
	if got, err := Holds(n.opts.Dir); err != nil || got != 4*1200+40+700000+manifests {
		t.Errorf("a fourth whose files ride a stream brings it to %d bytes (%v), want its own 1200 and "+
			"its manifest more", got, err)
	}
}
