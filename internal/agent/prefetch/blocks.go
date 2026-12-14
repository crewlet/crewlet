package prefetch

import (
	"context"
	"strings"

	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/provenance"
)

// The block read straight from a seat's own store: its past work.

const (
	// recallHits is how many past turns are recalled.
	//
	// Three, and low on purpose: each is a whole turn's ask and account,
	// expensive to read, and the fourth most-similar is rarely the one that
	// helps.
	recallHits = 3
)

// EmptyRecallHint is what the recall block says when the search was skipped
// on a thin trigger.
const EmptyRecallHint = "(no similar prior work surfaced at turn start — " +
	"query your episode history once you know what this task actually " +
	"involves)"

// episodeRecall renders similar prior work.
func (f *Fetcher) episodeRecall(ctx context.Context, r Request, vector turnVector) string {
	if f.src.Episodes == nil || r.Seat == nil || strings.TrimSpace(r.Task) == "" {
		return ""
	}
	handle := r.Seat.Handle()
	if handle == "" {
		return ""
	}
	if !r.judgeable() {
		// A similarity search against a pointer returns the seat's most
		// recent work rather than its most relevant.
		return EmptyRecallHint
	}
	v, ok := vector()
	if !ok {
		// NO FALLBACK TO RECENCY. Episode recall's whole claim is "this
		// resembles what you are doing now"; the three most recent turns
		// carry no such claim, and an executor told they are similar
		// work will treat them as precedent.
		return ""
	}
	hits, err := f.src.Episodes.Recall(ctx, learning.RecallQuery{
		Handle: handle, Embedding: v.Values, Model: v.Model, Limit: recallHits,
	})
	if err != nil {
		log.WarnContext(ctx, "episode_recall_failed", "seat", handle, "error", err.Error())
		return ""
	}
	if len(hits) == 0 {
		return ""
	}

	return joinBullets(renderEpisodes(hits, r.Boundary))
}

// renderEpisodes renders the recalled turns, each one's ask and account within
// a reader's [learning.EpisodeAccountBytes] through [learning.PastTurns], the
// one rendering the query_episodes tool shares (past it a text keeps its two
// ends and names the turn's id, for query_episodes to read it whole), and each
// turn rendered by [learning.RenderPastTurn], its ask fenced under b as the
// label it was asked with says.
func renderEpisodes(hits []learning.Hit, b provenance.Boundary) []string {
	episodes := make([]learning.Episode, len(hits))
	for i, hit := range hits {
		episodes[i] = hit.Episode
	}
	turns := learning.PastTurns(episodes, learning.EpisodeAccountBytes)
	bullets := make([]string, len(hits))
	for i, hit := range hits {
		bullets[i] = learning.RenderPastTurn(b, hit.Episode, turns[i])
	}
	return bullets
}

// firstNonEmpty is the first of values holding more than white space.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
