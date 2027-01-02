package config

import (
	"bytes"
	"encoding/json"
	"slices"
)

// WHAT A WRITE TAKES UP of a feature whatever runs the engine may withhold
// (ADR-0209), judged against the revision it replaces: a company already
// holding one keeps it and may give it up, and takes up none while it is
// withheld. The API's write path refuses a write that does (configapi).

// DelegationTakenUp reports whether next turns delegated decisions on, or
// changes them while they are on, over prior (nil: no document to keep), by
// more than narrowing them ([narrowsDelegation]). Turned off, as prior holds
// them, or narrowed, takes nothing up.
func DelegationTakenUp(next, prior *Company) bool {
	if !next.DelegatedDecisions.Enabled {
		return false
	}
	if prior == nil || !prior.DelegatedDecisions.Enabled {
		return true
	}
	return !narrowsDelegation(next.DelegatedDecisions, prior.DelegatedDecisions)
}

// narrowsDelegation reports whether next is was with rules, kinds or
// escalation people removed and nothing else changed: each rule of next is one
// of was's, in was's order, holding a part of its kinds and escalation people,
// its delegates and every other field as they were. Equal narrows nothing.
func narrowsDelegation(next, was DelegatedDecisions) bool {
	if !sameStored(withoutRules(next), withoutRules(was)) {
		return false
	}
	at := 0
	for _, rule := range next.Rules {
		if len(rule.Kinds) == 0 {
			return false
		}
		found := false
		for ; at < len(was.Rules); at++ {
			if slices.Contains(was.Rules[at].Kinds, rule.Kinds[0]) {
				found = true
				break
			}
		}
		if !found || !narrowsRule(rule, was.Rules[at]) {
			return false
		}
		at++
	}
	return true
}

// narrowsRule reports whether next is was with kinds or escalation people
// removed and every other field as it was. ITS DELEGATES AS THEY WERE: a panel
// left one delegate decides alone where two had to agree, which loosens it.
func narrowsRule(next, was DelegatedRule) bool {
	if !partOf(next.Kinds, was.Kinds) || !partOf(next.EscalateTo, was.EscalateTo) {
		return false
	}
	next.Kinds, next.EscalateTo = nil, nil
	was.Kinds, was.EscalateTo = nil, nil
	return sameStored(next, was)
}

// partOf reports whether every value of part is one of whole's.
func partOf[T comparable](part, whole []T) bool {
	return !slices.ContainsFunc(part, func(v T) bool { return !slices.Contains(whole, v) })
}

// withoutRules is d with no rules: what a narrowing keeps whole.
func withoutRules(d DelegatedDecisions) DelegatedDecisions {
	d.Rules = nil
	return d
}

// sameStored reports whether a and b are one value as stored, so a list
// spelled empty and one left out are one value.
func sameStored(a, b any) bool {
	was, err := json.Marshal(a)
	if err != nil {
		return false
	}
	now, err := json.Marshal(b)
	return err == nil && bytes.Equal(was, now)
}

// SubCeilingTakenUp is where next adds or changes a token ceiling beneath the
// company's own over prior (nil: no document to keep): each person's Ask
// Crewlet ceiling, a team's ([Company.teamCeilings]), matched by its key, or a
// seat's, matched by handle. A window kept as prior holds it, or removed, takes
// nothing up; false where none is taken up.
func SubCeilingTakenUp(next, prior *Company) (Path, bool) {
	var person windowCeilings
	teams, seats := map[string]windowCeilings{}, map[string]windowCeilings{}
	if prior != nil {
		person = windowCeilings(prior.Assistant.TokenBudget)
		for _, team := range prior.teamCeilings() {
			teams[team.id] = team.budget
		}
		for role := range prior.EachRole() {
			seats[role.Handle] = windowCeilings(role.TokenBudget)
		}
	}
	if !ceilingsKept(windowCeilings(next.Assistant.TokenBudget), person) {
		return at(field("assistant"), "token_budget"), true
	}
	for _, team := range next.teamCeilings() {
		if !ceilingsKept(team.budget, teams[team.id]) {
			return team.path, true
		}
	}
	for role, path := range next.EachRole() {
		if !ceilingsKept(windowCeilings(role.TokenBudget), seats[role.Handle]) {
			return at(path, "token_budget"), true
		}
	}
	return nil, false
}

// ceilingsKept reports whether every window next caps, prior caps the same.
func ceilingsKept(next, prior windowCeilings) bool {
	was := prior.byPeriod()
	for i, ceiling := range next.byPeriod() {
		if ceiling != nil && (was[i] == nil || *was[i] != *ceiling) {
			return false
		}
	}
	return true
}
