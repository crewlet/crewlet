package evals

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/words"
)

// judgeStructure holds what the turn drew to e's structural fields. It reads
// cards and the answer, which a live run produces too, so it is judged there.
func judgeStructure(e Expect, answer string, links []*wire.OpenOutsideCard, plans []*wire.PlanCard,
	fail func(string, ...any)) {
	for _, want := range e.Links {
		if !slices.ContainsFunc(links, func(c *wire.OpenOutsideCard) bool { return linksTo(c, want) }) {
			fail("links: no link to %s (linked %s)", want, words.And(linksSaid(links)))
		}
	}
	if p := e.Plan; p != nil {
		judgePlan(*p, plans, fail)
	}
	if e.CheckOffered {
		for _, plan := range plans {
			for _, s := range plan.Steps {
				// A SETUP'S STEP IS CHECKED BY ITS REQUIREMENT; A GOAL'S SAYS HOW.
				if s.Kind == wire.PlanOutside && s.Field == "" && s.Verify == "" {
					fail("check_offered: outside step %q offers no check", s.Title)
				}
			}
		}
	}
	if e.NoProseNavigation {
		for _, kind := range outside.Mentions(answer) {
			if !slices.ContainsFunc(links, func(c *wire.OpenOutsideCard) bool { return c.Integration == kind }) {
				fail("no_prose_navigation: the answer sends the person to %s without a link", kind)
			}
		}
	}
}

// linksTo reports whether c is under want's root and its path starts with
// want's path, segment by segment.
func linksTo(c *wire.OpenOutsideCard, want string) bool {
	kind, rest, _ := strings.Cut(want, ":")
	root, path, _ := strings.Cut(rest, "/")
	if c.Integration != kind || c.Root != root {
		return false
	}
	return path == "" || c.Path == path || strings.HasPrefix(c.Path, path+"/")
}

// linksSaid are links as a case names them.
func linksSaid(links []*wire.OpenOutsideCard) []string {
	out := make([]string, 0, len(links))
	for _, c := range links {
		said := c.Integration + ":" + c.Root
		if c.Path != "" {
			said += "/" + c.Path
		}
		out = append(out, said)
	}
	if len(out) == 0 {
		return []string{"none"}
	}
	return out
}

// judgePlan holds some plan the turn drew to want's kinds, in order, and its
// fewest steps.
func judgePlan(want ExpectPlan, plans []*wire.PlanCard, fail func(string, ...any)) {
	if len(plans) == 0 {
		fail("plan: the turn drew no plan")
		return
	}
	for _, plan := range plans {
		next := 0
		for _, s := range plan.Steps {
			if next < len(want.Kinds) && s.Kind == want.Kinds[next] {
				next++
			}
		}
		if next == len(want.Kinds) && len(plan.Steps) >= want.MinSteps {
			return
		}
	}
	fail("plan: no plan has %s in order and at least %d steps", words.And(kindsSaid(want.Kinds)), want.MinSteps)
}

func kindsSaid(kinds []wire.PlanStepKind) []string {
	out := make([]string, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, string(k))
	}
	return out
}
