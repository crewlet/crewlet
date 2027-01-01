package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/gitlet/checkrun"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// WHERE THE BOXES THAT THIS NODE MAKES REACH THE FLEET: an agent's tools, over the bridge
// (internal/api/mcpbridge), and Gitlet. At what the environment names ([ReadBoxURLs]), for a network that
// needs an address of its own, and otherwise at the fleet's own ([FleetBoxURL]), so that a server needs
// nothing beside its settings file.
//
// THE FLEET'S OWN IS ASKED FIRST ([mcpbridge.Bridge.TryFleet]), since it may be one machine's alone, and at
// each probe of the cells (runnerprobe.go) until it answers: no run starts in a cell whose boxes reach no
// tools, and agents go by what starts where (seatlacks.go).
//
// JUDGED IN ONE PLACE ([toolsOutOfReach]), for the launch that refuses such a run and the probe that says so
// of its cell.

// boxReach is what this node knows of the fleet's own address beside what its bridge keeps.
type boxReach struct {
	// client asks there, from this host, as a run's harness calls from a box on it.
	client *http.Client

	// serves is whether this node's own API serves yet ([Engine.APIServes]), and code whether Gitlet is
	// served wherever the address may lead ([Engine.gitletWithTheAPI]); unread, under mu, is what last kept
	// code from being known.
	serves, code atomic.Bool
	mu           sync.Mutex
	unread       string

	// said is the cells that the company saidOf was told of ([Engine.reportBridgeGaps]), the probe's loop's
	// alone.
	said   map[config.Placement]bool
	saidOf *Company
}

// APIServes says that this node's API serves. The fleet's own address may lead here, so until then a node with
// the ingress role doesn't ask for it ([Engine.askFleet]), and then it does at once.
func (e *Engine) APIServes() {
	e.reach.serves.Store(true)
	e.kickRunnerProbe()
}

// askFleet asks for the fleet's own address, until it has answered, and whether Gitlet is there too. What an
// ask found is said by whoever needs it: of a cell [toolsOutOfReach], of a repository the checkout.
func (e *Engine) askFleet(ctx context.Context) {
	if e.bridge == nil || e.profile.RunsIngress() && !e.reach.serves.Load() {
		return
	}
	asking, done := context.WithTimeout(ctx, sandbox.CellProbeBudget)
	defer done()
	if e.bridge.TryFleet(asking, e.reach.client) != nil || e.bridge.Fleet() == "" || e.boxGitURL != "" {
		return
	}
	code, err := e.gitletWithTheAPI(asking)
	if err == nil {
		e.reach.code.Store(code)
	}
	e.reach.mu.Lock()
	defer e.reach.mu.Unlock()
	e.reach.unread = sayFailing(ctx, e.reach.unread, err, "api_nodes_unread", "api_nodes_read_again",
		"whether every node that serves the API serves Gitlet too isn't known, so this node's boxes reach "+
			"Gitlet as they did")
}

// gitletWithTheAPI reports whether every live node that serves the API is a Gitlet node: whichever of them the
// fleet's own address leads to then has the routes a box clones from, which no other node serves.
func (e *Engine) gitletWithTheAPI(ctx context.Context) (bool, error) {
	if e.backends == nil || e.backends.Coord == nil {
		return false, nil
	}
	held, err := e.backends.Coord.ListLive(ctx, coord.ClassNode)
	if err != nil {
		return false, fmt.Errorf("engine: read the live nodes: %w", err)
	}
	served := false
	for _, lease := range held {
		profile, ok := placement.FromLease(lease)
		if !ok || !profile.RunsIngress() {
			continue
		}
		if !profile.Roles.Has(placement.RoleGitlet) {
			return false, nil
		}
		served = true
	}
	return served, nil
}

// boxGitBase is where a box that this node makes clones from and pushes to: what [sandbox.BoxGitURLVar] names,
// else Gitlet's routes at the fleet's own address, or why there is neither.
func (e *Engine) boxGitBase() (string, error) {
	fleet := e.bridge.Fleet()
	switch unanswered := e.bridge.Unanswered(); {
	case e.boxGitURL != "":
		return e.boxGitURL, nil
	case unanswered != nil:
		return "", unanswered
	case fleet == "":
		return "", errors.New("this node knows no address of the fleet's that a box reaches")
	case !e.reach.code.Load():
		return "", fmt.Errorf("not every node that serves the API at %s has the role gitlet", fleet)
	}
	return gitBelow(fleet, auth.BoxGitPrefix), nil
}

// checkBases is where a check's box reaches Gitlet: [Engine.boxGitBase], and beside it the route that it reads
// its commit at. None yet, and no error, until the fleet's own address has been asked for.
func (e *Engine) checkBases() (checkrun.Bases, error) {
	git, err := e.boxGitBase()
	switch {
	case errors.Is(err, mcpbridge.ErrNotAsked):
		return checkrun.Bases{}, nil
	case err != nil:
		return checkrun.Bases{}, fmt.Errorf("%s is unset here, and %w", sandbox.BoxGitURLVar, err)
	}
	return checkrun.Bases{Git: git, Code: checkCodeBase(git)}, nil
}

// noRoute reports whether nothing on this node answers a box: an ingress node on api.port 0 serves no route
// and joins no peer's (bridgefleet.go).
func (e *Engine) noRoute() bool {
	if e.bridge != nil {
		return !e.bridge.Reachable()
	}
	return e.boot != nil && e.boot.API.Port == 0 && e.profile.RunsIngress()
}

// toolsOutOfReach is [toolsOutOfReach] of this node, as it stands.
func (e *Engine) toolsOutOfReach(cell config.Placement) (fix string, why error) {
	return toolsOutOfReach(cell, e.noRoute(), e.bridge)
}

// toolsOutOfReach is why a run in cell would reach none of its agent's tools from a node, and the one thing to
// do about it; nil where it reaches them. noRoute is [Engine.noRoute]'s answer, and bridge the node's. Each half
// fits a cell of the status record ([coord.MaxModelSaidBytes]), which a page shows.
func toolsOutOfReach(cell config.Placement, noRoute bool, bridge *mcpbridge.Bridge) (fix string, why error) {
	direct := cell == config.PlacementDirect
	at, unanswered := bridge.Reaches(direct), bridge.Unanswered()
	switch {
	case noRoute:
		return "Set api.port in this node's settings file",
			errors.New("this node serves the API on no port (api.port is 0), so nothing here answers a run")
	case cell.OffHost() && httpx.LoopbackURL(at):
		return "Set it to the fleet's address as its boxes reach it", fmt.Errorf(
			"%s names this host's loopback, and a box in the %s cell runs on another machine", mcpbridge.BaseURLVar, cell)
	case at != "":
		return "", nil
	case unanswered != nil:
		return "Have that address lead to the fleet from here, or set " + mcpbridge.BaseURLVar +
			" in this node's environment to one that its boxes reach", unanswered
	case direct:
		return "Bind api.port on loopback or on every interface, or set api.external_url to the fleet's address",
			errors.New("this node has no listener that a run beside it reaches (api.port is 0, or api.host " +
				"another address), and knows no address of the fleet's")
	}
	fix = "Set api.external_url, or api.public.external_url where api.public is set, to the fleet's address as its " +
		"boxes reach it, or " + mcpbridge.BaseURLVar + " in this node's environment"
	if cell == config.PlacementContainer {
		fix += " (docs/concepts/code-sandbox.md, Local sandboxes)" // Which address each container runtime needs.
	}
	return fix, fmt.Errorf("this node knows no address of the fleet's that a box in the %s cell reaches", cell)
}
