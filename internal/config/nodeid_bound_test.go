package config_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// EVERY NODE ID FITS THE EXECUTOR LOG'S BOUND on the node an ending names as
// keeping its turn's box: an end a node with a longer id published would be
// refused, and its turn's next turn never told where its box is. Mutation:
// lower executorkeep.NodeIDMaxBytes, or let the pattern take a longer id.
func TestANodeIDFitsTheExecutorLog(t *testing.T) {
	t.Parallel()
	if !config.ValidNodeID(strings.Repeat("n", executorkeep.NodeIDMaxBytes)) {
		t.Errorf("a node id of %d bytes is refused, so the bound is not the longest id", executorkeep.NodeIDMaxBytes)
	}
	if config.ValidNodeID(strings.Repeat("n", executorkeep.NodeIDMaxBytes+1)) {
		t.Errorf("a node id past %d bytes is taken, and its ending would be refused", executorkeep.NodeIDMaxBytes)
	}
}
