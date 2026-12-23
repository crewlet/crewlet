package shortcopy

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// blocksOf makes a stream's directory of a member, as its server keeps it.
func blocksOf(t *testing.T, stream string, files map[string]string) (storeDir, msgs string) {
	t.Helper()
	storeDir = t.TempDir()
	msgs = filepath.Join(streamDir(storeDir, stream), blocksDir)
	if err := os.MkdirAll(msgs, 0o700); err != nil {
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
	a, err := setAside(storeDir, "S", noon)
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
	if _, err := setAside(storeDir, "S", noon); err == nil {
		t.Error("a stream this member doesn't keep was set aside")
	}
	storeDir, msgs := blocksOf(t, "S", map[string]string{"1.blk": "one"})
	if err := os.Mkdir(filepath.Join(msgs, "2.blk"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := setAside(storeDir, "S", noon); err == nil {
		t.Error("a last block that can't be read was set aside")
	}
	if left, _ := filepath.Glob(filepath.Join(storeDir, AsideDir, "S", "*")); len(left) > 0 {
		t.Errorf("left %q", left)
	}
}

// Wherever the member stopped, its next start sorts out what it finds: half a set-aside and
// one whose copy the server still uses go, and one whose copy is gone, or may be about to
// go, stays with the time it has. What the engine didn't put there is left alone.
func TestAStartSortsOutWhatAStopLeft(t *testing.T) {
	t.Parallel()
	storeDir, msgs := blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
	a, err := setAside(storeDir, "S", noon)
	if err != nil {
		t.Fatal(err)
	}
	a.Whole, a.Seen = noon.Add(time.Hour), noon.Add(2*time.Hour)
	if err := a.note(); err != nil {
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

	got, err := setAsideIn(storeDir, func(stream string) bool { return stream == "S" })
	if err != nil || len(got) != 1 || got[0].dir != a.dir || !got[0].Whole.Equal(a.Whole) || !got[0].Seen.Equal(a.Seen) || got[0].Bytes != 6 {
		t.Errorf("while S is lowered: %+v (%v), want what was noted of it", got, err)
	}
	if there(half) || there(filepath.Dir(half)) || !there(other) {
		t.Errorf("half a set-aside is there: %t, another's directory: %t; want false, true", there(half), there(other))
	}
	// The server replaced the copy: the blocks are the only ones left of it.
	if err := os.RemoveAll(msgs); err != nil {
		t.Fatal(err)
	}
	if got, err = setAsideIn(storeDir, never); err != nil || len(got) != 1 {
		t.Errorf("with its copy gone: %+v (%v), want it kept", got, err)
	}
	if err := os.MkdirAll(msgs, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(msgs, "2.blk"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err = setAsideIn(storeDir, never); err != nil || len(got) != 1 {
		t.Errorf("with a new copy in its place: %+v (%v), want it kept", got, err)
	}
	// Nothing came of it: the server still has the very file.
	if err := errOf(os.Remove(filepath.Join(msgs, "2.blk")),
		os.Link(filepath.Join(a.dir, lastFile), filepath.Join(msgs, "2.blk"))); err != nil {
		t.Fatal(err)
	}
	if got, err = setAsideIn(storeDir, never); err != nil || len(got) != 0 || there(a.dir) || !there(other) {
		t.Errorf("with its copy still in use: %+v (%v), directory there %t; want it gone", got, err, there(a.dir))
	}
	if body, err := os.ReadFile(filepath.Join(msgs, "2.blk")); err != nil || !bytes.Equal(body, []byte("two")) {
		t.Errorf("the server's own block reads %q (%v)", body, err)
	}
}

func errOf(errs ...error) error {
	if i := slices.IndexFunc(errs, func(err error) bool { return err != nil }); i >= 0 {
		return errs[i]
	}
	return nil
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
