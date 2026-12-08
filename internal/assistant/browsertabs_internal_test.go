package assistant

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A RUN NAMES AT MOST THE BROWSER'S TABS (ADR-0187): the first eight tabs it
// is shown get t1 to t8 for the life of the turn, and a tab past them gets no
// handle, so no call can name it. Mutation: give a handle past the cap, or a
// new handle to a tab already named, and this fails.
func TestARunNamesAtMostTheBrowsersTabs(t *testing.T) {
	t.Parallel()
	var r runTabs
	ids := make([]uuid.UUID, wire.BrowserMaxTabs+1)
	for i := range ids {
		ids[i] = uuid.New()
		want := handleOf(i)
		if i == wire.BrowserMaxTabs {
			want = ""
		}
		if got := r.saw(&ids[i]); got != want {
			t.Fatalf("tab %d got handle %q, want %q", i+1, got, want)
		}
	}
	if again := r.saw(&ids[0]); again != "t1" {
		t.Errorf("a tab seen again got %q, want its handle t1", again)
	}
	if _, _, err := r.target("t9", ""); err == nil {
		t.Error("a call naming a ninth tab was mapped")
	}
	listed := tabsResult(&wire.BrowserReport{Tabs: []wire.BrowserTab{
		{ID: ids[wire.BrowserMaxTabs], URL: "https://docs.example.com/"}}}, &r,
		provenance.NewBoundary(), func(provenance.Source, provenance.Trust) {})
	if !strings.Contains(listed, "no handle") {
		t.Errorf("a tab past the cap was listed as %q, want no handle", listed)
	}
}
