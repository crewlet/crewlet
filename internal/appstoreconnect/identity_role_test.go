package appstoreconnect_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/appstoreconnect"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// refusedShapes is each request Apple refused for its shape.
func (a *apple) refusedShapes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.malformed)
}

// EVERY ROLE READS AS ITSELF FROM REQUESTS APPLE TAKES AS SENT: against an
// Apple that refuses a malformed request before any role check, each role's
// key, handed in with the vendor number, comes out that role alone, and no
// probe is refused for its shape.
//
// Mutation: send limit to a read that does not page, or ask JSON of one that
// answers another media type, and Apple's refusal of the request votes as a
// role answer: the key fits no role, or reads as another.
func TestEachRoleReadsAsItselfFromWellFormedReads(t *testing.T) {
	t.Parallel()
	for role, name := range map[string]string{
		appstoreconnect.RoleAdmin: "Admin", appstoreconnect.RoleAppManager: "App Manager",
		appstoreconnect.RoleDeveloper: "Developer", appstoreconnect.RoleMarketing: "Marketing",
		appstoreconnect.RoleFinance: "Finance", appstoreconnect.RoleSales: "Sales",
		appstoreconnect.RoleCustomerSupport: "Customer Support", appstoreconnect.RoleAccessToReports: "Access to Reports",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newIdentityRig(t, "read")
			rig.apple.roles["TESTKEY001"] = role
			kept, err := rig.keepWith(t, p8(t), "AuthKey_TESTKEY001.p8", "85012345", nil, "read")
			if err != nil {
				t.Fatalf("KeepIdentity: %v", err)
			}
			if bad := rig.apple.refusedShapes(); len(bad) > 0 {
				t.Fatalf("Apple refused the check's requests for their shape: %v", bad)
			}
			if kept.Check.Role != name {
				t.Fatalf("a %s key read as %q: %s", name, kept.Check.Role, kept.Check.Said)
			}
		})
	}
}

// AN APP MANAGER KEY FOR AN OPERATE AGENT IS KEPT AS APP MANAGER, the key the
// setup guide asks for, read through requests each of Apple's reads takes.
//
// Mutation: count Apple's 400 or 406 for a request's shape as a read the role
// may make, and the key fits no role, which the sheet refuses.
func TestAnAppManagerKeyForAnOperateAgentIsKept(t *testing.T) {
	t.Parallel()
	rig := newIdentityRig(t, "operate")
	rig.apple.roles["TESTKEY001"] = appstoreconnect.RoleAppManager
	kept, err := rig.keep(t, p8(t), "AuthKey_TESTKEY001.p8", nil, "operate")
	if err != nil || kept.Check.Status != seataccess.IdentityReady || kept.Check.Role != "App Manager" ||
		kept.Check.Broader {
		t.Fatalf("an App Manager key for an operate agent: %+v, %v", kept.Check, err)
	}
	if bad := rig.apple.refusedShapes(); len(bad) > 0 {
		t.Fatalf("Apple refused the check's requests for their shape: %v", bad)
	}
}
