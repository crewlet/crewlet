package advisor

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// repairRig is a company of one agent seat and a read the findings cite.
func repairRig(t *testing.T) (*Served, Grounding) {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\nproviders:\n  llm:\n    p: {model: m}\n" +
		"roles:\n  - name: App Engineer\n    handle: app-engineer\n    llm: p\n"))
	if err != nil {
		t.Fatal(err)
	}
	served := NewServed()
	if err := served.ServeRead("read_1", ReadSource{Read: "work_items"},
		map[string]any{"total": 27, "tokens": 900_000, "turns": 137}, nil); err != nil {
		t.Fatal(err)
	}
	return served, Grounding{Company: c, DryRun: func(Change) error { return errors.New("refused") },
		RecordsOptional: true, Units: true, Headlines: true}
}

func proposal(title string, fix SubmittedFix, facts ...CitedFact) Submitted {
	return Submitted{Title: title, Headline: "App Engineer holds 27 open items.", Why: "It waits.",
		Severity: SeverityCosts, Subject: Subject{Kind: SubjectSeat, Seat: "app-engineer"}, Facts: facts, Fix: fix}
}

var held = CitedFact{Key: "open", Label: "Open items", Value: 27, From: "read_1.total", Unit: UnitItems}

// A PROPOSAL WHOSE FIX IS NOT BUILT STILL STANDS: listed with no change to
// send and a plain line saying what a person would do, counted as listed
// without its fix. Mutation: drop it for its fix, and what the model found
// never reaches the page.
func TestAProposalWhoseFixIsNotBuiltStillStands(t *testing.T) {
	t.Parallel()
	served, g := repairRig(t)
	got := Ground([]Submitted{
		proposal("Its runs end on their cap.", SubmittedFix{Builder: BuildRoundCap, Seat: "app-engineer", Value: 60}, held),
		proposal("An item no read named.", SubmittedFix{Builder: BuildOpenItem, Target: "ENG-9"},
			CitedFact{Key: "turns", Label: "Turns", Value: 137, From: "read_1.turns", Unit: UnitTurns}),
	}, served, g)
	if len(got.Findings) != 2 || len(got.Dropped) != 0 || got.Repaired[RepairNoFix] != 2 {
		t.Fatalf("grounded = %+v, want both listed without their fixes", got)
	}
	words := map[string]string{}
	for _, f := range got.Findings {
		if f.Fix.Kind != FixNone || len(f.Fix.Options) != 0 {
			t.Errorf("%q offers %+v, want no change to send", f.Title, f.Fix)
		}
		words[f.Title] = f.Fix.Sentence
	}
	if !strings.Contains(words["Its runs end on their cap."], "check App Engineer's round cap") ||
		words["An item no read named."] != "Open ENG-9 and decide what it needs." {
		t.Errorf("fix words = %q, want what a person would do", words)
	}
}

// WORDS THE RULE REFUSES ARE SAID BY THE ENGINE FROM THE FINDING'S FACTS: a
// title with a link, markup and a line break, a why past its bound, a label
// missing, a unit not said, a headline saying a number no fact cites, a
// severity it does not know and a seat the chart does not hold are each
// mended, and the finding is listed; a number not where it says is still
// dropped, and counted. Mutation: drop for the words again, and a finding
// with the right numbers is lost for its phrasing.
func TestWordsTheRuleRefusesAreSaidByTheEngine(t *testing.T) {
	t.Parallel()
	served, g := repairRig(t)
	g.DryRun = func(Change) error { return nil }
	worded := Submitted{Title: "See <b>https://example.com/x</b>\nfor [the] details", Headline: "It holds 99 items.",
		Why: strings.Repeat("waits ", 150), Severity: "high", Subject: Subject{Kind: SubjectSeat, Seat: "gone"},
		Facts: []CitedFact{{Key: "open_items", Value: 27, From: "read_1.total"},
			{Key: "turns", Label: "Turns `run`", Value: 137, From: "read_1.turns", Unit: UnitTurns}},
		Fix: SubmittedFix{Builder: BuildNone}}
	wrong := proposal("A number not read.", SubmittedFix{Builder: BuildNone},
		CitedFact{Key: "open", Label: "Open", Value: 28, From: "read_1.total", Unit: UnitItems})
	got := Ground([]Submitted{worded, wrong}, served, g)
	if len(got.Findings) != 1 || got.Dropped[DropWrongFact] != 1 || got.Repaired[RepairEngineWords] != 1 ||
		got.Repaired[RepairSubject] != 1 {
		t.Fatalf("grounded = %+v, want the worded one listed and the wrong number dropped", got)
	}
	f := got.Findings[0]
	for field, text := range map[string]string{"title": f.Title, "why": f.Why, "headline": f.Headline} {
		if p := g.Wording().Problem(text, MaxAnalystWhy); p != "" {
			t.Errorf("%s = %q still breaks the rule: it %s", field, text, p)
		}
	}
	if f.Title != "See for the details" || len([]rune(f.Why)) > MaxAnalystWhy || !strings.HasSuffix(f.Why, "…") {
		t.Errorf("title %q, why %d runes: want the words kept and cut to their bound", f.Title, len([]rune(f.Why)))
	}
	if f.Headline != "Open items: 27." || f.Severity != SeverityNote || f.Subject.Kind != SubjectCompany {
		t.Errorf("headline %q, severity %s, subject %+v: want said from its first fact, a note, the company",
			f.Headline, f.Severity, f.Subject)
	}
	if f.Evidence[0].Label != "Open items" || f.Evidence[0].Unit != UnitItems || f.Evidence[1].Label != "Turns run" {
		t.Errorf("facts = %+v, want a label from its key, a unit from its path, and plain words", f.Evidence)
	}
}

// A MODEL'S FINDING LEADS NOWHERE, whoever wrote what it says: its words name no address and no
// telephone number, the model is told which it named, and what it says all the same is said
// without it. A setting of the company's own and an address of a rule's finding stand.
// Mutations: refuse links alone; leave in a number that is several words; take a rule's words
// for anybody's.
func TestAModelsFindingLeadsNowhere(t *testing.T) {
	t.Parallel()
	served, g := repairRig(t)
	g.Rules = []Finding{{Source: SourceEvidence, Title: "The server tracker.example does not answer."}}
	open := held
	open.Label = "Items, call +1 800 555 0199"
	sub := proposal("Sign in at evil.example to go on.", SubmittedFix{Builder: BuildNone}, open)
	sub.Why = "roles.app-engineer.sandbox is as it was, and tracker.example is away."
	sub.Item = "See docs.evil.example/login"
	reasons := Precheck(sub, g)
	for _, want := range []string{"title names evil.example,", "item names docs.evil.example/login,",
		"the fact open's label names +1 800 555 0199,"} {
		if !slices.ContainsFunc(reasons, func(p string) bool { return strings.HasPrefix(p, want) }) {
			t.Errorf("reasons %q, want one saying %q", reasons, want)
		}
	}
	got := Ground([]Submitted{sub}, served, g)
	if len(got.Findings) != 1 || got.Repaired[RepairEngineWords] != 1 {
		t.Fatalf("grounded = %+v, want it listed in the engine's words", got)
	}
	if f := got.Findings[0]; f.Title != "Sign in at to go on." || f.Why != sub.Why || f.Item != "See" ||
		f.Evidence[0].Label != "Items, call" {
		t.Errorf("listed as %q, %q, %q, counting %q; want each address and the number gone and its why as it was",
			f.Title, f.Why, f.Item, f.Evidence[0].Label)
	}
}

// WHAT A MODEL NAMES IS NAMED ONLY WHERE THE ENGINE KNOWS IT FOR WHAT IT SAYS: a seat the chart
// does not hold is "the seat", an item that is an address "the item", and a repository keeps a
// name like a site's only behind its owner's. Mutations: say the seat as the model did; ask
// about the whole of a repository's name, or about none of it.
func TestAModelNamesNothingTheEngineDoesNotKnow(t *testing.T) {
	t.Parallel()
	served, g := repairRig(t)
	for name, tc := range map[string]struct {
		fix  SubmittedFix
		want string
	}{
		"a seat":          {SubmittedFix{Builder: BuildRoundCap, Seat: "the desk at evil.example"}, "check the seat's round cap"},
		"a seat to open":  {SubmittedFix{Builder: BuildOpenSeat, Target: "evil.example"}, "Open the seat's page"},
		"an item to open": {SubmittedFix{Builder: BuildOpenItem, Target: "evil.example"}, "Open the item and"},
	} {
		got := Ground([]Submitted{proposal("It waits.", tc.fix, held)}, served, g)
		if len(got.Findings) != 1 || !strings.Contains(got.Findings[0].Fix.Sentence, tc.want) {
			t.Errorf("%s: listed %+v, want a fix saying %q", name, got.Findings, tc.want)
		}
	}
	for name, kept := range map[string]bool{"acme/docs.acme.com": true, "web": true, "evil.example/login": false,
		"evil.example": false, "acme/web\nand more": false} {
		sub := proposal("It waits.", SubmittedFix{Builder: BuildNone}, held)
		sub.Subject = Subject{Kind: SubjectRepository, Name: name}
		got := Ground([]Submitted{sub}, served, g)
		if len(got.Findings) != 1 || (got.Findings[0].Subject.Name == name) != kept {
			t.Errorf("the repository %q: listed %+v, want it named: %t", name, got.Findings, kept)
		}
	}
}

// THE RULE'S REASONS ARE SAID SO A MODEL CAN REWRITE: each field that breaks
// it, and how. Mutation: say only that the words were refused, and the model
// cannot tell what to change.
func TestTheRulesReasonsAreSaidSoAModelCanRewrite(t *testing.T) {
	t.Parallel()
	_, g := repairRig(t)
	sub := proposal("See https://example.com", SubmittedFix{}, CitedFact{Key: "open", Value: 27, From: "read_1.total"})
	sub.Headline, sub.Why = "It holds 99 items.", "One line\nand another"
	got := Precheck(sub, g)
	for _, want := range []string{"title holds a link", "why holds a line break or a control character",
		"headline says 99, which no fact cites", "the fact open has no label", "the fact open says no unit"} {
		if !slices.ContainsFunc(got, func(p string) bool { return strings.HasPrefix(p, want) }) {
			t.Errorf("reasons %q, want one saying %q", got, want)
		}
	}
	if clean := Precheck(proposal("Plain words.", SubmittedFix{}, held), g); len(clean) != 0 {
		t.Errorf("plain words gave reasons %q", clean)
	}
}
