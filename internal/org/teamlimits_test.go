package org_test

import (
	"maps"
	"math"
	"testing"

	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
)

// THE LIMITS ON A TEAM are those of every team it is in, from the top down, each
// with the number of its one place: the default or the exception at the top, the
// team's own below it.
//
// Mutation: read a team's own budget at the top, multiply a fixed amount by the
// people, or leave out a team with no limit, whose use is then never counted.
func TestTheLimitsOnATeamRunFromTheTopDown(t *testing.T) {
	t.Parallel()
	week := func(n int) org.TokenCeilings { return org.TokenCeilings{period.Week: n} }
	build := func(l org.Limits) *org.Organization {
		tooling := &org.Unit{ID: "tooling", Name: "Tooling", TokenBudget: week(5)}
		platform := &org.Unit{ID: "platform", Name: "Platform", Children: []*org.Unit{tooling}}
		return &org.Organization{Limits: l, Units: []*org.Unit{
			{ID: "engineering", Name: "Engineering", TokenBudget: week(1), Children: []*org.Unit{platform}},
			{ID: "support", Name: "Support"}}}
	}
	type level struct {
		unit               string
		tokens             org.TokenCeilings
		standard, byPeople bool
	}
	for name, c := range map[string]struct {
		limits org.Limits
		unit   string
		people int
		want   []level
	}{
		"no limit anywhere above": {org.Limits{}, "tooling", 4, []level{{"engineering", nil, true, false},
			{"platform", nil, false, false}, {"tooling", week(5), false, false}}},
		"the default": {org.Limits{Teams: week(70)}, "support", 4, []level{{"support", week(70), true, false}}},
		"an amount for each person": {org.Limits{TeamsPerPerson: week(20)}, "platform", 4,
			[]level{{"engineering", week(80), true, true}, {"platform", nil, false, false}}},
		"a team with nobody in it": {org.Limits{TeamsPerPerson: week(20)}, "support", 0,
			[]level{{"support", week(20), true, true}}},
		"an amount too large to multiply": {org.Limits{TeamsPerPerson: week(math.MaxInt - 1)}, "support", 2,
			[]level{{"support", week(math.MaxInt), true, true}}},
		"a team that differs": {org.Limits{TeamsPerPerson: week(20), Differ: map[string]org.TokenCeilings{
			"support": {period.Day: 9}}}, "support", 4, []level{{"support", org.TokenCeilings{period.Day: 9}, false, false}}},
		"a default lifted": {org.Limits{Teams: week(70), Differ: map[string]org.TokenCeilings{"support": nil}},
			"support", 4, []level{{"support", nil, false, false}}},
		"no such team": {org.Limits{Teams: week(70)}, "sales", 4, nil},
	} {
		got := build(c.limits).LimitsOn(c.unit, func(*org.Unit) int { return c.people })
		if len(got) != len(c.want) {
			t.Errorf("%s: %d levels, want %d", name, len(got), len(c.want))
			continue
		}
		for i, want := range c.want {
			if got[i].Team.Key() != want.unit || !maps.Equal(got[i].Tokens, want.tokens) ||
				got[i].Default != want.standard || got[i].PerPerson != want.byPeople {
				t.Errorf("%s: level %d is %s with %+v, want %+v", name, i, got[i].Team.Key(), got[i], want)
			}
		}
	}
}
