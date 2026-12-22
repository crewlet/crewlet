package runner

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/runstep"
)

// marked is the two steps the marks below are of.
var marked = []runstep.Step{
	{Tool: "Bash", Call: "gh pr create", Made: 1, Failed: 1, At: 4, Of: 9, First: "exit code 127"},
	{Tool: "Bash", Call: "make test", Made: 1, Failed: 1, At: 6, Of: 9, First: "exit code 2"},
}

// ONE MARK A STEP, THE LAST A REVIEW GAVE OF IT, IN THE LIST'S ORDER, whatever
// order they came in; and what the call's check takes is what is read, so a step
// numbered in a string is that step. Each one left out is said for the log.
//
// Mutations, each red: keep a step's first mark; keep them in the order given;
// read a step's number by its JSON type; say nothing of one left out.
func TestAReviewsMarksAreOneAStepInTheListsOrder(t *testing.T) {
	t.Parallel()
	r, err := decodeReview(args(t, `{"decision":"done","marks":[
		{"step":2,"cause":"agent","why":"it ran the wrong target"},
		{"step":"1","cause":"setup","why":"gh is not in the box"},
		{"step":7,"cause":"setup","why":"no such step"},
		{"step":2,"cause":"crewlet","why":"the checkout was stale"}]}`))
	if err != nil {
		t.Fatalf("decodeReview: %v", err)
	}
	marks, dropped := readMarks(r.Marks, marked)
	want := []runstep.Mark{
		{Step: marked[0], Cause: runstep.CauseSetup, Why: "gh is not in the box"},
		{Step: marked[1], Cause: runstep.CauseCrewlet, Why: "the checkout was stale"},
	}
	if !slices.Equal(marks, want) {
		t.Errorf("the marks read are %+v\nwant %+v", marks, want)
	}
	if !slices.Equal(dropped, []string{"mark 3: its step is none of the 2 the review was shown"}) {
		t.Errorf("the marks left out are said to be %q", dropped)
	}
	if marks, dropped := readMarks(nil, marked); marks != nil || dropped != nil {
		t.Errorf("a review that marked nothing reads as %+v, %q left out", marks, dropped)
	}
}

// listed is the schema a review's reviewer is handed of its marks.
func listed(t *testing.T) map[string]any {
	t.Helper()
	props, _ := reviewSchema["properties"].(map[string]any)
	marks, ok := props[marksArg].(map[string]any)
	if !ok {
		t.Fatalf("the review's schema declares no %s", marksArg)
	}
	return marks
}

// NOTHING THE SCHEMA SAYS OF A MARK IS A REASON TO REFUSE ONE: it names the parts
// and their types. Most harnesses hold a call to its schema before the engine
// sees it and answer the model themselves, so a cause held to a list there, or a
// part required, would spend one of a review's few requests on a mark (ADR-2982).
//
// Mutations, each red: hold a mark's cause to an enum; require a part of it.
func TestTheSchemaOfAMarkAsksForNothing(t *testing.T) {
	t.Parallel()
	var walk func(at string, schema map[string]any)
	walk = func(at string, schema map[string]any) {
		for word, said := range schema {
			switch word {
			case "type", "description":
			case "items":
				entry, _ := said.(map[string]any)
				walk(at+"[]", entry)
			case "properties":
				parts, _ := said.(map[string]any)
				for name, part := range parts {
					entry, _ := part.(map[string]any)
					walk(at+"."+name, entry)
				}
			default:
				t.Errorf("the schema of %s says %s: %v, which a harness may refuse a review by", at, word, said)
			}
		}
	}
	walk(marksArg, listed(t))
}

// THE MARK THE SCHEMA ASKS FOR IS THE ONE THAT IS READ: every part it declares
// is kept, and every cause there is, it says what it means.
//
// Mutations, each red: add a part to the schema that nothing reads; leave a
// cause out of its words.
func TestAMarkShapedByTheSchemaIsReadWhole(t *testing.T) {
	t.Parallel()
	entry, _ := listed(t)["items"].(map[string]any)
	props, _ := entry["properties"].(map[string]any)
	cause, _ := props["cause"].(map[string]any)
	words, _ := cause["description"].(string)
	for _, cause := range runstep.Causes {
		if !strings.Contains(words, " "+string(cause)+": ") {
			t.Errorf("the schema doesn't say what the cause %s means: %s", cause, words)
		}
		sent := map[string]any{"step": 1.0, "cause": string(cause), "why": "because"}
		for name := range props {
			if _, ok := sent[name]; !ok {
				t.Errorf("the schema declares %s, which no mark keeps", name)
			}
		}
		marks, dropped := readMarks([]any{sent}, marked)
		want := []runstep.Mark{{Step: marked[0], Cause: cause, Why: "because"}}
		if !slices.Equal(marks, want) || len(dropped) != 0 {
			t.Errorf("a mark shaped by the schema reads as %+v, %q left out; want %+v", marks, dropped, want)
		}
	}
}
