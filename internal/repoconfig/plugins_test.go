package repoconfig_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/crewlet/crewlet/internal/repoconfig"
)

// A FOLDER OF PLUGINS IS PART OF THE DIGEST OF THE HARNESS THAT LOADS ONE FROM A CHECKOUT,
// each of its files under one root alone, whichever roots lie in one another: a file
// walked twice would be a manifest no digest takes.
func TestAFolderOfPluginsIsDigestedBesideTheRoots(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{".claude/settings.json": {Data: []byte("{}")}, ".claude/skills/s/SKILL.md": {Data: []byte("s")},
		"tools/lint/h.sh": {Data: []byte("x"), Mode: 0o755}, "tools/README.md": {Data: []byte("r")}, "src/a.go": {Data: []byte("a")}}
	fixed := []string{".claude/settings.json", ".claude/skills/s/SKILL.md"}
	for name, tc := range map[string]struct{ plugins, paths []string }{
		"none":                     {nil, fixed},
		"one":                      {[]string{"tools"}, append(slices.Clone(fixed), "tools/README.md", "tools/lint/h.sh")},
		"one in another":           {[]string{"tools/lint", "tools"}, append(slices.Clone(fixed), "tools/README.md", "tools/lint/h.sh")},
		"one named twice":          {[]string{"tools/lint", "tools/lint"}, append(slices.Clone(fixed), "tools/lint/h.sh")},
		"a root itself":            {[]string{".claude/skills"}, fixed},
		"one below a root":         {[]string{".claude/skills/s"}, fixed},
		"the parent of some roots": {[]string{".claude"}, fixed},
		"one that is not there":    {[]string{"gone"}, fixed},
	} {
		files, err := repoconfig.Walk(fsys, repoconfig.ClaudeCode, tc.plugins...)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var paths []string
		for _, f := range files {
			paths = append(paths, f.Path)
		}
		if !slices.Equal(paths, tc.paths) {
			t.Errorf("%s: walked %q, want %q", name, paths, tc.paths)
		}
		if _, err = repoconfig.Digest(repoconfig.ClaudeCode, files, tc.plugins...); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	files, err := repoconfig.Walk(fsys, repoconfig.ClaudeCode, "tools")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repoconfig.Digest(repoconfig.ClaudeCode, files); !errors.Is(err, repoconfig.ErrManifest) {
		t.Errorf("a manifest of a folder its config does not name digests: %v", err)
	}
}

// ONLY WHAT A TRUST'S RECORD CAN NAME IS A FOLDER OF PLUGINS: a clean path below the
// checkout, of a harness that loads one, within the record's room.
func TestOnlyFoldersARecordCanNameAreRoots(t *testing.T) {
	t.Parallel()
	many := make([]string, repoconfig.MaxPluginRoots+1)
	for i := range many {
		many[i] = fmt.Sprintf("p%02d", i)
	}
	for name, tc := range map[string]struct {
		harness repoconfig.Harness
		plugins []string
		want    error
	}{
		"a harness with none":  {repoconfig.Copilot, []string{"tools"}, repoconfig.ErrManifest},
		"an unknown harness":   {"codex", nil, repoconfig.ErrUnknownHarness},
		"the checkout itself":  {repoconfig.ClaudeCode, []string{"."}, repoconfig.ErrManifest},
		"one above it":         {repoconfig.ClaudeCode, []string{"../tools"}, repoconfig.ErrManifest},
		"an absolute one":      {repoconfig.ClaudeCode, []string{"/tools"}, repoconfig.ErrManifest},
		"too many":             {repoconfig.ClaudeCode, many, repoconfig.ErrTooLarge},
		"as many as it names":  {repoconfig.ClaudeCode, many[1:], nil},
		"too long together":    {repoconfig.ClaudeCode, []string{strings.Repeat("a", repoconfig.MaxPluginRootBytes-1)}, repoconfig.ErrTooLarge},
		"as long as it takes":  {repoconfig.ClaudeCode, []string{strings.Repeat("a", repoconfig.MaxPluginRootBytes-2)}, nil},
		"too long as recorded": {repoconfig.ClaudeCode, []string{strings.Repeat("<", repoconfig.MaxPluginRootBytes/6+1)}, repoconfig.ErrTooLarge},
	} {
		if _, err := repoconfig.AllRoots(tc.harness, tc.plugins...); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}
