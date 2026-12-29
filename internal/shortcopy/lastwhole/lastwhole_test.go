package lastwhole

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// store is a member's store directory with one stream, S, whose raft group is G.
type store struct {
	t         *testing.T
	dir       string
	live, log string
}

func newStore(t *testing.T, blocks map[string]string) store {
	t.Helper()
	dir := t.TempDir()
	s := store{t: t, dir: dir, live: filepath.Join(dir, "live"), log: filepath.Join(dir, "log")}
	s.must(os.MkdirAll(s.live, 0o700), os.MkdirAll(filepath.Join(s.log, BlocksDir), 0o700),
		os.MkdirAll(filepath.Join(s.log, snapshotsDir), 0o700))
	for name, content := range blocks {
		s.write(name, content)
	}
	return s
}

func (s store) must(errs ...error) {
	s.t.Helper()
	if err := errors.Join(errs...); err != nil {
		s.t.Fatal(err)
	}
}

// write puts another file in the place of the block name, as a server that compacts it does.
func (s store) write(name, content string) {
	s.t.Helper()
	at := filepath.Join(s.live, name)
	s.must(os.WriteFile(at+".tmp", []byte(content), 0o600), os.Rename(at+".tmp", at))
}

// appends goes on with the block name where it ends.
func (s store) appends(name, content string) {
	s.t.Helper()
	f, err := os.OpenFile(filepath.Join(s.live, name), os.O_APPEND|os.O_WRONLY, 0)
	s.must(err)
	_, err = f.WriteString(content)
	s.must(err, f.Close())
}

func (s store) open() *Sets {
	s.t.Helper()
	sets, err := Open(s.dir)
	s.must(err)
	return sets
}

// renew renews the set of S by whatever is gone.
func (s store) renew(sets *Sets, c Copy) {
	s.t.Helper()
	gone, err := sets.Gone("S", s.live)
	s.must(err, sets.Renew("S", c, s.live, gone), sets.Note())
}

// kept is what the set of S holds, by name.
func (s store) kept() map[string]string {
	s.t.Helper()
	dir := s.open().Blocks("S")
	names, _, err := BlocksIn(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	s.must(err)
	out := map[string]string{}
	for _, name := range names {
		body, err := os.ReadFile(filepath.Join(dir, name))
		s.must(err)
		out[name] = string(body)
	}
	return out
}

func (s store) wants(when string, want map[string]string) {
	s.t.Helper()
	if got := s.kept(); !maps.Equal(got, want) {
		s.t.Errorf("%s: the set holds %q, want %q", when, got, want)
	}
}

var noon = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

// WHAT THE SERVER REMOVES OR WRITES ANEW STAYS IN THE SET until that is renewed, and is named before: a leader whose copy is
// short makes it do both.
//
// Mutation: copy no name; answer nothing as gone, or leave out what was written anew; or renew without removing what is.
func TestABlockThatTheServerDropsStaysUntilTheSetIsRenewed(t *testing.T) {
	t.Parallel()
	s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two two", "10.blk": "ten"})
	sets := s.open()
	s.renew(sets, Copy{Group: "G", At: noon, Messages: 6})
	if c, _ := s.open().Of("S"); c.Block != "10.blk" || c.Length != 3 || c.Messages != 6 {
		t.Errorf("the next start is told of %+v, want the last block and its length of then", c)
	}
	s.must(os.Remove(filepath.Join(s.live, "1.blk")))
	s.write("2.blk", "two")
	s.appends("10.blk", " and on")
	s.write("11.blk", "new")
	s.wants("before it is renewed", map[string]string{"1.blk": "one", "2.blk": "two two", "10.blk": "ten and on"})
	gone, err := s.open().Gone("S", s.live)
	if want := []string{"1.blk", "2.blk"}; err != nil || !slices.Equal(gone.Names, want) || gone.Bytes != 10 {
		t.Errorf("gone is %+v (%v), want %q of 10 bytes", gone, err, want)
	}
	s.renew(sets, Copy{Group: "G", At: noon.Add(time.Minute)})
	s.wants("once it is", map[string]string{"2.blk": "two", "10.blk": "ten and on", "11.blk": "new"})
}

// A BLOCK THAT GOES AFTER SOMEBODY ASKED WHAT IS GONE keeps its name until it was asked for too: nobody has judged yet why.
//
// Mutation: have Renew remove every name whose block isn't there.
func TestABlockThatWentSinceIsLeftForTheNextLook(t *testing.T) {
	t.Parallel()
	s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two"})
	sets := s.open()
	s.renew(sets, Copy{Group: "G", At: noon})
	gone, err := sets.Gone("S", s.live)
	s.must(err, os.Remove(filepath.Join(s.live, "1.blk")))
	s.write("2.blk", "t")
	s.must(sets.Renew("S", Copy{Group: "G", At: noon}, s.live, gone))
	s.wants("renewed by an older look", map[string]string{"1.blk": "one", "2.blk": "two"})
	if gone, err = sets.Gone("S", s.live); err != nil || len(gone.Names) != 2 {
		t.Errorf("the next look finds %+v gone (%v), want both", gone, err)
	}
}

// A SERVER THAT PLAYS ITS LOG AGAIN CUTS A BLOCK IN PLACE, so a start copies those written since the log's last snapshot. One
// whose log holds nothing since cuts none, and copying would take room for nothing. A second crash takes no more.
//
// Mutation: copy nothing; copy where the log holds no entry; copy blocks from before the snapshot; or copy one again.
func TestAStartCopiesWhatItsServerMayCut(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		log      string // What the raft log's block holds.
		snapshot bool
		blocks   int
		want     map[string]string // After the server cut both blocks in place.
	}{
		"entries since the snapshot":       {log: "an entry that is longer than a mark of thirty bytes", snapshot: true, blocks: 1, want: map[string]string{"1.blk": "o", "2.blk": "two"}},
		"entries, and no snapshot yet":     {log: "an entry that is longer than a mark of thirty bytes", blocks: 2, want: map[string]string{"1.blk": "one", "2.blk": "two"}},
		"nothing since the snapshot":       {log: "a mark that is of thirty bytes", snapshot: true, want: map[string]string{"1.blk": "o", "2.blk": "t"}},
		"no log, as of a stream made anew": {snapshot: true, want: map[string]string{"1.blk": "o", "2.blk": "t"}},
	} {
		s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two"})
		s.renew(s.open(), Copy{Group: "G", At: noon})
		at := func(path string, written time.Time) { s.must(os.Chtimes(path, written, written)) }
		at(filepath.Join(s.live, "1.blk"), noon.Add(-2*snapshotTakes))
		at(filepath.Join(s.live, "2.blk"), noon.Add(-snapshotTakes/2)) // Of what the snapshot has, and since.
		if c.log != "" {
			s.must(os.WriteFile(filepath.Join(s.log, BlocksDir, "7.blk"), []byte(c.log), 0o600))
		}
		if c.snapshot {
			snap := filepath.Join(s.log, snapshotsDir, "snap.1.5")
			s.must(os.WriteFile(snap, nil, 0o600))
			at(snap, noon)
		}
		start := func() int {
			n, _, err := BeforeStart(s.dir, func(string) string { return s.log }, func(string) string { return s.live })
			s.must(err)
			return n
		}
		if n := start(); n != c.blocks {
			t.Errorf("%s: %d blocks are copied, want %d", name, n, c.blocks)
		}
		if n := start(); n != 0 {
			t.Errorf("%s: a second crash copies %d more", name, n)
		}
		for _, block := range []string{"1.blk", "2.blk"} {
			s.must(os.Truncate(filepath.Join(s.live, block), 1))
		}
		s.wants(name, c.want)
	}
}

// WHAT A SERVER CUT OFF AND WROTE AGAIN IS NOT GONE, so a crash leaves nothing to judge where nothing was lost.
//
// Mutation: go by the file alone, or by its length.
func TestABlockWrittenAgainAsItWasIsNotGone(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		now  string
		gone bool
	}{
		"as it was":      {now: "two"},
		"and more":       {now: "two and more"},
		"less":           {now: "tw", gone: true},
		"something else": {now: "owt and more", gone: true},
	} {
		s := newStore(t, map[string]string{"2.blk": "two"})
		sets := s.open()
		s.renew(sets, Copy{Group: "G", At: noon})
		s.write("2.blk", c.now)
		gone, err := sets.Gone("S", s.live)
		if err != nil || (len(gone.Names) > 0) != c.gone {
			t.Errorf("%s: gone is %+v (%v), want %v", name, gone, err, c.gone)
		}
		s.renew(sets, Copy{Group: "G", At: noon})
		s.appends("2.blk", "!")
		s.wants(name+", renewed", map[string]string{"2.blk": c.now + "!"})
	}
}

// WHERE ROOM IS SHORT ONLY WHAT TAKES ANY GOES, and the set says that it lacks blocks until it is renewed.
//
// Mutation: remove the names that share a block with the server; or forget that some went.
func TestGivingUpLeavesWhatTakesNoRoom(t *testing.T) {
	t.Parallel()
	s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two"})
	sets := s.open()
	s.renew(sets, Copy{Group: "G", At: noon})
	s.must(os.Remove(filepath.Join(s.live, "1.blk")))
	gone, err := sets.Gone("S", s.live)
	s.must(err, sets.GiveUp("S", gone), sets.Note())
	s.wants("given up", map[string]string{"2.blk": "two"})
	if c, _ := s.open().Of("S"); !c.Lacks || c.Group != "G" {
		t.Errorf("the set says %+v, want that it lacks blocks", c)
	}
	s.renew(sets, Copy{Group: "G", At: noon})
	if c, _ := sets.Of("S"); c.Lacks {
		t.Error("renewed, the set still says that it lacks blocks")
	}
	s.must(sets.Drop("S"), sets.Note())
	if _, err := os.Stat(filepath.Join(s.dir, Dir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("with its last set gone the directory is still there (%v)", err)
	}
}

// A NOTE THAT CAN'T BE READ TAKES NO SET AWAY: its blocks may be the only ones left.
//
// Mutation: go by the note for which sets there are.
func TestASetOutlastsItsNote(t *testing.T) {
	t.Parallel()
	s := newStore(t, map[string]string{"1.blk": "one"})
	s.renew(s.open(), Copy{Group: "G", At: noon})
	s.must(os.WriteFile(filepath.Join(s.dir, Dir, noteFile), []byte("{"), 0o600))
	sets, err := Open(s.dir)
	if c, kept := sets.Of("S"); err == nil || !kept || c != (Copy{}) {
		t.Errorf("read as %+v, kept %v (%v), want a set that nothing is known of, and an error", c, kept, err)
	}
	s.wantsAnyway(sets, map[string]string{"1.blk": "one"})
}

func (s store) wantsAnyway(sets *Sets, want map[string]string) {
	s.t.Helper()
	names, _, err := BlocksIn(sets.Blocks("S"))
	if err != nil || len(names) != len(want) {
		s.t.Errorf("the set holds %q (%v), want %q", names, err, want)
	}
}
