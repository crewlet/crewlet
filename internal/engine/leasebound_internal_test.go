package engine

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/secrets"
)

// EVERY LEASE THIS BUILD TAKES NAMES ITSELF WITHIN WHAT A LEASE'S RECORD
// HOLDS, at its widest: each writer's resource (a seat, a node's presence, a
// taker, a browser control, a capacity window, every duty claimed and hold
// taken, a surface's provisioning, an OAuth renewal, a module's, a growth act, the
// object store's raise), owner (an incarnation, a node's hold, a person's control)
// and preferred node, each within coord.MaxLeaseNameBytes; worklet's claims
// are held by its own TestAWalksClaimNamesItselfWithinALeasesRecord. The
// widest are an OAuth renewal's resource, 90 bytes, and a person's control.
//
// Mutation: name the growth act's lease by its account, or lower
// coord.MaxLeaseNameBytes to 100, and this is red.
func TestEveryLeaseThisBuildTakesNamesItselfWithinItsRecord(t *testing.T) {
	t.Parallel()
	node := strings.Repeat("n", coord.MaxNodeIDBytes)
	widest := uuid.MustParse("ffffffff-ffff-ffff-ffff-ffffffffffff")
	process := incarnation.New(node)
	names := map[string]string{
		"a seat":                 coord.SeatResource(widest),
		"a node's presence":      coord.NodeResource(node),
		"a taker":                coord.TakerResource(process),
		"a browser control":      coord.BrowserControlResource(widest),
		"a capacity window":      coord.MaintenanceResource(strings.Repeat("S", coord.MaxStreamNameBytes)),
		"a growth act":           growthActResource("write/search_console/" + strings.Repeat("p", 10<<10)),
		"a module's renewal":     moduleRenewalResource(widestRenewed()),
		"the object store raise": objectsRaiseClass.Resource(natsobj.Stream),
		"an incarnation":         process,
		"a node's hold":          node + "/" + widest.String(),
		"a person's control":     coord.BrowserControlOwner{Person: widest, Credential: iam.SessionPrefix + widest.String(), Take: widest}.Key(),
		"a preferred node":       node,
	}
	// Every duty claimed (dutyNames, which TestEveryClaimedDutyIsInTheNameTable
	// holds to every workerDuty and liveDuty call) and every hold taken
	// (holdNames, which TestEveryHoldIsInTheHoldTable holds to every
	// workerHold call and every company key minted).
	for _, duties := range dutyNames {
		for _, duty := range duties {
			names["the duty "+duty] = coord.WorkerResource(duty)
		}
	}
	for _, holds := range holdNames {
		for _, hold := range holds {
			names["the hold "+hold] = coord.WorkerResource(hold)
		}
	}
	for _, family := range coord.GrantFamilies {
		names["a "+family.Owner+" renewal"] = family.Renewal.Resource(strings.Repeat("g", coord.MaxGrantNameBytes))
	}
	longest := ""
	for what, name := range names {
		if err := coord.HoldLeaseName(what, name); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		if len(name) > len(names[longest]) {
			longest = what
		}
	}
	t.Logf("the widest name is %s's, %d bytes", longest, len(names[longest]))
}

// widestRenewed is the widest name that a value which a module's connection renews is kept
// under: a product's, with every name in it at its longest.
func widestRenewed() string {
	name := strings.Repeat("m", module.MaxName)
	return module.Ref{Installed: name, Product: name}.Space(name).Renewed(name)
}

// WHAT A MODULE'S CONNECTION RENEWS HAS A NAME OF THE ENGINE'S OWN, at its widest too, which
// no operator surface reads and no ${NAME} reaches.
func TestWhatAModuleRenewsIsNamedInTheEnginesPart(t *testing.T) {
	t.Parallel()
	for _, name := range []string{widestRenewed(), module.Ref{Installed: "depot"}.Space("depot").Renewed("access"),
		module.Ref{Installed: "depot"}.Space("depot_eu").Renewed("access")} {
		if err := secrets.CheckEstateName(name); err != nil || !secrets.Reserved(name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, most := len(widestRenewed()), 180; got != most {
		t.Errorf("the widest is %d bytes; secrets.MaxNameBytes and the lease on it say %d", got, most)
	}
}
