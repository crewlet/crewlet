package engine

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/fleet"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/research"
)

// ResearchSearch searches the web for query through Ask Crewlet's search run
// of its own model ([buildSearchers]): the harness's web search and no other
// tool, handed the query alone. The results are the search tool's own, with
// the tokens the run spent.
//
// RECORDED AND CHARGED HERE, under the attribution the asking turn put on ctx
// ([auxspend.UseFrom]): its turn and its meter, charged at the instant the
// record names, so the search counts in the day its budget did. A search no
// turn attributed is refused before it runs: it would be spend nobody records.
func (e *Engine) ResearchSearch(ctx context.Context, query string) (research.Results, error) {
	query = strings.Join(strings.Fields(query), " ")
	if query == "" || utf8.RuneCountInString(query) > research.MaxQuery {
		return research.Results{}, research.ErrQuery
	}
	key, searcher := e.researchSearcher()
	if searcher == nil {
		return research.Results{}, research.ErrSearchOff
	}
	use, attributed := auxspend.UseFrom(ctx)
	if !attributed {
		return research.Results{}, fmt.Errorf("%w: %w: no turn asked it", research.ErrSearch,
			auxspend.ErrUnattributed)
	}
	if err := use.Validate(); err != nil {
		return research.Results{}, fmt.Errorf("%w: %w", research.ErrSearch, err)
	}
	hits, tokens, err := searcher.Search(ctx, query, e.recordedSearch(ctx, key, searcher, use))
	if err != nil {
		return research.Results{}, fmt.Errorf("%w: %w", research.ErrSearch, err)
	}
	out := research.Results{Query: query, Results: make([]research.Result, 0, len(hits)),
		Tokens: tokens}
	for _, h := range hits {
		out.Results = append(out.Results, research.Result{Title: h.Title, URL: h.URL})
	}
	return out, nil
}

// searchRun is an entry's search-only run as Ask Crewlet asks it: a
// [harness.Provider]'s, run through the provider that records and charges it.
type searchRun interface {
	llm.Provider
	Search(ctx context.Context, query string, through llm.Provider) ([]harness.SearchHit, int, error)
	SittingOut() error
}

// CanResearchSearch reports whether Ask Crewlet's model has a search run.
func (e *Engine) CanResearchSearch() bool {
	_, s := e.researchSearcher()
	return s != nil
}

// recordedSearch is searcher's run as the seam records and charges it: under
// use, filed as the person the request acts as, on the turn's meter
// (use.Budget), as [assistantModels.Model] records a call of the turn's.
func (e *Engine) recordedSearch(ctx context.Context, key string, searcher llm.Provider,
	use auxspend.Use) llm.Provider {

	person, _ := iam.From(ctx)
	seat := auxspend.Seat{Person: person.Seat}
	c := e.Company()
	if c != nil && c.Org != nil {
		if role := c.Org.SeatByHandle(person.Seat); role != nil {
			seat.PersonRole = role.Name
		}
	}
	var meter spendRecorder
	if use.Budget != nil {
		meter = use.Budget
	}
	return recordedProvider{inner: searcher, key: key, use: use, seat: seat, meter: meter,
		ledger: e.auxSpend, zone: basisOf(c, nil).zone, now: e.now, clock: e.budgetClock}
}

// researchSearcher is the search run of the entry Ask Crewlet runs on now:
// its model's, or, on an LLM fleet, its home's while it is not sitting out,
// else the first member in the walk with a search run that is not ([helperPick],
// read without taking), with its entry's key. Nil where none has one.
func (e *Engine) researchSearcher() (string, searchRun) {
	c := e.Company()
	if c == nil || c.Config == nil || len(c.Searchers) == 0 {
		return "", nil
	}
	ref, err := c.Config.AssistantModel()
	if err != nil {
		return "", nil
	}
	key := ref
	if fleetKey, onFleet := config.FleetOf(ref); onFleet {
		key = c.Models.Home(fleet.Job{Fleet: fleetKey, Subject: "assistant", Job: "assistant"})
		if s := c.Searchers[key]; s != nil && s.SittingOut() == nil {
			return key, s
		}
		run, err := helperPick(c, c.Helpers, "assistant.model", ref, "assistant", false)
		if err != nil {
			return "", nil
		}
		firstKey, first := "", searchRun(nil)
		for _, m := range run.members {
			s := c.Searchers[m.Key]
			if s == nil {
				continue
			}
			if s.SittingOut() == nil {
				return m.Key, s
			}
			if first == nil {
				firstKey, first = m.Key, s
			}
		}
		return firstKey, first
	}
	if s := c.Searchers[key]; s != nil {
		return key, s
	}
	return "", nil
}
