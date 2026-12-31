package notify_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// company is the fixture every registry test resolves against: two agent
// seats and one human, the shape a real company has and the shape the
// agent/human distinction only shows up in.
func company() *org.Organization {
	return &org.Organization{
		Name: "nimbus",
		Roles: []*org.Role{
			{Name: "Engineering Lead"},
			{Name: "Backend Engineer"},
			{
				Name: "Dana Founder", Kind: org.KindHuman,
				Contact: &org.HumanContact{Accounts: map[string]string{"lounge": "U-Dana", "github": "DanaF"}},
			},
		},
		// A connected app whose accounts are one whatever their case, and one
		// whose are not.
		PeopleApps: map[string]org.PeopleApp{
			"github": {Title: "GitHub", IgnoreCase: true}, "lounge": {Title: "Acme Lounge"}},
	}
}

func registry(t *testing.T) *notify.Registry {
	t.Helper()
	o := company()
	o.Normalize()
	return notify.NewRegistry(o)
}

// inbox is a seat's mailbox subject in the fixture company.
//
// THROUGH THE ID, because that is what the service publishes to: a subject a
// case built from the handle would be one nothing writes to, and every
// assertion over it would pass by being empty.
//
// Derived rather than read off an org, so it answers for a seat a case adds
// mid-test as well. That is the same value the org would give.
func inbox(handle string) string {
	id, _ := org.DeriveAgentID(company().Name, handle)
	return topics.AgentInbox(id)
}

func TestASeatResolvesByItsHandle(t *testing.T) {
	r := registry(t)

	lead, ok := r.ByHandle("engineering-lead")
	if !ok {
		t.Fatal("the lead did not resolve by handle")
	}
	if lead.Name != "Engineering Lead" || lead.Human {
		t.Fatalf("resolved the wrong party: %+v", lead)
	}
	if lead.AgentID.String() == "00000000-0000-0000-0000-000000000000" {
		t.Fatal("an agent seat resolved with no derived id")
	}
}

// The id is DERIVED, so a second process building its own registry from the
// same org agrees — which is what lets one node address a seat another runs.
func TestTheDerivedIDMatchesTheOrgsOwnDerivation(t *testing.T) {
	r := registry(t)
	lead, _ := r.ByHandle("engineering-lead")

	want, ok := org.DeriveAgentID("nimbus", "engineering-lead")
	if !ok {
		t.Fatal("the org could not derive the id")
	}
	if lead.AgentID != want {
		t.Fatalf("the registry derived %s, the org derives %s", lead.AgentID, want)
	}
}

// A human seat is addressable and has NO agent id. Both halves matter: the
// first is why humans are indexed at all, the second is what stops a router
// treating a person as a seat it can wake.
func TestAHumanSeatIsAddressableAndHasNoAgentID(t *testing.T) {
	r := registry(t)

	dana, ok := r.ByHandle("dana-founder")
	if !ok {
		t.Fatal("the human seat did not resolve")
	}
	if !dana.Human {
		t.Fatal("the human seat resolved as an agent")
	}
	if dana.AgentID.String() != "00000000-0000-0000-0000-000000000000" {
		t.Fatalf("a human seat carries an agent id: %s", dana.AgentID)
	}
	if !strings.Contains(dana.Label(), "human colleague") {
		t.Fatalf("a human renders as %q", dana.Label())
	}
}

// Agent seats and human seats are indexed alike: a person left out would be a
// stranger to every agent.
func TestBothKindsOfSeatAreIndexed(t *testing.T) {
	r := registry(t)

	want := []string{"engineering-lead", "backend-engineer", "dana-founder"}
	for _, handle := range want {
		if p, ok := r.ByHandle(handle); !ok || p.Handle != handle {
			t.Errorf("%s resolves to %+v (%t)", handle, p, ok)
		}
	}
	if r.Len() != len(want) {
		t.Fatalf("Len is %d, want %d", r.Len(), len(want))
	}
}

// A node with no company answers "nobody matches" rather than panicking:
// `crewlet validate` and a node that has not applied a revision both run
// this way.
func TestAnEmptyRegistryAnswersNobody(t *testing.T) {
	r := notify.NewRegistry(nil)

	if _, ok := r.ByHandle("engineering-lead"); ok {
		t.Fatal("an empty registry resolved a handle")
	}
	if _, ok := r.ByExternalID("lounge", "U123"); ok {
		t.Fatal("an empty registry resolved an external id")
	}
	if r.Len() != 0 {
		t.Fatalf("an empty registry has %d parties", r.Len())
	}
	// And registering into it is refused, rather than accepted and inert.
	if err := r.Register("lounge", "U123", "engineering-lead"); err == nil {
		t.Fatal("registering against a company-less registry was accepted")
	}
}

// Validation rejects a duplicate handle, so this is a hand-built org — but
// FIRST WINS regardless, because a later seat displacing an earlier one
// would silently re-point an address other rows already reference.
func TestADuplicateHandleDoesNotDisplaceTheFirstSeat(t *testing.T) {
	o := &org.Organization{
		Name: "nimbus",
		Roles: []*org.Role{
			{Name: "Engineering Lead"},
			{Name: "engineering lead"},
		},
	}
	o.Normalize()
	r := notify.NewRegistry(o)

	p, ok := r.ByHandle("engineering-lead")
	if !ok {
		t.Fatal("the handle did not resolve at all")
	}
	if p.Name != "Engineering Lead" {
		t.Fatalf("the second seat displaced the first: %+v", p)
	}
	if r.Len() != 1 {
		t.Fatalf("both seats were enumerated: %d parties", r.Len())
	}
}

// A seat with no derivable handle cannot be addressed, named in a topic or
// given an id. It must not enter the index under an empty key, where it
// would answer for every other unaddressable seat.
func TestASeatWithNoHandleIsNotIndexed(t *testing.T) {
	o := &org.Organization{
		Name:  "nimbus",
		Roles: []*org.Role{{Name: "   "}, {Name: "Backend Engineer"}},
	}
	o.Normalize()
	r := notify.NewRegistry(o)

	if _, ok := r.ByHandle(""); ok {
		t.Fatal("an empty handle resolved to a seat")
	}
	if r.Len() != 1 {
		t.Fatalf("%d parties indexed, want only the addressable one", r.Len())
	}
}
