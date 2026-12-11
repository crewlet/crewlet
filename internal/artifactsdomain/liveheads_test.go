package artifactsdomain_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/statelog"
)

// EVERY LIVE ARTIFACT IS WALKED WITH ITS HEAD VERSION, a trashed one left
// out, and a walk resumed from an id takes up after it.
func TestEveryLiveArtifactIsWalked(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	jane := person("jane", artifacts.RoleOwner)
	a := n.create(jane, "Kept", upload(t, "index.html", "<p>a</p>")).Artifact
	b := n.create(jane, "Also kept", upload(t, "index.html", "<p>b</p>")).Artifact
	gone := n.create(jane, "Trashed", upload(t, "index.html", "<p>c</p>")).Artifact
	if _, err := n.writer.Trash(t.Context(), jane, gone); err != nil {
		t.Fatal(err)
	}
	n.drain()
	fresh := statelog.Freshness{Level: statelog.ReadStale}
	heads, _, err := n.reader.LiveHeads(t.Context(), "", fresh)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, h := range heads {
		ids = append(ids, h.ID.String())
		if h.Head != 1 {
			t.Errorf("%s answers head %d, want 1", h.Title, h.Head)
		}
	}
	want := []string{a.String(), b.String()}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("the live artifacts are %v; want %v", ids, want)
	}
	after, _, err := n.reader.LiveHeads(t.Context(), want[0], fresh)
	if err != nil || len(after) != 1 || after[0].ID.String() != want[1] {
		t.Errorf("after %s = %+v, %v", want[0], after, err)
	}
}

// AN EXPORT'S WALK NAMES ITS LEVEL: the export resolves its own, and a default
// chosen here would be chosen for every caller at once.
//
// Mutation: default an absent level to stale again, and the walk is served.
func TestTheLiveArtifactWalkRefusesAnAbsentLevel(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	if _, _, err := n.reader.LiveHeads(t.Context(), "", statelog.Freshness{}); err == nil ||
		!strings.Contains(err.Error(), "names no level") {
		t.Errorf("a walk naming no level answered %v", err)
	}
}
