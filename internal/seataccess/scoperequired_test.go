package seataccess_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"

	_ "github.com/crewlet/crewlet/internal/ssh"
)

// THE DOCUMENT'S RULES AND THE VENDORS AGREE ON WHICH LANES REQUIRE A SCOPE, so
// `crewlet validate`, the access routes and the sync refuse the same agent.
func TestTheDocumentAndTheVendorsAgreeOnARequiredScope(t *testing.T) {
	t.Parallel()
	seen := 0
	for _, v := range seataccess.Registered() {
		for _, spec := range v.Catalog().Lanes {
			seen++
			if got := config.SeatScopeRequired(string(spec.Lane)); got != spec.ScopeRequired {
				t.Errorf("%s: config says scope required = %v, the vendor %v", spec.Lane, got, spec.ScopeRequired)
			}
		}
	}
	if seen != len(config.SeatAccessLanes()) {
		t.Fatalf("checked %d lanes of the %d the document has: a vendor is not registered here",
			seen, len(config.SeatAccessLanes()))
	}
}

// written is a vendor whose reach is the document's: a role's project is an entry, and it
// is open where no role names one.
type written struct{ *seataccesstest.Vendor }

func (written) Reach(c *config.Company, _ *org.Organization, _ seataccess.Lane) seataccess.Reach {
	var out seataccess.Reach
	for role := range c.EachRole() {
		if role.Project != "" {
			out.Scope = append(out.Scope, role.Project)
		}
	}
	out.Open = len(out.Scope) == 0
	return out
}

// A REACH THE DOCUMENT WRITES IS KNOWN WHETHER OR NOT ITS VENDOR ANSWERS: an offer nobody
// could read still carries the list the company wrote, or reads open where it wrote none,
// and says it was read, so an empty list is never drawn as "could not read".
//
// Mutation: apply the reach only to an offer that was read, and each reads as unread.
func TestAReachTheDocumentWritesIsKnownWithoutItsVendor(t *testing.T) {
	t.Parallel()
	listed := &config.Company{Roles: []config.Role{{Name: "SRE", Handle: "sre", Project: "ENG"}}}
	empty := &config.Company{Roles: []config.Role{{Name: "SRE", Handle: "sre"}}}
	v := written{seataccesstest.NewVendor(robotsKind, "APP_KEY")}
	unread := seataccess.Options{Lane: robots, Scoped: true}
	if got := seataccess.WithReach(unread, v, listed, nil); !got.ScopeLive || got.ScopeOpen || !slices.Equal(got.Scope, []string{"ENG"}) {
		t.Errorf("with a list: %+v, want its scope, read", got)
	}
	if got := seataccess.WithReach(unread, v, empty, nil); !got.ScopeLive || !got.ScopeOpen || len(got.Scope) != 0 {
		t.Errorf("with none: %+v, want an open reach, read", got)
	}
	// WHAT THE VENDOR LISTED STAYS ITS LISTING when the document's list
	// replaces Scope, and an open reach's Scope is that listing.
	vendorListed := seataccess.Options{Lane: robots, Scoped: true, Scope: []string{"WEB"}}
	if got := seataccess.WithReach(vendorListed, v, listed, nil); !slices.Equal(got.Listing(), []string{"WEB"}) || !slices.Equal(got.Scope, []string{"ENG"}) {
		t.Errorf("a document's list over a listing: scope %v listing %v, want ENG over WEB", got.Scope, got.Listing())
	}
	if got := seataccess.WithReach(vendorListed, v, empty, nil); !slices.Equal(got.Listing(), []string{"WEB"}) {
		t.Errorf("an open reach's listing is %v, want what the vendor listed", got.Listing())
	}
	// A VENDOR THAT READS ITS REACH FROM ITSELF is left as it answered.
	if got := seataccess.WithReach(unread, v.Vendor, listed, nil); got.ScopeLive {
		t.Errorf("a vendor that reads its own reach was marked read: %+v", got)
	}
}
