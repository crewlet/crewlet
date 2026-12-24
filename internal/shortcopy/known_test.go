package shortcopy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A copy that lost a block file while its member was stopped, or had one cut short, is known to
// be short at the next start, by that stop's list, which is good for this one start.
func TestACopyThatLostAFileWhileStoppedIsKnown(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(msgs string) error
		lost   bool
	}{
		"nothing changed":  {func(string) error { return nil }, false},
		"a file gone":      {func(at string) error { return os.Remove(filepath.Join(at, "1.blk")) }, true},
		"a file cut short": {func(at string) error { return os.WriteFile(filepath.Join(at, "2.blk"), []byte("t"), 0o600) }, true},
		"every file gone":  {os.RemoveAll, true},
		"its index gone":   {func(at string) error { return os.Remove(filepath.Join(at, "index.db")) }, false},
		"a file longer":    {func(at string) error { return os.WriteFile(filepath.Join(at, "2.blk"), []byte("two more"), 0o600) }, false},
		"a file more":      {func(at string) error { return os.WriteFile(filepath.Join(at, "3.blk"), []byte("3"), 0o600) }, false},
	} {
		storeDir, msgs, _ := stoppedCopyOf(t)
		if err := writeList(storeDir, map[string]streamCopy{"S": held("a", 266, 1, 266), "REMOVED": held("a", 1, 1, 1)}); err != nil {
			t.Fatal(err)
		}
		if err := c.change(msgs); err != nil {
			t.Fatal(err)
		}
		found, err := lostFiles(storeDir, noon)
		k, lost := found["S"]
		if err != nil || lost != c.lost || len(found) > 1 {
			t.Errorf("%s: found %+v (%v), want S: %t", name, found, err, c.lost)
		}
		if lost && (k.Group != "S-1" || k.Stopped == nil || k.Stopped.Messages != 266 || k.Stopped.Last != 266) {
			t.Errorf("%s: known as %+v", name, k)
		}
		if again, err := lostFiles(storeDir, noon); err != nil || len(again) > 0 {
			t.Errorf("%s: the start after that finds %+v (%v) by a list of before", name, again, err)
		}
	}
}

// What is known of a short copy lives through a restart, from the first second on and with the
// time it was found, until the copy was compared with the member that held more.
func TestAKnownShortCopyIsReportedUntilItWasCompared(t *testing.T) {
	t.Parallel()
	short, whole := held("a", 197, 70, 266), held("b", 266, 1, 266)
	r := newRecord("a")
	r.recall(map[string]known{"S": {Stream: "S", Group: "S-1", Member: "b", Missing: 69, Since: noon.Add(-time.Hour)}}, nil)
	says := func(when string, want int) {
		t.Helper()
		got := r.short()
		if len(got) != want || want > 0 && !got[0].Since.Equal(noon.Add(-time.Hour)) {
			t.Errorf("%s: %+v, want %d since an hour ago", when, got, want)
		}
		if known := r.remembers(); len(known) != want {
			t.Errorf("%s: the next start is told of %+v", when, known)
		}
	}
	says("at the start", 1)
	r.look(map[string]streamCopy{}, copies(whole, true), noon)
	says("while the server still opens its streams", 1)
	r.look(copies(short, false), copies(held("c", 197, 70, 266), true), noon)
	says("compared with one as short", 1)
	r.look(copies(short, false), copies(whole, true), noon)
	says("compared, and as short as before", 1)
	r.look(copies(held("a", 266, 1, 266), false), copies(whole, true), noon)
	says("compared, and whole", 0)
}

// A copy that lost files names no member that holds more, so it is known until every other one
// was compared with it, a difference that hasn't stood for a minute included.
func TestACopyThatLostFilesIsKnownUntilEveryoneWasCompared(t *testing.T) {
	t.Parallel()
	mine := held("a", 266, 1, 266)
	r := newRecord("a")
	r.recall(map[string]known{"S": {Stream: "S", Group: "S-1", Since: noon, Stopped: &counts{}}}, nil)
	for i, look := range []struct {
		theirs streamCopy
		want   int
	}{{held("c", 266, 1, 266), 1}, {held("b", 280, 1, 266), 1}, {held("b", 266, 1, 266), 0}} {
		r.look(copies(mine, false), copies(look.theirs, true), noon)
		if got := r.short(); len(got) != look.want {
			t.Errorf("after look %d: %+v, want %d", i+1, got, look.want)
		}
	}
}

// A MAILBOX'S COPY THAT PLAYS ITS RAFT LOG AGAIN SHOWS THE LETTERS OF ITS LOST FILE for a
// second, then drops them: the alarm stands meanwhile, whether the copy was known from the last
// run or found by this one, until it has been whole for a minute.
func TestAMailboxThatLooksWholeForAMomentStaysShort(t *testing.T) {
	t.Parallel()
	mailbox := func(c *streamCopy) { c.dropsOnAcks = true }
	short, whole, full := with(held("a", 197, 70, 266), mailbox), with(held("a", 266, 1, 266), mailbox), with(held("b", 266, 1, 266), mailbox)
	for name, before := range map[string]func(*record){
		"known": func(r *record) {
			r.recall(map[string]known{"S": {Stream: "S", Group: "S-1", Member: "b", Missing: 69, Since: noon.Add(-time.Hour)}}, nil)
		},
		"found": func(r *record) {
			r.differs[pair{"S", "b"}] = difference{since: noon.Add(-time.Hour), last: noon, missing: 69}
		},
	} {
		r := newRecord("a")
		before(r)
		for _, look := range []struct {
			at   time.Duration
			mine streamCopy
			want int
		}{{0, whole, 1}, {time.Second, short, 1}, {2 * time.Second, whole, 1}, {lookEvery, whole, 1}, {lookEvery + 2*time.Second, whole, 0}} {
			r.look(copies(look.mine, false), copies(full, true), noon.Add(look.at))
			got := r.short()
			if len(got) != look.want || look.want > 0 && !got[0].Since.Equal(noon.Add(-time.Hour)) {
				t.Errorf("%s, %s in: %+v, want %d since an hour ago", name, look.at, got, look.want)
			}
		}
	}
}

// What was known of a copy goes with the copy: one being filled is told of by what was set
// aside, and one the group let go is none of this member's.
func TestWhatIsKnownGoesWithTheCopy(t *testing.T) {
	t.Parallel()
	without := with(leader(held("b", 266, 1, 266)), func(c *streamCopy) { c.members = []string{"b", "c"} })
	for name, c := range map[string]struct {
		mine, theirs streamCopy
		filling      bool
		want         int
	}{
		"held still":                     {held("a", 197, 70, 266), leader(held("b", 266, 1, 266)), false, 1},
		"not opened yet":                 {streamCopy{}, leader(held("b", 266, 1, 266)), false, 1},
		"nobody answers":                 {streamCopy{}, streamCopy{}, false, 1},
		"let go":                         {streamCopy{}, without, false, 0},
		"let go, and not dropped so far": {held("a", 197, 70, 266), without, false, 1},
		"being filled":                   {held("a", 1, 1, 1), leader(held("b", 266, 1, 266)), true, 0},
	} {
		r, own := threeCopies(c.mine, c.theirs, streamCopy{}, noon)
		if c.mine.group == "" {
			delete(own, "S")
		}
		r.known["S"] = known{Stream: "S"}
		if c.filling {
			r.filling["S"] = Short{Stream: "S"}
		}
		r.settle(own, noon)
		if len(r.known) != c.want {
			t.Errorf("%s: known %+v, want %d", name, r.known, c.want)
		}
	}
}

// The note is written where what it tells changed, not with every message missing more.
func TestTheNoteIsWrittenWhereItTellsSomethingNew(t *testing.T) {
	t.Parallel()
	w := &Watch{storeDir: t.TempDir(), record: newRecord("a")}
	note := filepath.Join(w.storeDir, knownFile)
	w.record.raft["S"] = "S-1"
	differ := func(missing uint64) {
		w.record.differs[pair{"S", "b"}] = difference{since: noon, last: noon.Add(lookEvery), missing: missing}
		w.remember()
	}
	differ(69)
	first, err := readKnown(w.storeDir)
	if err != nil || first["S"].Missing != 69 || first["S"].Group != "S-1" || first["S"].Member != "b" {
		t.Fatalf("noted %+v (%v)", first, err)
	}
	if err := os.Remove(note); err != nil {
		t.Fatal(err)
	}
	if differ(70); there(note) {
		t.Error("the note was written anew for one more message")
	}
	clear(w.record.differs)
	w.record.differs[pair{"S", "c"}] = difference{since: noon, last: noon.Add(lookEvery), missing: 70}
	if w.remember(); !there(note) {
		t.Error("another member holds more, and the note doesn't say so")
	}
	w.record.filling["S"] = Short{Stream: "S"}
	if w.remember(); there(note) {
		t.Error("the copy is being filled, and the next start is told to look at it again")
	}
	clear(w.record.filling)
	w.remember()
	clear(w.record.differs)
	if w.remember(); there(note) {
		t.Error("nothing is short, and the note is still there")
	}
}
