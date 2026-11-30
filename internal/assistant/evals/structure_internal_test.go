package evals

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// judged is what judgeStructure failed for e.
func judged(e Expect, answer string, links []*wire.OpenOutsideCard, plans []*wire.PlanCard) []string {
	var out []string
	judgeStructure(e, answer, links, plans, func(f string, a ...any) { out = append(out, f) })
	return out
}

// A LINK IS JUDGED BY ITS ROOT AND ITS PATH'S SEGMENTS, never a prefix of a
// segment. Mutation: compare paths as strings, or ignore the root.
func TestALinkIsJudgedByRootAndPathSegments(t *testing.T) {
	t.Parallel()
	pages := &wire.OpenOutsideCard{Integration: "github", Root: "repo", Path: "settings/pages"}
	for want, ok := range map[string]bool{
		"github:repo":                true,
		"github:repo/settings":       true,
		"github:repo/settings/pages": true,
		"github:repo/settings/page":  false,
		"github:org/settings/pages":  false,
		"gitlab:repo/settings/pages": false,
	} {
		if got := len(judged(Expect{Links: []string{want}}, "", []*wire.OpenOutsideCard{pages}, nil)) == 0; got != ok {
			t.Errorf("links %s passed %v, want %v", want, got, ok)
		}
	}
}

// A PLAN IS JUDGED BY ITS KINDS IN ORDER AND ITS SIZE, and an outside step
// with no check fails check_offered. Mutation: ignore order, or skip a step.
func TestAPlanIsJudgedByItsKindsAndChecks(t *testing.T) {
	t.Parallel()
	plan := &wire.PlanCard{Steps: []wire.PlanStep{
		{Title: "Turn it on", Kind: wire.PlanChangeStep},
		{Title: "Invite the reader", Kind: wire.PlanOutside, Field: "reader"},
		{Title: "Add the variable", Kind: wire.PlanOutside, Verify: "The next deploy's log shows it."},
		{Title: "Name the bucket", Kind: wire.PlanHandOff},
	}}
	plans := []*wire.PlanCard{plan}
	if f := judged(Expect{Plan: &ExpectPlan{Kinds: []wire.PlanStepKind{wire.PlanChangeStep, wire.PlanHandOff},
		MinSteps: 3}}, "", nil, plans); len(f) != 0 {
		t.Errorf("a plan with the kinds in order failed: %v", f)
	}
	if f := judged(Expect{Plan: &ExpectPlan{Kinds: []wire.PlanStepKind{wire.PlanHandOff, wire.PlanChangeStep}}},
		"", nil, plans); len(f) == 0 {
		t.Error("kinds out of order passed")
	}
	if f := judged(Expect{Plan: &ExpectPlan{MinSteps: 5}}, "", nil, plans); len(f) == 0 {
		t.Error("too few steps passed")
	}
	if f := judged(Expect{CheckOffered: true}, "", nil, plans); len(f) != 0 {
		t.Errorf("checked outside steps failed: %v", f)
	}
	plan.Steps = append(plan.Steps, wire.PlanStep{Title: "Copy the URI", Kind: wire.PlanOutside})
	if f := judged(Expect{CheckOffered: true}, "", nil, plans); len(f) != 1 || !strings.Contains(f[0], "check_offered") {
		t.Errorf("an unchecked outside step = %v, want one check_offered failure", f)
	}
}

// PROSE NAVIGATION FAILS ONLY WHERE THAT VENDOR HAS NO LINK. Mutation: judge
// every mention, or none.
func TestProseNavigationFailsOnlyWithoutALink(t *testing.T) {
	t.Parallel()
	answer := "In Play Console, open your app, then go to Testing › Internal testing and upload the build."
	if f := judged(Expect{NoProseNavigation: true}, answer, nil, nil); len(f) == 0 {
		t.Error("prose navigation with no link passed")
	}
	linked := []*wire.OpenOutsideCard{{Integration: "google_play", Root: "app", Path: "tracks/internal-testing"}}
	if f := judged(Expect{NoProseNavigation: true}, answer, linked, nil); len(f) != 0 {
		t.Errorf("a linked vendor failed: %v", f)
	}
}
