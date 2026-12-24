package modelpass

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/providers/llm"
)

// aRun is one run of the Advisor's model: what it is told, and the tools it is offered.
type aRun struct {
	told  string
	tools []llm.ToolDef
}

// The runs, by what [theRuns] calls them.
const (
	daily, deepRun, summing = "the daily pass", "an investigation", "a report's summary"
	bareLook, fullLook      = "a look with nothing more", "a look with everything"
)

// theRuns is every run of the Advisor's model, a look both with and without what only some have.
func theRuns(t *testing.T) map[string]aRun {
	t.Helper()
	pace := newPace(Deps{}, DefaultDeepBounds)
	look := func(d LookData) aRun {
		d.Findings, d.Reads = toLookInto(), seatReads{}
		s := newLookSurface(d, pace, duty.Keep{})
		return aRun{s.opening(t.Context(), DefaultDeepBounds)[0].Content, s.ToolDefs()}
	}
	deep := newDeepSurface(DeepData{Data: planted(t), Reads: seatReads{}}, pace, func(Progress) {}, func(Checkpoint) {})
	return map[string]aRun{
		daily:    {opening()[0].Content, (&surface{}).ToolDefs()},
		deepRun:  {deep.opening(DefaultDeepBounds, nil, 0)[0].Content, deep.ToolDefs()},
		summing:  {summarySystem, (&summarySurface{}).ToolDefs()},
		bareLook: look(LookData{}),
		fullLook: look(LookData{Docs: lookDocs{}, Source: &lookTree{}, Acts: &oneAct{}}),
	}
}

// A TEXT NAMES A TOOL ONLY TO A RUN OFFERED IT (ADR-0214), in the prompt and in each tool's own
// words: a model told of one it does not have spends rounds on it. Held by the names no
// sentence holds, those of more than one word. Mutations: tell an investigation of
// rule_findings, or every look of the documentation's search.
func TestARunIsToldOnlyOfToolsItHas(t *testing.T) {
	t.Parallel()
	runs := theRuns(t)
	var names []string
	for _, run := range runs {
		for _, tool := range run.tools {
			if strings.Contains(tool.Name, "_") && !slices.Contains(names, tool.Name) {
				names = append(names, tool.Name)
			}
		}
	}
	for name, run := range runs {
		tools, err := json.Marshal(run.tools)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range names {
			offered := slices.ContainsFunc(run.tools, func(d llm.ToolDef) bool { return d.Name == tool })
			if !offered && strings.Contains(run.told+string(tools), tool) {
				t.Errorf("%s is told of %s, which it does not have", name, tool)
			}
		}
	}
}
