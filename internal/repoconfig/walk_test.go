package repoconfig_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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

// THE BOX'S WALK IS THE MANIFEST THE ENGINE DIGESTS: every file under a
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
// config past the bounds, refused rather than cut.
func TestWalkRefusesWhatNoDigestCanStandFor(t *testing.T) {
	t.Parallel()
	link := func(target string) fstest.MapFS {
		return fstest.MapFS{".agents/hooks.json": {Data: []byte(target), Mode: fs.ModeSymlink | 0o777}}
	}
	many := fstest.MapFS{}
	for i := range repoconfig.MaxFiles + 1 {
		many[".agents/skills/"+strings.Repeat("s", i+1)] = &fstest.MapFile{Data: []byte("x")}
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
	// A link to another root's spelling stays inside the roots.
	if _, err := repoconfig.Walk(link("../.agent/hooks.json"), repoconfig.AntigravityCLI); err != nil {
		t.Errorf("a link into another root: %v", err)
	}
}

// ON A REAL CHECKOUT A ROOT THAT IS A LINK IS NEVER WALKED: it is digested
// as its target text, and the directory it names is walked only where it is
// itself a root. A path that is not UTF-8 is refused, since the manifest's
// JSON would rewrite it and no recomputed digest could match.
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
