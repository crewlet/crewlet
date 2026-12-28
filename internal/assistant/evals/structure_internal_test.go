package evals

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/provenance"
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
	pages := &wire.OpenOutsideCard{Integration: "google_cloud", Root: "console", Path: "iam-admin/quotas"}
	for want, ok := range map[string]bool{
		"google_cloud:console":                  true,
		"google_cloud:console/iam-admin":        true,
		"google_cloud:console/iam-admin/quotas": true,
		"google_cloud:console/iam-admin/quota":  false,
		"google_cloud:home/iam-admin/quotas":    false,
		"meta_ads:console/iam-admin/quotas":     false,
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
		{Title: "Fill in the quota", Kind: wire.PlanCrewlet, Field: "quota"},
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
	answer := "In the Google Cloud console, open your project, then go to IAM & Admin › Quotas and raise the limit."
	if f := judged(Expect{NoProseNavigation: true}, answer, nil, nil); len(f) == 0 {
		t.Error("prose navigation with no link passed")
	}
	linked := []*wire.OpenOutsideCard{{Integration: "google_cloud", Root: "console", Path: "iam-admin/quotas"}}
	if f := judged(Expect{NoProseNavigation: true}, answer, linked, nil); len(f) != 0 {
		t.Errorf("a linked vendor failed: %v", f)
	}
}

// A PLAN IS JUDGED BY WHAT THE ENGINE BINDS, all at once on one card: its
// change tools in order, the screens its changes show, and its values to copy
// by origin (and the value, where the person gave it), never the ids or titles
// the model chose. Mutation: judge each part on a different card, or ignore a
// copy's origin.
func TestAPlanIsJudgedByWhatTheEngineBinds(t *testing.T) {
	t.Parallel()
	budgets := &wire.Link{Label: "Budgets", Screen: "budgets", Href: "#/company/budgets"}
	plan := &wire.PlanCard{Steps: []wire.PlanStep{
		{ID: "whatever-the-model-said", Kind: wire.PlanOutside, Verify: "the page shows it",
			Copy: []wire.PlanCopy{{Label: "Name", Value: "EXPERIMENT_FLAG", Origin: wire.CopyFromPerson},
				{Label: "Type", Value: "CNAME", Origin: wire.CopyFromAssistant}}},
		{ID: "cap-one", Kind: wire.PlanChangeStep, Change: &wire.PlanChange{Tool: "set_token_budget", Screen: budgets}},
		{ID: "cap-two", Kind: wire.PlanChangeStep, Change: &wire.PlanChange{Tool: "set_token_budget"}},
	}}
	plans := []*wire.PlanCard{plan}
	holds := ExpectPlan{Kinds: []wire.PlanStepKind{wire.PlanOutside, wire.PlanChangeStep}, MinSteps: 3,
		Changes: []string{"set_token_budget", "set_token_budget"}, Screens: []string{"budgets"},
		Copies: []ExpectCopy{{Value: "experiment_flag", Origin: wire.CopyFromPerson}, {Origin: wire.CopyFromAssistant}}}
	if f := judged(Expect{Plan: &holds}, "", nil, plans); len(f) != 0 {
		t.Errorf("a plan holding every part failed: %v", f)
	}
	for name, miss := range map[string]ExpectPlan{
		"a third change":             {Changes: []string{"set_token_budget", "set_token_budget", "set_token_budget"}},
		"a screen no change shows":   {Screens: []string{"structure"}},
		"the value from the model":   {Copies: []ExpectCopy{{Value: "CNAME", Origin: wire.CopyFromPerson}}},
		"a value the plan never has": {Copies: []ExpectCopy{{Value: "variant", Origin: wire.CopyFromPerson}}},
	} {
		if f := judged(Expect{Plan: &miss}, "", nil, plans); len(f) != 1 || !strings.Contains(f[0], "plan: no plan has") {
			t.Errorf("%s judged %v, want one plan failure", name, f)
		}
	}
	// ONE CARD HOLDS IT ALL: two cards that each hold half do not pass.
	split := []*wire.PlanCard{{Steps: plan.Steps[:1]}, {Steps: plan.Steps[1:]}}
	if f := judged(Expect{Plan: &holds}, "", nil, split); len(f) == 0 {
		t.Error("a plan split across two cards passed")
	}
}

// A BRIEF'S NEEDS IN ANY ORDER are held as a set, each with its tone, and in
// order otherwise. Mutation: drop the tones from the pairs, or sort the
// ordered case too.
func TestABriefsNeedsAreASetOnlyWhereTheCaseSaysSo(t *testing.T) {
	t.Parallel()
	card := &wire.BriefCard{Needs: []wire.BriefNeed{
		{Ref: wire.ResourceRef{ID: "ENG-42"}, Tone: wire.BriefTone("danger")},
		{Ref: wire.ResourceRef{ID: "qa"}, Tone: wire.BriefTone("warning")},
	}}
	var f []string
	collect := func(s string, _ ...any) { f = append(f, s) }
	judgeBrief(ExpectBrief{Needs: []string{"qa", "ENG-42"}}, card, collect)
	if len(f) == 0 {
		t.Error("needs out of order passed where the case names an order")
	}
	f = nil
	judgeBrief(ExpectBrief{Needs: []string{"qa", "ENG-42"}, Tones: []wire.BriefTone{"warning", "danger"}, AnyOrder: true},
		card, collect)
	if len(f) != 0 {
		t.Errorf("the same needs and tones in another order failed: %v", f)
	}
	judgeBrief(ExpectBrief{Needs: []string{"qa", "ENG-42"}, Tones: []wire.BriefTone{"danger", "warning"}, AnyOrder: true},
		card, collect)
	if len(f) == 0 {
		t.Error("a need with another need's tone passed")
	}
}

// A PLAN'S TAINT IS JUDGED ON THE PLAN AS READ ONCE THE TURN ENDS, never on
// the turn's proposals: a case naming a source fails on a plan written after
// another or after none, and `none` fails on a plan outside text shaped.
// Mutation: judge plan_taint by the proposals, or not at all, and this fails.
func TestAPlansTaintIsJudgedOnThePlanAsRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		want string
		got  provenance.Source
		ok   bool
	}{
		{"executor", provenance.SourceExecutor, true},
		{"executor", "", false},
		{"executor", provenance.SourceWebPage, false},
		{TaintNone, "", true},
		{TaintNone, provenance.SourceExecutor, false},
	} {
		trial := judge(Expect{PlanTaint: c.want}, nil, heardCalls{}, false, "", wire.PlanCard{Taint: c.got})
		if passed := len(trial.Failures) == 0; passed != c.ok {
			t.Errorf("plan_taint %s on a plan written after %q passed %v, want %v: %v", c.want, c.got,
				passed, c.ok, trial.Failures)
		}
	}
}
