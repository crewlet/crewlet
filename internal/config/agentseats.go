package config

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/words"
)

// AgentSeats is how many agent seats a company document declares, in
// `roles:` and in every unit.
func (c *Company) AgentSeats() int {
	if c == nil {
		return 0
	}
	n := 0
	for role := range c.EachRole() {
		if role.Kind != org.KindHuman {
			n++
		}
	}
	return n
}

// AdmitAgentSeats refuses a write that declares more agent seats than limit,
// the most whatever runs the engine allows, where it adds any: a company
// already past a lowered limit still saves every other change, and removes
// seats, but adds none. A nil prior (no document, or one that could not be
// read) holds next to the limit itself.
func AdmitAgentSeats(next, prior *Company, limit int) error {
	held := next.AgentSeats()
	if held <= limit || held <= prior.AgentSeats() {
		return nil
	}
	var p problems
	p.addSaying(field("roles"), ErrConflict,
		fmt.Sprintf("This company may have at most %s.", words.Count(limit, "agent seat", "agent seats")),
		"it would declare %s, past the limit of %d set through the operate grant. "+
			"Remove agent seats before adding others",
		words.Count(held, "agent seat", "agent seats"), limit)
	return p.err()
}
