package prefetch

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/org"
)

// The PULL side of the same two searches the turn-start prefetch pushes.
//
// Both are the prefetch's own searches, re-run on demand (`## Similar prior
// work` and the similarity half of `## Personal memory`); a second
// implementation would drift from the block shown at turn start.
//
// # Why a pull exists at all
//
// The push runs once against the trigger, and a thin one ("PR #42 got a
// comment") is a pointer: neither block searches by meaning against it, the
// episode block says to look again after recon, and the memory block shows
// only the newest notes. These methods are what the seat looks with.

// RecallEpisodes returns the seat's past turns most similar to text.
//
// No fallback to recency, as in the block: recent turns read as precedent.
//
// Three answers, never two: a search (no hits means nothing searched
// resembles this), [ErrNoSimilarity] for a company with no embeddings, and an
// error wrapping [ErrSimilarityFailed] for a search that could not run (the
// embedder refused or missed [EmbedBudget], or the store is unreadable);
// conflating those sent a model away from a search that would answer next call.
// It also counts turns with no vector of the query's model
// ([learning.EpisodeSearch.Unsearched]): "nothing similar" over an unsearched
// history said its work was new.
func (f *Fetcher) RecallEpisodes(ctx context.Context, seat *org.Role, text string, limit int) (learning.EpisodeSearch, error) {
	if f == nil || f.src.Episodes == nil || seat == nil || seat.Handle() == "" {
		return learning.EpisodeSearch{}, fmt.Errorf("%w: this node holds no episode store for the seat", ErrSimilarityFailed)
	}
	handle := seat.Handle()
	if strings.TrimSpace(text) == "" {
		return learning.EpisodeSearch{}, nil
	}
	embedCtx, cancel := context.WithTimeout(ctx, EmbedBudget)
	vector, err := f.embed(embedCtx, text)
	cancel()
	if errors.Is(err, learning.ErrNoEmbeddings) {
		return learning.EpisodeSearch{}, ErrNoSimilarity
	}
	if err != nil {
		return learning.EpisodeSearch{}, fmt.Errorf("%w: embedding the query: %w", ErrSimilarityFailed, err)
	}
	hits, err := f.src.Episodes.Recall(ctx, learning.RecallQuery{
		Handle: handle, Embedding: vector.Values, Model: vector.Model, Limit: limit,
	})
	if err != nil {
		return learning.EpisodeSearch{}, fmt.Errorf("%w: reading %s's episodes: %w", ErrSimilarityFailed, handle, err)
	}
	unsearched, err := f.src.Episodes.Unsearchable(ctx, handle, vector.Model)
	if err != nil {
		return learning.EpisodeSearch{}, fmt.Errorf("%w: counting %s's episodes: %w", ErrSimilarityFailed, handle, err)
	}
	return learning.EpisodeSearch{Hits: hits, Unsearched: unsearched}, nil
}

// SearchMemories returns the seat's notes most similar to hint, most similar
// first, at most limit: the turn-start block's similarity half, under the same
// hold and the same rule on who a note may be shown to (senders, the turn's).
//
// Three answers, as [Fetcher.RecallEpisodes] gives: the notes (none means none
// searched resembles the hint), [ErrNoSimilarity] for a company with no
// embeddings, and an error wrapping [ErrSimilarityFailed] for a search that
// could not run. What it returns is marked retrieved, as the block's hits are.
func (f *Fetcher) SearchMemories(ctx context.Context, seat *org.Role, agentID, hint string,
	senders []learning.Subject, limit int,
) ([]learning.DiaryEntry, error) {
	if f == nil || f.src.Diary == nil || seat == nil || agentID == "" || f.src.Fleet.IsZero() {
		return nil, fmt.Errorf("%w: this node holds no diary for the seat", ErrSimilarityFailed)
	}
	if strings.TrimSpace(hint) == "" {
		return nil, nil
	}
	embedCtx, cancel := context.WithTimeout(ctx, EmbedBudget)
	vector, err := f.embed(embedCtx, hint)
	cancel()
	if errors.Is(err, learning.ErrNoEmbeddings) {
		return nil, ErrNoSimilarity
	}
	if err != nil {
		return nil, fmt.Errorf("%w: embedding the hint: %w", ErrSimilarityFailed, err)
	}
	// THE SAME HOLD AS THE TURN'S START: when the seat was last told its access.
	request := Request{Seat: seat, AgentID: agentID, Senders: senders}
	if f.src.AccessChanged != nil {
		request.AccessChanged = f.src.AccessChanged(ctx, seat.Handle())
	}
	hits, err := f.src.Diary.Recall(ctx, agentID, learning.RecallQuery{
		Handle: agentID, Embedding: vector.Values, Model: vector.Model,
		Limit: limit, Held: f.currency(request),
	}, f.src.Fleet)
	if err != nil {
		return nil, fmt.Errorf("%w: reading %s's notes: %w", ErrSimilarityFailed, seat.Handle(), err)
	}
	out := make([]learning.DiaryEntry, 0, len(hits))
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		if hit.Entry.Expired(f.src.Fleet) || !hit.Entry.ShownTo(senders) {
			continue
		}
		out = append(out, hit.Entry)
		ids = append(ids, hit.Entry.ID)
	}
	f.markRetrieved(ctx, ids)
	return out, nil
}

// ErrNoSimilarity reports that this company configured no embeddings, so a
// similarity search cannot run at all. It wraps [learning.ErrNoEmbeddings],
// which is what a caller that does not import this package tests for.
//
// Its own error rather than an empty result, because the two send a model to
// opposite places: "nothing resembles this" is an answer it should act on, and
// "this company cannot search by meaning" is a reason to fall back to a
// conversation filter it can still use.
var ErrNoSimilarity = fmt.Errorf("prefetch: a similarity search cannot run: %w", learning.ErrNoEmbeddings)

// ErrSimilarityFailed reports a similarity search that could have run and did
// not: the embedder refused or did not answer in time, or the store could not
// be read. Distinct from [ErrNoSimilarity] because it is not how the company
// is set up. Whether the same call may answer later is the CAUSE's to say,
// and it is wrapped beside this one: an embedder's failure keeps its class
// (embeddings.ErrConfiguration, embeddings.ErrRefused,
// embeddings.ErrTransient) through the wrap, and only a transient one or a
// deadline is worth asking again.
var ErrSimilarityFailed = errors.New("prefetch: the similarity search could not run")
