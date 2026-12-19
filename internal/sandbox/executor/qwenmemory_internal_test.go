package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// measuredQwenKeys is testdata/qwen/0.28.4/key/measured.txt: each realpath a
// Qwen Code 0.28.4 session ran in, with its project scope pinned to the
// working directory, and the projects/ directory it made, "none" where the
// session made none.
func measuredQwenKeys(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "key", "measured.txt"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.LastIndexByte(line, '\t')
		if i < 0 {
			t.Fatalf("measured.txt line %q holds no tab", line)
		}
		out[line[:i]] = line[i+1:]
	}
	if len(out) < 12 {
		t.Fatalf("measured.txt holds %d keys; the fixture reads nothing", len(out))
	}
	return out
}

// QWEN'S PROJECT KEY IS THE MEASURED ONE, NONE IS GUESSED, AND A BOX IT DOES
// NOT FIT RUNS WITH MEMORY OFF: every directory Qwen 0.28.4 made for a
// measured realpath is the key computed for it, a realpath it made none for
// (its key past 255 bytes, where memory on ends the session) has no key and
// runs with memory off, every class the key covers has a measured example,
// and a path holding a character of no measured class has no key though its
// memory stays on.
//
// Mutation: hyphen a four-byte character once, keep a key past 255 bytes,
// turn memory off at a key of 255, or key a character no measurement covers,
// and a case goes red.
func TestQwensProjectKeyIsTheMeasuredOne(t *testing.T) {
	t.Parallel()
	measured := measuredQwenKeys(t)
	classes := map[string]bool{}
	atMax, past := false, false
	for realpath, dir := range measured {
		got, ok := qwenProjectKey(realpath)
		switch {
		case dir == "none":
			past = true
			if ok || qwenMemoryFits(realpath) {
				t.Errorf("%q has key %q (%v) and memory on (%v), though Qwen made no directory for it",
					realpath, got, ok, qwenMemoryFits(realpath))
			}
		case !ok || got != dir:
			t.Errorf("the key of %q is %q (%v), measured %q", realpath, got, ok, dir)
		case !qwenMemoryFits(realpath):
			t.Errorf("%q runs with memory off, though Qwen made its directory %q", realpath, dir)
		default:
			atMax = atMax || len(dir) == qwenKeyMax
		}
		for _, r := range realpath {
			classes[qwenKeyClass(r)] = true
		}
	}
	if !atMax || !past {
		t.Errorf("measured.txt holds a key of %d bytes: %v, and a realpath keyed past it: %v; the bound is a guess",
			qwenKeyMax, atMax, past)
	}
	for _, c := range qwenKeyClasses {
		if !classes[c] {
			t.Errorf("the key covers class %q, of which measured.txt holds no example", c)
		}
	}
	for _, realpath := range []string{"/tmp/new\nline/workspace", "/tmp/bell\a/workspace", "/tmp/del\x7f",
		"/tmp/euro€/workspace", "/tmp/not-utf8-\xff", "relative/workspace"} {
		if got, ok := qwenProjectKey(realpath); ok {
			t.Errorf("%q has key %q, though no measurement covers it", realpath, got)
		}
		if strings.HasPrefix(realpath, "/") && !qwenMemoryFits(realpath) {
			t.Errorf("%q runs with memory off, though its key fits", realpath)
		}
	}
}

// A QWEN BOX WHOSE KEY WOULD END ITS SESSION RUNS WITH MEMORY OFF AND NAMES
// ITS PROJECT NOTES UNKEYED: its workspace's realpath keys past 255 bytes, so
// its launch turns memory off ([qwenMemoryFits]), the seat's project notes
// are neither restored nor taken and the take names them `unkeyed`, while
// its user notes, which no key names, are restored as any box's.
//
// Mutation: key a path past 255 bytes, or keep memory on there, and the case
// goes red.
func TestAQwenBoxWhoseKeyWouldEndItsSessionLeavesItsProjectNotesUnkeyed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, box, _ := memoryBox(t)
	r, paths := NewQwenCode(), PathsFor(box)
	// Inside the home and named relative to it, as a direct box refuses a
	// workspace that escapes it.
	rel := filepath.Join(strings.Repeat("l", 120), strings.Repeat("m", 120))
	if err := os.MkdirAll(filepath.Join(paths.Home, rel), 0o755); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(paths.Home, sandbox.WorkspaceSubdir)
	if err := os.RemoveAll(ws); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, ws); err != nil {
		t.Fatal(err)
	}
	realpath, err := boxWorkspace(ctx, box, paths)
	if err != nil {
		t.Fatal(err)
	}
	if qwenMemoryFits(realpath) {
		t.Fatalf("the workspace %q keys within %d bytes; the case proves nothing", realpath, qwenKeyMax)
	}
	project := "projects/" + memoryKeyToken + "/memory/MEMORY.md"
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: project, Content: "- [a](project/a.md) — a\n"},
		{Path: "memories/MEMORY.md", Content: "- [b](user/b.md) — b\n"}}}
	req := sandbox.RunRequest{Memory: mem}
	setup, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Join(paths.QwenMemoryDir(), "projects")); len(entries) != 0 {
		t.Errorf("a box whose key does not fit restored its project notes into %v", entries)
	}
	if got, err := os.ReadFile(filepath.Join(paths.QwenMemoryDir(), "memories", "MEMORY.md")); err != nil ||
		string(got) != "- [b](user/b.md) — b\n" {
		t.Errorf("the box's user notes read %q (%v), want the seat's", got, err)
	}
	take, err := r.TakeMemory(ctx, box, nil)
	if err != nil {
		t.Fatal(err)
	}
	if left := leftByPath(take); len(take.Changes) != 0 || left["projects/"+memoryKeyToken] != executorkeep.LeftUnkeyed {
		t.Errorf("the take changes %v and leaves out %v: want nothing taken and the project notes named unkeyed",
			keysOf(changesByPath(take)), left)
	}
}
