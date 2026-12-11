package homecache

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeBuild is a Builder writing files into a fresh home beside the cache:
// files(n, steps) is what its nth build (from 1) leaves, escape(steps) the
// step it reports leaving the home, and blockFirst holds the first build until
// release closes, having said so on building.
type fakeBuild struct {
	base   string
	files  func(n int, steps []Step) map[string]string
	escape func(steps []Step) *Cut

	mu    sync.Mutex
	steps [][]Step

	blockFirst bool
	building   chan struct{}
	release    chan struct{}
}

func (f *fakeBuild) build(_ context.Context, steps []Step) (Built, error) {
	f.mu.Lock()
	f.steps = append(f.steps, steps)
	n := len(f.steps)
	f.mu.Unlock()
	if f.blockFirst && n == 1 {
		close(f.building)
		<-f.release
	}
	home, err := os.MkdirTemp(f.base, "build-")
	if err != nil {
		return Built{}, err
	}
	for rel, body := range f.files(n, steps) {
		path := filepath.Join(home, rel)
		if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return Built{}, err
		}
		if err = os.WriteFile(path, []byte(body), 0o600); err != nil {
			return Built{}, err
		}
	}
	b := Built{Home: home}
	if f.escape != nil {
		b.Escaped = f.escape(steps)
	}
	return b, nil
}

func (f *fakeBuild) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.steps)
}

// release writes the build's number, as an unpinned install writes whatever
// release is newest when it runs.
func release(n int, _ []Step) map[string]string {
	return map[string]string{".npm-global/harness/VERSION": fmt.Sprint(n)}
}

func newCache(t *testing.T) (*Cache, string) {
	t.Helper()
	base := t.TempDir()
	c, err := Open(filepath.Join(base, "cache"), "workspace", ".crewlet")
	if err != nil {
		t.Fatal(err)
	}
	return c, base
}

func input(commands ...string) Input {
	return Input{
		Owner:   "sre",
		Runtime: "docker",
		ImageID: "sha256:aaaa",
		Env:     map[string]string{"CREWLET_AGENT_HANDLE": "sre"},
		Steps:   []Step{{Name: "coding-tools", Commands: commands}},
	}
}

func provision(t *testing.T, c *Cache, in Input, f *fakeBuild) (Result, string, error) {
	t.Helper()
	dst := t.TempDir()
	res, err := c.Provision(t.Context(), in, f.build, dst)
	return res, dst, err
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

// withSecrets is in with the credential values a launch hands its box.
func withSecrets(in Input, secrets ...string) Input {
	in.Secrets = secrets
	return in
}

// A build is handed no credential, so a credential in what it left is an
// engine bug: the tree is discarded, nothing is copied, the key is cut at its
// first step so every step runs in the box, and the cut names where without
// saying what. A value too short to tell from ordinary text is not one.
func TestABuildLeavingACredentialIsKeptNowhere(t *testing.T) {
	const secret = "ghs_0123456789abcdefSECRET"
	for name, files := range map[string]map[string]string{
		"in a file": {".npmrc": "//registry/:_authToken=" + secret + "\n"},
		// Across the scan's chunk boundary, which a scan of each chunk alone misses.
		"across a chunk": {"bin/tool": strings.Repeat("a", scanChunk-5) + secret + "b"},
		"in a name":      {".config/" + secret + "/x": "x"},
	} {
		t.Run(name, func(t *testing.T) {
			c, base := newCache(t)
			f := &fakeBuild{base: base, files: func(int, []Step) map[string]string { return files }}
			in := withSecrets(input("install"), "", "5432", secret)
			res, dst, err := provision(t, c, in, f)
			if err != nil {
				t.Fatal(err)
			}
			if res.Prefix != 0 || len(res.Cuts) != 1 || res.Cuts[0].Secret == "" || res.Cuts[0].Step != 0 {
				t.Fatalf("a build that left the credential was taken: %+v", res)
			}
			if strings.Contains(fmt.Sprint(res.Cuts), secret) {
				t.Errorf("the cut says the credential: %+v", res.Cuts)
			}
			if got := entries(t, c.trees()); len(got) != 0 {
				t.Errorf("the tree was kept: %v", got)
			}
			if got := entries(t, dst); len(got) != 0 {
				t.Errorf("the box was handed %v", got)
			}
			if res, _, err = provision(t, c, in, f); err != nil || res.Prefix != 0 || len(res.Cuts) != 0 || f.calls() != 1 {
				t.Errorf("the next box: %+v, %v, %d builds: the cut was not kept", res, err, f.calls())
			}
		})
	}
	t.Run("a value too short to tell", func(t *testing.T) {
		c, base := newCache(t)
		f := &fakeBuild{base: base, files: func(int, []Step) map[string]string {
			return map[string]string{"bin/tool": "listens on 5432"}
		}}
		if res, _, err := provision(t, c, withSecrets(input("install"), "5432"), f); err != nil || res.Prefix != 1 {
			t.Fatalf("a home holding a port was refused as a credential: %+v, %v", res, err)
		}
	})
	t.Run("a link to it", func(t *testing.T) {
		c, base := newCache(t)
		f := &fakeBuild{base: base, files: release}
		build := func(ctx context.Context, steps []Step) (Built, error) {
			b, err := f.build(ctx, steps)
			if err == nil {
				err = os.Symlink("/tmp/"+secret, filepath.Join(b.Home, "token"))
			}
			return b, err
		}
		res, err := c.Provision(t.Context(), withSecrets(input("install"), secret), build, t.TempDir())
		if err != nil || len(res.Cuts) != 1 || res.Cuts[0].Secret != "token" {
			t.Fatalf("a link naming the credential was taken: %+v, %v", res, err)
		}
	})
}

// An unpinned install is frozen at the release its build found: nothing but a
// change of its key builds it again. Every input the key covers rebuilds.
func TestAHomeIsRebuiltWhenItsKeyChangesAndNeverOtherwise(t *testing.T) {
	c, base := newCache(t)
	f := &fakeBuild{base: base, files: release}
	in := input("npm install -g some-harness")
	for range 3 {
		_, dst, err := provision(t, c, in, f)
		if err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, filepath.Join(dst, ".npm-global/harness/VERSION")); got != "1" {
			t.Fatalf("an unchanged key was rebuilt: the box holds release %s", got)
		}
	}
	changes := map[string]func(*Input){
		"a newer image":  func(in *Input) { in.ImageID = "sha256:bbbb" },
		"the runtime":    func(in *Input) { in.Runtime = "podman" },
		"the identity":   func(in *Input) { in.Env = map[string]string{"CREWLET_AGENT_HANDLE": "qa"} },
		"a command":      func(in *Input) { in.Steps[0].Commands = []string{"npm install -g some-harness@2"} },
		"a file":         func(in *Input) { in.Steps[0].Files = map[string]string{".profile": "x"} },
		"a step's env":   func(in *Input) { in.Steps[0].Env = map[string]string{"A": "b"} },
		"a step's bound": func(in *Input) { in.Steps[0].TimeoutSeconds = 60 },
		"a step's name":  func(in *Input) { in.Steps[0].Name = "tools" },
	}
	for _, name := range slices.Sorted(maps.Keys(changes)) {
		changed := input("npm install -g some-harness")
		changes[name](&changed)
		changed.Owner = name // its own seat, so no other tree is replaced as its owner's
		before := f.calls()
		res, dst, err := provision(t, c, changed, f)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Built || f.calls() != before+1 {
			t.Errorf("%s did not rebuild the home", name)
		}
		if got := readFile(t, filepath.Join(dst, ".npm-global/harness/VERSION")); got != fmt.Sprint(before+1) {
			t.Errorf("%s: the box holds release %s, not the new build's", name, got)
		}
	}
	if KeyOf(Input{Env: map[string]string{}, Steps: in.Steps}, 1) != KeyOf(Input{Steps: in.Steps}, 1) {
		t.Error("an empty environment and none are two keys")
	}
}

// Two takers of one key, in two descriptions of its lock as two processes
// are, build it once: the second waits, then copies the first's tree.
func TestTwoTakersOfOneKeyBuildItOnce(t *testing.T) {
	first, base := newCache(t)
	second, err := Open(first.root, "workspace", ".crewlet")
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{})
	second.waiting = func(Key) { close(waiting) }
	f := &fakeBuild{base: base, files: release, blockFirst: true,
		building: make(chan struct{}), release: make(chan struct{})}
	in := input("install")
	type outcome struct {
		dst string
		err error
	}
	firstDone, secondDone := make(chan outcome, 1), make(chan outcome, 1)
	firstDst, secondDst := t.TempDir(), t.TempDir()
	ctx := t.Context()
	go func() {
		_, perr := first.Provision(ctx, in, f.build, firstDst)
		firstDone <- outcome{firstDst, perr}
	}()
	<-f.building
	go func() {
		_, perr := second.Provision(ctx, in, f.build, secondDst)
		secondDone <- outcome{secondDst, perr}
	}()
	select {
	case <-waiting:
	case o := <-secondDone:
		close(f.release)
		<-firstDone
		t.Fatalf("the second taker did not wait for the first's build (%v): %d builds", o.err, f.calls())
	}
	close(f.release)
	for _, done := range []chan outcome{firstDone, secondDone} {
		o := <-done
		if o.err != nil {
			t.Fatal(o.err)
		}
		if got := readFile(t, filepath.Join(o.dst, ".npm-global/harness/VERSION")); got != "1" {
			t.Errorf("a taker's box holds release %s, not the one build's", got)
		}
	}
	if f.calls() != 1 {
		t.Errorf("two takers of one key built it %d times", f.calls())
	}
}

// Collection never takes a tree a box is being copied from; once the copy is
// done, it takes the tree and every file it alone held.
func TestCollectionSparesACopyInFlight(t *testing.T) {
	c, base := newCache(t)
	f := &fakeBuild{base: base, files: release}
	in := input("install")
	inCopy, resume := make(chan struct{}), make(chan struct{})
	c.copying = func(Key) {
		close(inCopy)
		<-resume
	}
	done := make(chan error, 1)
	dst, ctx := t.TempDir(), t.Context()
	go func() {
		_, perr := c.Provision(ctx, in, f.build, dst)
		done <- perr
	}()
	<-inCopy
	removed, err := c.Collect(nil)
	if err != nil {
		t.Fatal(err)
	}
	close(resume)
	if perr := <-done; perr != nil {
		t.Fatalf("the copy in flight failed: %v", perr)
	}
	if len(removed) != 0 {
		t.Fatalf("collection took %v while a box was copied from it", removed)
	}
	c.copying = nil
	if _, _, err = provision(t, c, in, f); err != nil || f.calls() != 1 {
		t.Fatalf("the next box: %v, %d builds", err, f.calls())
	}
	if removed, err = c.Collect([]string{"sre"}); err != nil || len(removed) != 0 {
		t.Fatalf("collection took a key its owner holds: %v, %v", removed, err)
	}
	if removed, err = c.Collect(nil); err != nil || len(removed) != 1 {
		t.Fatalf("collection left a key nothing uses: %v, %v", removed, err)
	}
	for _, dir := range []string{c.trees(), c.objects()} {
		if got := entries(t, dir); len(got) != 0 {
			t.Errorf("collection left %v in %s", got, dir)
		}
	}
}

// A step whose effects leave the home ends the cached prefix: the cache builds
// once more without it, says so once, and never tries the longer prefix again
// while the setup is unchanged.
func TestAStepLeavingTheHomeIsCutOnce(t *testing.T) {
	steps := []Step{{Name: "a", Commands: []string{"a"}}, {Name: "apt", Commands: []string{"apt-get install x"}},
		{Name: "c", Commands: []string{"c"}}}
	for _, tc := range []struct {
		name   string
		at     int
		builds []int
	}{
		{"after a step", 1, []int{3, 1}},
		{"at the first step", 0, []int{3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, base := newCache(t)
			f := &fakeBuild{base: base, files: release, escape: func(s []Step) *Cut {
				if len(s) > tc.at {
					return &Cut{Step: tc.at, Name: s[tc.at].Name, Paths: []string{"/usr/bin/x"}}
				}
				return nil
			}}
			in := Input{Owner: "sre", Runtime: "docker", ImageID: "sha256:aaaa", Steps: steps}
			res, _, err := provision(t, c, in, f)
			if err != nil {
				t.Fatal(err)
			}
			if res.Prefix != tc.at || len(res.Cuts) != 1 || res.Cuts[0].Name != steps[tc.at].Name {
				t.Fatalf("the first box: prefix %d, cuts %+v", res.Prefix, res.Cuts)
			}
			var lens []int
			for _, s := range f.steps {
				lens = append(lens, len(s))
			}
			if !slices.Equal(lens, tc.builds) {
				t.Errorf("builds of %v steps, want %v", lens, tc.builds)
			}
			res, _, err = provision(t, c, in, f)
			if err != nil {
				t.Fatal(err)
			}
			if res.Prefix != tc.at || len(res.Cuts) != 0 || f.calls() != len(tc.builds) {
				t.Errorf("the next box: prefix %d, cuts %+v, %d builds: the cut was not kept",
					res.Prefix, res.Cuts, f.calls())
			}
			if removed, cerr := c.Collect([]string{"sre"}); cerr != nil || len(removed) != 0 {
				t.Errorf("collection took a cut key in use: %v, %v", removed, cerr)
			}
		})
	}
}

// Homes that differ only by a seat's identity share their harness's bytes,
// and a box is handed copies, never the cache's own files.
func TestIdenticalFilesOfTwoHomesAreOneInodeAndABoxGetsACopy(t *testing.T) {
	c, base := newCache(t)
	f := &fakeBuild{base: base, files: func(_ int, _ []Step) map[string]string {
		return map[string]string{"bin/harness": strings.Repeat("x", 4096)}
	}}
	// In a directory without write permission, as Go's module cache keeps one.
	build := func(ctx context.Context, steps []Step) (Built, error) {
		b, err := f.build(ctx, steps)
		if err != nil {
			return b, err
		}
		return b, os.Chmod(filepath.Join(b.Home, "bin"), 0o555)
	}
	sre, qa := input("install"), input("install")
	qa.Owner, qa.Env = "qa", map[string]string{"CREWLET_AGENT_HANDLE": "qa"}
	dst, dst2 := t.TempDir(), t.TempDir()
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(dst, "bin"), 0o700)
		_ = os.Chmod(filepath.Join(dst2, "bin"), 0o700)
		_, _ = c.Collect(nil)
	})
	r1, err := c.Provision(t.Context(), sre, build, dst)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := c.Provision(t.Context(), qa, build, dst2)
	if err != nil {
		t.Fatal(err)
	}
	a, err := os.Stat(filepath.Join(c.tree(r1.Key), "bin/harness"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(filepath.Join(c.tree(r2.Key), "bin/harness"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(a, b) {
		t.Error("two homes keep the same file twice")
	}
	inBox, err := os.Stat(filepath.Join(dst, "bin/harness"))
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(a, inBox) {
		t.Error("a box was handed the cache's own file, which its run would write")
	}
}

// A copied home holds what the build left, modes, links and read-only
// directories included, and none of the box's own paths.
func TestACopiedHomeIsTheBuildsLessTheBoxsOwn(t *testing.T) {
	c, base := newCache(t)
	f := &fakeBuild{base: base, files: func(int, []Step) map[string]string {
		return map[string]string{"workspace/repo/x": "x", ".crewlet/run": "r", ".profile": "p", "ro/f": "f"}
	}}
	build := func(ctx context.Context, steps []Step) (Built, error) {
		b, err := f.build(ctx, steps)
		if err != nil {
			return b, err
		}
		return b, errors.Join(
			os.Chmod(filepath.Join(b.Home, ".profile"), 0o755),
			os.Symlink(".profile", filepath.Join(b.Home, "link")),
			os.Chmod(filepath.Join(b.Home, "ro"), 0o500))
	}
	dst := t.TempDir()
	if _, err := c.Provision(t.Context(), input("install"), build, dst); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dst, "ro"), 0o700) })
	// A tree holding a directory without write permission is collected whole.
	t.Cleanup(func() {
		if removed, err := c.Collect(nil); err != nil || len(removed) != 1 {
			t.Errorf("collecting a tree with a read-only directory: %v, %v", removed, err)
		}
	})
	if got := slices.Sorted(slices.Values(entries(t, dst))); !slices.Equal(got, []string{".profile", "link", "ro"}) {
		t.Errorf("the box holds %v", got)
	}
	if info, err := os.Stat(filepath.Join(dst, ".profile")); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf(".profile: %v, %v", info, err)
	}
	if target, err := os.Readlink(filepath.Join(dst, "link")); err != nil || target != ".profile" {
		t.Errorf("link: %q, %v", target, err)
	}
	if info, err := os.Stat(filepath.Join(dst, "ro")); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("ro: %v, %v", info, err)
	}
	if got := readFile(t, filepath.Join(dst, "ro/f")); got != "f" {
		t.Errorf("ro/f holds %q", got)
	}
}

// A build that fails keeps nothing and holds nothing: the next box builds.
func TestAFailedBuildKeepsNothing(t *testing.T) {
	c, base := newCache(t)
	f := &fakeBuild{base: base, files: release}
	failing := func(context.Context, []Step) (Built, error) { return Built{}, errors.New("exit 1") }
	if _, err := c.Provision(t.Context(), input("install"), failing, t.TempDir()); err == nil {
		t.Fatal("a failed build was taken")
	}
	if got := entries(t, c.trees()); len(got) != 0 {
		t.Fatalf("a failed build left %v", got)
	}
	if res, _, err := provision(t, c, input("install"), f); err != nil || !res.Built {
		t.Fatalf("the next box did not build: %+v, %v", res, err)
	}
}

// A seat's box provisioned from a new key (its setup or image changed) takes
// the seat's older tree with it: an owner holds its current key alone.
func TestAnOwnersNewKeyRemovesItsOlderTree(t *testing.T) {
	c, base := newCache(t)
	f := &fakeBuild{base: base, files: release}
	old, err := c.Provision(t.Context(), input("install@1"), f.build, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other := input("install@1")
	other.Owner, other.Env = "qa", map[string]string{"CREWLET_AGENT_HANDLE": "qa"}
	kept, err := c.Provision(t.Context(), other, f.build, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	current, err := c.Provision(t.Context(), input("install@2"), f.build, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got := entries(t, c.trees())
	if slices.Contains(got, string(old.Key)) {
		t.Errorf("the seat's older tree was kept beside its new one: %v", got)
	}
	if !slices.Contains(got, string(current.Key)) || !slices.Contains(got, string(kept.Key)) {
		t.Errorf("a current tree went: %v", got)
	}
}

// A HELD TREE IS NEVER COLLECTED: a seal reads a box's cached home while the
// tree is held, so a collection spares it until its release, then takes it; a
// key this node holds no tree of, or one no build names (read back from a box's
// record), is held by none.
//
// Mutation: hold without the key's lock, or name a tree from any string, and
// this goes red.
func TestAHeldTreeIsNeverCollected(t *testing.T) {
	c, base := newCache(t)
	f := &fakeBuild{base: base, files: release}
	res, _, err := provision(t, c, input("install"), f)
	if err != nil || res.Key == "" {
		t.Fatalf("provision = %+v, %v", res, err)
	}
	for _, key := range []Key{KeyOf(input("never built"), 1), "../trees", Key(strings.ToUpper(string(res.Key)))} {
		if _, _, held, err := c.Hold(t.Context(), key); held || err != nil {
			t.Errorf("Hold(%q) = %v, %v; want no tree held", key, held, err)
		}
	}
	dir, done, held, err := c.Hold(t.Context(), res.Key)
	if err != nil || !held || readFile(t, filepath.Join(dir, ".npm-global/harness/VERSION")) != "1" {
		t.Fatalf("Hold = %q, %v, %v; want the built tree", dir, held, err)
	}
	if removed, err := c.Collect(nil); err != nil || len(removed) != 0 {
		t.Fatalf("a collection took %v (%v) while the tree was held", removed, err)
	}
	done()
	if removed, err := c.Collect(nil); err != nil || len(removed) != 1 || removed[0] != res.Key {
		t.Errorf("the collection after the release took %v (%v), want %s", removed, err, res.Key)
	}
}
