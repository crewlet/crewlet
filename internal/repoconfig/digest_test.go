package repoconfig_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// golden is a manifest of every kind, unsorted, and goldenDigest its digest,
// computed outside Go from the package doc's encoding (Python's hashlib over
// the same lines), so a change to the encoding cannot pass by changing both
// the code and a vector it printed.
var golden = []repoconfig.File{
	{Path: "_agent/mcp_config.json", Kind: repoconfig.KindFile, Bytes: 0,
		SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
	{Path: ".agents/hooks.json", Kind: repoconfig.KindFile, Bytes: 13,
		SHA256: "835ebdaad11cf79db45900077122021ff66145ffd446ee5b45f21aec9b7d9ce2"},
	{Path: ".agents/rules/link.md", Kind: repoconfig.KindLink, Bytes: 13,
		SHA256: "4bf01edf33555ef62b45265e19488d6110a18cad0bd110b4e3ef7ec26bd14672"},
	{Path: ".agents/bin/run.sh", Kind: repoconfig.KindExec, Bytes: 18,
		SHA256: "299001868fb8c02fd431c336c6d058f5558c5dff5b5af5e6fe04b870a6a9cbba"},
}

const goldenDigest = "8ddc4970931e578a803824437e83bff68806c69ab5e57e7bb8abc89d534f3b1d"

// THE DIGEST IS THE PACKAGE DOC'S VERSIONED ENCODING, byte for byte: the
// helper's digest when a seat trusts and its digest at each later start, by
// whichever build the box then runs, must agree on it, so a vector computed
// outside Go holds it.
func TestTheDigestIsTheVersionedEncoding(t *testing.T) {
	t.Parallel()
	got, err := repoconfig.Digest(repoconfig.AntigravityCLI, golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != goldenDigest {
		t.Errorf("Digest = %s, want %s", got, goldenDigest)
	}
}

// A MANIFEST IN ANY ORDER IS ONE DIGEST, sorted by path bytes: a seat may
// hand its entries in any order, and "a-c" sorts before "a/b" though a walk
// visits "a/b" first. Mutation, red: drop Digest's sort.
func TestTheDigestIsTheSameInAnyOrder(t *testing.T) {
	t.Parallel()
	byteOrder := []repoconfig.File{
		{Path: ".agents/a-c", Kind: repoconfig.KindFile, SHA256: strings.Repeat("1", 64), Bytes: 1},
		{Path: ".agents/a/b", Kind: repoconfig.KindFile, SHA256: strings.Repeat("2", 64), Bytes: 2},
	}
	walkOrder := []repoconfig.File{byteOrder[1], byteOrder[0]}
	a, err := repoconfig.Digest(repoconfig.AntigravityCLI, byteOrder)
	if err != nil {
		t.Fatal(err)
	}
	b, err := repoconfig.Digest(repoconfig.AntigravityCLI, walkOrder)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Errorf("the same manifest in two orders digests as %s and %s", a, b)
	}
	reversed := slices.Clone(golden)
	slices.Reverse(reversed)
	if got, err := repoconfig.Digest(repoconfig.AntigravityCLI, reversed); err != nil || got != goldenDigest {
		t.Errorf("the golden manifest reversed digests as %s, %v; want %s", got, err, goldenDigest)
	}
}

// EVERY FIELD OF AN ENTRY IS IN THE DIGEST, and the harness: an execute bit
// alone changes what a hook runs, and a size the digest did not cover would
// let a record show counts it does not stand for.
func TestEveryFieldOfAnEntryChangesTheDigest(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*repoconfig.File){
		"exec for file": func(f *repoconfig.File) { f.Kind = repoconfig.KindExec },
		"link for file": func(f *repoconfig.File) { f.Kind = repoconfig.KindLink },
		"bytes":         func(f *repoconfig.File) { f.Bytes++ },
		"content":       func(f *repoconfig.File) { f.SHA256 = strings.Repeat("0", 64) },
		"path":          func(f *repoconfig.File) { f.Path = ".agent/hooks.json" },
	} {
		files := slices.Clone(golden)
		change(&files[1])
		got, err := repoconfig.Digest(repoconfig.AntigravityCLI, files)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got == goldenDigest {
			t.Errorf("%s: changing it left the digest %s", name, got)
		}
	}
}

// A MANIFEST THE DIGEST CANNOT STAND FOR IS REFUSED, never digested: a path
// outside the roots (which no launch checks) or listed twice, a malformed
// field, a harness this package does not gate, or one past the bounds.
func TestDigestRefusesAManifestItCannotStandFor(t *testing.T) {
	t.Parallel()
	entry := func(p string) repoconfig.File {
		return repoconfig.File{Path: p, Kind: repoconfig.KindFile, SHA256: strings.Repeat("a", 64)}
	}
	with := func(change func(*repoconfig.File)) []repoconfig.File {
		f := entry(".agents/hooks.json")
		change(&f)
		return []repoconfig.File{f}
	}
	many := make([]repoconfig.File, repoconfig.MaxFiles+1)
	for i := range many {
		many[i] = entry(".agents/" + strings.Repeat("x", i+1))
	}
	half := func(p string) repoconfig.File { f := entry(p); f.Bytes = repoconfig.MaxBytes/2 + 1; return f }
	for name, tc := range map[string]struct {
		harness repoconfig.Harness
		files   []repoconfig.File
		want    error
	}{
		"outside the roots":     {repoconfig.AntigravityCLI, []repoconfig.File{entry("AGENTS.md")}, repoconfig.ErrManifest},
		"a root's look-alike":   {repoconfig.AntigravityCLI, []repoconfig.File{entry(".agentsx/hooks.json")}, repoconfig.ErrManifest},
		"listed twice":          {repoconfig.AntigravityCLI, []repoconfig.File{entry(".agents/a"), entry(".agents/a")}, repoconfig.ErrManifest},
		"absolute":              {repoconfig.AntigravityCLI, []repoconfig.File{entry("/.agents/a")}, repoconfig.ErrManifest},
		"unclean":               {repoconfig.AntigravityCLI, []repoconfig.File{entry(".agents/../.agents/a")}, repoconfig.ErrManifest},
		"not UTF-8":             {repoconfig.AntigravityCLI, []repoconfig.File{entry(".agents/\xff")}, repoconfig.ErrManifest},
		"unknown kind":          {repoconfig.AntigravityCLI, with(func(f *repoconfig.File) { f.Kind = "dir" }), repoconfig.ErrManifest},
		"uppercase sha256":      {repoconfig.AntigravityCLI, with(func(f *repoconfig.File) { f.SHA256 = strings.Repeat("A", 64) }), repoconfig.ErrManifest},
		"short sha256":          {repoconfig.AntigravityCLI, with(func(f *repoconfig.File) { f.SHA256 = "abc" }), repoconfig.ErrManifest},
		"negative bytes":        {repoconfig.AntigravityCLI, with(func(f *repoconfig.File) { f.Bytes = -1 }), repoconfig.ErrManifest},
		"unknown harness":       {"claude-code", []repoconfig.File{entry(".claude/settings.json")}, repoconfig.ErrUnknownHarness},
		"past MaxFiles":         {repoconfig.AntigravityCLI, many, repoconfig.ErrTooLarge},
		"past MaxBytes in all":  {repoconfig.AntigravityCLI, []repoconfig.File{half(".agents/a"), half(".agents/b")}, repoconfig.ErrTooLarge},
		"past MaxBytes in one":  {repoconfig.AntigravityCLI, with(func(f *repoconfig.File) { f.Bytes = repoconfig.MaxBytes + 1 }), repoconfig.ErrManifest},
		"an empty path":         {repoconfig.AntigravityCLI, []repoconfig.File{entry("")}, repoconfig.ErrManifest},
		"a root's parent alone": {repoconfig.AntigravityCLI, []repoconfig.File{entry(".")}, repoconfig.ErrManifest},
	} {
		got, err := repoconfig.Digest(tc.harness, tc.files)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: Digest = %q, %v; want %v", name, got, err, tc.want)
		}
	}
}

// EVERY HARNESS THIS PACKAGE GATES IS ONE CONFIG KNOWS, spelt alike: the
// engine looks a launch's harness up here by config's spelling, so a
// misspelt one would gate nothing.
func TestEveryHarnessIsOneConfigKnows(t *testing.T) {
	t.Parallel()
	for _, h := range repoconfig.Harnesses {
		if !config.Harness(h).Valid() {
			t.Errorf("repoconfig gates harness %q, which config does not know", h)
		}
		if !h.Valid() || len(repoconfig.Roots(h)) == 0 {
			t.Errorf("harness %q is gated with no roots", h)
		}
	}
	if repoconfig.Harness(config.HarnessAntigravityCLI) != repoconfig.AntigravityCLI {
		t.Errorf("AntigravityCLI is %q, config spells it %q", repoconfig.AntigravityCLI, config.HarnessAntigravityCLI)
	}
	if repoconfig.Harness("custom").Valid() || repoconfig.Roots("custom") != nil {
		t.Error("a harness with no measured roots is gated")
	}
	roots := repoconfig.Roots(repoconfig.AntigravityCLI)
	roots[0] = "src"
	if repoconfig.Roots(repoconfig.AntigravityCLI)[0] == "src" {
		t.Error("a caller's change to Roots' answer changed the next one")
	}
}
