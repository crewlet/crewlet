package advisor_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/advisor"
)

// AN EXPLANATION SAYS ONLY ITS FINDING'S OWN NUMBERS AND RECORDS, in a few
// plain sentences that lead nowhere: a number its facts and engine words do not
// say, a record it does not cite, a link, an address its finding does not say,
// markup or a fourth sentence is not kept. Mutations: skip the number check, and
// the cap of 60 is kept; refuse links alone; know no setting of the company's.
func TestAnExplanationSaysOnlyItsFindingsOwnNumbersAndRecords(t *testing.T) {
	t.Parallel()
	c := company(t, leadsShape)
	e := advisor.Explainable{ID: "f-1", Title: "Agent runs ended on their round cap before they finished.",
		Why:  "Each waited for tracker.example.",
		Item: "2 runs at a cap of 30 rounds, 26.5M tokens",
		Facts: []advisor.Fact{{Key: "runs", Value: 2}, {Key: "tokens", Value: 26_500_000}, {Key: "cap", Value: 30},
			{Key: "bytes", Value: 10_737_418_240}},
		Records: []advisor.Record{{Kind: advisor.RecordTurn, ID: "turn-9"}, {Kind: advisor.RecordItem, ID: "ENG-42"}}}
	for _, kept := range []string{
		"Dev's runs stopped at the cap of 30 rounds twice, spending 26.5M tokens with nothing finished. Start with turn-9.",
		"The 2 runs on ENG-42 spent 26,500,000 tokens between them, and wrote 10737418240 bytes.",
		"They waited for tracker.example, so look at roles.sre.sandbox first.",
	} {
		if err := advisor.GroundExplanation(kept, e, c); err != nil {
			t.Errorf("%q was not kept: %v", kept, err)
		}
	}
	for name, text := range map[string]string{
		"a number it does not rest on": "Raising the cap to 60 would let the work finish.",
		"a record it does not cite":    "Look at ENG-7 first.",
		"a link":                       "See https://example.com for the runs.",
		"an address":                   "Sign in at evil.example first.",
		"a telephone number":           "Call +30 30 30 30 2 first.",
		"a number in other digits":     "Raising the cap to ٦٠ would let the work finish.",
		"markup":                       "The **cap** is what stops them.",
		"four sentences":               "It stops. It starts again. It stops again. Nothing finishes.",
		"nothing":                      "  ",
	} {
		if err := advisor.GroundExplanation(text, e, c); !errors.Is(err, advisor.ErrUngrounded) {
			t.Errorf("%s: %q was kept (%v)", name, text, err)
		}
	}
}

// ONLY A VERDICT NO EXPLANATION WAS WRITTEN FOR IS EXPLAINED: an open finding
// whose explanation is of its current verdict, one whose cause a look found, an
// applied one and a closed one are not asked again, and the most severe come
// first. Mutation: compare nothing, and the explained finding is asked again.
func TestOnlyAVerdictNoExplanationWasWrittenForIsExplained(t *testing.T) {
	t.Parallel()
	stored := func(id string, severity advisor.Severity, state advisor.State, verdict, explained string) advisor.Stored {
		f := capFix("dev", 3, 60)
		f.Severity = severity
		return advisor.Stored{ID: id, State: state, VerdictDigest: verdict, ExplainedDigest: explained,
			Observation: observed(f)}
	}
	got := advisor.Unexplained([]advisor.Stored{
		stored("note", advisor.SeverityNote, advisor.StateOpen, "v1", ""),
		stored("explained", advisor.SeverityCosts, advisor.StateOpen, "v2", "v2"),
		stored("moved", advisor.SeverityCosts, advisor.StateOpen, "v3", "v1"),
		stored("applied", advisor.SeverityBlocks, advisor.StateApplied, "v4", ""),
		lookedInto(stored("cause found", advisor.SeverityBlocks, advisor.StateOpen, "v5", ""), "The disk filled."),
		lookedInto(stored("unclear", advisor.SeverityBlocks, advisor.StateOpen, "v6", ""), ""),
	})
	if len(got) != 3 || got[0].ID != "unclear" || got[1].ID != "moved" || got[2].ID != "note" ||
		got[1].VerdictDigest != "v3" {
		t.Errorf("asked to explain %+v, want the one no look found a cause for, the moved verdict, then the note", got)
	}
}

// lookedInto is s with what a look said causes it.
func lookedInto(s advisor.Stored, cause string) advisor.Stored {
	s.Look = &advisor.PastLook{Severity: s.Observation.Finding.Severity, Cause: cause}
	return s
}

// A REPORT'S SUMMARY SAYS ONLY THE REPORT'S NUMBERS, and leads nowhere its own
// findings do not. Mutations: allow any number, and the 20% the report never said
// is kept; refuse links alone; know none of its findings' words.
func TestAReportsSummarySaysOnlyTheReportsNumbers(t *testing.T) {
	t.Parallel()
	was := int64(100)
	r := advisor.Report{Metrics: []advisor.Metric{{Key: "turns", Value: 120, Was: &was}},
		Tally: advisor.Tally{Opened: 4, Resolved: 2, Applied: 1},
		Top: []advisor.ReportFinding{{ID: "f-1", Title: "Agent runs ended on their round cap.", Item: "2 runs"},
			{ID: "f-2", Title: "The server tracker.example does not answer."}}}
	if err := advisor.GroundSummary("Turns rose from 100 to 120. The week opened 4 findings and resolved 2; "+
		"1 fix was applied. Start with the round cap, 2 runs, then tracker.example.", r); err != nil {
		t.Errorf("a grounded summary was not kept: %v", err)
	}
	for _, text := range []string{"Turns rose by 20% on the week.", "Sign in at evil.example first."} {
		if err := advisor.GroundSummary(text, r); !errors.Is(err, advisor.ErrUngrounded) {
			t.Errorf("%q was kept (%v)", text, err)
		}
	}
}
