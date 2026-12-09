package engine

import (
	"encoding/hex"
	"fmt"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// offHostRefusal is why a launch into cell cannot hand its box the engine's
// addresses: a box off the engine host is handed each as written, so one on
// this host's loopback reaches nothing. nil for a cell on the engine host, and
// for addresses that are unset (each has its own refusal) or routable.
func (e *Engine) offHostRefusal(cell sandbox.Placement) error {
	if cell.OnEngineHost() {
		return nil
	}
	otel := ""
	if e.sandboxOtel != nil {
		otel = e.sandboxOtel.Reaches(false)
	}
	for _, address := range []struct{ name, value string }{
		{mcpbridge.BaseURLVar, e.bridge.Reaches(false)},
		{sandbox.OtelReceiverURLVar, otel},
		{sandbox.BoxGitURLVar, e.boxGitURL},
	} {
		if httpx.LoopbackURL(address.value) {
			return sandbox.Because(sandbox.WhyConfiguration, fmt.Errorf(
				"a box in the %s cell runs on another machine and dials the engine's addresses as "+
					"written, and %s names this host's loopback (%s): set it to the fleet's address "+
					"that its boxes reach", cell, address.name, address.value))
		}
	}
	return nil
}

// fleetBoxOwnerInfo is the purpose the fleet's part of an off-host box's owner
// is derived under from the fleet keyring ([secrets.Keyring.Derive]).
const fleetBoxOwnerInfo = "crewlet.box-owner.v1"

// fleetBoxOwner is the name node makes kubernetes boxes under: a tag every node
// of one fleet derives alike from its keyring, and the node's id, since node
// ids repeat across fleets (each defaults to node-0) and one namespace may
// serve several. A key rotation renames it: boxes made before are still reached
// by id, and one no run names ends at its pod's max_run_seconds. "" where the
// keyring derives no tag, which the kubernetes cell's build refuses rather than
// fall back to the node's id alone.
func fleetBoxOwner(fleet []byte, node string) string {
	if len(fleet) < 8 || node == "" {
		return ""
	}
	return hex.EncodeToString(fleet[:8]) + "/" + node
}
