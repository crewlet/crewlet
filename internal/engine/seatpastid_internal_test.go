package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/org"
)

// A REMOVED SEAT'S PAST IS READ UNDER THE ID ITS HANDLE DERIVES: the revision
// removing a seat leaves its events, tagged with that id, in the history, and a
// roster lookup finds nobody. The control is the held seat, which derivation and
// roster answer alike.
//
// Mutation: look the seat up in the roster instead, and the removed seat's past
// reads under no id.
func TestARemovedSeatsPastKeepsTheIDItsHandleDerives(t *testing.T) {
	t.Parallel()
	held := audienceChart(t)
	want, ok := held.AgentIDFor(held.AgentSeatByHandle("swe"))
	if !ok {
		t.Fatal("the fixture's swe is not an agent seat")
	}

	if got := derivedAgentID(&Company{Org: held}, "swe"); got != want.String() {
		t.Fatalf("a held seat's past is read under %q, want its agent id %s", got, want)
	}
	removed := &Company{Org: &org.Organization{Name: held.Name}}
	if got := derivedAgentID(removed, "swe"); got != want.String() {
		t.Errorf("a seat the revision removed is read under %q, want the id its "+
			"handle derives (%s), which its events are tagged with", got, want)
	}
	if got := derivedAgentID(nil, "swe"); got != "" {
		t.Errorf("a node with no company read a seat's past under %q, want no id", got)
	}
}
