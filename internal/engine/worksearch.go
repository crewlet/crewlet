package engine

import (
	"context"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/worklet"
)

// Ranking work items over the node's own index. The lexical index covers pages
// and work items together ([search.LexicalSource]) and the corpus is a filter
// on the fan-out, so this is the knowledge search's scan with `task` for
// `page`, and the two rankings cannot drift.

// itemRanker is [worklet.Ranker] over this node's index and fan-out.
type itemRanker struct {
	fan   *search.FanOut
	index *search.Indexer
}

// Candidates implements [worklet.Ranker]: the work items the index ranks for
// the query, best first, each with what it says around the query's words, and
// what the ranking covered.
//
// PARTIAL IS NOT REFUSED, as in the knowledge search: an answer over part of
// the corpus beats none. The coverage rides in the answer to the surface that
// asked, where a person or a seat can act on it.
func (r itemRanker) Candidates(ctx context.Context, q worklet.SearchQuery) (worklet.RankedCandidates, error) {
	if r.fan == nil || r.index == nil || strings.TrimSpace(q.Text) == "" {
		return worklet.RankedCandidates{Coverage: knowledge.Coverage{Nodes: []knowledge.NodeCoverage{}}}, nil
	}
	answer, err := r.fan.Search(ctx, search.FanQuery{
		Text:    q.Text,
		Sources: []string{string(search.SourceTask)},
	})
	if err != nil {
		return worklet.RankedCandidates{}, err
	}
	hits, err := r.index.Hydrate(ctx, answer.Keys, q.Text, q.Limit, nil)
	if err != nil {
		return worklet.RankedCandidates{}, err
	}
	out := worklet.RankedCandidates{Docs: make([]worklet.RankedDoc, 0, len(hits)), Coverage: answer.Coverage()}
	for _, hit := range hits {
		out.Docs = append(out.Docs, worklet.RankedDoc{ID: hit.ID, Snippet: hit.Snippet})
	}
	return out, nil
}

// Building implements [worklet.Ranker], for the work items alone: they are all
// that it ranks, and the pages' first lap may come after theirs, where the
// company turned Doclet on later.
func (r itemRanker) Building(_ context.Context) bool {
	return r.index != nil && !r.index.ReadyFor(string(search.SourceTask))
}

// WorkSearcher is the ranked item search as people's surfaces take it (the
// operator's MCP endpoint, the API); an agent's tools take the router's own
// ([Engine.workDeps]). It answers through the router on every node, so a node
// holding no data asks one that does, over the same fleet-wide index.
//
// IT ANSWERS AN UNTYPED NIL, not an interface holding a nil [worklet.Searcher]:
// a `deps.Search != nil` gate handed the latter registers a tool that can only
// fail. And ONLY WHERE THE COMPANY RUNS WORKLET: every data node ranks items, so
// under a vendor's tracker a searcher finds nothing or what the company left
// behind, and reads as an answer. [OperatorNative] decides that
// once for every operator read seam.
func WorkSearcher(e *Engine) builtin.WorkSearcher {
	if reads := OperatorNative(e); reads.Search {
		return e.router.Work()
	}
	return nil
}
