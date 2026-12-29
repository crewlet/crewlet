package docsgate

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/statelog"
)

// TestEveryReasonForNoSnapshotIsExplained holds the two pages that list why a node took no snapshot to the engine's reasons
// ([statelog.SkipReasons]), both ways: `crewlet retention snapshots` and the dashboard show the bare word, so a reader
// looks it up there.
//
// Mutations: leave a reason out of either page; name one there that the engine doesn't have.
func TestEveryReasonForNoSnapshotIsExplained(t *testing.T) {
	t.Parallel()
	root, err := sourcetree.ModuleRoot()
	if err != nil {
		t.Fatal(err)
	}
	reason := regexp.MustCompile("`([a-z_]+)`")
	var want []string
	for _, r := range statelog.SkipReasons {
		want = append(want, string(r))
	}
	slices.Sort(want)
	table := tableAfter(t, readPage(t, root, "docs/guides/retention.md"), func(l string) bool {
		return strings.HasPrefix(l, "Every skip is published on the node's own register row")
	})
	listed := map[string]bool{}
	for _, line := range sectionOf(t, readPage(t, root, "docs/reference/cli.md"), "### `crewlet retention snapshots`") {
		for _, m := range reason.FindAllStringSubmatch(line, -1) {
			listed[m[1]] = true
		}
	}
	for page, named := range map[string]map[string]bool{
		"docs/guides/retention.md": firstCells(table, reason),
		"docs/reference/cli.md":    listed,
	} {
		if got := slices.Sorted(maps.Keys(named)); !slices.Equal(got, want) {
			t.Errorf("%s explains %q as why a node took no snapshot, and the engine gives %q: add what is missing and drop what "+
				"it doesn't give", page, got, want)
		}
	}
}
