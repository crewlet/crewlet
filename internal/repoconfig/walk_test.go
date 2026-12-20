package repoconfig_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/crewlet/crewlet/internal/repoconfig"
)

// checkout is a checkout holding the golden manifest's files beside files
// outside every root: instructions, source, and a directory named like a
// root that is not one.
func checkout() fstest.MapFS {
	return fstest.MapFS{
		".agents/hooks.json":      {Data: []byte(`{"hooks":{}}` + "\n"), Mode: 0o644},
		".agents/bin/run.sh":      {Data: []byte("#!/bin/sh\necho hi\n"), Mode: 0o755},
		".agents/rules/link.md":   {Data: []byte("../hooks.json"), Mode: fs.ModeSymlink | 0o777},
		"_agent/mcp_config.json":  {Data: nil, Mode: 0o600},
		"AGENTS.md":               {Data: []byte("instructions")},
		"GEMINI.md":               {Data: []byte("instructions")},
		"src/main.go":             {Data: []byte("package main")},
		".agentsx/hooks.json":     {Data: []byte("{}")},
		"docs/.agents/hooks.json": {Data: []byte("{}")},
	}
}

// THE BOX'S WALK IS THE MANIFEST THE DIGEST STANDS FOR: every file under a
// root, in byte order, each of its kind, a link as its target text and never
// its target's content, and nothing outside the roots (instructions, source,
// a look-alike directory, a root's spelling below the checkout's top).
// Mutation, red: hash a link's target content.
func TestTheWalkIsTheManifestTheDigestStandsFor(t *testing.T) {
	t.Parallel()
	files, err := repoconfig.Walk(checkout(), repoconfig.AntigravityCLI)
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(golden)
	slices.SortFunc(want, func(a, b repoconfig.File) int { return strings.Compare(a.Path, b.Path) })
	if !slices.Equal(files, want) {
		t.Errorf("Walk =\n%+v\nwant\n%+v", files, want)
	}
	if got, err := repoconfig.Digest(repoconfig.AntigravityCLI, files); err != nil || got != goldenDigest {
		t.Errorf("the walk digests as %s, %v; want %s", got, err, goldenDigest)
	}
}

// A CHECKOUT WITH NO ROOT HAS AN EMPTY CONFIG, and a walk of it is no error:
// most checkouts carry none.
func TestACheckoutWithNoRootHasAnEmptyConfig(t *testing.T) {
	t.Parallel()
	files, err := repoconfig.Walk(fstest.MapFS{"README.md": {Data: []byte("x")}}, repoconfig.AntigravityCLI)
	if err != nil || len(files) != 0 {
		t.Errorf("Walk = %+v, %v; want nothing", files, err)
	}
}

// WHAT NO DIGEST CAN STAND FOR MAKES THE CHECKOUT UNTRUSTABLE, refused
// whole: a link whose target leaves the roots (its content could change what
// loads with no change to the digest), a pipe, an unknown harness, and a
// config past the bounds, refused rather than cut; one at them is walked.
// Mutation, red: refuse at MaxFiles-1 files.
func TestWalkRefusesWhatNoDigestCanStandFor(t *testing.T) {
	t.Parallel()
	link := func(target string) fstest.MapFS {
		return fstest.MapFS{".agents/hooks.json": {Data: []byte(target), Mode: fs.ModeSymlink | 0o777}}
	}
	many := fstest.MapFS{}
	for i := range repoconfig.MaxFiles + 1 {
		many[fmt.Sprintf(".agents/skills/s%05d", i)] = &fstest.MapFile{Data: []byte("x")}
	}
	for name, tc := range map[string]struct {
		fsys    fstest.MapFS
		harness repoconfig.Harness
		want    error
	}{
		"a link out of the checkout":   {link("../../etc/hooks.json"), repoconfig.AntigravityCLI, repoconfig.ErrUntrustable},
		"a link to source":             {link("../src/hooks.json"), repoconfig.AntigravityCLI, repoconfig.ErrUntrustable},
		"an absolute link":             {link("/etc/hooks.json"), repoconfig.AntigravityCLI, repoconfig.ErrUntrustable},
		"a pipe":                       {fstest.MapFS{".agents/hooks.json": {Mode: fs.ModeNamedPipe}}, repoconfig.AntigravityCLI, repoconfig.ErrUntrustable},
		"past MaxFiles":                {many, repoconfig.AntigravityCLI, repoconfig.ErrTooLarge},
		"past MaxBytes":                {fstest.MapFS{".agents/big": {Data: make([]byte, repoconfig.MaxBytes+1)}}, repoconfig.AntigravityCLI, repoconfig.ErrTooLarge},
		"a harness this does not gate": {checkout(), "claude-code", repoconfig.ErrUnknownHarness},
	} {
		files, err := repoconfig.Walk(tc.fsys, tc.harness)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: Walk = %d files, %v; want %v", name, len(files), err, tc.want)
		}
	}
	// A config at the bound is walked whole.
	delete(many, fmt.Sprintf(".agents/skills/s%05d", repoconfig.MaxFiles))
	if files, err := repoconfig.Walk(many, repoconfig.AntigravityCLI); err != nil || len(files) != repoconfig.MaxFiles {
		t.Errorf("a config of MaxFiles files: Walk = %d files, %v; want %d", len(files), err, repoconfig.MaxFiles)
	}
	// A link to another root's spelling stays inside the roots.
	if _, err := repoconfig.Walk(link("../.agent/hooks.json"), repoconfig.AntigravityCLI); err != nil {
		t.Errorf("a link into another root: %v", err)
	}
}

// ON A REAL CHECKOUT A ROOT THAT IS A LINK IS NEVER WALKED: it is digested
// as its target text, and the directory it names is walked only where it is
// itself a root. A path that is not UTF-8 is refused, since no tool shows it
// to the seat as it is.
func TestARealCheckoutsLinksAreNeverFollowed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(rel string, mode os.FileMode) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(rel), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(".agents/hooks.json", 0o644)
	write(".agents/run.sh", 0o755)
	if err := os.Symlink(".agents", filepath.Join(dir, ".agent")); err != nil {
		t.Fatal(err)
	}
	files, err := repoconfig.Walk(os.DirFS(dir).(fs.ReadLinkFS), repoconfig.AntigravityCLI)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Path+" "+string(f.Kind))
	}
	if want := []string{".agent link", ".agents/hooks.json file", ".agents/run.sh exec"}; !slices.Equal(got, want) {
		t.Errorf("Walk = %v, want %v", got, want)
	}

	if err := os.Symlink("../src", filepath.Join(dir, "_agents")); err != nil {
		t.Fatal(err)
	}
	if _, err := repoconfig.Walk(os.DirFS(dir).(fs.ReadLinkFS), repoconfig.AntigravityCLI); !errors.Is(err, repoconfig.ErrUntrustable) {
		t.Errorf("a root linked out of the roots: %v, want %v", err, repoconfig.ErrUntrustable)
	}

	odd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(odd, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(odd, ".agents", "\xff.json"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := repoconfig.Walk(os.DirFS(odd).(fs.ReadLinkFS), repoconfig.AntigravityCLI); !errors.Is(err, repoconfig.ErrUntrustable) {
		t.Errorf("a path that is not UTF-8: %v, want %v", err, repoconfig.ErrUntrustable)
	}
}

// A LINK IS JUDGED WHERE THE KERNEL RESOLVES IT: a link at a time, each `..`
// after the link before it, every step inside the roots (the checkout's top
// passed through on the way from one root to another). A target that only
// reads as inside, and a chain that leaves the roots through a link outside
// them, are refused; a chain that stays inside is digested link by link; a
// chain past the kernel's 40 links, which loads nothing, is refused with it.
// A link ending at the checkout's top is refused too.
// Mutations, red: resolve the target lexically; judge only where it ends;
// bound the chain at 39 or 41; read on past a file; accept an empty end.
func TestALinkIsJudgedWhereTheKernelResolvesIt(t *testing.T) {
	t.Parallel()
	link := func(target string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte(target), Mode: fs.ModeSymlink | 0o777}
	}
	file := &fstest.MapFile{Data: []byte("{}"), Mode: 0o644}
	chain := func(n int) fstest.MapFS {
		fsys := fstest.MapFS{".agents/f": file}
		for i := range n {
			next := "f"
			if i < n-1 {
				next = fmt.Sprintf("l%d", i+1)
			}
			fsys[fmt.Sprintf(".agents/l%d", i)] = link(next)
		}
		return fsys
	}
	for name, tc := range map[string]struct {
		fsys fstest.MapFS
		want error
	}{
		// Lexically .agents/sub/f; the kernel reads <checkout>/sub/f.
		"a .. after a link": {fstest.MapFS{".agents/d": link("../.agents"), ".agents/x": link("d/../sub/f"),
			"sub/f": file}, repoconfig.ErrUntrustable},
		// Lexically .agents/f; src is not digested, so it could aim anywhere.
		"a chain through a link outside the roots": {fstest.MapFS{"src": link(".agent/sub"),
			".agents/x": link("../src/../.agents/f"), ".agents/f": file, ".agent/sub/g": file}, repoconfig.ErrUntrustable},
		"a loop": {fstest.MapFS{".agents/a": link("b"), ".agents/b": link("a")}, repoconfig.ErrUntrustable},
		"a chain that stays inside": {fstest.MapFS{".agents/a": link("b"), ".agents/b": link("../.agent/c"),
			".agent/c": link("../_agents/d/../f"), "_agents/d/g": file, "_agents/f": file}, nil},
		"a link to a missing file inside the roots": {fstest.MapFS{".agents/a": link("gone/../../.agent/f")}, nil},
		"a link through a missing file out of them": {fstest.MapFS{".agents/a": link("gone/../../src/f")}, repoconfig.ErrUntrustable},
		"a link through a file":                     {fstest.MapFS{".agents/a": link("f/../../src"), ".agents/f": file}, repoconfig.ErrUntrustable},
		// agy would read <checkout>/hooks.json and the checkout's skills, none of it digested.
		"a root that names the checkout":  {fstest.MapFS{".agents": link(".")}, repoconfig.ErrUntrustable},
		"a link up to the checkout's top": {fstest.MapFS{".agents/skills": link("..")}, repoconfig.ErrUntrustable},
		"a chain of 40 links":             {chain(40), nil},
		"a chain of 41 links":             {chain(41), repoconfig.ErrUntrustable},
	} {
		files, err := repoconfig.Walk(tc.fsys, repoconfig.AntigravityCLI)
		if !errors.Is(err, tc.want) || err != nil && tc.want == nil {
			t.Errorf("%s: Walk = %d files, %v; want %v", name, len(files), err, tc.want)
		}
	}

	// On a real checkout a link past a file finds nothing (ENOTDIR) and is
	// digested; the kernel reads the first case's link at sub/f, outside the
	// roots, which the walk therefore refuses.
	dir := t.TempDir()
	for _, d := range []string{".agents", "sub"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"sub/f", ".agents/f"} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(f)), []byte("outside"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("f/g", filepath.Join(dir, ".agents", "y")); err != nil {
		t.Fatal(err)
	}
	if _, err := repoconfig.Walk(os.DirFS(dir).(fs.ReadLinkFS), repoconfig.AntigravityCLI); err != nil {
		t.Errorf("a real checkout's link past a file: %v", err)
	}
	for name, target := range map[string]string{"d": "../.agents", "x": "d/../sub/f"} {
		if err := os.Symlink(target, filepath.Join(dir, ".agents", name)); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dir, ".agents", "x")); err != nil || string(got) != "outside" {
		t.Fatalf("the kernel reads .agents/x as %q, %v; want sub/f's %q", got, err, "outside")
	}
	if _, err := repoconfig.Walk(os.DirFS(dir).(fs.ReadLinkFS), repoconfig.AntigravityCLI); !errors.Is(err, repoconfig.ErrUntrustable) {
		t.Errorf("a real checkout's .. after a link: %v, want %v", err, repoconfig.ErrUntrustable)
	}
}

// A WALK HASHES THROUGH ONE BUFFER, never one per file: the per-file cost
// [repoconfig.MaxFiles] is measured at (BenchmarkWalkAndDigest). Not parallel,
// so no other test allocates while it reads the heap's total.
// Mutation, red: io.Copy, which allocates 32 KiB a file here.
func TestAWalkHashesThroughOneBuffer(t *testing.T) {
	const n = 256
	fsys := fstest.MapFS{}
	for i := range n {
		fsys[fmt.Sprintf(".agents/skills/f%03d.md", i)] = &fstest.MapFile{Data: []byte("x"), Mode: 0o644}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := repoconfig.Walk(fsys, repoconfig.AntigravityCLI); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if got, most := after.TotalAlloc-before.TotalAlloc, uint64(n*(8<<10)); got > most {
		t.Errorf("walking %d files allocated %d bytes, more than %d: a buffer per file", n, got, most)
	}
}
