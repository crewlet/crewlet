package engine

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// ContainerReachWarnings is the advisory for a Linux host (goos, as
// runtime.GOOS) whose container boxes cannot reach the engine: one starts on
// this node (a seat's, where it runs seats placed in the `container` cell, or a
// check's, where it serves Gitlet and the company's checks run there), and the
// listener a box dials binds loopback. Neither tier can say it alone (the bind
// is Tier A's, the cells the company's). On Linux a box reaches
// [sandbox.EngineAddress] from its runtime's network, which a 127.0.0.1 bind
// never hears. A warning, not a refusal: a proxy on that network, or a runtime
// forwarding loopback (Docker Desktop for Linux), works unseen. It judges the
// public listener when `api.public.port` is set, else `api` (no listener at all
// is the launch's to report), on an ingress node alone, the one serving what a
// box dials. A `direct` box shares the host's loopback.
func ContainerReachWarnings(boot *config.Bootstrap, c *config.Company, goos string) []config.Warning {
	if boot == nil || c == nil || goos != "linux" {
		return nil
	}
	profile := boot.Profile("")
	_, contained := c.SeatPlacements()[config.PlacementContainer]
	seats := profile.RunsSeats() && contained
	checks := profile.Roles.Has(placement.RoleGitlet) && c.ChecksCell() == config.PlacementContainer
	if !profile.RunsIngress() || (!seats && !checks) {
		return nil
	}
	path, host := "api.host", boot.API.Host
	switch {
	case boot.API.Public.Port > 0:
		path, host = "api.public.host", boot.API.Public.Host
	case boot.API.Port <= 0:
		return nil
	}
	if !httpx.LoopbackHost(host) {
		return nil
	}
	return []config.Warning{config.AdvisoryAt(path, fmt.Sprintf(
		"a seat's code work or a check runs in a container on this Linux host, which reaches the "+
			"engine from the container runtime's network, and %s %q accepts connections "+
			"from this host's loopback alone, so a container box can reach neither its "+
			"tool bridge, the telemetry receiver nor Gitlet. Serve the box routes on that network "+
			"apart from the rest of the API: bind api.public.host, with api.public.port, to the "+
			"address it reaches this host at (under rootful Docker docker0's gateway, 172.17.0.1 by "+
			"default; under rootful Podman podman0's, 10.88.0.1), keep api.host on loopback, name "+
			"that address in %s, %s and %s, and let the host's firewall admit the boxes, and no "+
			"other machine, to that port (docs/concepts/code-sandbox.md, Local sandboxes, gives the "+
			"address for each runtime)",
		path, host, mcpbridge.BaseURLVar, sandbox.OtelReceiverURLVar, sandbox.BoxGitURLVar))}
}
