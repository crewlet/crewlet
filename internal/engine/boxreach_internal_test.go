package engine

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/checkrun"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// fleetsAddress is the fleet's own address, as the files of these cases' nodes name it.
const fleetsAddress = "https://crewlet.example.com"

// fleetBridge is the bridge of a node whose file names [fleetsAddress], and, where hostURL is not "", whose own
// listener a box beside it dials there.
func fleetBridge(t *testing.T, hostURL string) *mcpbridge.Bridge {
	t.Helper()
	return bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), HostURL: hostURL, FleetURL: fleetsAddress})
}

// anyCellCompany is a company whose boxes may run in any cell, and that has no agent.
const anyCellCompany = `name: Acme
providers:
  sandbox: {fake: true}
roles:
  - {name: Founder, handle: founder, kind: human}
`

// reachAnswers is a client to which a node of this fleet answers at every address, and how often it was asked.
func reachAnswers(t *testing.T) (*http.Client, *atomic.Int64) {
	t.Helper()
	var away atomic.Bool
	return reachAnswersUnless(t, &away)
}

// reachAnswersUnless is [reachAnswers] while away is false, and [reachUnanswered] while it is true, whose asks are
// not counted.
func reachAnswersUnless(t *testing.T, away *atomic.Bool) (*http.Client, *atomic.Int64) {
	t.Helper()
	mux, asked := http.NewServeMux(), &atomic.Int64{}
	mux.Handle(mcpbridge.ReachPattern, fleetBridge(t, "").ReachHandler())
	return httpxtest.InProcess(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if away.Load() {
			http.NotFound(w, r)
			return
		}
		asked.Add(1)
		mux.ServeHTTP(w, r)
	})), asked
}

// reachUnanswered is a client to which something that isn't this fleet answers at every address.
func reachUnanswered(t *testing.T) *http.Client {
	t.Helper()
	return httpxtest.InProcess(t, http.NotFoundHandler())
}

// THE ONE JUDGEMENT OF WHETHER A RUN REACHES ITS AGENT'S TOOLS, for each cell and whatever its node knows: what
// keeps it from them and the one thing to do, each short enough for the page that shows it. A box on the host
// needs no address of the fleet's where its node has a listener beside it, and only a box on another machine is
// kept from one on this host's loopback.
//
// Mutations, each red: judge a container by the host's listener; take the fleet's own address before it has
// answered; give a pod a loopback address; drop api.port 0, or the order that says it first.
func TestWhyARunReachesNoToolsIsSaidWithItsFix(t *testing.T) {
	t.Parallel()
	const own = "http://127.0.0.1:8080"
	named := func(base string) *mcpbridge.Bridge {
		return bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
			Material: runtoken.OneKey("k", "test-key"), BaseURL: base})
	}
	asked := func(client *http.Client, hostURL string) *mcpbridge.Bridge {
		b := fleetBridge(t, hostURL)
		_ = b.TryFleet(t.Context(), client)
		return b
	}
	there, _ := reachAnswers(t)
	type said struct{ why, fix []string }
	setting := []string{"api.external_url", "api.public.external_url", mcpbridge.BaseURLVar}
	for name, tc := range map[string]struct {
		noRoute                       bool
		bridge                        *mcpbridge.Bridge
		direct, container, kubernetes *said // nil where the run reaches its tools
	}{
		"nothing at all": {
			direct:     &said{why: []string{"api.port is 0"}, fix: []string{"api.port", "api.external_url"}},
			container:  &said{why: []string{"container cell"}, fix: append([]string{"Local sandboxes"}, setting...)},
			kubernetes: &said{why: []string{"kubernetes cell"}, fix: setting},
		},
		"its own listener alone": {bridge: hostOnlyBridge(t),
			container:  &said{why: []string{"container cell"}, fix: setting},
			kubernetes: &said{why: []string{"kubernetes cell"}, fix: setting},
		},
		"the API on no port, whatever it knows": {noRoute: true, bridge: named("https://engine.example.com"),
			direct:     &said{why: []string{"api.port is 0"}, fix: []string{"Set api.port"}},
			container:  &said{why: []string{"api.port is 0"}, fix: []string{"Set api.port"}},
			kubernetes: &said{why: []string{"api.port is 0"}, fix: []string{"Set api.port"}},
		},
		"an address that the variable names": {bridge: named("https://engine.example.com")},
		"the host's loopback in the variable": {bridge: named("http://localhost:8000"),
			kubernetes: &said{why: []string{mcpbridge.BaseURLVar, "loopback", "another machine"}, fix: []string{"as its boxes reach it"}},
		},
		"the fleet's own, not asked for yet": {bridge: fleetBridge(t, own),
			container:  &said{why: []string{"not asked yet"}, fix: []string{mcpbridge.BaseURLVar}},
			kubernetes: &said{why: []string{"not asked yet"}, fix: []string{mcpbridge.BaseURLVar}},
		},
		"the fleet's own, where something else answers": {bridge: asked(reachUnanswered(t), ""),
			direct:     &said{why: []string{fleetsAddress, "isn't this fleet's"}, fix: []string{"lead to the fleet", mcpbridge.BaseURLVar}},
			container:  &said{why: []string{fleetsAddress, "isn't this fleet's"}, fix: []string{"lead to the fleet", mcpbridge.BaseURLVar}},
			kubernetes: &said{why: []string{fleetsAddress, "isn't this fleet's"}, fix: []string{"lead to the fleet", mcpbridge.BaseURLVar}},
		},
		"the fleet's own, which has answered": {bridge: asked(there, "")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for cell, want := range map[config.Placement]*said{config.PlacementDirect: tc.direct,
				config.PlacementContainer: tc.container, config.PlacementKubernetes: tc.kubernetes} {
				fix, why := toolsOutOfReach(cell, tc.noRoute, tc.bridge)
				if want == nil {
					if why != nil || fix != "" {
						t.Errorf("%s: %v (%s), want its tools within reach", cell, why, fix)
					}
					continue
				}
				if why == nil {
					t.Errorf("%s: its tools are within reach, want them out of it", cell)
					continue
				}
				for _, word := range want.why {
					if !strings.Contains(why.Error(), word) {
						t.Errorf("%s: why is %q, which doesn't say %q", cell, why, word)
					}
				}
				for _, word := range want.fix {
					if !strings.Contains(fix, word) {
						t.Errorf("%s: the fix is %q, which doesn't name %q", cell, fix, word)
					}
				}
				if len(fix) > coord.MaxModelSaidBytes || len(why.Error()) > coord.MaxModelSaidBytes {
					t.Errorf("%s: %d and %d bytes, want each within the %d that a page is given", cell,
						len(why.Error()), len(fix), coord.MaxModelSaidBytes)
				}
			}
		})
	}
}

// A NODE THAT SERVES THE API ASKS FOR THE FLEET'S ADDRESS ONCE IT SERVES IT, AND THEN AT ONCE: the address may
// lead to itself, which answers only then, so an earlier ask would find a fault that is none. Any other node asks
// with its first probe.
//
// Mutations, each red: ask at once whatever the node's roles; leave the serving node to its next probe.
func TestANodeAsksForTheFleetsAddressOnceItsOwnAPIServes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		roles  placement.RoleSet
		before int64
	}{
		"one that serves the API": {roles: placement.Roles(placement.RoleIngress, placement.RoleSeats)},
		"one that doesn't":        {roles: placement.Roles(placement.RoleSeats), before: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			company := companyWith(t, anyCellCompany)
			synctest.Test(t, func(t *testing.T) {
				client, asked := reachAnswers(t)
				e := &Engine{bridge: fleetBridge(t, ""), profile: placement.NodeProfile{ID: "node-a", Roles: tc.roles}}
				e.reach.client = client
				e.epoch.current.Store(company)
				e.startRunnerProbe(t.Context())
				t.Cleanup(e.stopRunnerProbe)
				synctest.Wait()
				if got := asked.Load(); got != tc.before {
					t.Errorf("before the node's own API serves it asked %d times, want %d", got, tc.before)
				}
				e.APIServes()
				synctest.Wait()
				if got := asked.Load(); got != 1 || e.bridge.Fleet() != fleetsAddress {
					t.Errorf("once it serves it has asked %d times and its boxes dial %q, want one ask and %s", got,
						e.bridge.Fleet(), fleetsAddress)
				}
			})
		})
	}
}

// A CELL IS READY ONCE ITS BOXES REACH THE FLEET, so agents go where their runs reach their tools: a pod or a
// container on a node that only knows the fleet's own address is not ready until it has answered, with why and
// what to do, and a direct box beside the node's listener is ready without it.
//
// Mutations, each red: leave the ask out of the probe; take a cell for ready whatever its boxes reach.
func TestACellIsReadyOnceItsBoxesReachTheFleet(t *testing.T) {
	t.Parallel()
	e := &Engine{bridge: fleetBridge(t, "http://127.0.0.1:8080"),
		profile: placement.NodeProfile{ID: "node-a", Roles: placement.Roles(placement.RoleSeats)}}
	_ = e.bridge.Handler() // Mounted, as on a node that serves its boxes beside it.
	e.reach.client = reachUnanswered(t)
	e.epoch.current.Store(companyWith(t, anyCellCompany))

	got := e.probeRunners(t.Context())
	if got.Direct.State != coord.RunnerReady {
		t.Errorf("direct = %+v, want ready: a box beside the node dials its own listener", got.Direct)
	}
	for name, cell := range map[string]coord.RunnerCell{"container": got.Container, "kubernetes": got.Kubernetes} {
		if cell.State != coord.RunnerNotReady || !strings.Contains(cell.Detail, fleetsAddress) || cell.Fix == "" {
			t.Errorf("%s = %+v, want not ready, naming the address that doesn't lead to the fleet, and a fix", name, cell)
		}
	}

	e.reach.client, _ = reachAnswers(t)
	got = e.probeRunners(t.Context())
	for name, cell := range map[string]coord.RunnerCell{"direct": got.Direct, "container": got.Container, "kubernetes": got.Kubernetes} {
		if cell.State != coord.RunnerReady || cell.Fix != "" {
			t.Errorf("%s once the address has answered = %+v, want ready", name, cell)
		}
	}
}

// A BOX REACHES GITLET AT THE FLEET'S OWN ADDRESS ONLY WHERE EVERY NODE THAT SERVES THE API SERVES GITLET: the
// address may lead to any of them, and another answers a clone with 404. What the variable names is taken as it
// stands, and nothing is asked for it.
//
// Mutations, each red: go by this node's own role; take one Gitlet node for enough; count a node that serves no
// API; go on once the live nodes could not be read; prefer the fleet's own address to the variable's.
func TestABoxReachesGitletAtTheFleetsAddressWhereEveryNodeBehindItServesIt(t *testing.T) {
	t.Parallel()
	const data, ingress, code, seats = placement.RoleData, placement.RoleIngress, placement.RoleGitlet, placement.RoleSeats
	runs := func(id string, roles ...placement.NodeRole) placement.NodeProfile {
		return placement.NodeProfile{ID: id, Roles: placement.Roles(roles...)}
	}
	for name, tc := range map[string]struct {
		has      []placement.NodeRole
		others   []placement.NodeProfile
		variable string
		want     string
		why      string
	}{
		"every one does": {has: []placement.NodeRole{seats},
			others: []placement.NodeProfile{runs("node-b", data, ingress, code), runs("node-c", data, ingress, code)},
			want:   fleetsAddress + "/box/git"},
		"one behind it doesn't": {has: []placement.NodeRole{data, ingress, code, seats},
			others: []placement.NodeProfile{runs("node-b", data, ingress)}, why: "not every node that serves the API"},
		"one that serves no API doesn't": {has: []placement.NodeRole{data, ingress, code, seats},
			others: []placement.NodeProfile{runs("node-b", data, seats)}, want: fleetsAddress + "/box/git"},
		"none serves the API": {has: []placement.NodeRole{data, code, seats}, why: "not every node that serves the API"},
		"an address that the variable names": {has: []placement.NodeRole{seats},
			variable: "https://git.example.com/box/git", want: "https://git.example.com/box/git"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := besideNodeA(t, placement.Roles(tc.has...), tc.others)
			e.bridge, e.boxGitURL = fleetBridge(t, ""), tc.variable
			client, _ := reachAnswers(t)
			e.reach.client = client
			e.reach.serves.Store(true)
			if tc.variable == "" {
				if bases, err := e.checkBases(); bases != (checkrun.Bases{}) || err != nil {
					t.Errorf("before it was asked for, a check's box reaches Gitlet at %+v, %v; want that not known yet", bases, err)
				}
				if _, err := e.boxGitBase(); !errors.Is(err, mcpbridge.ErrNotAsked) {
					t.Errorf("before it was asked for: %v, want %v", err, mcpbridge.ErrNotAsked)
				}
			}
			e.askFleet(t.Context())
			got, err := e.boxGitBase()
			bases, unfit := e.checkBases()
			if tc.why != "" {
				for _, said := range []error{err, unfit} {
					if said == nil || !strings.Contains(said.Error(), tc.why) || !strings.Contains(said.Error(), fleetsAddress) {
						t.Errorf("a box reaches Gitlet at %q, %+v, %v; want none, and why", got, bases, said)
					}
				}
				return
			}
			if got != tc.want || err != nil {
				t.Errorf("a box reaches Gitlet at %q, %v; want %q", got, err, tc.want)
			}
			if want := (checkrun.Bases{Git: tc.want, Code: strings.Replace(tc.want, "/box/git", "/box/gitlet", 1)}); bases != want || unfit != nil {
				t.Errorf("a check's box reaches it at %+v, %v; want %+v", bases, unfit, want)
			}
		})
	}
}

// unreadLeases is a lease store whose live leases can't be listed.
type unreadLeases struct{ coord.Backend }

func (unreadLeases) ListLive(context.Context, coord.Class) ([]coord.Lease, error) {
	return nil, coord.ErrUnavailable
}

// WHAT A FAILED READ OF THE LIVE NODES LEFT UNKNOWN STAYS AS IT WAS: a store that is away for a moment takes no
// repository from the runs of this node, and it gives none either.
//
// Mutation: keep what a failed read answered → red.
func TestAnUnreadListOfNodesTakesNoRepositoryFromARun(t *testing.T) {
	t.Parallel()
	e := besideNodeA(t, placement.Roles(placement.RoleData, placement.RoleIngress, placement.RoleGitlet), nil)
	e.bridge = fleetBridge(t, "")
	e.reach.client, _ = reachAnswers(t)
	e.reach.serves.Store(true)
	leases := e.backends.Coord
	e.backends.Coord = unreadLeases{leases}
	e.askFleet(t.Context())
	if base, err := e.boxGitBase(); err == nil {
		t.Errorf("before the live nodes were ever read a box reaches Gitlet at %s, want none", base)
	}
	e.backends.Coord = leases
	e.askFleet(t.Context())
	e.backends.Coord = unreadLeases{leases}
	e.askFleet(t.Context())
	if base, err := e.boxGitBase(); base != fleetsAddress+"/box/git" || err != nil {
		t.Errorf("once they can't be read any more a box reaches Gitlet at %q, %v; want it where it did", base, err)
	}
}

// A CELL WHOSE BOXES REACH NO TOOLS IS SAID ONCE A COMPANY, not with each probe, and not while the fleet's own
// address has not been asked for, which a node that just started has still to do. Another company is told again.
//
// Mutations, each red: say it with every probe; say it before the ask; keep what one company was told for the next.
func TestACellWithoutItsToolsIsSaidOnceACompany(t *testing.T) {
	logs := captureLogs(t)
	said := func() (cells []string) {
		for _, record := range logs.records(t) {
			if record["msg"] == "executor_bridge_unreachable" {
				cells = append(cells, record["cell"].(string))
			}
		}
		return cells
	}
	company := func() *Company { return &Company{Config: parseCompany(t, bridgeReachCompany)} }
	e := &Engine{bridge: fleetBridge(t, "http://127.0.0.1:8080"),
		profile: placement.NodeProfile{ID: "node-a", Roles: placement.Roles(placement.RoleSeats)}}
	_ = e.bridge.Handler()
	first := company()
	e.reportBridgeGaps(t.Context(), first)
	if got := said(); len(got) != 0 {
		t.Fatalf("before the address was asked for the log says %q, want nothing", got)
	}
	if err := e.bridge.TryFleet(t.Context(), reachUnanswered(t)); err == nil {
		t.Fatal("the premise: something else answers at the fleet's address")
	}
	e.reportBridgeGaps(t.Context(), first)
	e.reportBridgeGaps(t.Context(), first)
	if got := said(); len(got) != 1 || got[0] != "container" {
		t.Fatalf("after two probes of one company the log says %q, want the container cell once", got)
	}
	e.reportBridgeGaps(t.Context(), company())
	if got := said(); len(got) != 2 {
		t.Errorf("after the next company's probe the log says %q, want it told too", got)
	}
}

// A RUN'S REPOSITORIES COME FROM THE FLEET'S OWN ADDRESS WHERE NO VARIABLE NAMES ANOTHER: a checkout is granted
// there once the address has answered and every node behind it serves Gitlet, and until then refused, saying what
// is missing, before anything is read or written.
//
// Mutation: go by the variable alone → red.
func TestACheckoutGoesToTheFleetsOwnAddress(t *testing.T) {
	t.Parallel()
	rig := newReposRig(t, launchReposDoc, "")
	rig.host.add(project("web", "Engineering", gitlet.VisibilityCompany), map[string]string{"refs/heads/main": mainHead})
	rig.e.bridge = fleetBridge(t, "")
	_, err := rig.launch(t, rig.turn(t, "swe", nil), builtin.RepoRequest{Repo: "web"})
	if err == nil || !strings.Contains(err.Error(), sandbox.BoxGitURLVar) || !strings.Contains(err.Error(), "not asked yet") {
		t.Fatalf("before the address was asked for a checkout answered %v, want it refused, saying so", err)
	}
	client, _ := reachAnswers(t)
	if err := rig.e.bridge.TryFleet(t.Context(), client); err != nil {
		t.Fatal(err)
	}
	if _, err = rig.launch(t, rig.turn(t, "swe", nil), builtin.RepoRequest{Repo: "web"}); err == nil ||
		!strings.Contains(err.Error(), "not every node that serves the API") {
		t.Fatalf("with Gitlet not behind the address a checkout answered %v, want it refused, saying so", err)
	}
	rig.e.reach.code.Store(true)
	if row, err := rig.launch(t, rig.turn(t, "swe", nil), builtin.RepoRequest{Repo: "web"}); err != nil || len(row.repos) != 1 {
		t.Errorf("a checkout at the fleet's own address answered %+v, %v; want web", row.repos, err)
	}
}

// A LAUNCH ASKS FOR THE ADDRESS ITSELF WHERE NONE IS KNOWN YET, since a run keeps for its life what its launch
// gave it: one that came before the node's first ask gets its git all the same.
//
// Mutation: leave the ask to the probe → red.
func TestALaunchBeforeTheFirstAskGetsItsGit(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, parseCompany(t, gitletHostCompany), func(o *Options) { o.Bridge = fleetBridge(t, "") })
	seat := e.Company().Org.Role("ceo")
	// The node behind the address: this one takes its seats, and so its own presence, only once it is started.
	behind := placement.NodeProfile{ID: "node-b",
		Roles: placement.Roles(placement.RoleData, placement.RoleIngress, placement.RoleGitlet)}
	if _, _, err := e.backends.Coord.TryAcquire(t.Context(), coord.NodeResource(behind.ID),
		coord.AcquireOptions{Owner: behind.ID + ":1", TTL: 30 * time.Second, Meta: behind.Meta()}); err != nil {
		t.Fatal(err)
	}
	var away atomic.Bool
	away.Store(true)
	client, asked := reachAnswersUnless(t, &away)
	// Before the API is said to serve: no ask of the node's own reads it until then.
	e.reach.client = client
	e.reach.serves.Store(true)
	if mint := e.launchBoxGit(t.Context(), seat, uuid.NewString()); mint != nil {
		t.Error("a launch got git where nothing of this fleet answers at its address")
	}
	away.Store(false)
	mint := e.launchBoxGit(t.Context(), seat, uuid.NewString())
	if mint == nil || asked.Load() != 1 {
		t.Fatalf("a launch got no git after %d asks, want it asked for and given", asked.Load())
	}
	launched, err := mint(uuid.NewString(), "", nil)
	if err != nil || launched.Env[sandbox.GitURLVar] != fleetsAddress+"/box/git" {
		t.Errorf("the run's base is %q (%v), want Gitlet's routes at the fleet's own address", launched.Env[sandbox.GitURLVar], err)
	}
}
