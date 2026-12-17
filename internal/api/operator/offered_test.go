package operator_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/toolname/toolnametest"
)

// AN ASSISTANT IS TOLD OF ANOTHER TOOL ONLY WHERE ITS CATALOGUE OFFERS IT
// (ADR-0214): each description is listed among the catalogue's names, and each
// call carries them, so the page comment tool tells a Worklet company's
// assistant to ask on a work item, a missing page's refusal points to the
// knowledge search where the company has one, and no description or schema
// names a declared tool (toolnametest.Names) the catalogue does not list, to a
// company without Worklet or a node serving the reads alone.
//
// Mutations: list each tool's plain Description, or put no offer on a call, and
// the Worklet assistant is not told of the comment tool or the search; name a
// tool whatever the offer, and an assistant whose catalogue lacks it is told.
func TestAnAssistantIsToldOfAnotherToolOnlyWhereItsCatalogueOffersIt(t *testing.T) {
	t.Parallel()
	pages := builtin.PageDeps{Reader: stubPageReader{}, Writer: stubPageWriter{}}
	followUps := builtin.FollowUpCancelDeps{Canceller: stubCanceller{}, Actor: builtin.PrincipalActor}
	search := struct{ builtin.KnowledgeSearcher }{}
	builds := map[string]struct {
		halves   operator.Halves
		comments bool
		searches bool
	}{
		"Worklet": {operator.Halves{Work: builtin.WorkDeps{Reader: stubWorkReader{}, Writer: stubWorkWriter,
			Merges: stubWorkMerger}, Pages: pages, FollowUps: followUps, Knowledge: search}, true, true},
		"no Worklet": {operator.Halves{Pages: pages, FollowUps: followUps}, false, false},
		"the reads alone": {operator.Halves{Work: builtin.WorkDeps{Reader: stubWorkReader{}},
			Pages: builtin.PageDeps{Reader: stubPageReader{}}, Knowledge: search}, false, true},
	}
	listings := map[string][]*mcp.Tool{}
	universe := toolnametest.Names(t)
	for name, c := range builds {
		s := newSurface(t, operator.Options{Halves: fixed(c.halves), Org: nowhereChart})
		sess := dialOperator(t, s, machine("token:ops-bot", iam.Apps...))
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		listed, err := sess.ListTools(ctx, nil)
		if err != nil {
			cancel()
			t.Fatalf("%s: list tools: %v", name, err)
		}
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: builtin.GetPageTool,
			Arguments: map[string]any{"page": "ENG/Nobody Wrote This"}})
		cancel()
		if err != nil || !res.IsError {
			t.Fatalf("%s: the premise: a page nobody wrote was answered %v (%v), want it refused", name, res, err)
		}
		if said := textOf(res); strings.Contains(said, builtin.SearchKnowledgeTool) != c.searches {
			t.Errorf("%s: the refusal names %s: %v, want %v: %q", name, builtin.SearchKnowledgeTool, !c.searches,
				c.searches, said)
		}
		listings[name] = listed.Tools
		for _, tool := range listed.Tools {
			universe = append(universe, tool.Name)
		}
		if searches := slices.ContainsFunc(listed.Tools, func(tool *mcp.Tool) bool {
			return tool.Name == builtin.SearchKnowledgeTool
		}); searches != c.searches {
			t.Fatalf("the premise: %s's assistant is offered %s: %v", name, builtin.SearchKnowledgeTool, searches)
		}
	}
	for name, c := range builds {
		described, names := map[string]string{}, []string{}
		for _, tool := range listings[name] {
			schema, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			described[tool.Name], names = tool.Description+"\n"+string(schema), append(names, tool.Name)
		}
		if _, ok := described[builtin.CommentOnPageTool]; !ok && c.halves.Pages.Writer != nil {
			t.Fatalf("%s: the assistant is not offered %s", name, builtin.CommentOnPageTool)
		}
		if c.comments && !strings.Contains(described[builtin.CommentOnPageTool], builtin.CommentOnWorkTool) {
			t.Errorf("%s: %s reads %q", name, builtin.CommentOnPageTool, described[builtin.CommentOnPageTool])
		}
		for tool, said := range described {
			for _, word := range strings.FieldsFunc(said, func(r rune) bool {
				return r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9')
			}) {
				if word != tool && slices.Contains(universe, word) && !slices.Contains(names, word) {
					t.Errorf("%s: %s names %s, which the assistant is not offered", name, tool, word)
				}
			}
		}
	}
}

// stubCanceller is a follow-up canceller a listing never calls.
type stubCanceller struct{ builtin.FollowUpCanceller }
