package coord_test

import (
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// A TRUST DECLARES THE WORDS IT HOLDS THAT ITS SEAT AND THE ENGINE DID NOT
// CHOOSE: the repository's name, a remote's key (its host and path) and the
// branch are its owner's and pushers', and the reason is the seat's own at
// length. Every reader of the record (the
// REST listing, a future read tool) finds them by the tag, so an undeclared
// one would reach a model or a screen as the engine's words.
//
// Mutation: drop the tag on Repo, RepoKey, Branch or Reason and this names it.
func TestATrustDeclaresTheWordsSomebodyElseWrote(t *testing.T) {
	t.Parallel()
	got := map[string]string{}
	typ := reflect.TypeFor[coord.RepoConfigTrust]()
	for i := range typ.NumField() {
		if kind, ok := typ.Field(i).Tag.Lookup(provenance.FieldTag); ok {
			got[typ.Field(i).Name] = kind
		}
	}
	want := map[string]string{"Repo": provenance.FieldName, "RepoKey": provenance.FieldName,
		"Branch": provenance.FieldName, "Reason": provenance.FieldFence}
	if !maps.Equal(got, want) {
		t.Fatalf("a trust declares %v, want %v", got, want)
	}
}

// A TRUST NAMES A FOLDER OF PLUGINS ONLY FOR A HARNESS THAT LOADS ONE FROM A CHECKOUT, and
// only by a path a digest could have covered: any other root in a record would say its seat
// had read what no start checks.
//
// Mutation, red: leave [repoconfig.AllRoots] unasked, or take any harness's.
func TestATrustNamesFoldersOfPluginsAsTheDigestDoes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		harness repoconfig.Harness
		roots   []string
		says    string // "" where the roots are a trust's
	}{
		"beside the fixed roots": {repoconfig.ClaudeCode, []string{".claude/settings.json", "tools", "a/b"}, ""},
		"another harness's":      {repoconfig.Copilot, []string{"tools"}, "is not one of"},
		"above the checkout":     {repoconfig.ClaudeCode, []string{"../tools"}, "../tools"},
		"the checkout":           {repoconfig.ClaudeCode, []string{"."}, `"."`},
		"too long a path":        {repoconfig.ClaudeCode, []string{strings.Repeat("a", repoconfig.MaxPluginRootBytes)}, "too large"},
	} {
		var roots []coord.RepoConfigRoot
		for _, root := range tc.roots {
			roots = append(roots, coord.RepoConfigRoot{Path: root, Files: 1, Bytes: 1})
		}
		err := coord.CheckRepoConfigRoots(tc.harness, roots)
		if (err == nil) != (tc.says == "") || err != nil && !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v, want %q in it", name, err, tc.says)
		}
	}
}
