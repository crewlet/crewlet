package engine

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
)

// NO CONNECTION HAS A NAME OF THE ENGINE'S OWN: its events and its items would be taken
// for the engine's, whose senders are the company's own handles.
func TestNoConnectionHasANameOfTheEnginesOwn(t *testing.T) {
	t.Parallel()
	own := append(declaredInboundSources(), firstPartySources...)
	for source := range workItemNamers {
		own = append(own, source)
	}
	own = append(own, string(types.WorkWorklet))
	for _, name := range own {
		if config.IsConnectionName(name) {
			t.Errorf("a connection may be called %q", name)
		}
	}
	if !config.IsConnectionName("desk") || !slices.Contains(own, "work") {
		t.Errorf("the names asked about are %q", own)
	}
}
