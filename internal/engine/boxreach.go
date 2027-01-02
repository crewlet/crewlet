package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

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
// tools, and agents go by what starts where (seatlacks.go). A CONTAINER THEN TRIES IT ITSELF
// ([Engine.tryFromContainer]), which may not get where its host does.
//
// JUDGED IN ONE PLACE ([toolsOutOfReach]), for the launch that refuses such a run and the probe that says so
// of its cell.

// boxReach is what this node knows of the fleet's own address beside what its bridge keeps.
type boxReach struct {
	// client asks there, from this host.
	client *http.Client

	// tried is what a container came to there, nil before one was made, and try makes one: [fromContainer]
	// outside a test.
	tried atomic.Pointer[containerTry]
	try   func(ctx context.Context, c *Company, to string, within time.Duration) (sandbox.Reach, error)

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

// goesByTheFleet reports whether a box in cell would go by the fleet's own address: for its agent's tools, or
// with git, where the company has Gitlet and no variable names it.
func (e *Engine) goesByTheFleet(cell config.Placement) bool {
	_, code := OperatorCode(e)
	return e.bridge.Reaches(cell == config.PlacementDirect) == "" || code && e.boxGitURL == ""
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

// containerTry is what a container of this node came to at the fleet's own address.
type containerTry struct {
	of   *config.LocalSandbox // the settings it was made by
	at   time.Time            // when it began
	over bool                 // whether another would say no more while those stay
	why  error                // why it doesn't get there, nil where it does and where that isn't known

	unmade string // what last kept one from being made ([sayFailing])
}

// tryFromContainer has a container of this node's, made as an agent's is, come to the fleet's own address once
// this host has. IT MAY NOT WHERE ITS HOST DOES: rootless Podman gives a container the addresses of its
// machine, so on the one that serves the fleet it comes to itself there; a firewall may take its connection for
// a stranger's; and a name may be known to the host alone.
//
// One that got there is made no more, as what answered is asked no more ([mcpbridge.Bridge.TryFleet]), and after
// one that didn't another with each full probe of the cells, so that what was mended shows. NONE WAITS FOR ITS
// IMAGE, which the first run fetches: until then the host's word counts, as where an image has nothing to try with.
func (e *Engine) tryFromContainer(ctx context.Context, c *Company) {
	fleet, local := e.bridge.Fleet(), c.Config.Providers.Sandbox.Local
	if fleet == "" || e.bridge.Reaches(false) != fleet && e.boxGitURL != "" || !e.startsContainers() {
		return // Nothing in a container dials it.
	}
	var last containerTry
	if was := e.reach.tried.Load(); was != nil && reflect.DeepEqual(was.of, local) {
		last = *was
	}
	now := containerTry{of: local, at: time.Now(), why: last.why}
	if last.over || now.at.Sub(last.at) < runnerProbeInterval-lacksInterval {
		return // Not with the probes between two full ones, which ask what a seat still lacks.
	}
	try := e.reach.try
	if try == nil {
		try = fromContainer
	}
	got, err := try(ctx, c, hostPorts(fleet)[0], sandbox.CellProbeBudget)
	switch {
	case ctx.Err() != nil, errors.Is(err, sandbox.ErrImageAbsent):
		return
	case errors.Is(err, sandbox.ErrNoGit), err == nil && got == sandbox.Reached:
		now.over, now.why, err = true, nil, nil
	case err == nil:
		now.why = fmt.Errorf("a container on this node doesn't get through to the fleet at %s: %s", fleet, notThrough[got])
	}
	now.unmade = sayFailing(ctx, last.unmade, err, "fleet_address_not_tried", "fleet_address_tried",
		"no container could be made to try the fleet's own address, so what the last one found stands, or where "+
			"there was none what this host found; it is tried again every minute")
	e.reach.tried.Store(&now)
}

// notThrough is how a container didn't get to the fleet.
var notThrough = map[sandbox.Reach]string{
	sandbox.TurnedAway: "its connection is refused",
	sandbox.Unanswered: "nothing answers it",
	sandbox.Unresolved: "it finds no address for that name",
}

// fromContainer has a container of this node's try an address, "host:port" ([sandbox.Local.TryAddress]).
func fromContainer(ctx context.Context, c *Company, to string, within time.Duration) (sandbox.Reach, error) {
	cell, ok := c.catalogue.ClosedBoxes()
	if !ok {
		return "", errors.New("engine: this node has nothing to make a container with")
	}
	return cell.TryAddress(ctx, to, within)
}

// notFromHere is why a box in cell doesn't get to the fleet's own address though this host does, nil where it
// does, as far as is known.
func (r *boxReach) notFromHere(cell config.Placement) error {
	if tried := r.tried.Load(); tried != nil && cell == config.PlacementContainer {
		return tried.why
	}
	return nil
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

// boxGitBase is where a box that this node makes in cell clones from and pushes to: what
// [sandbox.BoxGitURLVar] names, else Gitlet's routes at the fleet's own address, or why there is neither.
func (e *Engine) boxGitBase(cell sandbox.Placement) (string, error) {
	fleet, stopped := e.bridge.Fleet(), e.reach.notFromHere(config.Placement(cell))
	switch unanswered := e.bridge.Unanswered(); {
	case e.boxGitURL != "":
		return e.boxGitURL, nil
	case unanswered != nil:
		return "", unanswered
	case fleet == "":
		return "", errors.New("this node knows no address of the fleet's that a box reaches")
	case stopped != nil:
		return "", stopped
	case !e.reach.code.Load():
		return "", fmt.Errorf("not every node that serves the API at %s has the role gitlet", fleet)
	}
	return gitBelow(fleet, auth.BoxGitPrefix), nil
}

// checkBases is where a check's box in cell reaches Gitlet: [Engine.boxGitBase], and beside it the route that it
// reads its commit at. None yet, and no error, until the fleet's own address has been asked for.
func (e *Engine) checkBases(cell sandbox.Placement) (checkrun.Bases, error) {
	git, err := e.boxGitBase(cell)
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

// toolsOutOfReach is [toolsOutOfReach] of this node, as it stands, and by what a box itself came to where it
// dials the fleet's own address.
func (e *Engine) toolsOutOfReach(cell config.Placement) (fix string, why error) {
	if fix, why = toolsOutOfReach(cell, e.noRoute(), e.bridge); why != nil || e.bridge.Reaches(false) != e.bridge.Fleet() {
		return fix, why
	}
	if why = e.reach.notFromHere(cell); why != nil {
		fix = "Set " + mcpbridge.BaseURLVar + " and " + sandbox.BoxGitURLVar + " in this node's environment to an address " +
			"where one does (docs/concepts/code-sandbox.md, Local sandboxes)"
	}
	return fix, why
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
