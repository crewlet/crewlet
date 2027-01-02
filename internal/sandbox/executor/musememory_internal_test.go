package executor

import (
	"context"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitref"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// measuredMuseKeys is testdata/muse/1.4.25/key/measured.txt: each realpath a
// Muse 1.4.25 session ran in, and the personal_project directory it made.
func measuredMuseKeys(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "muse", "1.4.25", "key", "measured.txt"))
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
	if len(out) < 40 {
		t.Fatalf("measured.txt holds %d keys; the fixture reads nothing", len(out))
	}
	return out
}

// MUSE'S PROJECT KEY IS THE MEASURED ONE, AND NONE IS GUESSED: every
// directory Muse 1.4.25 made for a measured realpath is the key computed for
// it, every class of character the key covers has a measured example, and a
// path holding a character of no measured class, or not starting as every
// measured one did, has no key.
//
// Mutation: compute a key for a character no measurement covers, cut the slug
// elsewhere, or store the slug without its hash, and a case goes red.
func TestMusesProjectKeyIsTheMeasuredOne(t *testing.T) {
	t.Parallel()
	measured := measuredMuseKeys(t)
	classes := map[string]bool{}
	for realpath, dir := range measured {
		if got, ok := museProjectKey(realpath); !ok || got != dir {
			t.Errorf("the key of %q is %q (%v), measured %q", realpath, got, ok, dir)
		}
		for _, r := range realpath {
			classes[museKeyClass(r)] = true
		}
	}
	cut, whole := false, false
	for realpath := range measured {
		slug := len([]rune(realpath)) - 1
		cut, whole = cut || slug == museKeySlugMax+1, whole || slug == museKeySlugMax
	}
	if !cut || !whole {
		t.Errorf("measured.txt holds a slug of %d characters: %v, and of one more: %v; the cut is a guess",
			museKeySlugMax, whole, cut)
	}
	for _, c := range museKeyClasses {
		if !classes[c] {
			t.Errorf("the key covers class %q, of which measured.txt holds no example", c)
		}
	}
	for _, realpath := range []string{"/tmp/new\nline/workspace", "/tmp/bell\a/workspace", "/tmp/del\x7f",
		"/tmp/not-utf8-\xff", "/-lead/workspace", "/.hidden/workspace", "relative/workspace", "/"} {
		if got, ok := museProjectKey(realpath); ok {
			t.Errorf("%q has key %q, though no measurement covers it", realpath, got)
		}
	}
}

// museBox is a real box on the engine host and a Muse Code runner.
func museBox(t *testing.T) (*Runner, sandbox.Sandbox, Paths) {
	t.Helper()
	_, box, _ := memoryBox(t)
	return NewMuse(), box, PathsFor(box)
}

// museKeyOf is the key Muse gives box's workspace.
func museKeyOf(t *testing.T, paths Paths) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(filepath.Join(paths.Home, sandbox.WorkspaceSubdir))
	if err != nil {
		t.Fatal(err)
	}
	k, ok := museProjectKey(real)
	if !ok {
		t.Fatalf("the test box's workspace %q has no key", real)
	}
	return k
}

const museProjects = museMemoryDir + "/projects/"

// A SEAT'S MUSE PROJECT MEMORY FOLLOWS IT INTO A BOX OF ANOTHER HOME: the set
// names Muse's key directory by its token, a restore writes it under the key
// Muse gives this box's workspace, and a take hands what Muse wrote there back
// under the token, so the next box, whose home and key differ, reads it where
// its Muse looks. The personal and project scopes land where they lie.
//
// Mutation: store the raw key (no token), or restore under the token, and the
// second box's Muse finds nothing.
func TestASeatsMuseProjectMemoryFollowsItIntoABoxOfAnotherHome(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, box, paths := museBox(t)
	stored := museProjects + memoryKeyToken + "/"
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: stored + "MEMORY.md", Content: "- [deploys](deploys.md): deploy day\n"},
		{Path: stored + "deploys.md", Content: "Fridays\n"},
		{Path: museMemoryDir + "/personal/MEMORY.md", Content: "- [me](me.md): who\n"},
		{Path: sandbox.WorkspaceSubdir + "/.agents/memory/MEMORY.md", Content: "- [p](p.md): project\n"},
	}}
	cleared, err := r.clearMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.restoreMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}, cleared); err != nil {
		t.Fatal(err)
	}
	key := museKeyOf(t, paths)
	for rel, want := range map[string]string{museProjects + key + "/deploys.md": "Fridays\n",
		museMemoryDir + "/personal/MEMORY.md":                 "- [me](me.md): who\n",
		sandbox.WorkspaceSubdir + "/.agents/memory/MEMORY.md": "- [p](p.md): project\n"} {
		if got, err := os.ReadFile(filepath.Join(paths.Home, rel)); err != nil || string(got) != want {
			t.Errorf("restored %s reads %q (%v), want %q", rel, got, err, want)
		}
	}
	put(t, paths.Home, museProjects+key+"/owners.md", "the release team\n")
	put(t, paths.Home, museProjects+key+"/.muse-memory.lock", "")
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	changes := changesByPath(take)
	if len(changes) != 1 || changes[stored+"owners.md"].Captured == nil || !take.LeftOut.Empty() {
		t.Fatalf("the take is %v, left out %v: want owners.md alone, under the token", keysOf(changes),
			take.LeftOut)
	}
	r2, box2, paths2 := museBox(t)
	key2 := museKeyOf(t, paths2)
	if key2 == key {
		t.Fatalf("two boxes share the key %s; the test proves nothing", key)
	}
	mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: stored + "owners.md",
		Content: *changes[stored+"owners.md"].Captured})
	cleared2, err := r2.clearMemory(ctx, box2, paths2, sandbox.RunRequest{Memory: mem}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r2.restoreMemory(ctx, box2, paths2, sandbox.RunRequest{Memory: mem}, cleared2); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(paths2.Home, museProjects+key2, "owners.md")); err != nil ||
		string(got) != "the release team\n" {
		t.Errorf("the second box's Muse reads owners.md as %q (%v)", got, err)
	}
}

// A MUSE TAKE NAMES WHAT IT CANNOT KEY AND WHAT IS NOT THE BOX'S: a box whose
// workspace's realpath holds a character the key's measurement does not
// cover neither restores nor takes the keyed scope, and names it; each
// directory beside the box's own key (Muse started elsewhere) is named, at
// most memoryOtherKeysNamedMax of them, the rest counted.
//
// Mutation: compute the key anyway, or skip the other directories silently,
// and the take goes red.
func TestAMuseTakeNamesWhatItCannotKeyAndWhatIsNotTheBoxs(t *testing.T) {
	t.Parallel()
	t.Run("unkeyed", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		state := filepath.Join(t.TempDir(), "a\nb")
		local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: state})
		if err != nil {
			t.Fatalf("NewLocal: %v", err)
		}
		box, err := local.Create(ctx, sandbox.Spec{})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		t.Cleanup(func() { box.Close(context.WithoutCancel(ctx)) })
		r, paths := NewMuse(), PathsFor(box)
		stored := museProjects + memoryKeyToken + "/MEMORY.md"
		mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: stored, Content: "- [a](a.md): a\n"}}}
		cleared, err := r.clearMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.restoreMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}, cleared); err != nil {
			t.Fatal(err)
		}
		if entries, _ := os.ReadDir(filepath.Join(paths.Home, museProjects)); len(entries) != 0 {
			t.Errorf("a box with no measured key restored its project memory into %v", entries)
		}
		put(t, paths.Home, museProjects+"home-a-b-0123456789abcdef/MEMORY.md", "muse's own\n")
		take, err := r.TakeMemory(ctx, box, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		left := leftByPath(take)
		if len(take.Changes) != 0 || left[museProjects+memoryKeyToken] != executorkeep.LeftUnkeyed {
			t.Errorf("the take changes %v and leaves out %v: want nothing taken and the keyed scope named "+
				"unkeyed", keysOf(changesByPath(take)), left)
		}
	})
	t.Run("other keys", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		r, box, paths := museBox(t)
		mem := &sandbox.HarnessMemory{}
		cleared, err := r.clearMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.restoreMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}, cleared); err != nil {
			t.Fatal(err)
		}
		const others = memoryOtherKeysNamedMax + 2
		for i := range others {
			put(t, paths.Home, museProjects+"elsewhere-"+string(rune('a'+i))+"/MEMORY.md", "theirs\n")
		}
		take, err := r.TakeMemory(ctx, box, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		named := 0
		for p, why := range leftByPath(take) {
			if why == executorkeep.LeftOtherKey && strings.HasPrefix(p, museProjects+"elsewhere-") {
				named++
			}
		}
		if named != memoryOtherKeysNamedMax || take.LeftOut.More != others-memoryOtherKeysNamedMax ||
			len(take.Changes) != 0 || !take.LeftOut.Within() {
			t.Errorf("the take names %d other keys and counts %d more (changes %v): want %d named, %d counted",
				named, take.LeftOut.More, keysOf(changesByPath(take)), memoryOtherKeysNamedMax,
				others-memoryOtherKeysNamedMax)
		}
	})
}

// NO MEMORY SCOPE LIES IN A CHECKOUT: repositories clone to `workspace/<repository>`, so no
// scope's directory under the workspace may begin with a name a repository can take (`.agents`
// is none, and a run refuses a repository so named), where a scope of one file holds no
// directory ([memoryScope.File]); and a scope a checkout holds all the same, one cloned there by
// hand or the workspace itself, is the repository's: a launch neither empties nor restores it,
// and a take names it and takes nothing of it. One its harness shares with a box's setup may be
// the seat's in a workspace that is a checkout ([repoScopes.Beside]), no other.
//
// Mutations, each red: drop the checkout test, and the clear empties the
// repository's directory and the take hands its files back; have a row say
// nothing of a workspace that is a checkout.
func TestNoMemoryScopeLiesInACheckout(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/crewlet"}
	ws := path.Join(paths.Home, sandbox.WorkspaceSubdir)
	for name, row := range harnessMemory {
		if row.State != memoryOn {
			continue
		}
		for _, s := range row.Scopes {
			abs := path.Join(row.Root(paths), s.Dir)
			if abs == ws || within(ws, abs) {
				t.Errorf("%s's scope %s holds the workspace, every checkout in it", name, abs)
				continue
			}
			if rel, ok := strings.CutPrefix(abs, ws+"/"); ok {
				if first, _, _ := strings.Cut(rel, "/"); !s.File && gitref.ValidRepoName(first) {
					t.Errorf("%s's scope %s lies where a repository named %s is checked out", name, abs, first)
				}
				if !s.WorkspaceRepo && !s.Shared && !s.placed() { // a placed one is judged where a launch places it
					t.Errorf("%s's scope %s is emptied in a workspace that is itself a repository's checkout", name, abs)
				}
			}
		}
	}
	err := sandbox.RunRepo{Repo: ".agents", RepoID: "11111111-2222-4333-8444-555555555555",
		Access: sandbox.RepoWrite, Branch: "main"}.ValidateFor(sandbox.CloneCoding)
	if err == nil {
		t.Error("a run takes a repository named .agents, which would be checked out over Muse's project memory")
	}
	scope := sandbox.WorkspaceSubdir + "/.agents/memory"
	for _, checkout := range []string{sandbox.WorkspaceSubdir + "/.agents", sandbox.WorkspaceSubdir} {
		r, box, home := museBox(t)
		put(t, home.Home, checkout+"/.git/HEAD", "ref: refs/heads/main\n")
		put(t, home.Home, scope+"/MEMORY.md", "the repository's\n")
		mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: scope + "/seat.md", Content: "seat\n"}}}
		launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
		if got := readBoxFile(home.Home, scope+"/MEMORY.md"); got != "the repository's\n" {
			t.Errorf("the launch emptied the memory of the checkout at %s: %q", checkout, got)
		}
		if _, err := os.Stat(filepath.Join(home.Home, scope, "seat.md")); err == nil {
			t.Errorf("the launch restored the seat's memory into the checkout at %s", checkout)
		}
		put(t, home.Home, scope+"/MEMORY.md", "the repository's, edited\n")
		if changes, left := memoryTaken(t, r, box); len(changes) != 0 || left[scope] != executorkeep.LeftInCheckout {
			t.Errorf("in the checkout at %s the take changes %v and leaves out %v: want nothing taken and %s named in_checkout",
				checkout, changes, left, scope)
		}
	}
	if !harnessMemory[MuseName].neverCarried(museMemoryDir + "/personal/.muse-memory.lock") {
		t.Error("Muse's row carries its write lock")
	}
}

// keysOf is m's keys, sorted.
func keysOf[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
