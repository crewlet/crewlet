package builtin_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/embeddings"
	"github.com/crewlet/crewlet/internal/tools"
)

// The company's own retrieval_limit is what query_episodes recalls by default.
func TestQueryEpisodesHonoursTheConfiguredRetrievalLimit(t *testing.T) {
	t.Parallel()
	episodes := &countingEpisodes{}
	tool := registered(t, builtin.Deps{Episodes: episodes, EpisodeLimit: 17},
		builtin.QueryEpisodesTool)
	turn := turnFor(t, "agent-ceo")

	callFor(t, tool, turn, map[string]any{})
	if episodes.limit != 17 {
		t.Errorf("recalled %d turns, want the company's 17", episodes.limit)
	}
	// The model's own argument wins, bounded by what a prompt can carry.
	callFor(t, tool, turn, map[string]any{"limit": 3})
	if episodes.limit != 3 {
		t.Errorf("recalled %d turns, want the model's 3", episodes.limit)
	}
	callFor(t, tool, turn, map[string]any{"limit": 500})
	if episodes.limit != 25 {
		t.Errorf("recalled %d turns, want the prompt ceiling of 25", episodes.limit)
	}
}

// A registry built with no company still gets a working tool, not one that
// returns nothing.
func TestQueryEpisodesFallsBackToTheShippedLimit(t *testing.T) {
	t.Parallel()
	episodes := &countingEpisodes{}
	tool := registered(t, builtin.Deps{Episodes: episodes}, builtin.QueryEpisodesTool)

	callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{})
	if episodes.limit != builtin.DefaultEpisodeLimit {
		t.Errorf("recalled %d turns, want the shipped %d",
			episodes.limit, builtin.DefaultEpisodeLimit)
	}
}

// countingEpisodes records the limit it was asked for.
type countingEpisodes struct{ limit int }

func (c *countingEpisodes) Get(context.Context, string, string) (learning.Episode, bool, error) {
	return learning.Episode{}, false, nil
}

func (c *countingEpisodes) Recent(_ context.Context, _ string, limit int) ([]learning.Episode, error) {
	c.limit = limit
	return nil, nil
}

func (c *countingEpisodes) ForConversation(_ context.Context, _, _ string, limit int) ([]learning.Episode, error) {
	c.limit = limit
	return nil, nil
}

// The body cap (max_body_chars) holds on what refine_skill stores, or a skill
// that grows an annotation per turn grows without bound.
func TestARefinementOverTheBodyCapIsRefused(t *testing.T) {
	t.Parallel()
	skills := &recordingSkills{skill: learning.Skill{ID: "s-1", Name: "deploys", Version: 3}}
	tool := registered(t, builtin.Deps{Refinable: skills, SkillBodyMax: 100},
		builtin.RefineSkillTool)

	res := callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{
		"skill_name": "deploys",
		"content":    strings.Repeat("x", 200),
	})
	if !res.Failed {
		t.Fatalf("a 200-character body was accepted under a cap of 100: %q", res.Output)
	}
	if !strings.Contains(res.Output, "max_body_chars") {
		t.Errorf("the refusal does not name the setting: %q", res.Output)
	}
	// REFUSED, not truncated, and therefore not written: half a procedure
	// is worse than the one the seat already has.
	if skills.updated {
		t.Error("the over-cap body was stored anyway")
	}
}

// ONE STORE, ONE RULE: every writer sharing the diary's content bound refuses
// an over-long note. A clipped note is worse than a refused one — the seat
// reads back half of what it wrote and cannot tell — and the refusal NAMES the
// limit or a model has nothing to aim at.
func TestEveryDiaryWriterRefusesAnOverLongNoteAndNamesTheCap(t *testing.T) {
	t.Parallel()
	over := strings.Repeat("z", learning.MaxContentChars+1)
	at := strings.Repeat("z", learning.MaxContentChars)

	for _, tc := range []struct {
		name string
		args func(content string) map[string]any
		tool string
		deps func() (builtin.Deps, func() bool)
	}{
		{
			name: "mark_onboarded",
			tool: builtin.MarkOnboardedTool,
			args: func(c string) map[string]any { return map[string]any{"notes": c} },
			deps: func() (builtin.Deps, func() bool) {
				m := &onboardingStore{}
				return builtin.Deps{Onboarding: m}, func() bool { return len(m.marks) > 0 }
			},
		},
		{
			name: "refine_skill reason",
			tool: builtin.RefineSkillTool,
			args: func(c string) map[string]any {
				return map[string]any{"skill_name": "deploys", "content": "step one", "reason": c}
			},
			deps: func() (builtin.Deps, func() bool) {
				sk := &recordingSkills{skill: learning.Skill{ID: "s-1", Name: "deploys"}}
				return builtin.Deps{Refinable: sk}, func() bool { return sk.updated }
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deps, wrote := tc.deps()
			res := callFor(t, registered(t, deps, tc.tool), turnFor(t, "agent-ceo"), tc.args(over))
			if !res.Failed {
				t.Fatalf("an over-long note was accepted: %q", res.Output)
			}
			if !strings.Contains(res.Output, strconv.Itoa(learning.MaxContentChars)) {
				t.Errorf("the refusal does not name the cap: %q", res.Output)
			}
			if wrote() {
				t.Error("the over-long value was written anyway")
			}

			deps, wrote = tc.deps()
			if res := callFor(t, registered(t, deps, tc.tool), turnFor(t, "agent-ceo"),
				tc.args(at)); res.Failed {
				t.Errorf("a note exactly at the cap was refused: %q", res.Output)
			} else if !wrote() {
				t.Error("a note at the cap was accepted but not written")
			}
		})
	}
}

// The company's `max_versions_kept` reaches the store: its prune is the ONLY
// bound on the skill-version table.
func TestARefinementCarriesTheConfiguredVersionBound(t *testing.T) {
	t.Parallel()
	skills := &recordingSkills{skill: learning.Skill{ID: "s-1", Name: "deploys", Version: 3}}
	tool := registered(t, builtin.Deps{Refinable: skills, SkillVersionsKept: 3},
		builtin.RefineSkillTool)

	callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{
		"skill_name": "deploys", "content": "step one",
	})
	if !skills.updated {
		t.Fatal("the refinement was not stored")
	}
	if skills.refinement.KeepVersions != 3 {
		t.Errorf("KeepVersions = %d, want the company's 3", skills.refinement.KeepVersions)
	}
}

// recordingSkills is a RefinableSkills that remembers what it was asked to do.
type recordingSkills struct {
	skill      learning.Skill
	updated    bool
	refinement learning.Refinement
}

func (r *recordingSkills) Get(context.Context, string, string) (learning.Skill, bool, error) {
	return r.skill, true, nil
}

func (r *recordingSkills) Update(_ context.Context, _ string, _ learning.Revision,
	ref learning.Refinement,
) (learning.Skill, error) {
	r.updated, r.refinement = true, ref
	return r.skill, nil
}

func (r *recordingSkills) List(context.Context, string, learning.ListOptions) ([]learning.Skill, error) {
	return []learning.Skill{r.skill}, nil
}

func (r *recordingSkills) MarkLoaded(context.Context, string, time.Time) learning.Use {
	return learning.Use{}
}

// Loading a skill publishes skill_used: it answers "are the skills the
// synthesizer drafts ever loaded again", the one question skill induction has
// to answer to be worth its cost.
func TestLoadingASkillIsPublished(t *testing.T) {
	t.Parallel()
	out := &recordingTelemetry{}
	skills := &recordingSkills{skill: learning.Skill{
		ID: "s-1", Name: "deploys", Content: "step one",
	}}
	tool := registered(t, builtin.Deps{Skills: skills, Events: out}, builtin.UseSkillTool)

	turn := turnFor(t, "agent-ceo")
	res := callFor(t, tool, turn, map[string]any{"skill_name": "deploys"})
	if res.Failed {
		t.Fatalf("use_skill failed: %q", res.Output)
	}
	if len(out.sent) != 1 {
		t.Fatalf("published %d events, want one per load (topics %v)", len(out.sent), out.topics)
	}
	payload, ok := out.sent[0].Data.(*types.SkillUsed)
	if !ok {
		t.Fatalf("payload is %T", out.sent[0].Data)
	}
	if payload.SkillName != "deploys" || payload.SkillID != "s-1" {
		t.Errorf("event names %q/%q", payload.SkillName, payload.SkillID)
	}
	if payload.SourceKind != types.SkillSourceSynthesized {
		t.Errorf("source kind = %q, want %q — a company-published tool skill "+
			"and a seat reusing its own answer different questions",
			payload.SourceKind, types.SkillSourceSynthesized)
	}
	if payload.AgentHandle != "agent-ceo" || payload.TurnID != turn.RunID {
		t.Errorf("event does not place the load: handle %q turn %q",
			payload.AgentHandle, payload.TurnID)
	}
	if out.sent[0].Source != "agent-ceo" {
		t.Errorf("source = %q, want the seat — the activity feed groups on it",
			out.sent[0].Source)
	}
}

// A refinement is published with its VERSION, which is what makes successive
// refinements of one skill distinguishable in the feed.
func TestARefinementIsPublished(t *testing.T) {
	t.Parallel()
	out := &recordingTelemetry{}
	skills := &recordingSkills{skill: learning.Skill{ID: "s-1", Name: "deploys", Version: 4}}
	tool := registered(t, builtin.Deps{Refinable: skills, Events: out}, builtin.RefineSkillTool)

	callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{
		"skill_name": "deploys", "content": "step one",
	})
	if len(out.sent) != 1 {
		t.Fatalf("published %d events, want one (topics %v)", len(out.sent), out.topics)
	}
	payload, ok := out.sent[0].Data.(*types.SkillRefined)
	if !ok {
		t.Fatalf("payload is %T", out.sent[0].Data)
	}
	if payload.SkillVersion != 4 {
		t.Errorf("version = %d, want the stored 4", payload.SkillVersion)
	}
	if payload.RefinementKind == "" {
		t.Error("no refinement kind — a success annotation and a counter-example " +
			"read the same without it")
	}
}

// A publish that fails must not cost the model the skill it asked for: the
// load already happened, and the event describes it rather than causing it.
func TestAFailedPublishStillReturnsTheSkill(t *testing.T) {
	t.Parallel()
	out := &recordingTelemetry{err: errors.New("the broker is unreachable")}
	skills := &recordingSkills{skill: learning.Skill{
		ID: "s-1", Name: "deploys", Content: "step one",
	}}
	tool := registered(t, builtin.Deps{Skills: skills, Events: out}, builtin.UseSkillTool)

	res := callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{"skill_name": "deploys"})
	if res.Failed {
		t.Errorf("a telemetry failure cost the agent its skill: %q", res.Output)
	}
	if !strings.Contains(res.Output, "step one") {
		t.Errorf("output = %q, want the skill body", res.Output)
	}
}

// recordingTelemetry captures what a builtin published.
type recordingTelemetry struct {
	topics []string
	sent   []*events.Event
	err    error
}

func (r *recordingTelemetry) Publish(_ context.Context, topic string, ev *events.Event) error {
	r.topics = append(r.topics, topic)
	r.sent = append(r.sent, ev)
	return r.err
}

// --- the pull side of the turn-start prefetch's two searches -------------- //

// query_episodes searches by meaning on `query`: the docs' escape hatch for a
// thin trigger (a pointer with no content, where the prefetch block renders a
// hint instead of a search).
func TestQueryEpisodesSearchesByMeaning(t *testing.T) {
	t.Parallel()
	recall := &fakeRecall{hits: []learning.Hit{
		{Episode: learning.Episode{TaskSummary: "fixed the search indexing bug",
			ReviewOutcome: "done"}},
	}}
	episodes := &countingEpisodes{}
	tool := registered(t, builtin.Deps{Episodes: episodes, Recall: recall},
		builtin.QueryEpisodesTool)

	res := callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{
		"query": "search indexing",
	})
	if res.Failed {
		t.Fatalf("query_episodes failed: %q", res.Output)
	}
	if recall.text != "search indexing" {
		t.Errorf("searched for %q, want the model's own words", recall.text)
	}
	if episodes.limit != 0 {
		t.Error("a semantic query fell through to the recency read")
	}
	if !strings.Contains(res.Output, "fixed the search indexing bug") {
		t.Errorf("output = %q, want the hit", res.Output)
	}
}

// "Nothing resembles this", "no embeddings here" and "the search FAILED" send
// a model to different places, so each says which. Only a failure that may
// clear says "calling again may answer": a configuration no request avoids (a
// revoked key) would cost an executor rounds of every turn. Each error is as
// the recall path hands it over, the provider's classified error wrapped twice.
// The class agrees with the sentence: setup or an embedder's answer is a
// CONDITION (a refused query, the argument's); only a broken episode store is
// internal_error, its error (a database path) logged, never in the sentence.
//
// Mutation: class the store's failure through similarityFailure's embedder
// arms and its case goes red as unavailable with the path in the sentence;
// drop the learning.ErrNoEmbeddings arm and the no-embeddings case does.
func TestQueryEpisodesSaysWhyItCouldNotSearchByMeaning(t *testing.T) {
	t.Parallel()
	const retry = "calling again may answer"
	// failed is an embed failure as prefetch.RecallEpisodes wraps it.
	failed := func(err error) builtin.Recaller {
		return &fakeRecall{err: fmt.Errorf("%w: embedding the query: %w", prefetch.ErrSimilarityFailed, err)}
	}
	for _, tc := range []struct {
		name    string
		recall  builtin.Recaller
		class   tools.Refusal
		want    string
		wantNot string
	}{
		{
			name:   "a company with no embeddings",
			recall: &fakeRecall{err: fmt.Errorf("prefetch: a similarity search cannot run: %w", prefetch.ErrNoSimilarity)},
			class:  tools.RefusalUnavailable,
			want:   "configures no embeddings", wantNot: "again",
		},
		{
			name: "a provider that rejects the key",
			recall: failed(&embeddings.Error{Model: "text-embedding-3-small", Status: 401,
				Class: embeddings.ErrConfiguration, Err: errors.New("invalid api key")}),
			class: tools.RefusalUnavailable,
			want:  "until an operator fixes providers.embeddings", wantNot: retry,
		},
		{
			name: "a vector of a width the store was not sized for",
			recall: failed(fmt.Errorf("%w: text-embedding-3-small returned a 3072-wide vector but "+
				"providers.embeddings.dimensions says 1536", embeddings.ErrConfiguration)),
			class: tools.RefusalUnavailable,
			want:  "misconfigured on this deployment", wantNot: retry,
		},
		{
			name: "a provider that refuses this query",
			recall: failed(&embeddings.Error{Model: "text-embedding-3-small", Status: 400,
				Class: embeddings.ErrRefused, Err: errors.New("invalid input")}),
			class: tools.RefusalInvalid,
			want:  "will refuse it again unchanged", wantNot: retry,
		},
		{
			name: "a provider that is overloaded",
			recall: failed(&embeddings.Error{Model: "text-embedding-3-small", Status: 503,
				Class: embeddings.ErrTransient, Err: errors.New("service unavailable")}),
			class: tools.RefusalUnavailable,
			want:  retry, wantNot: "no embeddings",
		},
		{
			name:   "an embedder that did not answer in time",
			recall: failed(context.DeadlineExceeded),
			class:  tools.RefusalUnavailable,
			want:   retry, wantNot: "no embeddings",
		},
		{
			name: "an episode store that could not be read",
			recall: &fakeRecall{err: fmt.Errorf("%w: reading ceo's episodes: %w", prefetch.ErrSimilarityFailed,
				errors.New("learning: recall: open /var/lib/crewlet/node.db: database disk image is malformed"))},
			class: tools.RefusalInternalError,
			want:  "node's log", wantNot: "/var/lib",
		},
		{
			name:  "a registry with no search wired",
			class: tools.RefusalUnavailable,
			want:  "not available here", wantNot: "no embeddings",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deps := builtin.Deps{Episodes: &countingEpisodes{}}
			if tc.recall != nil {
				deps.Recall = tc.recall
			}
			tool := registered(t, deps, builtin.QueryEpisodesTool)
			res := callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{"query": "anything"})
			if !res.Failed {
				t.Fatalf("a search that could not run reported success: %q", res.Output)
			}
			if got := tools.RefusalOf(res); got != tc.class {
				t.Errorf("classed %q, want %q: %q", got, tc.class, res.Output)
			}
			if !strings.Contains(res.Output, tc.want) || strings.Contains(res.Output, tc.wantNot) {
				t.Errorf("refusal = %q, want it to say %q and not %q", res.Output, tc.want, tc.wantNot)
			}
			if !strings.Contains(res.Output, "`conversation`") {
				t.Errorf("the refusal does not name the path that still works: %q", res.Output)
			}
		})
	}
}

// A SEARCH THAT COULD NOT REACH A SEAT'S TURNS NEVER CALLS ITS WORK NEW: turns
// with another model's vector are not compared, so it says how many it did not
// search and where to read them. "New work" is for a fully searched history.
func TestQueryEpisodesSaysWhatItCouldNotSearch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		hits       []learning.Hit
		unsearched int
		want       []string
		wantNot    string
	}{
		{name: "nothing found, history unsearched", unsearched: 214,
			want:    []string{"214 earlier turns have no vector", "`conversation`"},
			wantNot: "new work"},
		{name: "one turn unsearched", unsearched: 1,
			want: []string{"1 earlier turn has no vector"}, wantNot: "new work"},
		{name: "hits beside unsearched turns", unsearched: 9,
			hits: []learning.Hit{{Episode: learning.Episode{TaskSummary: "rotated the certs"}}},
			want: []string{"rotated the certs", "9 earlier turns have no vector"}, wantNot: "new work"},
		{name: "nothing found, everything searched",
			want: []string{"This is new work"}, wantNot: "no vector"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recall := &fakeRecall{hits: tc.hits, unsearched: tc.unsearched}
			tool := registered(t, builtin.Deps{Episodes: &countingEpisodes{}, Recall: recall},
				builtin.QueryEpisodesTool)
			res := callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{
				"query": "rotate the staging certs",
			})
			if res.Failed {
				t.Fatalf("query_episodes failed: %q", res.Output)
			}
			for _, want := range tc.want {
				if !strings.Contains(res.Output, want) {
					t.Errorf("output = %q, want it to say %q", res.Output, want)
				}
			}
			if strings.Contains(res.Output, tc.wantNot) {
				t.Errorf("output = %q, must not say %q", res.Output, tc.wantNot)
			}
		})
	}
}

// A SIMILARITY ANSWER SAYS IT IS RANKED BY SIMILARITY, or a model reads the
// closest match as its latest work.
func TestQueryEpisodesHeadsASimilaritySearchAsMostSimilar(t *testing.T) {
	t.Parallel()
	recall := &fakeRecall{hits: []learning.Hit{{Episode: learning.Episode{TaskSummary: "a past turn"}}}}
	tool := registered(t, builtin.Deps{Episodes: &countingEpisodes{}, Recall: recall},
		builtin.QueryEpisodesTool)
	res := callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{"query": "deploys"})
	if !strings.HasPrefix(res.Output, "Your 1 most similar turns like deploys") {
		t.Fatalf("output = %q, want it headed as a similarity ranking", res.Output)
	}
}

// The outcome filter, and the over-fetch that makes it usable: the search
// ranks by similarity and the filter is applied to what came back, so asking
// for two and keeping only the failures would otherwise return none.
func TestQueryEpisodesFiltersByOutcome(t *testing.T) {
	t.Parallel()
	recall := &fakeRecall{hits: []learning.Hit{
		{Episode: learning.Episode{TaskSummary: "one", ReviewOutcome: "done"}},
		{Episode: learning.Episode{TaskSummary: "two", ReviewOutcome: "failed"}},
		{Episode: learning.Episode{TaskSummary: "three", ReviewOutcome: "done"}},
	}}
	tool := registered(t, builtin.Deps{Episodes: &countingEpisodes{}, Recall: recall},
		builtin.QueryEpisodesTool)

	res := callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{
		"query": "anything", "outcome_filter": "FAILED", "limit": 2,
	})
	if strings.Contains(res.Output, "one") || strings.Contains(res.Output, "three") {
		t.Errorf("output = %q, want only the failed turn", res.Output)
	}
	if !strings.Contains(res.Output, "two") {
		t.Errorf("output = %q, want the failed turn", res.Output)
	}
	if recall.limit <= 2 {
		t.Errorf("searched for %d hits with a filter on a limit of 2 — a filter "+
			"applied to what came back needs a wider search", recall.limit)
	}
}

// REFRESH_MEMORY'S HINT IS A SEARCH BY MEANING, never the recency list: the
// hint goes to the turn-start block's own similarity search with who is
// asking, and the notes it ranks come back.
//
// Mutation: drop the senders, or answer a hint from the recency read, and
// this goes red.
func TestRefreshMemorySearchesItsNotesByMeaningOnAHint(t *testing.T) {
	t.Parallel()
	recall := &fakeRecall{notes: []learning.DiaryEntry{
		{Kind: "convention", Content: "semantic commit messages"},
	}}
	diary := &countingDiary{}
	tool := registered(t, builtin.Deps{Fleet: fleettime.New(nil, nil), Diary: diary, Recall: recall},
		builtin.RefreshMemoryTool)
	turn := turnFor(t, "agent-ceo")
	turn.Senders = []types.CanonicalIdentity{{ExternalID: "U1", Platform: "slack", DisplayName: "Morgan"}}

	res := callFor(t, tool, turn, map[string]any{"context_hint": "fixing the indexing bug", "limit": 3})
	if res.Failed {
		t.Fatalf("refresh_memory failed: %q", res.Output)
	}
	if recall.hint != "fixing the indexing bug" || recall.limit != 3 {
		t.Errorf("searched %q for %d notes, want the hint and the limit", recall.hint, recall.limit)
	}
	want := []learning.Subject{{ExternalID: "U1", Platform: "slack", Name: "Morgan"}}
	if !slices.Equal(recall.senders, want) {
		t.Errorf("the search was told the senders were %+v, want %+v", recall.senders, want)
	}
	if diary.limit != 0 {
		t.Error("a hinted refresh fell through to the recency read")
	}
	if !strings.Contains(res.Output, "semantic commit messages") {
		t.Errorf("output = %q, want the note the search found", res.Output)
	}
}

// A HINT WITH NO SEARCH BY MEANING IS REFUSED, pointing at the call that still
// answers: a company with no embeddings, or a registry with no search wired,
// cannot rank by the hint, and a recency list passed off as one would read as
// the notes that bear on it.
//
// Mutation: fall back to the recency read on a hint, and this goes red.
func TestRefreshMemoryOnAHintIsRefusedWithoutEmbeddings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		recall builtin.Recaller
	}{
		{"no embeddings configured", &fakeRecall{err: prefetch.ErrNoSimilarity}},
		{"no search wired", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			diary := &countingDiary{entries: []learning.DiaryEntry{{Kind: "long", Content: "a note"}}}
			tool := registered(t, builtin.Deps{Fleet: fleettime.New(nil, nil), Diary: diary, Recall: tc.recall},
				builtin.RefreshMemoryTool)
			res := callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{"context_hint": "the deploy freeze"})
			if !res.Failed || tools.RefusalOf(res) != tools.RefusalUnavailable {
				t.Fatalf("a hint with no search answered %+v, want an unavailable refusal", res)
			}
			if !strings.Contains(res.Output, "without `context_hint`") || strings.Contains(res.Output, "a note") {
				t.Errorf("the refusal = %q, want it to point at the call without a hint and list nothing", res.Output)
			}
		})
	}
}

// THE PLAIN LIST IS HELD TO THE TURN'S SENDERS: a preference note is shown only
// on a turn its person speaks in, and one naming nobody never, whatever the
// store hands back — a row carried in from a peer is held to the rule too.
//
// Mutation: drop the tool's ShownTo pass, or read with no senders, and this
// goes red.
func TestRefreshMemoryShowsAPreferenceOnlyToItsPerson(t *testing.T) {
	t.Parallel()
	morgan := learning.Subject{ExternalID: "U1", Platform: "slack", Name: "Morgan"}
	sam := learning.Subject{ExternalID: "U2", Platform: "slack", Name: "Sam"}
	diary := &countingDiary{entries: []learning.DiaryEntry{
		{Kind: "long", Content: "deploys go out on thursdays"},
		{Kind: "long", About: learning.AboutPreference, Person: morgan, Content: "Morgan wants tables"},
		{Kind: "long", About: learning.AboutPreference, Person: sam, Content: "Sam wants bullets"},
		{Kind: "long", About: learning.AboutPreference, Content: "wants replies in French"},
	}}
	tool := registered(t, builtin.Deps{Fleet: fleettime.New(nil, nil), Diary: diary},
		builtin.RefreshMemoryTool)
	turn := turnFor(t, "agent-ceo")
	turn.Senders = []types.CanonicalIdentity{{ExternalID: "U1", Platform: "slack", DisplayName: "Morgan"}}

	res := callFor(t, tool, turn, nil)
	if !strings.Contains(res.Output, "thursdays") || !strings.Contains(res.Output, "Morgan wants tables") {
		t.Fatalf("output = %q, want the company note and Morgan's preference", res.Output)
	}
	if strings.Contains(res.Output, "Sam wants") || strings.Contains(res.Output, "French") {
		t.Fatalf("a preference about somebody not asking, or nobody, was shown:\n%s", res.Output)
	}
	if !slices.Equal(diary.held.Senders, []learning.Subject{morgan}) {
		t.Errorf("the read was held to %+v, want the turn's sender", diary.held.Senders)
	}
}

// A PREFERENCE NAMES ITS PERSON, ONE OF THE TURN'S SENDERS, and nothing else
// names anybody: a preference with no `person`, or one naming somebody not
// asking, is refused naming the field and listing who may be named; `person`
// on any other note is refused naming the field; a preference naming a sender
// is kept with that sender as its person.
//
// Mutation: keep a preference with no person, or accept `person` on a company
// note, and this goes red.
func TestReflectAndPersistKeepsAPreferenceOnlyAboutASender(t *testing.T) {
	t.Parallel()
	d := &countingDiary{}
	tool := registered(t, builtin.Deps{Fleet: fleettime.New(nil, nil), Diary: d}, builtin.ReflectAndPersistTool)
	turn := turnFor(t, "agent-ceo")
	turn.Senders = []types.CanonicalIdentity{{ExternalID: "U1", Platform: "slack", DisplayName: "Morgan"}}

	for _, tc := range []struct {
		name string
		args map[string]any
		want []string
	}{
		{"a preference with no person", map[string]any{"content": "Wants tables.", "about": "preference"},
			[]string{"`person`", "slack:U1"}},
		{"a preference about somebody not asking", map[string]any{"content": "Wants tables.",
			"about": "preference", "person": "slack:U9"}, []string{"`person`", "slack:U1"}},
		{"a person on a company note", map[string]any{"content": "Deploys on Thursdays.",
			"person": "slack:U1"}, []string{"`person`"}},
	} {
		res := callFor(t, tool, turn, tc.args)
		if !res.Failed {
			t.Fatalf("%s was kept: %q", tc.name, res.Output)
		}
		for _, want := range tc.want {
			if !strings.Contains(res.Output, want) {
				t.Errorf("%s: the refusal %q does not name %s", tc.name, res.Output, want)
			}
		}
	}
	if len(d.wrote) != 0 {
		t.Fatalf("a refused note was kept: %+v", d.wrote)
	}

	if res := callFor(t, tool, turn, map[string]any{"content": "Wants tables.", "about": "preference",
		"person": "slack:U1"}); res.Failed {
		t.Fatalf("a preference about the sender was refused: %q", res.Output)
	}
	want := learning.Subject{ExternalID: "U1", Platform: "slack", Name: "Morgan"}
	if len(d.wrote) != 1 || d.wrote[0].Person != want || d.wrote[0].About != learning.AboutPreference {
		t.Fatalf("kept %+v, want one preference about Morgan", d.wrote)
	}
}

// fakeRecall stands in for the turn-start prefetch's searches.
type fakeRecall struct {
	hits []learning.Hit
	// unsearched is how many of the seat's turns the search says it could
	// not reach.
	unsearched int
	notes      []learning.DiaryEntry
	err        error
	text       string
	hint       string
	senders    []learning.Subject
	limit      int
}

func (f *fakeRecall) RecallEpisodes(_ context.Context, _ *org.Role, text string, limit int) (learning.EpisodeSearch, error) {
	f.text, f.limit = text, limit
	if f.err != nil {
		return learning.EpisodeSearch{}, f.err
	}
	return learning.EpisodeSearch{Hits: f.hits, Unsearched: f.unsearched}, nil
}

func (f *fakeRecall) SearchMemories(_ context.Context, _ *org.Role, _, hint string,
	senders []learning.Subject, limit int,
) ([]learning.DiaryEntry, error) {
	f.hint, f.senders, f.limit = hint, senders, limit
	if f.err != nil {
		return nil, f.err
	}
	return f.notes, nil
}

// countingDiary is a store that hands back every note it holds, recording what
// its recency read was asked for and what was written.
type countingDiary struct {
	entries []learning.DiaryEntry
	wrote   []learning.DiaryEntry
	limit   int
	held    learning.Currency
}

func (c *countingDiary) Write(_ context.Context, e learning.DiaryEntry) error {
	c.wrote = append(c.wrote, e)
	return nil
}

func (c *countingDiary) RecentHeldTo(_ context.Context, _ string, held learning.Currency, _ fleettime.Clock,
	limit int) ([]learning.DiaryEntry, error) {
	c.limit, c.held = limit, held
	return c.entries, nil
}
