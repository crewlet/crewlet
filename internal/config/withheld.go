package config

import (
	"bytes"
	"encoding/json"
)

// WHAT A WRITE TAKES UP of a feature whatever runs the engine may withhold
// (ADR-0209), judged against the revision it replaces: a company already
// holding one keeps it and may give it up, and takes up none while it is
// withheld. The API's write path refuses a write that does (configapi).

// DelegationTakenUp reports whether next turns delegated decisions on, or
// changes them while they are on, over prior (nil: no document to keep).
// Turned off, or as prior holds them, takes nothing up.
func DelegationTakenUp(next, prior *Company) bool {
	if !next.DelegatedDecisions.Enabled {
		return false
	}
	if prior == nil {
		return true
	}
	// AS STORED, so a rule list spelled empty and one left out are one value.
	was, err := json.Marshal(prior.DelegatedDecisions)
	if err != nil {
		return true
	}
	now, err := json.Marshal(next.DelegatedDecisions)
	return err != nil || !bytes.Equal(was, now)
}

// SubCeilingTakenUp is where next adds or changes a token ceiling beneath the
// company's own over prior (nil: no document to keep): each person's Ask
// Crewlet ceiling, or a seat's, matched by handle. A window kept as prior
// holds it, or removed, takes nothing up; false where none is taken up.
func SubCeilingTakenUp(next, prior *Company) (Path, bool) {
	var person TokenBudget
	seats := map[string]TokenBudget{}
	if prior != nil {
		person = prior.Assistant.TokenBudget
		for role := range prior.EachRole() {
			seats[role.Handle] = role.TokenBudget
		}
	}
	if !ceilingsKept(next.Assistant.TokenBudget, person) {
		return at(field("assistant"), "token_budget"), true
	}
	for role, path := range next.EachRole() {
		if !ceilingsKept(role.TokenBudget, seats[role.Handle]) {
			return at(path, "token_budget"), true
		}
	}
	return nil, false
}

// ceilingsKept reports whether every window next caps, prior caps the same.
func ceilingsKept(next, prior TokenBudget) bool {
	was := prior.byPeriod()
	for i, ceiling := range next.byPeriod() {
		if ceiling != nil && (was[i] == nil || *was[i] != *ceiling) {
			return false
		}
	}
	return true
}
