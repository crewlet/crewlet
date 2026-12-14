package prefetch_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/embeddings"
)

// What every similarity search is made against: the turn's ASK, never the
// brief the executor is handed.

// countingEmbed records every text it was asked to embed.
type countingEmbed struct {
	mu    sync.Mutex
	texts []string
}

func (c *countingEmbed) embed(_ context.Context, text string) (learning.Vector, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.texts = append(c.texts, text)
	return learning.Vector{Values: []float32{0.1, 0.2}, Model: "m"}, nil
}

func (c *countingEmbed) asked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.texts...)
}

// ONE VECTOR A TURN, OF WHAT IT WAS ASKED. The memory and episode searches
// are judged against the same text, and each embedding it was two billed
// round trips for one vector; and the text is the ask, because the brief's
// scaffolding is the same on every turn of its surface and dominated the
// vector of every one.
func TestATurnEmbedsWhatItWasAskedOnceForBothSearches(t *testing.T) {
	t.Parallel()
	embedder := &countingEmbed{}
	fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:    diary{recent: []learning.DiaryEntry{memory("m1", "a memory")}},
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{TaskSummary: "a past turn"}}}},
		Embed:    embedder.embed,
	}, request(t))

	got := embedder.asked()
	if len(got) != 1 {
		t.Fatalf("the turn was embedded %d times (%q), want once for both searches", len(got), got)
	}
	if got[0] != theAsk {
		t.Fatalf("the turn's vector is of %q, want what it was asked (%q)", got[0], theAsk)
	}
}

// AN ASK WITH NOTHING IN IT IS A THIN TRIGGER: there is nothing to rank by
// meaning against, so nothing is embedded, the memory block keeps its newest
// notes and the recall block says to look again — exactly as for a pointer.
func TestAnEmptyAskIsJudgedLikeAThinTrigger(t *testing.T) {
	t.Parallel()
	embedder := &countingEmbed{}
	r := request(t)
	r.Ask = prefetch.PlainAsk("  \n ")
	blocks := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:    diary{recent: []learning.DiaryEntry{memory("m1", "a memory")}},
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{TaskSummary: "a past turn"}}}},
		Embed:    embedder.embed,
	}, r)
	if blocks.PersonalMemory != "- a memory" || blocks.EpisodeRecall != prefetch.EmptyRecallHint {
		t.Fatalf("blocks = %+v, want the newest note and the recall hint", blocks)
	}
	if got := embedder.asked(); len(got) != 0 {
		t.Fatalf("an empty ask embedded %q", got)
	}
}

// A THIN TRIGGER EMBEDS NOTHING, the memory block's similarity half included:
// a vector of a pointer is a search keyed on nothing, and the gate the docs
// promised for it was skipped — every pointer turn paid a provider call for a
// pool the gate then threw away.
func TestAThinTriggerEmbedsNothing(t *testing.T) {
	t.Parallel()
	embedder := &countingEmbed{}
	r := request(t)
	r.RequiresRecon = true
	blocks := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:    diary{recent: []learning.DiaryEntry{memory("m1", "a memory")}},
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{TaskSummary: "a past turn"}}}},
		Embed:    embedder.embed,
	}, r)
	if got := embedder.asked(); len(got) != 0 {
		t.Fatalf("a thin trigger embedded %q", got)
	}
	if blocks.PersonalMemory != "- a memory" {
		t.Fatalf("memory = %q, want the newest note", blocks.PersonalMemory)
	}
	// And a seat with NO memories renders nothing: no line about notes that
	// do not exist.
	none := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil), Diary: diary{}, Embed: embedder.embed}, r)
	if none.PersonalMemory != "" {
		t.Fatalf("a seat with no memories was told of some: %q", none.PersonalMemory)
	}
}

// THE TURN'S VECTOR IS BOUNDED BY ITS OWN BUDGET, not by the provider's: a
// provider having a bad minute costs the turn its similarity half, never its
// start.
func TestATurnWaitsNoLongerThanItsBudgetForItsVector(t *testing.T) {
	t.Parallel()
	slow := func(ctx context.Context, _ string) (learning.Vector, error) {
		<-ctx.Done()
		return learning.Vector{}, ctx.Err()
	}
	began := time.Now()
	blocks := fetch(t, prefetch.Sources{
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{TaskSummary: "a past turn"}}}},
		Embed:    slow,
	}, request(t))
	if took := time.Since(began); took > prefetch.EmbedBudget+time.Second {
		t.Fatalf("the turn start waited %v on its vector, past the %v budget", took, prefetch.EmbedBudget)
	}
	if blocks.EpisodeRecall != "" {
		t.Fatalf("recall = %q with no vector, want nothing", blocks.EpisodeRecall)
	}
}

// REFRESH_MEMORY'S HINT IS A SEARCH BY MEANING, held to the turn's senders as
// the block is: the hint is embedded, the seat's notes ranked by it, and a
// preference note reaches the answer only where its person is asking — never
// one that names nobody, even from a store that hands it back.
//
// Mutation: drop SearchMemories' ShownTo check, or search the hint by recency,
// and this goes red.
func TestSearchMemoriesSearchesByMeaningForTheTurnsSenders(t *testing.T) {
	t.Parallel()
	ana := learning.Subject{ExternalID: "U1", Platform: "chat", Name: "Ana Ruiz"}
	morgan := learning.Subject{ExternalID: "U2", Platform: "chat", Name: "Morgan Okafor"}
	embedder := &countingEmbed{}
	log := &retrievalLog{}
	f := prefetch.New(prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{unfiltered: true, marked: log, hits: []learning.DiaryHit{
			{Entry: memory("c1", "the deploy freeze ends on the 9th")},
			{Entry: preference("p1", "Ana wants freeze dates in UTC", ana)},
			{Entry: preference("p2", "Morgan wants freeze dates as a table", morgan)},
			{Entry: preference("p0", "wants freeze dates in French", learning.Subject{})},
		}, recent: []learning.DiaryEntry{memory("r1", "a note only recency finds")}},
		Embed: embedder.embed,
	})
	_, seat := company(t)
	got, err := f.SearchMemories(t.Context(), seat, "agent-1", "the deploy freeze",
		[]learning.Subject{ana}, 8)
	if err != nil {
		t.Fatalf("SearchMemories: %v", err)
	}
	var ids []string
	for _, e := range got {
		ids = append(ids, e.ID)
	}
	if strings.Join(ids, ",") != "c1,p1" {
		t.Fatalf("SearchMemories = %v, want the company note and Ana's preference, in rank order", ids)
	}
	if asked := embedder.asked(); len(asked) != 1 || asked[0] != "the deploy freeze" {
		t.Fatalf("embedded %q, want the hint", asked)
	}
	if marked, _ := log.seen(); strings.Join(marked, ",") != "c1,p1" {
		t.Errorf("marked %v, want the notes the search answered with", marked)
	}
}

// A HINT ON A COMPANY WITH NO EMBEDDINGS IS NO SIMILARITY, never a recency list
// passed off as a search: the tool refuses it and points at the call without a
// hint.
func TestSearchMemoriesWithNoEmbeddingsIsNoSimilarity(t *testing.T) {
	t.Parallel()
	_, seat := company(t)
	f := prefetch.New(prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{recent: []learning.DiaryEntry{memory("r1", "a note")}}})
	got, err := f.SearchMemories(t.Context(), seat, "agent-1", "the deploy freeze", nil, 8)
	if !errors.Is(err, prefetch.ErrNoSimilarity) || !errors.Is(err, learning.ErrNoEmbeddings) || got != nil {
		t.Fatalf("SearchMemories = %v, %v; want ErrNoSimilarity and nothing", got, err)
	}
}

// THE PULL TELLS A FAILED SEARCH FROM A COMPANY WITH NO EMBEDDINGS. Every
// embed failure answered ErrNoSimilarity — "no embeddings are configured" —
// so a model on a company that has them was told to stop searching by
// meaning because its provider timed out once.
func TestRecallEpisodesTellsAFailedSearchFromNoEmbeddings(t *testing.T) {
	t.Parallel()
	_, seat := company(t)
	hits := episodes{hits: []learning.Hit{{Episode: learning.Episode{TaskSummary: "a past turn"}}}}
	failing := func(context.Context, string) (learning.Vector, error) {
		return learning.Vector{}, errors.New("503 from the embeddings provider")
	}
	unconfigured := func(context.Context, string) (learning.Vector, error) {
		return learning.Vector{}, learning.ErrNoEmbeddings
	}
	for _, tc := range []struct {
		name   string
		src    prefetch.Sources
		none   bool // the company configures no embeddings
		failed bool // the search could have run and did not
	}{
		{name: "no embed seam at all", src: prefetch.Sources{Episodes: hits}, none: true},
		{name: "an epoch with no embeddings", src: prefetch.Sources{Episodes: hits, Embed: unconfigured}, none: true},
		{name: "an embedder that failed", src: prefetch.Sources{Episodes: hits, Embed: failing}, failed: true},
		{name: "a store that could not be read", failed: true, src: prefetch.Sources{
			Episodes: episodes{err: errors.New("database is locked")}, Embed: embeds}},
		{name: "a search that ran", src: prefetch.Sources{Episodes: hits, Embed: embeds}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := prefetch.New(tc.src).RecallEpisodes(t.Context(), seat, "the deploy freeze", 3)
			if none := errors.Is(err, learning.ErrNoEmbeddings); none != tc.none ||
				errors.Is(err, prefetch.ErrNoSimilarity) != tc.none {
				t.Fatalf("err = %v: reads as no embeddings %v, want %v", err, none, tc.none)
			}
			if failed := errors.Is(err, prefetch.ErrSimilarityFailed); failed != tc.failed {
				t.Fatalf("err = %v: reads as a failed search %v, want %v", err, failed, tc.failed)
			}
			if !tc.none && !tc.failed && (err != nil || len(got.Hits) != 1) {
				t.Fatalf("RecallEpisodes = %v, %v; want the hit", got, err)
			}
		})
	}
}

// AN EMBEDDER'S FAILURE KEEPS ITS CLASS THROUGH THE PULL, because the class is
// what tells the tool's model whether asking again can help: a revoked key
// (a configuration no request avoids) and an overloaded provider (which may
// answer next time) are both a failed search, and only the class says which.
func TestRecallEpisodesKeepsTheEmbeddersFailureClass(t *testing.T) {
	t.Parallel()
	_, seat := company(t)
	for _, class := range []error{embeddings.ErrConfiguration, embeddings.ErrRefused, embeddings.ErrTransient} {
		t.Run(class.Error(), func(t *testing.T) {
			t.Parallel()
			embed := func(context.Context, string) (learning.Vector, error) {
				return learning.Vector{}, &embeddings.Error{Model: "embed-small", Status: 401, Class: class,
					Err: errors.New("the provider said no")}
			}
			_, err := prefetch.New(prefetch.Sources{Episodes: episodes{}, Embed: embed}).
				RecallEpisodes(t.Context(), seat, "the deploy freeze", 3)
			if !errors.Is(err, prefetch.ErrSimilarityFailed) || !errors.Is(err, class) {
				t.Fatalf("err = %v: want a failed search that is still %v", err, class)
			}
		})
	}
}

// THE PULL SAYS WHAT IT COULD NOT SEARCH: turns with no vector of the query's
// model, counted under the model the query was embedded with, so an empty
// answer after a model change is not read as a seat that never did the work.
func TestRecallEpisodesCountsTheTurnsItCouldNotSearch(t *testing.T) {
	t.Parallel()
	_, seat := company(t)
	movedOn := episodes{unsearched: 40, searchedModel: "the-old-model"}
	got, err := prefetch.New(prefetch.Sources{Episodes: movedOn, Embed: embeds}).
		RecallEpisodes(t.Context(), seat, "the deploy freeze", 3)
	if err != nil {
		t.Fatalf("RecallEpisodes: %v", err)
	}
	if len(got.Hits) != 0 || got.Unsearched != 40 {
		t.Fatalf("search = %+v, want no hits and the 40 turns it could not reach", got)
	}
	current := episodes{unsearched: 40, searchedModel: "m"}
	if got, err := prefetch.New(prefetch.Sources{Episodes: current, Embed: embeds}).
		RecallEpisodes(t.Context(), seat, "the deploy freeze", 3); err != nil || got.Unsearched != 0 {
		t.Fatalf("a search of the model every turn has = %+v, %v; want nothing unsearched", got, err)
	}
}

// THE TURN SAYS WHAT BECAME OF ITS VECTOR. An episode block left empty by a
// failed embed and one left empty by nothing similar are the same empty
// string, so the summary carries which it was — and nothing at all where no
// search asked for a vector.
func TestTheTurnSaysWhatBecameOfItsVector(t *testing.T) {
	t.Parallel()
	hits := episodes{hits: []learning.Hit{{Episode: learning.Episode{TaskSummary: "a past turn"}}}}
	failing := func(context.Context, string) (learning.Vector, error) {
		return learning.Vector{}, errors.New("503 from the embeddings provider")
	}
	thin := request(t)
	thin.RequiresRecon = true
	for _, tc := range []struct {
		name string
		src  prefetch.Sources
		r    prefetch.Request
		want types.EmbedOutcome
	}{
		{"embedded", prefetch.Sources{Episodes: hits, Embed: embeds}, request(t), types.EmbedEmbedded},
		{"failed", prefetch.Sources{Episodes: hits, Embed: failing}, request(t), types.EmbedFailed},
		{"unconfigured", prefetch.Sources{Episodes: hits}, request(t), types.EmbedUnconfigured},
		{"not asked for on a thin trigger", prefetch.Sources{Episodes: hits, Embed: embeds}, thin, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := fetch(t, tc.src, tc.r).TurnEmbedding; got != tc.want {
				t.Fatalf("turn embedding = %q, want %q", got, tc.want)
			}
		})
	}
}

// WHAT THE TURN EMBEDS AND RECORDS IS THE ASK WITH NO FENCE: a fence's token is
// drawn at random, so a vector of the fenced text would differ for every
// rendering of one question, and every recorded ask would carry labels.
func TestTheTurnEmbedsItsAskWithNoFence(t *testing.T) {
	t.Parallel()
	embedder := &countingEmbed{}
	r := request(t)
	r.Ask = prefetch.Ask{{Text: theAsk,
		Label: &provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustExternal}}}
	fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{recent: []learning.DiaryEntry{memory("m1", "a memory")}},
		Embed: embedder.embed,
	}, r)
	if got := embedder.asked(); len(got) != 1 || got[0] != theAsk {
		t.Fatalf("the turn embedded %q, want what it was asked (%q) and nothing else", got, theAsk)
	}
	if got := r.Ask.Text(); got != theAsk {
		t.Fatalf("the ask reads %q, want %q", got, theAsk)
	}
}
