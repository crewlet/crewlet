package builtin

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// Finding a work item by what it SAYS, descriptions included, which the
// board's `text` (a substring of key or title) cannot see.
//
// Not folded into `list_work_items`: a board narrows a list in its own order,
// while this ranks and its answer IS the order, so `sort` would mean two things
// and a keyset cursor cannot page a ranking. Not `search_knowledge` either:
// that seam has Confluence behind it, which has no work items
// (worklet/search.go).

// WorkSearcher ranks work items by text, declared by the consumer.
//
// Nil with no index (a company on Jira, or an index not wired), and the tool is
// then omitted rather than refusing, on [Register]'s rule.
type WorkSearcher interface {
	Search(ctx context.Context, q worklet.SearchQuery) (worklet.SearchAnswer, error)
}

// ---- search_work_items --------------------------------------------------- //

type searchWorkItems struct{ deps WorkDeps }

var (
	_ tools.SeatCallable   = (*searchWorkItems)(nil)
	_ tools.DescribedAmong = (*searchWorkItems)(nil)
)

func (t *searchWorkItems) Name() string { return worklet.SearchWorkItemsTool }

// Description is [searchWorkItems.DescriptionAmong] for a reader offered
// nothing beside it.
func (t *searchWorkItems) Description() string { return t.DescriptionAmong(nil) }

// DescriptionAmong is the tool for a reader offered the tools named in offered:
// the board's filter and the read of one item named where the reader holds
// each (ADR-0214).
func (t *searchWorkItems) DescriptionAmong(offered []string) string {
	return "Find work items by what they SAY — ranked over every item's title " +
		"and description, not a substring match. Use this when you remember " +
		"what a piece of work was about but not which item it is: \"the " +
		"retry backoff on the payment client\"." + ifOffered(offered, ListWorkItemsTool, " "+ListWorkItemsTool+
		" is the other half — it filters a board by assignee, status, project and the rest, "+
		"and its `text` only matches a key or a title.") + " Exactly one task key in `text` answers that " +
		"task first" + ifOffered(offered, GetWorkItemTool, ", but "+GetWorkItemTool+" reads a key you already "+
		"hold whole") + "."
}

func (t *searchWorkItems) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"text": map[string]any{
				"type": "string",
				"description": fmt.Sprintf("What the work is about, in plain words "+
					"— at most %d bytes. Not a query language. An item is found by its "+
					"words, in any of their forms, so where these find nothing, try "+
					"others for the same thing.", knowledge.MaxQueryBytes),
			},
			"limit": map[string]any{
				"type": "integer",
				"description": fmt.Sprintf("How many to return, 1..%d (default %d).",
					worklet.MaxSearchLimit, worklet.SearchLimit),
			},
		},
		"required": []any{"text"},
	}
}

func (t *searchWorkItems) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *searchWorkItems) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	actor, err := t.deps.actor(ctx, turn)
	if err != nil {
		//nolint:nilerr // A tool failure is a RESULT the caller reads.
		return unattributed(worklet.SearchWorkItemsTool, err), nil
	}
	if t.deps.Search == nil {
		return unconfigured(worklet.SearchWorkItemsTool), nil
	}
	text := strings.TrimSpace(argString(args, "text"))
	if text == "" {
		return failed(SearchWorkItemsTool + " needs `text` — what the work is " +
			"about, in plain words."), nil
	}
	if knowledge.CheckQuery(text) != nil {
		// Refused, not cut, at [knowledge.MaxQueryBytes]: the search behind
		// refuses it as an error a model reads as the tracker failing, and
		// this says what to send instead.
		//nolint:nilerr // A tool failure is a RESULT the caller reads.
		return failed(fmt.Sprintf(SearchWorkItemsTool+"' `text` is %d bytes and takes at "+
			"most %d — say what the work is about in a phrase, not the task or a "+
			"pasted thread.", len(text), knowledge.MaxQueryBytes)), nil
	}
	answer, err := t.deps.Search.Search(ctx, worklet.SearchQuery{
		Text: text, Limit: argInt(args, "limit", 0),
	})
	switch {
	case errors.Is(err, worklet.ErrIndexBuilding):
		// Not an empty answer: a model acts on "there is nothing" by
		// filing a duplicate, and a node still building cannot say yet.
		return refusedBy(tools.RefusalUnavailable, waits(), "This node is still building "+
			"its search index, so it cannot answer that yet — it says nothing "+
			"about whether the work exists. Try again shortly, or narrow it "+
			"with "+ListWorkItemsTool+"."), nil
	case err != nil:
		return readFailure(ctx, worklet.SearchWorkItemsTool, err), nil
	}
	hits := answer.Hits
	if hits == nil {
		hits = []worklet.Ranked{}
	}
	out := map[string]any{"query": text, "matches": hits, "count": len(hits)}
	// Said, because a ranking over part of the corpus, or none of it, reads
	// exactly like one over all of it.
	switch coverage := answer.Coverage; {
	case !coverage.Searched():
		out["partial"] = "none of the company's work could be searched just " +
			"now, so this says nothing about whether an item exists — try " +
			"again shortly"
	case !coverage.Complete:
		out["partial"] = "this search covered only part of the company's " +
			"work — some of the fleet did not answer in time — so an item " +
			"not listed here may still exist"
	}
	// Each snippet is fenced as the description it was cut from, as
	// get_work_item fences it (ADR-0040). The index keeps no author and only
	// company principals write here, so it is a colleague's text with nobody
	// named ([provenance.TrustForPartial]).
	read := newForeignRead(turn, actor.Handle)
	for i, hit := range hits {
		read.fence(fieldPath{}.key("matches").index(i).key("snippet"),
			provenance.SourceWorkDescription, nil, true, hit.Snippet)
	}
	// Every title is a name nobody is recorded as writing.
	if len(hits) > 0 {
		namesBy(read)
	}
	return read.answer(ctx, worklet.SearchWorkItemsTool, out, "Ask for fewer with `limit`.")
}
