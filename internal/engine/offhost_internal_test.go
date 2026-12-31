package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// AN OFF-HOST BOX IS HANDED THE ENGINE'S ADDRESSES AS WRITTEN, so a launch
// into the kubernetes cell is refused where the bridge's is this host's
// loopback, naming the variable, and goes ahead where it is the fleet's
// routable address. Mutation: drop the off-host refusal, and the loopback row
// launches a box that can never call a tool.
func TestAnOffHostLaunchIsRefusedALoopbackAddress(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		base   string
		refuse bool
	}{
		"the fleet's address":    {base: "https://crewlet.example.com"},
		"this host's loopback":   {base: "http://127.0.0.1:8080", refuse: true},
		"a name under localhost": {base: "http://engine.localhost:8080", refuse: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, seat := chainCompany(t, chainMember{key: "api", agent: "claude-code",
				model: "claude-golden", runIn: config.PlacementKubernetes})
			e, jobs := launchRig(t, c, bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
				Material: runtoken.OneKey("k", "test-key"), BaseURL: tc.base,
			}))
			l := launcherOn(e, c, seat, "t1")
			_, err := l.LaunchExecutor(t.Context(), launchRequest(l, nil))
			if !tc.refuse {
				if err != nil {
					t.Fatalf("a kubernetes box with the fleet's address to dial was refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), mcpbridge.BaseURLVar) {
				t.Fatalf("a kubernetes launch with a loopback bridge = %v, want a refusal naming %s",
					err, mcpbridge.BaseURLVar)
			}
			if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration {
				t.Errorf("the refusal is classed %q, want configuration", why)
			}
			refusedCleanly(t, e, "t1", jobs)
		})
	}
}

// A NODE'S BOXES ARE MADE UNDER ITS FLEET'S NAME AND ITS OWN: node ids repeat
// across fleets, so two fleets' node-0 never list each other's boxes.
func TestABoxOwnerIsUniquePerFleet(t *testing.T) {
	t.Parallel()
	a := fleetBoxOwner([]byte("fleet-a-derived-key-material-32b"), "node-0")
	b := fleetBoxOwner([]byte("fleet-b-derived-key-material-32b"), "node-0")
	if a == b || !strings.HasSuffix(a, "/node-0") {
		t.Errorf("owners %q and %q, want two names, each ending in the node's id", a, b)
	}
	if again := fleetBoxOwner([]byte("fleet-a-derived-key-material-32b"), "node-0"); again != a {
		t.Errorf("the owner moved between derivations: %q then %q", a, again)
	}
}

// A NODE WITH NO FLEET TAG MAKES NO KUBERNETES BOX: where the keyring derives
// none, the owner is empty and the cell's build is refused naming why, never
// the node's id alone, which another fleet's node may share. Mutation: fall
// back to the node's id, and node-1 builds a backend two fleets would share.
func TestABoxOwnerWithoutAFleetTagRefusesTheBuild(t *testing.T) {
	t.Parallel()
	for _, fleet := range [][]byte{nil, []byte("short")} {
		if owner := fleetBoxOwner(fleet, "node-1"); owner != "" {
			t.Errorf("fleetBoxOwner(%q, node-1) = %q, want none", fleet, owner)
		}
	}
	spec := &config.SandboxProvider{Kubernetes: &config.KubernetesSandbox{
		Namespace: "acme-box", Image: "registry.example/box@sha256:" + strings.Repeat("a", 64),
		DefaultSize: config.BoxSize{CPUMillicores: 500, MemoryMiB: 1024},
		Ceiling:     config.BoxSize{CPUMillicores: 1000, MemoryMiB: 2048}, MaxRunSeconds: 3600,
	}}
	_, err := buildSandboxProvider(spec, nil, config.PlacementKubernetes, nil, nil, boxOwners{fleet: fleetBoxOwner(nil, "node-1")}, nil,
		time.Time{})
	if err == nil || !strings.Contains(err.Error(), "none of the fleet's keys") {
		t.Fatalf("building the kubernetes cell with no fleet tag = %v, want a refusal naming the keyring", err)
	}
}
