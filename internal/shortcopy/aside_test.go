package shortcopy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// blocksOf makes a stream's directory of a member, as its server keeps it, and that of its
// raft group S-1.
func blocksOf(t *testing.T, stream string, files map[string]string) (storeDir, msgs string) {
	t.Helper()
	storeDir = t.TempDir()
	msgs = filepath.Join(streamDir(storeDir, stream), blocksDir)
	if err := errOf(os.MkdirAll(msgs, 0o700), os.MkdirAll(GroupDir(storeDir, "S-1"), 0o700)); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(msgs, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return storeDir, msgs
}

func never(string) bool { return false }

// What is set aside stays as it was while the server goes on: it appends to the last block,
// puts another file in a compacted one's place, and removes one.
func TestWhatIsSetAsideStaysAsItWas(t *testing.T) {
	t.Parallel()
	storeDir, msgs := blocksOf(t, "S", map[string]string{"2.blk": "two", "9.blk": "nine", "10.blk": "ten",
		"index.db": "i", "x.blk": "no block"})
	a, err := setAside(storeDir, known{Stream: "S", Group: "S-1"}, noon)
	if err != nil {
		t.Fatal(err)
	}
	last, err := os.OpenFile(filepath.Join(msgs, "10.blk"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = last.WriteString(" and more")
	compacted := filepath.Join(msgs, "new")
	for _, err := range []error{err, last.Close(), os.WriteFile(compacted, []byte("less"), 0o600),
		os.Rename(compacted, filepath.Join(msgs, "9.blk")), os.Remove(filepath.Join(msgs, "2.blk"))} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if want := filepath.Join(storeDir, AsideDir, "S", "20261223T120000.000Z"); a.dir != want || a.Bytes != 10 {
		t.Errorf("set %d bytes aside in %s, want 10 in %s", a.Bytes, a.dir, want)
	}
	got := map[string]string{}
	entries, err := os.ReadDir(filepath.Join(a.dir, blocksDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		body, err := os.ReadFile(filepath.Join(a.dir, blocksDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		got[e.Name()] = string(body)
	}
	if len(got) != 3 || got["2.blk"] != "two" || got["9.blk"] != "nine" || got["10.blk"] != "ten" {
		t.Errorf("the blocks set aside are %q", got)
	}
}

// A copy that can't be set aside whole leaves nothing behind, and says so.
func TestNothingIsLeftOfACopyThatCannotBeSetAside(t *testing.T) {
	t.Parallel()
	storeDir := t.TempDir()
	if _, err := setAside(storeDir, known{Stream: "S", Group: "S-1"}, noon); err == nil {
		t.Error("a stream this member doesn't keep was set aside")
	}
	storeDir, msgs := blocksOf(t, "S", map[string]string{"1.blk": "one"})
	if err := os.Mkdir(filepath.Join(msgs, "2.blk"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := setAside(storeDir, known{Stream: "S", Group: "S-1"}, noon); err == nil {
		t.Error("a last block that can't be read was set aside")
	}
	storeDir, _ = blocksOf(t, "S", map[string]string{"1.blk": "one"})
	if _, err := setAside(storeDir, known{Stream: "S", Group: "S-2"}, noon); err == nil {
		t.Error("a copy was set aside whose raft log isn't where it is looked for")
	}
	if left, _ := filepath.Glob(filepath.Join(storeDir, AsideDir, "S", "*")); len(left) > 0 {
		t.Errorf("left %q", left)
	}
}

// Wherever the member stopped, its next start sorts out what it finds: half a set-aside goes,
// and so does one whose copy the server still uses, once nothing can let that copy go any
// more. One whose copy is gone stays. The files say nothing of it: the
// server replaces the last block of a copy in use too. What the engine didn't put there is
// left alone.
func TestAStartSortsOutWhatAStopLeft(t *testing.T) {
	t.Parallel()
	storeDir, msgs := blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
	a, err := setAside(storeDir, known{Stream: "S", Group: "S-1"}, noon)
	if err != nil {
		t.Fatal(err)
	}
	half := filepath.Join(storeDir, AsideDir, "T", "20261223T130000.000Z"+unfinished)
	other := filepath.Join(storeDir, AsideDir, "S", "mine")
	for _, dir := range []string{filepath.Join(half, blocksDir), other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	there := func(dir string) bool { _, err := os.Stat(dir); return err == nil }

	mark, logMark := filepath.Join(streamDir(storeDir, "S"), markFile), filepath.Join(GroupDir(storeDir, "S-1"), markFile)
	lowered := func(stream string) bool { return stream == "S" }
	got, err := setAsideIn(storeDir, nil, lowered, noon.Add(24*time.Hour))
	if err != nil || len(got) != 1 || got[0].dir != a.dir || !got[0].used || got[0].Bytes != 6 {
		t.Errorf("while S is lowered: %+v (%v), want what was noted of it, in use", got, err)
	}
	if there(half) || there(filepath.Dir(half)) || !there(other) {
		t.Errorf("half a set-aside is there: %t, another's directory: %t; want false, true", there(half), there(other))
	}
	// The copy is in use, and its last block another file by now.
	if err := errOf(os.Remove(filepath.Join(msgs, "2.blk")),
		os.WriteFile(filepath.Join(msgs, "3.blk"), []byte("three"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if got, err = setAsideIn(storeDir, nil, never, noon.Add(againAfter-time.Second)); err != nil || len(got) != 1 || !got[0].used {
		t.Errorf("right after the try: %+v (%v), want it kept, in use", got, err)
	}
	if got, err = setAsideIn(storeDir, nil, never, noon.Add(againAfter)); err != nil || len(got) != 0 || there(a.dir) || there(mark) || there(logMark) || !there(other) {
		t.Errorf("with its copy still in use: %+v (%v), directory there %t, marks there %t and %t; want them gone", got, err, there(a.dir), there(mark), there(logMark))
	}

	if _, err = setAside(storeDir, known{Stream: "S", Group: "S-1"}, noon); err != nil {
		t.Fatal(err)
	}
	// The server replaced the copy: the blocks are the only ones left of it.
	if err := os.RemoveAll(filepath.Dir(msgs)); err != nil {
		t.Fatal(err)
	}
	if got, err = setAsideIn(storeDir, nil, never, noon.Add(time.Hour)); err != nil || len(got) != 1 || got[0].used {
		t.Errorf("with its copy gone: %+v (%v), want it kept, not in use", got, err)
	}
	if err := errOf(os.MkdirAll(msgs, 0o700), os.WriteFile(filepath.Join(msgs, "2.blk"), []byte("two"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if got, err = setAsideIn(storeDir, nil, never, noon.Add(time.Hour)); err != nil || len(got) != 1 || got[0].used {
		t.Errorf("with a new copy in its place: %+v (%v), want it kept, not in use", got, err)
	}
	// Another try sets the new copy aside too.
	if _, err = setAside(storeDir, known{Stream: "S", Group: "S-1"}, noon.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err = setAsideIn(storeDir, nil, never, noon.Add(time.Hour)); err != nil || len(got) != 2 || got[0].used || !got[1].used {
		t.Errorf("with a second one set aside: %+v (%v), want both, the second in use", got, err)
	}
}

// WHAT CAN'T BE READ IS NOT GONE. A copy counts as gone only where its mark isn't there: one
// failed read would else end the wait for it, or pass its blocks for those of a copy that left.
func TestACopyWhoseMarkCannotBeReadIsNotGone(t *testing.T) {
	t.Parallel()
	storeDir, _ := blocksOf(t, "S", map[string]string{"1.blk": "one"})
	a, err := setAside(storeDir, known{Stream: "S", Group: "S-1"}, noon)
	if err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(streamDir(storeDir, "S"), markFile)
	if err := errOf(os.Remove(mark), os.Mkdir(mark, 0o700)); err != nil {
		t.Fatal(err)
	}
	if a.left(storeDir) {
		t.Error("a mark that can't be read says the copy is gone")
	}
	if got, err := setAsideIn(storeDir, nil, never, noon.Add(24*time.Hour)); err == nil || len(got) != 0 {
		t.Errorf("set aside: %+v (%v), want an error", got, err)
	}
	if _, err := os.Stat(a.dir); err != nil {
		t.Errorf("its blocks: %v", err)
	}
	if err := os.Remove(mark); err != nil {
		t.Fatal(err)
	}
	if !a.left(storeDir) {
		t.Error("a mark that isn't there says the copy is still kept")
	}
}

func errOf(errs ...error) error {
	if i := slices.IndexFunc(errs, func(err error) bool { return err != nil }); i >= 0 {
		return errs[i]
	}
	return nil
}

// A copy that lost messages after it had been made anew whole is on a volume that loses files.
// One that came out short itself is made anew once more, and then no more until a person had
// a look: the alarm says how. One made on the old copy's log doesn't count. One that was compared with one other only is a try.
func TestACopyIsMadeAnewOnceMoreWhereTheNewOneCameOutShort(t *testing.T) {
	t.Parallel()
	of := func(outcomes ...outcome) (kept []*aside) {
		for _, o := range outcomes {
			kept = append(kept, &aside{Outcome: o, At: noon, dir: "/kept/S/here"})
		}
		return kept
	}
	used := of(outcomeOpen)
	used[0].used = true
	for name, c := range map[string]struct {
		kept []*aside
		want string
	}{
		"nothing kept":          {nil, ""},
		"short":                 {of(outcomeShort), ""},
		"short twice":           {of(outcomeShort, outcomeShort), "it was refilled 2 times and came out short each time, so look at this node's volume, then copy /kept/S elsewhere and remove it here to have it tried again"},
		"short on the old log":  {of(outcomeCut), ""},
		"and then short":        {of(outcomeCut, outcomeShort), ""},
		"and twice":             {of(outcomeShort, outcomeCut, outcomeShort), "it was refilled 2 times and came out short each time, so look at this node's volume, then copy /kept/S elsewhere and remove it here to have it tried again"},
		"whole copies' blocks":  {of(outcomeUntold, outcomeUntold, outcomeUntold), ""},
		"and one try":           {of(outcomeUntold, outcomeShort, outcomeUntold), ""},
		"and two":               {of(outcomeUntold, outcomeShort, outcomeUntold, outcomeShort), "it was refilled 2 times and came out short each time, so look at this node's volume, then copy /kept/S elsewhere and remove it here to have it tried again"},
		"like one other":        {of(outcomeAlike), ""},
		"and short after that":  {of(outcomeAlike, outcomeShort), "it was refilled 2 times and came out short each time, so look at this node's volume, then copy /kept/S elsewhere and remove it here to have it tried again"},
		"a later build's":       {of("something new"), ""},
		"whole":                 {of(outcomeWhole), "it was refilled within the last days and the old blocks are still in /kept/S/here, so this volume keeps losing files"},
		"whole the second time": {of(outcomeShort, outcomeWhole), "it was refilled within the last days and the old blocks are still in /kept/S/here, so this volume keeps losing files"},
		"a try not finished":    {used, "the last try was not finished, and is given up at 2026-12-23T12:10:00Z"},
	} {
		if got := refusal(c.kept, streamCopy{}); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A NOTE WITH AN OUTCOME THAT THIS BUILD DOESN'T KNOW, as a later one may write, is read like any other, and so are those beside it.
//
// Mutation: skip a note whose outcome isn't known, or answer an error for it.
func TestANoteWithAnotherOutcomeIsRead(t *testing.T) {
	t.Parallel()
	storeDir, _ := blocksOf(t, "S", map[string]string{"1.blk": "one"})
	a, err := setAside(storeDir, known{Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 1, Since: noon}, noon)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(filepath.Join(streamDir(storeDir, "S"), blocksDir)); err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(GroupDir(storeDir, "S-1")); err != nil {
		t.Fatal(err)
	}
	other := *a
	other.dir = a.dir + "9"
	if err = os.Mkdir(other.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	a.Outcome, other.Outcome = "something new", outcomeWhole
	if err = errors.Join(a.note(), other.note()); err != nil {
		t.Fatal(err)
	}
	kept, err := setAsideIn(storeDir, nil, never, noon)
	if err != nil || len(kept) != 2 || kept[0].Outcome != "something new" || kept[1].Outcome != outcomeWhole {
		t.Errorf("%d notes are read (%v), want both, each with its outcome", len(kept), err)
	}
}

// A clock set back leaves a time to come in the note: the three days begin anew from now.
func TestOldBlocksOutliveAClockSetBack(t *testing.T) {
	t.Parallel()
	a := &aside{Whole: noon.Add(time.Hour), Seen: noon.Add(time.Hour)}
	if a.look(groupWhole, noon) || !a.Whole.Equal(noon) {
		t.Errorf("whole since %s at %s", a.Whole, noon)
	}
}

// Old blocks go after three days in a row of a whole group. A copy found short starts the
// time anew, and so does a group unseen for longer than an hour; a member's restart doesn't.
func TestOldBlocksGoAfterThreeWholeDaysInARow(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	type span struct {
		state groupState
		lasts time.Duration
	}
	for name, c := range map[string]struct {
		spans []span
		want  time.Duration // 0 is never
	}{
		"whole":                     {[]span{{groupWhole, 4 * day}}, 3 * day},
		"never seen":                {[]span{{groupUnknown, 9 * day}}, 0},
		"whole for less":            {[]span{{groupWhole, 3*day - time.Minute}, {groupUnknown, 6 * day}}, 0},
		"a restart":                 {[]span{{groupWhole, day}, {groupUnknown, 50 * time.Minute}, {groupWhole, 4 * day}}, 3 * day},
		"a restart at the very end": {[]span{{groupWhole, 3*day - time.Minute}, {groupUnknown, 50 * time.Minute}, {groupWhole, day}}, 3*day + 49*time.Minute},
		"away for two hours":        {[]span{{groupWhole, day}, {groupUnknown, 2 * time.Hour}, {groupWhole, 4 * day}}, 4*day + 2*time.Hour},
		"short again":               {[]span{{groupWhole, 2 * day}, {groupShort, time.Minute}, {groupWhole, 4 * day}}, 5*day + time.Minute},
	} {
		a, at, gone := &aside{}, time.Duration(0), time.Duration(0)
		for _, s := range c.spans {
			for end := at + s.lasts; at < end && gone == 0; at += time.Minute {
				if a.look(s.state, noon.Add(at)) {
					gone = at
				}
			}
		}
		if gone != c.want {
			t.Errorf("%s: the blocks go after %s, want %s", name, gone, c.want)
		}
	}
}

// WHAT LOOKS FOUND OF ALL THAT IS SET ASIDE IS IN ONE FILE: a rolling restart leaves hundreds of directories, and to read or write
// a note of each as often as the member looks costs more than all else that a look does. A restart of the member goes on by that
// file, one that was away for longer than a rolling restart takes counts anew, and the file goes with the last directory.
//
// Mutation: write each directory's note as the looks go on; read all notes at each look; write the file at each look, or never; or
// go on after any time.
func TestWhatLooksFoundIsInOneFile(t *testing.T) {
	t.Parallel()
	const every, until = noteEvery / 2, 6 * time.Hour
	for name, c := range map[string]struct{ away, want time.Duration }{
		"a restart":       {away: 10 * time.Minute, want: keepFor},
		"a night stopped": {away: 10 * time.Hour, want: until + 10*time.Hour + awayFor/2 + keepFor}, // From the second look, the first that can tell.
	} {
		storeDir := t.TempDir()
		for _, stream := range []string{"S", "T"} {
			asideAs(t, storeDir, stream, outcomeUntold, map[string]string{"1.blk": "one"})
		}
		notes, _ := filepath.Glob(filepath.Join(storeDir, AsideDir, "*", "*", noteFile))
		is := func(at string) os.FileInfo {
			info, err := os.Stat(at)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			return info
		}
		untouched := func(a, b os.FileInfo) bool { return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) }
		before := []os.FileInfo{is(notes[0]), is(notes[1])}
		looksAt := func(m *mender, now time.Time) int {
			r, own := threeCopies(held("a", 266, 1, 266), leader(held("b", 266, 1, 266)), held("c", 266, 1, 266), now)
			for _, said := range r.said {
				said.copies["T"] = said.copies["S"]
			}
			own["T"] = own["S"]
			m.w.record.said = r.said
			m.ends.next()
			if _, err := m.keep(t.Context(), own, now); err != nil {
				t.Fatal(err)
			}
			return len(m.untold["S"]) + len(m.untold["T"])
		}
		m, looks, body := menderOf(recordOf("a"), storeDir), filepath.Join(storeDir, looksFile), contentOf(t, notes[0])
		writes, last, on := 0, is(looks), time.Duration(0)
		for ; on < until; on += every {
			if n := looksAt(m, noon.Add(on)); n != 2 {
				t.Fatalf("%s: %d directories are kept %s on, want both", name, n, on)
			}
			if now := is(looks); last == nil || !untouched(now, last) {
				writes, last = writes+1, now
			}
		}
		if most := int(until/noteEvery) + 2; writes < most/2 || writes > most {
			t.Errorf("%s: %s of looks write their file %d times, want one every %s", name, until, writes, noteEvery)
		}
		for i, note := range notes {
			if !untouched(is(note), before[i]) {
				t.Errorf("%s: %s of looks wrote %s anew", name, until, note)
			}
		}
		if err := os.WriteFile(notes[0], []byte("not a note"), 0o600); err != nil {
			t.Fatal(err)
		}
		if n := looksAt(m, noon.Add(on)); n != 2 {
			t.Errorf("%s: a look reads the notes again, and knows %d of 2 directories", name, n)
		}
		if err := os.WriteFile(notes[0], []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		m = menderOf(recordOf("a"), storeDir)
		for on += c.away; looksAt(m, noon.Add(on)) > 0 && on < 2*keepFor; on += awayFor / 2 {
		}
		if on.Truncate(awayFor/2) != c.want || is(looks) != nil {
			t.Errorf("%s: they are kept for %s, want %s; the looks' file is left: %v", name, on, c.want, is(looks) != nil)
		}
	}
}
