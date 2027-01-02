package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/nodestart"
)

// midGrowth is a keeper that starts in the middle of a growth, at step of it, with something at each of its places, old and new. backup is what
// becomes of its last one.
func midGrowth(t *testing.T, step growPart, backup func(context.Context, string) error) (FleetGrowthPart, *growNote) {
	t.Helper()
	dir := t.TempDir()
	s := keeperFile(t, dir, "")
	boot := bootOf(t, s)
	plan := growPlanOf(aFleetGrowth(coord.FleetGrowthMoves), boot, nil)
	patch, places, err := plan.patch("node-a", boot)
	if err != nil {
		t.Fatal(err)
	}
	note := &growNote{ID: growID, Keeper: "node-a", Step: step, Patch: patch, growPlaces: places, Backup: filepath.Join(dir, "last-backup-3f9a2c1e")}
	if err = note.keep(s, "node-a"); err != nil {
		t.Fatal(err)
	}
	for _, at := range slices.Concat(places.Old, places.New, []string{note.Backup}) {
		if err = os.WriteFile(at, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return FleetGrowthPart{Node: "node-a", Settings: s, Boot: boot, Backup: backup, At: func(string) {}, Says: func(string) {}}, note
}

// stands reports of each of at whether something is there.
func whatStands(at ...string) (is []bool) {
	for _, path := range at {
		_, err := os.Lstat(path)
		is = append(is, err == nil)
	}
	return is
}

func settingsText(t *testing.T, s *SettingsFile) string {
	t.Helper()
	file, err := s.File.Now()
	if err != nil {
		t.Fatal(err)
	}
	return string(file.Text())
}

// WHERE THE COMPANY HASN'T MOVED, ITS SERVER GOES ON IN THE SAME START, by the file it had: nothing is left of the new places, the old ones were not
// touched, and it is written down what the move failed by, so that the next start doesn't try it again.
//
// Mutations: end the start with the failure; leave the note as it was; leave a new place, or the backup; clear an old one; change the file.
func TestAServerThatCouldNotMoveGoesOnAsBefore(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		backup func(context.Context, string) error
		edit   string // that somebody made of its file meanwhile
		why    string
	}{
		"its last backup failed":   {backup: func(context.Context, string) error { return errors.New("no space left on device") }, why: "the last backup failed: no space left on device"},
		"its file can't be had so": {edit: "\nstore: {path: a, path: b}\n", why: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, note := midGrowth(t, growWaits, tc.backup)
			if tc.edit != "" {
				writeSettings(t, g.Settings.File.Path(), settingsText(t, g.Settings)+tc.edit)
			}
			was := settingsText(t, g.Settings)
			if moved, err := g.Carry(t.Context()); moved || err != nil {
				t.Fatalf("it moved: %v (%v), want it to go on", moved, err)
			}
			left, err := growNoteOf(g.Settings, "node-a")
			if err != nil || left == nil || left.Step != growFails || !strings.HasPrefix(left.Why, tc.why) || left.Why == "" {
				t.Errorf("the next process finds %+v (%v), want that it failed by %q", left, err, tc.why)
			}
			if got := whatStands(append(slices.Clone(note.Old), append(note.New, note.Backup)...)...); !slices.Equal(got, []bool{true, true, true, false, false, false, false}) {
				t.Errorf("of its old and new places and its backup there are %v, want the old ones", got)
			}
			if now := settingsText(t, g.Settings); now != was {
				t.Errorf("its settings file is\n%s\nwant it as it was", now)
			}
			if moved, err := g.Carry(t.Context()); moved || err != nil {
				t.Errorf("and the next start: %v (%v)", moved, err)
			}
		})
	}
}

// THE LAST BACKUP IS TAKEN BY A PROCESS THAT NOBODY REACHES, whatever the server's file says of who finds it where.
//
// Mutations: leave it the leaf listener, or the other roles; take the port alone from a file that says where others find it.
func TestNobodyReachesTheServerThatTakesTheLastBackup(t *testing.T) {
	t.Parallel()
	boot := bootOf(t, keeperFile(t, t.TempDir(), ""))
	boot.Stream.Leaf = config.StreamLeaf{Host: "10.0.0.1", Port: 7422, Advertise: "core.example.com:7422"}
	was := *boot
	alone := aloneWithItsData(boot)
	if err := alone.Validate(); err != nil {
		t.Errorf("no process starts by it: %v", err)
	}
	if !reflect.DeepEqual(alone.Stream.Leaf, config.StreamLeaf{}) || !slices.Equal(alone.Node.Roles, []string{"data"}) {
		t.Errorf("it has the leaf listener %+v and the roles %v", alone.Stream.Leaf, alone.Node.Roles)
	}
	if !reflect.DeepEqual(*boot, was) {
		t.Error("and what the server itself goes by has changed")
	}
}

// WHAT ANYBODY MAY READ OF IT HOLDS NOTHING OF WHAT WENT WRONG: an error names a path or an address, and the server's log and whoever may see
// the nodes have it.
//
// Mutation: say there what the last backup failed by.
func TestNobodyOutsideReadsWhatAMoveFailedBy(t *testing.T) {
	t.Parallel()
	g, _ := midGrowth(t, growWaits, func(context.Context, string) error { return errors.New("open /srv/acme/last: no space left on device") })
	var read []string
	g.At = func(doing string) { read = append(read, doing) }
	if moved, err := g.Carry(t.Context()); moved || err != nil {
		t.Fatalf("it moved: %v (%v), want it to go on", moved, err)
	}
	if !slices.Equal(read, []string{growBacksUp}) {
		t.Errorf("whoever asks reads %q, want %q alone", read, growBacksUp)
	}
}

// A SERVER THAT IS STOPPED WHILE IT TAKES THE LAST BACKUP HAS NOT FAILED: the next start takes that anew.
//
// Mutation: take a stop for a failure.
func TestAStopOnTheWayIsNoFailure(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	g, note := midGrowth(t, growWaits, func(ctx context.Context, dir string) error {
		if got := whatStands(dir); got[0] {
			t.Error("the backup begins over what an earlier one left")
		}
		stop()
		return ctx.Err()
	})
	if moved, err := g.Carry(ctx); moved || !errors.Is(err, context.Canceled) {
		t.Fatalf("it moved: %v (%v), want the start to end as it was told", moved, err)
	}
	if left, err := growNoteOf(g.Settings, "node-a"); err != nil || !reflect.DeepEqual(left, note) {
		t.Errorf("the next process finds %+v (%v), want %+v", left, err, note)
	}
}

// FROM WHERE THE CLUSTER HAS THE COMPANY THERE IS NO WAY BACK, whatever fails: the server doesn't start by its old file, and keeps the backup.
//
// Mutations: go back; clear the new places; take a last backup of what is old by now.
func TestThereIsNoWayBackOnceTheClusterHasTheCompany(t *testing.T) {
	t.Parallel()
	g, note := midGrowth(t, growEnds, func(context.Context, string) error { return errors.New("a second last backup") })
	writeSettings(t, g.Settings.File.Path(), "store: {path: a, path: b}\n")
	if moved, err := g.Carry(t.Context()); moved || err == nil || !strings.Contains(err.Error(), "the company's data is on three servers now") {
		t.Errorf("it moved: %v (%v), want the start to end", moved, err)
	}
	if left, err := growNoteOf(g.Settings, "node-a"); err != nil || !reflect.DeepEqual(left, note) {
		t.Errorf("the next process finds %+v (%v), want %+v", left, err, note)
	}
	if got := whatStands(append(note.New, note.Backup)...); slices.Contains(got, false) {
		t.Errorf("of its new places and the backup there are %v", got)
	}
}

// ONCE THE DATA IS HERE THE SERVER GOES BY ITS NEW FILE, which has what somebody wrote into the old one meanwhile, and is the same node beside its
// new places. Its old ones are there still, and its backup isn't.
//
// Mutations: put the file there as it was made when the move began; draw another engine's id; clear the old places at once; keep the backup, or
// the patch. One that ended between the two writes: move again.
func TestAServerArrivesAtItsNewPlaces(t *testing.T) {
	t.Parallel()
	g, note := midGrowth(t, growWaits, nil)
	old := nodestart.Beside(g.Boot.Store.Path)
	id, _, err := old.EngineID()
	if err != nil {
		t.Fatal(err)
	}
	if err = old.Started(); err != nil {
		t.Fatal(err)
	}
	_, _, is, err := g.becomes(note)
	if err != nil {
		t.Fatal(err)
	}
	writeSettings(t, g.Settings.File.Path(), settingsText(t, g.Settings)+"backup: {keep_daily: 3}\n")
	if err = g.arrives(t.Context(), note, is); err != nil {
		t.Fatal(err)
	}
	text := settingsText(t, g.Settings)
	file, err := config.ParseNodeFile([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	now, err := file.Becomes(map[string]any{}, nil)
	if err != nil || now.Is.Store.Path != note.New[0] || now.Is.Stream.Replicas != 3 || !strings.Contains(text, "keep_daily") {
		t.Errorf("its settings file is (%v)\n%s", err, text)
	}
	for what, files := range map[string]nodestart.Files{"its new store": nodestart.Beside(note.New[0]), "its old one": old} {
		got, drawn, err := files.EngineID()
		ran, unread := files.HasRun()
		if got != id || drawn || !ran || err != nil || unread != nil {
			t.Errorf("beside %s it is %v, and has run: %v (%v, %v); want %v", what, got, ran, err, unread, id)
		}
	}
	over := func(what string) {
		t.Helper()
		left, err := growNoteOf(g.Settings, "node-a")
		if err != nil || left == nil || left.Step != growOver || left.Since.IsZero() || left.Patch != nil || !reflect.DeepEqual(left.growPlaces, note.growPlaces) {
			t.Errorf("%s, the next process finds %+v (%v), want that it is over", what, left, err)
		}
		if got := whatStands(append(slices.Clone(note.Old), note.Backup)...); !slices.Equal(got, []bool{true, true, true, false}) {
			t.Errorf("%s, of its old places and the backup there are %v, want the places alone", what, got)
		}
	}
	over("once it has arrived")

	g, note = midGrowth(t, growWaits, func(context.Context, string) error { return errors.New("it moves again") })
	between := *g.Boot
	between.Store.Path = note.New[0]
	g.Boot = &between
	if moved, err := g.Carry(t.Context()); moved || err != nil {
		t.Fatalf("one that goes by its new file already moved: %v (%v)", moved, err)
	}
	over("one that was ended on the way")
}
