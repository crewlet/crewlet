package lastwhole

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// way is a volume with free bytes left, of which others need leave.
func (s store) way(free, leave int64) Way {
	return Way{Free: free, Used: 1 << 40, Leave: leave, Live: func(string) string { return s.live }}
}

// A SET ENDS WHERE THE COPY ENDED AT ITS LOOK. The server notes in the last block what a short leader had it drop, so with a
// byte more a reader of the set would drop that too.
//
// Mutation: copy the last block whole; copy one by the server's name alone, so that what it has replaced stays as long as it
// got; leave a block that came after the look; or copy one again.
func TestASetEndsWhereTheCopyEndedAtItsLook(t *testing.T) {
	t.Parallel()
	want := map[string]string{"1.blk": "one", "2.blk": "two"}
	for name, after := range map[string]func(s store){
		"written on": func(store) {},
		"rewritten":  func(s store) { s.write("2.blk", "2") },
		"dropped":    func(s store) { s.must(os.Remove(filepath.Join(s.live, "2.blk"))) },
		"a look that wasn't noted": func(s store) {
			s.write("3.blk", "three")
			s.must(os.Link(filepath.Join(s.live, "3.blk"), filepath.Join(s.open().Blocks("S"), "3.blk")))
		},
	} {
		s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two"})
		s.renew(s.open(), Copy{Group: "G", At: noon})
		s.appends("2.blk", " and a removal")
		after(s)
		sets := s.open() // As the next run would.
		copied, err := sets.Settle("S", s.live)
		if s.must(err); copied != 3 {
			t.Errorf("%s: %d bytes are copied, want the 3 of then", name, copied)
		}
		s.wants(name, want)
		if copied, err = sets.Settle("S", s.live); err != nil || copied != 0 {
			t.Errorf("%s: %d bytes are copied again (%v)", name, copied, err)
		}
		if strings.HasPrefix(name, "written") {
			s.appends("2.blk", "!")
			s.wants(name+", and on", want)
			s.renew(sets, Copy{Group: "G", At: noon.Add(time.Minute)})
			s.appends("2.blk", "!")
			s.wants("renewed", map[string]string{"1.blk": "one", "2.blk": "two and a removal!!"})
		}
	}
}

// A SET THAT NOBODY NOTED THE END OF keeps all it has, in a file of its own.
//
// Mutation: go by the note's zero length.
func TestASetWithoutANoteIsCopiedAsItIs(t *testing.T) {
	t.Parallel()
	s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two"})
	s.renew(s.open(), Copy{Group: "G", At: noon})
	s.must(os.Remove(filepath.Join(s.dir, Dir, noteFile)))
	if copied, err := s.open().Settle("S", s.live); err != nil || copied != 3 {
		t.Errorf("%d bytes are copied (%v), want the last block's 3", copied, err)
	}
	s.appends("2.blk", " and on")
	s.wants("without a note", map[string]string{"1.blk": "one", "2.blk": "two"})
}

// WHAT KEEPS DATA IS NEVER WHY A VOLUME IS FULL: a name counts for its block's size while the server has the block too, since the
// server may drop it at any time and write as much anew. What only the set has is gone from the free room already, and counts
// again only until the server has written as much, or as much as the stream's leader holds.
//
// Mutation: count only what the server dropped; count that for good; or leave out what the leader holds.
func TestANameCostsItsBlocksSizeBeforeTheServerDropsIt(t *testing.T) {
	t.Parallel()
	s := newStore(t, map[string]string{"1.blk": "one", "2.blk": "two"})
	sets := s.open()
	s.renew(sets, Copy{Group: "G", At: noon})
	for _, step := range []struct {
		what  string
		does  func()
		leads int64
		want  Room
	}{
		{"the server has both", func() {}, 0, Room{Named: 6, Owed: 6}},
		{"it writes on", func() { s.write("3.blk", "3") }, 0, Room{Named: 6, Owed: 6}},
		{"the leader has more", func() {}, 9, Room{Named: 6, Owed: 8}},
		{"the last one is a copy", func() { _, err := sets.Settle("S", s.live); s.must(err) }, 0, Room{Named: 6, Taken: 3, Owed: 3}},
		{"it drops both", func() { s.must(os.RemoveAll(s.live), os.MkdirAll(s.live, 0o700)) }, 5, Room{Named: 6, Taken: 6, Owed: 6}},
		{"it has written some again", func() { s.write("4.blk", "four") }, 0, Room{Named: 6, Taken: 6, Owed: 2}},
		{"and more than before", func() { s.write("5.blk", "five") }, 0, Room{Named: 6, Taken: 6}},
		{"less than the leader has", func() {}, 10, Room{Named: 6, Taken: 6, Owed: 2}},
	} {
		step.does()
		if got, err := sets.Room("S", s.live, step.leads); err != nil || got != step.want {
			t.Errorf("once %s, the set takes %+v (%v), want %+v", step.what, got, err, step.want)
		}
	}
}

// setsOf is a store with a set for each of sizes, whose server has the blocks too but of the streams in dropped.
func setsOf(t *testing.T, sizes map[string]int, dropped ...string) (s store, way func(free, leave int64) Way) {
	t.Helper()
	s = newStore(t, nil)
	live := func(stream string) string { return filepath.Join(s.dir, "server", stream) }
	sets := s.open()
	for stream, size := range sizes {
		s.must(os.MkdirAll(live(stream), 0o700), os.WriteFile(filepath.Join(live(stream), "1.blk"), make([]byte, size), 0o600),
			sets.Renew(stream, Copy{Group: "G", At: noon}, live(stream), Gone{}))
		if slices.Contains(dropped, stream) {
			s.must(os.Remove(filepath.Join(live(stream), "1.blk")))
		}
	}
	s.must(sets.Note())
	return s, func(free, leave int64) Way { return Way{Free: free, Used: 1 << 40, Leave: leave, Live: live} }
}

// THE SET THAT NAMES MOST GOES FIRST, and whole, until the rest fits beside what others need: the big streams have snapshots and
// backups of their own, and the small ones are what the sets are for.
//
// Mutation: the smallest first; go on once the rest fits; give up no more than one; not count what a set gave back; or make one
// that doesn't fit all the same.
func TestTheBiggestSetsGiveWayFirst(t *testing.T) {
	t.Parallel()
	sizes := map[string]int{"LOG": 5000, "EVENTS": 3000, "MAIL": 200, "LEASES": 100}
	for name, c := range map[string]struct {
		dropped     []string
		free, leave int64
		renews      map[string]int
		given       []string
		bytes       int64
		short       bool
	}{
		"room for all":                         {free: 9300, leave: 1000},
		"a byte short":                         {free: 9299, leave: 1000, given: []string{"LOG"}},
		"room for the small ones":              {free: 1300, leave: 1000, given: []string{"LOG", "EVENTS"}},
		"room for none, and enough for others": {free: 1000, leave: 1000, given: []string{"LOG", "EVENTS", "MAIL", "LEASES"}},
		"and not enough":                       {free: 999, leave: 1000, given: []string{"LOG", "EVENTS", "MAIL", "LEASES"}, short: true},
		"what goes gives its room":             {dropped: []string{"LOG"}, free: 0, leave: 1000, given: []string{"LOG"}, bytes: 5000},
		"one that is about to be made":         {free: 9300, leave: 1000, renews: map[string]int{"NEW": 7000}, given: []string{"NEW"}},
		"one that is made beside the rest":     {free: 9350, leave: 1000, renews: map[string]int{"NEW": 50}},
	} {
		s, way := setsOf(t, sizes, c.dropped...)
		w := way(c.free, c.leave)
		w.Renews = map[string]Copy{}
		for stream, size := range c.renews {
			w.Renews[stream] = Copy{Group: "new", At: noon}
			s.must(os.MkdirAll(w.Live(stream), 0o700), os.WriteFile(filepath.Join(w.Live(stream), "1.blk"), make([]byte, size), 0o600))
		}
		sets := s.open()
		given, err := sets.GiveWay(w)
		if err != nil || !slices.Equal(given.Streams, c.given) || given.Bytes != c.bytes || given.Short != c.short {
			t.Errorf("%s: gives up %+v (%v), want %q of %d bytes, others short %v", name, given, err, c.given, c.bytes, c.short)
		}
		for stream := range sizes {
			names, _, _ := BlocksIn(sets.Blocks(stream))
			of, _ := sets.Of(stream)
			if goes := slices.Contains(c.given, stream); of.Lacks != goes || len(names) == 0 != goes {
				t.Errorf("%s: the set of %s has %q and says %+v, want it given up: %v", name, stream, names, of, goes)
			}
		}
	}
}

// A START LEAVES THE SERVER ITS ROOM: a server that is sent a snapshot writes its stream anew, and what the old blocks take isn't
// there then. So sets go before it opens the store, and no last block is copied into room that others need.
//
// Mutation: don't ask for room at the start; or copy before that.
func TestAStartGivesWayBeforeItCopies(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		free   int64
		given  []string
		copied int
	}{
		"room for both":         {free: 1000 + 5100, copied: 2},
		"room for the small":    {free: 1000 + 5099, given: []string{"LOG"}, copied: 1},
		"room for neither":      {free: 1099, given: []string{"LOG", "MAIL"}},
		"less than others need": {free: 1, given: []string{"LOG", "MAIL"}},
	} {
		s, way := setsOf(t, map[string]int{"LOG": 5000, "MAIL": 100})
		did, err := BeforeStart(s.dir, way(c.free, 1000), func(string) string { return s.log })
		if err != nil || !slices.Equal(did.Given.Streams, c.given) || did.Copied != c.copied {
			t.Errorf("%s: a start does %+v (%v), want %q given up and %d blocks copied", name, did, err, c.given, c.copied)
		}
		told := map[string]bool{}
		for stream, of := range s.open().of {
			told[stream] = of.Lacks
		}
		if want := map[string]bool{"LOG": slices.Contains(c.given, "LOG"), "MAIL": slices.Contains(c.given, "MAIL")}; !maps.Equal(told, want) {
			t.Errorf("%s: the next run is told that these lack their blocks: %v, want %v", name, told, want)
		}
	}
}
