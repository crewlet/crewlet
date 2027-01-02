package engine

import (
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// hostOnlyBridge is the bridge a seats node builds from its own listener
// alone, as `crewlet run` builds it for the quickstart's company: an address
// on loopback for a box on this host, and none for any other.
func hostOnlyBridge(t *testing.T) *mcpbridge.Bridge {
	t.Helper()
	return bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), HostURL: "http://127.0.0.1:8080",
	})
}

// A DIRECT BOX DIALS THE NODE'S OWN LISTENER, AND A BOX ELSEWHERE THE FLEET'S OWN
// ADDRESS, ONCE IT HAS ANSWERED, OR IS REFUSED BY WHAT IT NEEDS. A box on the host
// can always dial the host's own socket, so the quickstart's company (one `direct`
// cell) launches on it. A box in any other cell cannot, so where no address of the
// fleet's is known its refusal names the setting, the variable and the cell, never
// api.port, which is set, and where one doesn't lead to the fleet, that address. It
// is classed as configuration: an operator clears it, and no wait does.
//
// Mutation: open every session off the host and the direct row is refused;
// open every session on it and the container row dials a loopback it cannot
// reach; drop the cell refusal's class and the container row goes red; launch
// before the fleet's own address has answered.
func TestALaunchDialsTheBridgeWhereItsCellReachesIt(t *testing.T) {
	t.Parallel()
	const own = "http://127.0.0.1:8080"
	there, _ := reachAnswers(t)
	for name, tc := range map[string]struct {
		runIn config.Placement
		// asks is who answers at the fleet's own address, nil for a node whose file names none.
		asks    *http.Client
		dials   string
		refused []string
	}{
		"a direct box":  {runIn: config.PlacementDirect, dials: own},
		"the default's": {dials: own},
		"a direct box of a node that knows the fleet's own address": {runIn: config.PlacementDirect, asks: there, dials: own},
		"a container box": {runIn: config.PlacementContainer,
			refused: []string{"api.external_url", mcpbridge.BaseURLVar}},
		"a container box where the fleet's own address has answered": {runIn: config.PlacementContainer, asks: there,
			dials: fleetsAddress},
		"a container box where something else answers there": {runIn: config.PlacementContainer, asks: reachUnanswered(t),
			refused: []string{fleetsAddress, mcpbridge.BaseURLVar}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, seat := chainCompany(t, chainMember{key: "api", agent: "claude-code",
				model: "claude-golden", runIn: tc.runIn})
			bridge := hostOnlyBridge(t)
			if tc.asks != nil {
				bridge = fleetBridge(t, own)
				_ = bridge.TryFleet(t.Context(), tc.asks)
			}
			e, jobs := launchRig(t, c, bridge)
			l := launcherOn(e, c, seat, "t1")
			_, err := l.LaunchExecutor(t.Context(), launchRequest(l, nil))
			if tc.refused != nil {
				if err == nil {
					t.Fatal("a box off this host launched with no address of the fleet's to dial")
				}
				for _, word := range append(tc.refused, string(tc.runIn)) {
					if !strings.Contains(err.Error(), word) {
						t.Errorf("the refusal does not name %s: %v", word, err)
					}
				}
				if strings.Contains(err.Error(), "api.port") {
					t.Errorf("the refusal names api.port, which is set: %v", err)
				}
				if why, ok := sandbox.WhyOf(err); !ok || why != sandbox.WhyConfiguration {
					t.Errorf("the refusal is classed %q (%v), want %q", why, ok, sandbox.WhyConfiguration)
				}
				refusedCleanly(t, e, "t1", jobs)
				return
			}
			if err != nil {
				t.Fatalf("a box was refused with %s to dial: %v", tc.dials, err)
			}
			started := jobs.Started()
			if len(started) != 1 {
				t.Fatalf("started %d jobs, want one", len(started))
			}
			var dialed string
			for _, server := range started[0].MCPServers {
				if strings.Contains(server.URL, mcpbridge.PathPrefix) {
					dialed = server.URL
				}
			}
			if !strings.HasPrefix(dialed, tc.dials+mcpbridge.PathPrefix) {
				t.Errorf("the box dials the bridge at %q, want it under %s", dialed, tc.dials)
			}
		})
	}
}

// bridgeReachCompany is a company with one seat whose executor can land in
// the direct cell (its head) and the container cell (its fallback), and one
// whose executor lands in direct alone.
const bridgeReachCompany = `name: Acme
providers:
  sandbox:
    local: {image: example.com/coding:1}
    default_run_in: direct
  llm:
    main:
      model: claude-golden
    boxed:
      model: sonnet
      run_in: container
roles:
  - name: SWE
    llm: [main, boxed]
  - name: PM
    llm: main
`

// A NODE WITH NO BRIDGE AT ALL REFUSES AN EXECUTOR, naming the settings that
// give it one, and opens nothing: a box without the seat's tools burns its run on
// prose nothing collects. Classed as configuration, which no wait clears.
//
// Mutation: drop the class from the refusal and this goes red.
func TestAnExecutorIsRefusedOnANodeWithNoBridge(t *testing.T) {
	t.Parallel()
	c, seat := executorCompany(t)
	e, jobs := launchRig(t, c, hostOnlyBridge(t))
	e.bridge = nil
	l := launcherOn(e, c, seat, "t1")
	_, err := l.LaunchExecutor(t.Context(), launchRequest(l, nil))
	if err == nil || !strings.Contains(err.Error(), "api.port") || !strings.Contains(err.Error(), "api.external_url") {
		t.Fatalf("a launch on a node with no bridge = %v, want it refused naming api.port and api.external_url", err)
	}
	if why, ok := sandbox.WhyOf(err); !ok || why != sandbox.WhyConfiguration {
		t.Errorf("the refusal is classed %q (%v), want %q", why, ok, sandbox.WhyConfiguration)
	}
	refusedCleanly(t, e, "t1", jobs)
}

// AN UNREACHABLE CELL IS FOUND ONCE, WHOEVER RUNS IN IT, since every launch in
// it is refused with the same fix. Each cell the company's executors launch
// in, a fallback member's included, is weighed against the fleet's reach rule:
// nothing where this node serves the API on no listener, the fleet's address
// alone where it has no bridge, a direct cell on the node's own listener, any
// other cell on an address of the fleet's alone.
//
// Mutation: weigh only the catalogue's default and the container row is never
// said; give every cell the host address and the container row reads as
// reachable.
func TestEveryCellAnExecutorCannotReachIsFoundOnce(t *testing.T) {
	t.Parallel()
	cfg, err := config.ParseCompany([]byte(bridgeReachCompany))
	if err != nil {
		t.Fatalf("the fixture does not parse: %v", err)
	}
	both := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), HostURL: "http://127.0.0.1:8080",
		BaseURL: "https://engine.example.com",
	})
	for name, tc := range map[string]struct {
		offline bool
		bridge  *mcpbridge.Bridge
		want    map[config.Placement]string
	}{
		"an ingress node on api.port 0, the variable set": {
			offline: true, bridge: bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
				Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com",
			}),
			want: map[config.Placement]string{config.PlacementDirect: "api.port",
				config.PlacementContainer: "api.port"},
		},
		"a node with no bridge": {
			bridge: nil,
			want: map[config.Placement]string{config.PlacementDirect: "api.port",
				config.PlacementContainer: mcpbridge.BaseURLVar},
		},
		"its own listener alone": {
			bridge: hostOnlyBridge(t),
			want:   map[config.Placement]string{config.PlacementContainer: mcpbridge.BaseURLVar},
		},
		"its own listener and the variable": {
			bridge: both, want: map[config.Placement]string{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gaps := bridgeGaps(cfg, func(cell config.Placement) (string, error) {
				return toolsOutOfReach(cell, tc.offline, tc.bridge)
			})
			got := map[config.Placement]string{}
			for _, gap := range gaps {
				if _, twice := got[gap.cell]; twice {
					t.Errorf("the %s cell is said twice", gap.cell)
				}
				got[gap.cell] = gap.fix
			}
			if len(got) != len(tc.want) {
				t.Fatalf("gaps %+v, want one for each of %v", gaps, tc.want)
			}
			for cell, names := range tc.want {
				if !strings.Contains(got[cell], names) {
					t.Errorf("the %s cell's fix is %q, want it to name %s", cell, got[cell], names)
				}
			}
			for _, gap := range gaps {
				if gap.cell == config.PlacementDirect && gap.seats != 2 {
					t.Errorf("the direct cell counts %d seats, want both", gap.seats)
				}
			}
		})
	}
}
