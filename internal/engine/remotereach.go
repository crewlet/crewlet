package engine

import (
	"encoding/hex"
	"fmt"
	"net/url"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// loopbackURL reports whether raw is an address of this host's loopback, which
// no box on another machine can dial (ADR-0188).
func loopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && httpx.LoopbackHost(u.Hostname())
}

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
		if loopbackURL(address.value) {
			return sandbox.Because(sandbox.WhyConfiguration, fmt.Errorf(
				"a box in the %s cell runs on another machine and dials the engine's addresses as "+
					"written, and %s names this host's loopback (%s): set it to the fleet's address "+
					"that the box service's boxes reach", cell, address.name, address.value))
		}
	}
	return nil
}

// remoteBoxOwnerInfo is the purpose the fleet's part of a remote box's owner
// is derived under from the fleet keyring ([secrets.Keyring.Derive]).
const remoteBoxOwnerInfo = "crewlet.remote-box-owner.v1"

// remoteBoxOwner is the name node makes remote boxes under: a tag every node of
// one fleet derives alike from its keyring, and the node's id, since node ids
// repeat across fleets (each defaults to node-0) and a box service may serve
// several. A key rotation renames it: boxes made before are still reached by id,
// and one no run names is bounded by its lease. "" where the keyring derives no
// tag, which the remote cell's build refuses rather than fall back to the
// node's id alone.
func remoteBoxOwner(fleet []byte, node string) string {
	if len(fleet) < 8 || node == "" {
		return ""
	}
	return hex.EncodeToString(fleet[:8]) + "/" + node
}
