package lastwhole

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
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

// HOW MANY MESSAGES A COPY DROPPED is what it held and what was written since, less what it holds: neither the last sequence nor
// the count says it alone.
//
// Mutation: go by the counts alone; or by the sequences alone.
func TestACopyDroppedWhatItHeldAndGotAndHasNoMore(t *testing.T) {
	t.Parallel()
	was := Copy{Messages: 100, First: 101, Last: 200}
	for name, c := range map[string]struct {
		later   Copy
		dropped uint64
		dense   bool
	}{
		"nothing":                 {later: was, dense: true},
		"what was written since":  {later: Copy{Messages: 100, First: 111, Last: 210}, dropped: 10, dense: true},
		"from its middle":         {later: Copy{Messages: 90, First: 101, Last: 200}, dropped: 10},
		"all of it":               {later: Copy{First: 201, Last: 200}, dropped: 100, dense: true},
		"cut down at its end":     {later: Copy{Messages: 50, First: 101, Last: 150}, dropped: 50, dense: true},
		"more than it could have": {later: Copy{Messages: 120, First: 101, Last: 205}},
	} {
		if got := was.Dropped(c.later); got != c.dropped || c.later.Dense() != c.dense {
			t.Errorf("%s: %d dropped, and dense %v, want %d and %v", name, got, c.later.Dense(), c.dropped, c.dense)
		}
	}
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

// A SERVER GOES ON WRITING THE LAST BLOCK, and one that plays its log again cuts others in place, so a start copies the last
// one always, and those written since the log's last snapshot. One whose log holds nothing since cuts none, and copying them
// would take room for nothing. A second crash takes no more.
//
// Mutation: copy nothing; copy the last one only where the log holds an entry; copy others where it holds none, or from before
// the snapshot; or copy one again.
func TestAStartCopiesWhatItsServerMayCut(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		log      string // What the raft log's block holds.
		snapshot bool
		blocks   int
		want     map[string]string // After the server cut both blocks in place.
	}{
		"entries since the snapshot":       {log: "an entry that is longer than a mark of thirty bytes", snapshot: true, blocks: 2, want: map[string]string{"1.blk": "o", "2.blk": "two", "3.blk": "three"}},
		"entries, and no snapshot yet":     {log: "an entry that is longer than a mark of thirty bytes", blocks: 3, want: map[string]string{"1.blk": "one", "2.blk": "two", "3.blk": "three"}},
		"nothing since the snapshot":       {log: "a mark that is of thirty bytes", snapshot: true, blocks: 1, want: map[string]string{"1.blk": "o", "2.blk": "t", "3.blk": "three"}},
		"no log, as of a stream made anew": {snapshot: true, blocks: 1, want: map[string]string{"1.blk": "o", "2.blk": "t", "3.blk": "three"}},
	} {
		s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two", "3.blk": "three"})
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
			did, err := BeforeStart(s.dir, s.way(1<<40, 0), func(string) string { return s.log })
			s.must(err)
			return did.Copied
		}
		if n := start(); n != c.blocks {
			t.Errorf("%s: %d blocks are copied, want %d", name, n, c.blocks)
		}
		if n := start(); n != 0 {
			t.Errorf("%s: a second crash copies %d more", name, n)
		}
		for _, block := range []string{"1.blk", "2.blk", "3.blk"} {
			s.must(os.Truncate(filepath.Join(s.live, block), 1))
		}
		s.wants(name, c.want)
	}
}

// A START GOES BY WHAT ITS SERVER WILL READ: a log it finds under another name than the last look did may hold entries, and the
// half of a snapshot that it was killed over is none.
//
// Mutation: take a log that isn't there for an empty one; or count every file beside the snapshots.
func TestAStartGoesByWhatItsServerReads(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(s store)
		blocks int
	}{
		"as it was noted":        {change: func(store) {}, blocks: 2},
		"the log is another one": {change: func(s store) { s.must(os.RemoveAll(s.log)) }, blocks: 3},
		"killed over a snapshot": {change: func(s store) {
			s.must(os.WriteFile(filepath.Join(s.log, snapshotsDir, "snap.1.9.tmp"), nil, 0o600)) // Of now.
		}, blocks: 2},
	} {
		s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two", "3.blk": "three"})
		s.renew(s.open(), Copy{Group: "G", At: noon})
		snap := filepath.Join(s.log, snapshotsDir, "snap.1.5")
		s.must(os.WriteFile(filepath.Join(s.log, BlocksDir, "7.blk"), []byte("an entry that is longer than a mark of thirty bytes"), 0o600),
			os.WriteFile(snap, nil, 0o600))
		for path, at := range map[string]time.Time{snap: noon, filepath.Join(s.live, "1.blk"): noon.Add(-2 * snapshotTakes), filepath.Join(s.live, "2.blk"): noon} {
			s.must(os.Chtimes(path, at, at))
		}
		c.change(s)
		if did, err := BeforeStart(s.dir, s.way(1<<40, 0), func(string) string { return s.log }); err != nil || did.Copied != c.blocks {
			t.Errorf("%s: %d blocks are copied (%v), want %d", name, did.Copied, err, c.blocks)
		}
	}
}

// A MEMBER THAT STOPPED CLEANLY HAS NOTHING TO SAY AT ITS START, though its server dropped the last block since the last look, as
// it does all the time where mail is read. What a start that was killed left half copied goes.
//
// Mutation: hand on that the server hasn't got a block; or leave the half.
func TestAStartWithTheLastBlockGoneSaysNothing(t *testing.T) {
	t.Parallel()
	s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two"})
	s.renew(s.open(), Copy{Group: "G", At: noon})
	half := filepath.Join(s.open().Blocks("S"), "1.blk"+unfinished)
	s.must(os.Remove(filepath.Join(s.live, "2.blk")), os.WriteFile(half, []byte("o"), 0o600))
	if did, err := BeforeStart(s.dir, s.way(1<<40, 0), func(string) string { return s.log }); err != nil || did.Copied != 0 {
		t.Errorf("a start copies %d blocks and says %v, want neither", did.Copied, err)
	}
	s.wants("once started", map[string]string{"1.blk": "one", "2.blk": "two"})
	if _, err := os.Stat(half); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the half copied block is still there (%v)", err)
	}
}

// A COPY STAYS UNTIL THE SERVER'S OWN BLOCK HAS TAKEN ITS NAME: whoever is killed over a renewal, or finds the block dropped just
// then, still has what it held.
//
// Mutation: remove the copy first.
func TestACopyStaysUntilTheServersBlockHasItsName(t *testing.T) {
	t.Parallel()
	s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two"})
	sets := s.open()
	s.renew(sets, Copy{Group: "G", At: noon})
	_, err := sets.Settle("S", s.live)
	s.must(err)
	gone, err := sets.Gone("S", s.live)
	s.must(err, os.Remove(filepath.Join(s.live, "2.blk")), sets.Renew("S", Copy{Group: "G", At: noon}, s.live, gone))
	s.wants("renewed as the server drops the block", map[string]string{"1.blk": "one", "2.blk": "two"})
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

// A SET THAT WAS GIVEN UP IS GONE WHOLE, for half a stream's blocks help nobody, and says that it is until it is renewed.
//
// Mutation: leave the names that share a block with the server; or forget that they went.
func TestASetIsGivenUpWhole(t *testing.T) {
	t.Parallel()
	s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two"})
	sets := s.open()
	s.renew(sets, Copy{Group: "G", At: noon})
	s.must(os.Remove(filepath.Join(s.live, "1.blk")), sets.GiveUp("S", Copy{}), sets.Note())
	s.wants("given up", nil)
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
	if c, kept := sets.Of("S"); err == nil || !kept || !reflect.DeepEqual(c, Copy{}) {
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

// A DOUBT STAYS UNTIL THE SET IS RENEWED, also through a restart, and WHAT WAS HEARD IS WRITTEN ONCE, not at each look every few seconds.
//
// Mutation: go by the last word; write no doubt that comes alone; or write at each look.
func TestWhatWasHeardSinceIsWrittenOnceAndStays(t *testing.T) {
	t.Parallel()
	s := newStore(t, map[string]string{"1.blk": "one"})
	s.renew(s.open(), Copy{Group: "G", At: noon, Runs: map[string]string{"a": "a1", "b": "b1"}})
	sets, note := s.open(), filepath.Join(s.dir, Dir, noteFile)
	sets.Follow("another", map[string]string{"a": "a1"}, true, true)
	restarted := map[string]string{"a": "a1", "b": "b2"}
	for _, c := range []struct {
		heard         string
		runs          map[string]string
		doubt, short  bool
		writes        bool
		stays, lacked bool
	}{
		{"nothing new", map[string]string{"a": "a1", "b": "b1"}, false, false, false, false, false},
		{"a restart", restarted, false, false, true, false, false},
		{"a doubt", restarted, true, false, true, true, false},
		{"the same doubt", restarted, true, false, false, true, false},
		{"none any more", restarted, false, false, false, true, false},
		{"a short copy", restarted, false, true, true, true, true},
		{"the same one", restarted, false, true, false, true, true},
		{"none any more, nor a doubt", restarted, false, false, false, true, true},
	} {
		before, err := os.Stat(note)
		s.must(err)
		sets.Follow("S", c.runs, c.doubt, c.short)
		s.must(sets.Note())
		after, err := os.Stat(note)
		s.must(err)
		if writes := !os.SameFile(before, after); writes != c.writes {
			t.Errorf("%s: the note is written %t, want %t", c.heard, writes, c.writes)
		}
		if of, _ := s.open().Of("S"); of.Doubt != c.stays || of.Short != c.lacked || !maps.Equal(of.Runs, c.runs) {
			t.Errorf("%s: the next run reads %+v, want these runs, a doubt %t and a short copy %t", c.heard, of, c.stays, c.lacked)
		}
	}
	if of, kept := s.open().Of("another"); kept {
		t.Errorf("a stream without a set has got the note %+v", of)
	}
	s.renew(sets, Copy{Group: "G", At: noon.Add(time.Minute), Runs: restarted})
	if of, _ := s.open().Of("S"); of.Doubt || of.Short {
		t.Error("the renewed set is in doubt still")
	}
	sets.Follow("S", restarted, false, true)
	if of, _ := sets.Of("S"); !of.Doubt || !of.Short {
		t.Errorf("a short copy alone leaves %+v, want a doubt too", of)
	}
	s.renew(sets, Copy{Group: "G", At: noon.Add(2 * time.Minute), Runs: restarted})
	if of, _ := s.open().Of("S"); of.Doubt || of.Short {
		t.Error("the renewed set is in doubt still")
	}
}
