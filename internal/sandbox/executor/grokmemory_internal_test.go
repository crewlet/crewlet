package executor

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// measuredGrokKeys is testdata/grok/2.0.15/key/measured.txt: each realpath
// and the directory Grok 2.0.15 kept its memory in.
func measuredGrokKeys(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "grok", grokSupported(), "key", "measured.txt"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		at := strings.LastIndex(line, "\t")
		if at < 0 {
			t.Fatalf("measured.txt line %q holds no tab", line)
		}
		out[line[:at]] = line[at+1:]
	}
	if len(out) < 20 {
		t.Fatalf("measured.txt holds %d keys; the case reads too few", len(out))
	}
	return out
}

// GROK'S WORKSPACE KEY IS THE MEASURED ONE, AND NONE IS GUESSED: every
// directory Grok 2.0.15 made for a measured home is the key computed for its
// realpath (a name of no ASCII letter or digit, a name past the cut, a path of
// several BLAKE3 blocks among them), and a path the rule is not measured for
// has no key.
//
// Mutation: keep a non-ASCII byte, keep a hyphen at either end, drop the cut,
// the lowercasing or `workspace`, or hash another input, and a case goes red.
func TestGroksWorkspaceKeyIsTheMeasuredOne(t *testing.T) {
	t.Parallel()
	measured := measuredGrokKeys(t)
	cut, empty, blocks := false, false, false
	for realpath, dir := range measured {
		if got, ok := grokWorkspaceKey(realpath); !ok || got != dir {
			t.Errorf("the key of %q is %q (%v), measured %q", realpath, got, ok, dir)
		}
		base := filepath.Base(realpath)
		cut = cut || len(base) > grokKeyNameMax
		empty = empty || strings.HasPrefix(dir, "workspace-")
		blocks = blocks || len(realpath) > 128
	}
	if !cut || !empty || !blocks {
		t.Errorf("measured.txt holds a name past the cut: %v, a name of no letter or digit: %v, a path past two "+
			"BLAKE3 blocks: %v; the rule for the rest is a guess", cut, empty, blocks)
	}
	long := "/" + strings.Repeat("d/", 510) + "home" // 1,025 bytes: Grok started no session at 1,028
	if len(long) != grokKeyPathMax+1 {
		t.Fatalf("the long path is %d bytes, want %d", len(long), grokKeyPathMax+1)
	}
	for _, realpath := range []string{long, "relative/home", "", "/home/" + strings.Repeat("a", 40) + ".b"} {
		if got, ok := grokWorkspaceKey(realpath); ok {
			t.Errorf("%q has key %q, though no measurement covers it", realpath, got)
		}
	}
}

// GROK'S KEY HASH IS BLAKE3: the specification's vectors for an empty input
// and "abc", whose first 8 hex digits are a key's hash.
//
// Mutation: change a rotation, the permutation or a flag, and a vector goes red.
func TestGroksKeyHashIsBLAKE3(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"":    "af1349b9f5f9a1a6a0404dea36dcc9499bcb25c9adc112b7cc9a93cae41f3262",
		"abc": "6437b3ac38465133ffb63b75273a8db548c558465d79db03fd359c6cd5bd9d85",
	} {
		if sum := blake3Chunk([]byte(in)); hex.EncodeToString(sum[:]) != want {
			t.Errorf("BLAKE3(%q) = %x, want %s", in, sum, want)
		}
	}
}

// grokKeyOf is the key Grok gives box's home, where it starts.
func grokKeyOf(t *testing.T, paths Paths) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(paths.Home)
	if err != nil {
		t.Fatal(err)
	}
	k, ok := grokWorkspaceKey(real)
	if !ok {
		t.Fatalf("the test box's home %q has no key", real)
	}
	return k
}

// A SEAT'S GROK WORKSPACE MEMORY FOLLOWS IT INTO A BOX OF ANOTHER HOME: the set
// names the key directory by its token, a restore writes it under the key Grok
// gives this box's home, where Grok starts, and a take hands back what Grok
// wrote there under the token, never its index, database or archive, so the
// next box, whose home and key differ, reads it where its Grok looks. The
// global scope lands where it lies.
//
// Mutation: key the scope from the workspace, carry the index, the database or
// the archive, or restore under the token, and a case goes red.
func TestASeatsGrokWorkspaceMemoryFollowsItIntoABoxOfAnotherHome(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, box, _ := memoryBox(t)
	r, paths := NewGrok(), PathsFor(box)
	stored := "workspaces/" + memoryKeyToken + "/"
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: stored + "topics/deploys.md", Content: "# Deploys\n\nThursdays\n"},
		{Path: "global/topics/me.md", Content: "# Me\n"},
	}}
	if _, err := r.clearMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.restoreMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}, noSetup); err != nil {
		t.Fatal(err)
	}
	key := grokKeyOf(t, paths)
	root := paths.grokMemoryDir()
	for rel, want := range map[string]string{"workspaces/" + key + "/topics/deploys.md": "# Deploys\n\nThursdays\n",
		"global/topics/me.md": "# Me\n"} {
		if got, err := os.ReadFile(filepath.Join(root, rel)); err != nil || string(got) != want {
			t.Errorf("restored %s reads %q (%v), want %q", rel, got, err, want)
		}
	}
	inbox := "workspaces/" + key + "/observations/_inbox/s__t000001-000001__n000.md"
	put(t, root, inbox, "---\nschema_version: 2\n---\n\n# Deploys are on Thursday\n")
	for _, own := range []string{"workspaces/" + key + "/MEMORY.md", "global/MEMORY.md",
		"workspaces/" + key + "/memory_state.sqlite", "global/memory_state.sqlite-wal",
		"workspaces/" + key + "/archive/old.md", "global/archive/old.md"} {
		put(t, root, own, "Grok's own\n")
	}
	take, err := r.TakeMemory(ctx, box, nil)
	if err != nil {
		t.Fatal(err)
	}
	changes := changesByPath(take)
	want := stored + "observations/_inbox/s__t000001-000001__n000.md"
	if len(changes) != 1 || changes[want].Captured == nil || !take.LeftOut.Empty() {
		t.Fatalf("the take is %v, left out %v: want the observation alone, under the token", keysOf(changes),
			take.LeftOut)
	}
	_, box2, _ := memoryBox(t)
	r2, paths2 := NewGrok(), PathsFor(box2)
	key2 := grokKeyOf(t, paths2)
	if key2 == key {
		t.Fatalf("two boxes share the key %s; the test proves nothing", key)
	}
	mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: want, Content: *changes[want].Captured})
	if _, err = r2.clearMemory(ctx, box2, paths2, sandbox.RunRequest{Memory: mem}); err != nil {
		t.Fatal(err)
	}
	if _, err = r2.restoreMemory(ctx, box2, paths2, sandbox.RunRequest{Memory: mem}, noSetup); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(paths2.grokMemoryDir(), "workspaces", key2, "observations", "_inbox",
		"s__t000001-000001__n000.md"))
	if err != nil || !strings.Contains(string(got), "Thursday") {
		t.Errorf("the second box's Grok reads the observation as %q (%v)", got, err)
	}
}
