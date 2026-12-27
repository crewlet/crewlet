package evals

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/cards"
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
		for _, kind := range outside.BuiltIn().Mentions(answer) {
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

// judgePlan holds some plan the turn drew to all of want at once: its kinds in
// order and fewest steps, its change tools in order, its change screens, the
// screens its steps open and its values to copy by origin.
func judgePlan(want ExpectPlan, plans []*wire.PlanCard, fail func(string, ...any)) {
	if len(plans) == 0 {
		fail("plan: the turn drew no plan")
		return
	}
	if slices.ContainsFunc(plans, func(p *wire.PlanCard) bool { return planHolds(want, p) }) {
		return
	}
	fail("plan: no plan has %s", words.And(planSaid(want)))
}

// planHolds reports whether plan holds every part of want.
func planHolds(want ExpectPlan, plan *wire.PlanCard) bool {
	var kinds []wire.PlanStepKind
	var tools, screens []string
	var copies []wire.PlanCopy
	for _, s := range plan.Steps {
		kinds = append(kinds, s.Kind)
		if c := s.Change; c != nil {
			tools = append(tools, c.Tool)
			if c.Screen != nil {
				screens = append(screens, c.Screen.Screen)
			}
		}
		copies = append(copies, s.Copy...)
	}
	return inOrder(kinds, want.Kinds) && len(plan.Steps) >= want.MinSteps && inOrder(tools, want.Changes) &&
		!slices.ContainsFunc(want.Screens, func(w string) bool { return !slices.Contains(screens, w) }) &&
		!slices.ContainsFunc(want.Opens, func(w ExpectOpen) bool { return !opens(plan, w) }) &&
		!slices.ContainsFunc(want.Copies, func(w ExpectCopy) bool {
			return !slices.ContainsFunc(copies, func(c wire.PlanCopy) bool {
				return c.Origin == w.Origin && (w.Value == "" || strings.EqualFold(c.Value, w.Value))
			})
		})
}

// opens reports whether a step of plan opens want's screen with exactly its
// parameters, as the link table reads the bound address back.
func opens(plan *wire.PlanCard, want ExpectOpen) bool {
	return slices.ContainsFunc(plan.Steps, func(s wire.PlanStep) bool {
		if s.Open == nil {
			return false
		}
		screen, params, ok := cards.ScreenOf(s.Open.Href)
		return ok && screen == want.Screen && maps.Equal(params, want.Params)
	})
}

// inOrder reports whether want appears in got in its order, others between.
func inOrder[E comparable](got, want []E) bool {
	next := 0
	for _, g := range got {
		if next < len(want) && g == want[next] {
			next++
		}
	}
	return next == len(want)
}

// planSaid is want as a failure names it.
func planSaid(want ExpectPlan) []string {
	var out []string
	if len(want.Kinds) > 0 {
		out = append(out, "steps "+words.And(kindsSaid(want.Kinds))+" in order")
	}
	if want.MinSteps > 0 {
		out = append(out, fmt.Sprintf("at least %d steps", want.MinSteps))
	}
	if len(want.Changes) > 0 {
		out = append(out, "changes by "+words.And(want.Changes)+" in order")
	}
	for _, s := range want.Screens {
		out = append(out, "a change shown on "+s)
	}
	for _, o := range want.Opens {
		var with []string
		for _, k := range slices.Sorted(maps.Keys(o.Params)) {
			with = append(with, k+"="+o.Params[k])
		}
		out = append(out, "a step opening "+o.Screen+" with "+words.And(with))
	}
	for _, c := range want.Copies {
		said := "a value to copy from " + string(c.Origin)
		if c.Value != "" {
			said += " (" + c.Value + ")"
		}
		out = append(out, said)
	}
	return out
}

func kindsSaid(kinds []wire.PlanStepKind) []string {
	out := make([]string, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, string(k))
	}
	return out
}
