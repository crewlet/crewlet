// Two readers that were written, tested, and asked by nothing.
//
// Each of these has existed for as long as the subsystem behind it: the item
// search a seat calls with `search_work_items`, and the per-recipient routing
// the tracker's applier records.
// Both are read by the engine itself and reach no screen, which is the
// quietest way for a feature to be absent — it is not missing, it is
// merely unaddressable.

package queries

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/worklet"
)

// WorkSearcher is the ranked item search, as this surface needs it.
//
// Consumer-defined like every other seam here, and the READ half only: the
// index is this node's own and the rows are the fleet's, which the searcher
// already reconciles.
type WorkSearcher interface {
	Search(ctx context.Context, q worklet.SearchQuery) (worklet.SearchAnswer, error)
}

// DefaultSearchLimit is what a caller that names none gets.
//
// TWENTY-FIVE, against a seat's own [worklet.SearchLimit] of 20 and under the
// reader's [worklet.MaxSearchLimit] ceiling of 50, so it is a real default
// rather than a second spelling of either. The two callers want different
// numbers: a tool's answer is read into a PROMPT, where every row costs
// context the turn could spend on the work, and a screen's is SCANNED, where a
// reader flicks past a row in a fraction of a second and the cost of one more
// is a pixel. Twenty-five is about two screenfuls at `--row-h`, which is where
// a reader stops scanning and re-types the query instead — past that the rows
// are paid for and never read.
const DefaultSearchLimit = 25

// workSearch ranks the company's work against plain text.
//
// THE REFUSAL THAT IS NOT A FAILURE: an index still catching up answers
// `building` rather than an error, because nothing is wrong — this node joined
// recently and the company's work is simply not all searchable from here yet.
// Reported as an empty result with a reason, exactly as `knowledge` reports
// its own unavailable states, so a screen says "try again in a moment"
// instead of "nothing matches" — which a reader acts on by filing a duplicate.
//
// THE SAME `coverage` AS `knowledge`, so a screen says the same thing about
// both searches.
func (s Sources) workSearch(ctx context.Context, p Params) (any, error) {
	text := strings.TrimSpace(p.String("q"))
	if err := searchTextRefusal(text); err != nil {
		return nil, err
	}
	answer, err := s.WorkSearch.Search(ctx, worklet.SearchQuery{
		Text: text, Limit: p.Int("limit", DefaultSearchLimit),
	})
	switch {
	case errors.Is(err, worklet.ErrIndexBuilding):
		return map[string]any{
			"hits":      []worklet.Ranked{},
			"available": false,
			"reason":    "building",
			"note": "this node joined recently and is still indexing the company's work, " +
				"so items that exist are simply not findable from here yet",
			"coverage": covered(knowledge.Coverage{}),
		}, nil
	case err != nil:
		return nil, err
	}
	hits := answer.Hits
	if hits == nil {
		// An EMPTY SLICE, never null: a client that renders `hits.length`
		// on the answer should not have to guard the field as well.
		hits = []worklet.Ranked{}
	}
	return map[string]any{"hits": hits, "available": true, "coverage": covered(answer.Coverage)}, nil
}

// workRouting answers who one change woke, and under which reason.
//
// THE FACT NO OTHER TRACKER RECORDS. Every tracker can tell you that somebody
// was notified; this one records, per change and per recipient, the ONE reason
// of eighteen it reached them under, whether it ASKS something of them, and
// whether they were reached only because nobody better was found. The applier
// has written exactly that set since the domain landed and its only trace on
// any surface was a boolean — `work_activity.notified` — saying that somebody,
// somewhere, was told.
func (s Sources) workRouting(ctx context.Context, p Params) (any, error) {
	record := strings.TrimSpace(p.String("record_id"))
	if record == "" {
		return nil, badParams("record_id", "", nil)
	}
	fresh, err := Freshness(p)
	if err != nil {
		return nil, err
	}
	answer, err := s.Work.Routing(ctx, worklet.RoutingQuery{
		RecordID: record,
		// THE HORIZON THIS COMPANY IS ACTUALLY RUNNING, read per call
		// from the current epoch — which is the whole reason the
		// reader takes it rather than holding it. An absent recipient
		// set is dated against it: older than the horizon and its
		// absence is not evidence, newer and it is.
		Retention: s.inboxRetention(),
		Level:     fresh.Level,
		MaxLag:    fresh.MaxLag,
		MaxLagSeq: fresh.MaxLagSeq,
		Floors:    fresh.Floors,
	}, s.trackerNow())
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// inboxRetention is the company's own inbox horizon, or zero when this process
// cannot say.
//
// ZERO IS "I DO NOT KNOW", which the reader answers `unknown` to rather than
// guessing — see [github.com/crewlet/crewlet/internal/routing.DeliveryUnknown].
// A registry wired without a company source genuinely cannot say how long
// this company keeps a notice, and answering with the shipped default would
// date a set against a retention nobody here is running.
func (s Sources) inboxRetention() time.Duration {
	if s.Company == nil {
		return 0
	}
	company, _ := s.Company()
	if company == nil {
		return 0
	}
	return company.Inbox.Retention()
}
