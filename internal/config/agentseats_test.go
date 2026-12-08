package config

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/org"
)

// companyOfSeats is a company declaring agents agent seats at the root and one
// human seat inside a unit.
func companyOfSeats(agents int) *Company {
	c := &Company{Name: "Acme", Units: []Unit{{Name: "People", Roles: []Role{
		{Name: "Founder", Handle: "founder", Kind: org.KindHuman}}}}}
	for i := range agents {
		c.Roles = append(c.Roles, Role{Name: "Agent", Handle: "agent-" + string(rune('a'+i))})
	}
	return c
}

// AN AGENT SEAT LIMIT REFUSES A WRITE THAT ADDS SEATS PAST IT, naming `roles`,
// and nothing else: a company already past a lowered limit still saves, and
// removes seats, but adds none. Human seats never count.
func TestAnAgentSeatLimitRefusesOnlyAnAdd(t *testing.T) {
	if got := companyOfSeats(3).AgentSeats(); got != 3 {
		t.Fatalf("a company of three agents and a person counts %d agent seats", got)
	}
	err := AdmitAgentSeats(companyOfSeats(3), companyOfSeats(2), 2)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("a third agent seat past a limit of two answered %v", err)
	}
	if got := Problems(err); len(got) != 1 || got[0].Path != "roles" {
		t.Errorf("the refusal names %v, want roles alone", got)
	}
	for name, c := range map[string]struct{ next, prior, limit int }{
		"within":               {2, 1, 2},
		"unchanged past":       {3, 3, 2},
		"removing past":        {3, 4, 2},
		"a first write within": {2, 0, 2},
	} {
		if err := AdmitAgentSeats(companyOfSeats(c.next), companyOfSeats(c.prior), c.limit); err != nil {
			t.Errorf("%s: %v, want it admitted", name, err)
		}
	}
	if err := AdmitAgentSeats(companyOfSeats(1), nil, 0); !errors.Is(err, ErrConflict) {
		t.Errorf("a first write past a limit of zero answered %v", err)
	}
}
