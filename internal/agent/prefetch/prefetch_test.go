package prefetch_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/compact"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
)

// ── the fakes ──

// aux answers the auxiliary calls, recording what it was asked.
type aux struct {
	mu      sync.Mutex
	answers []string
	asked   []llm.Request
	err     error
}

func (a *aux) Complete(_ context.Context, r llm.Request) (*llm.Completion, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, r)
	if a.err != nil {
		return nil, a.err
	}
	if len(a.answers) == 0 {
		return &llm.Completion{}, nil
	}
	answer := a.answers[0]
	if len(a.answers) > 1 {
		a.answers = a.answers[1:]
	}
	return &llm.Completion{Content: answer}, nil
}

func (a *aux) Model() string { return "aux-model" }

func (a *aux) prompts() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, 0, len(a.asked))
	for _, r := range a.asked {
		var b strings.Builder
		for _, m := range r.Messages {
			b.WriteString(m.Content + "\n")
		}
		out = append(out, b.String())
	}
	return out
}

func (a *aux) calls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.asked)
}

// models is the auxiliary seam, recording the attribution each call states
// when uses is set.
type models struct {
	provider llm.Provider
	uses     *useLog
}

func (m models) Auxiliary(_ *org.Role, use auxspend.Use) (chain.Member, error) {
	m.uses.add(use)
	if m.provider == nil {
		return chain.Member{}, errors.New("no auxiliary model")
	}
	return chain.Member{Key: "aux", Provider: m.provider}, nil
}

// useLog is every attribution the seam was handed. A POINTER, because the
// fake is a value in struct literals throughout.
type useLog struct {
	mu   sync.Mutex
	uses []auxspend.Use
}

func (l *useLog) add(u auxspend.Use) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.uses = append(l.uses, u)
}

func (l *useLog) all() []auxspend.Use {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.uses)
}

type diary struct {
	hits   []learning.DiaryHit
	recent []learning.DiaryEntry
	err    error

	// marked collects the ids handed to MarkRetrieved. A POINTER because
	// the fake is used as a value in struct literals throughout, so a
	// plain slice field would record into a copy the test cannot see.
	marked *retrievalLog
}

// Recall refuses what the real one refuses: a query with no vector, or one
// that does not say which model the vector came from.
func (d diary) Recall(_ context.Context, _ string, q learning.RecallQuery,
	_ fleettime.Clock) ([]learning.DiaryHit, error) {
	if len(q.Embedding) == 0 || q.Model == "" {
		return nil, learning.ErrNoEmbedding
	}
	var hits []learning.DiaryHit
	for _, h := range d.hits {
		if !h.Entry.HeldBack(q.Held) {
			hits = append(hits, h)
		}
	}
	return hits, d.err
}

// RecentHeldTo leaves out what c holds back, as the real one's query does.
func (d diary) RecentHeldTo(_ context.Context, _ string, c learning.Currency, _ fleettime.Clock,
	_ int) ([]learning.DiaryEntry, error) {
	var out []learning.DiaryEntry
	for _, e := range d.recent {
		if !e.HeldBack(c) {
			out = append(out, e)
		}
	}
	return out, d.err
}

// Hold counts what c holds back among the recent notes.
func (d diary) Hold(_ context.Context, _ string, c learning.Currency, _ fleettime.Clock,
	_ time.Time) (int, error) {
	n := 0
	for _, e := range d.recent {
		if e.HeldBack(c) {
			n++
		}
	}
	return n, d.err
}

// MarkRetrieved honours ctx, like the real one: store.ExecContext refuses a
// dead context, so a fake that recorded regardless would make the detach
// untestable — the mark would "land" whether or not it was detached.
func (d diary) MarkRetrieved(ctx context.Context, ids []string, at fleettime.Started) {
	if d.marked == nil || ctx.Err() != nil {
		return
	}
	d.marked.record(ids, at)
}

// retrievalLog is what the fake diary saw marked, across goroutines: the
// mark is a DETACHED write, so it does not run on the caller's goroutine
// ordering and a plain slice would be a race under -race.
type retrievalLog struct {
	mu   sync.Mutex
	ids  []string
	at   fleettime.Started
	call int
}

func (l *retrievalLog) record(ids []string, at fleettime.Started) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ids = append(l.ids, ids...)
	l.at = at
	l.call++
}

func (l *retrievalLog) seen() ([]string, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.ids), l.call
}

func (l *retrievalLog) stamped() fleettime.Started {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at
}

type episodes struct {
	hits []learning.Hit
	err  error

	// unsearched is how many turns have no vector of any model but
	// searchedModel.
	unsearched    int
	searchedModel string
}

// Recall refuses what the real one refuses, as the diary fake does.
func (e episodes) Recall(_ context.Context, q learning.RecallQuery) ([]learning.Hit, error) {
	if len(q.Embedding) == 0 || q.Model == "" {
		return nil, learning.ErrNoEmbedding
	}
	return e.hits, e.err
}

// Unsearchable answers for the model the turns were embedded under: none of
// them is outside a search of it, and every one is outside a search of any
// other — what a company that moved models has.
func (e episodes) Unsearchable(_ context.Context, _, model string) (int, error) {
	if e.err != nil {
		return 0, e.err
	}
	if model == e.searchedModel {
		return 0, nil
	}
	return e.unsearched, nil
}

type counterparties struct {
	byExternal map[string]learning.Profile
	err        error
}

func (c counterparties) Get(_ context.Context, _ string, s learning.Subject) (learning.Profile, bool, error) {
	if c.err != nil {
		return learning.Profile{}, false, c.err
	}
	p, ok := c.byExternal[s.ExternalID]
	return p, ok, nil
}

type skills struct {
	rows []learning.Skill
	err  error
}

func (s skills) List(context.Context, string, learning.ListOptions) ([]learning.Skill, error) {
	return s.rows, s.err
}

// searcher is a knowledge backend that records the query it was given.
type searcher struct {
	mu      sync.Mutex
	hits    []knowledge.Hit
	queries []knowledge.Query
	cannot  bool

	// unsearched is a search that did not run: no hits and no mode
	// served, which every reader of the outcome renders as "could not be
	// searched".
	unsearched bool

	// building reports the backend's index as still catching up. A real
	// one that keeps no index does not implement this at all, which is
	// why the fetcher reaches it through an optional interface — the
	// method is here unconditionally because a fake cannot be two types.
	building bool
}

func (s *searcher) Backend() string { return "fake" }

func (s *searcher) CanSearch(*org.Role, *org.Organization) bool { return !s.cannot }

func (s *searcher) Building(context.Context) bool { return s.building }

func (s *searcher) Search(_ context.Context, q knowledge.Query) knowledge.Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries = append(s.queries, q)
	if s.unsearched {
		return knowledge.Result{Outcome: knowledge.Outcome{
			Coverage: knowledge.Coverage{Nodes: []knowledge.NodeCoverage{}},
		}}
	}
	return knowledge.Result{Hits: s.hits, Outcome: knowledge.Outcome{
		ServedMode: knowledge.ModeKeyword,
		Coverage:   knowledge.Coverage{Nodes: []knowledge.NodeCoverage{}, Complete: true},
	}}
}

func (s *searcher) asked() []knowledge.Query {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]knowledge.Query(nil), s.queries...)
}

// ── the fixture ──

func company(t *testing.T) (*org.Organization, *org.Role) {
	t.Helper()
	o := &org.Organization{Name: "Nimbus", Units: []*org.Unit{{
		Name: "Engineering", Lead: "lead",
		Roles: []*org.Role{{Name: "Tech Lead", DeclaredHandle: "lead"}},
	}}}
	o.Normalize()
	return o, o.Role("lead")
}

// triageScaffold stands in for the guidance an integration's prompt wraps
// around a message before the executor sees it — the part of the task no
// relevance judgement may read.
const triageScaffold = "## Triage — decide BEFORE replying\n\"@PM open a ticket for @SWE\" → addressee = PM"

// theAsk is what the fixture turn was asked.
const theAsk = "fix the login redirect loop on staging"

// turnAux is the fixture turn's attribution: the turn stage, its run, its
// unit of work and its tally.
var turnAux = auxspend.Use{Stage: types.AuxStageTurn, TurnID: "turn-1", WorkKey: "wk-1",
	Tally: auxspend.NewTally()}

func request(t *testing.T) prefetch.Request {
	t.Helper()
	o, seat := company(t)
	return prefetch.Request{
		Seat: seat, AgentID: "agent-1", Org: o,
		Task: triageScaffold + "\n\n**Message:** " + theAsk,
		Ask:  prefetch.PlainAsk(theAsk),
		Aux:  turnAux,
		Senders: []learning.Subject{
			{ExternalID: "U1", Platform: "chat", Name: "Ana Ruiz"},
		},
	}
}

func memory(id, content string) learning.DiaryEntry {
	return learning.DiaryEntry{
		ID: id, AgentID: "agent-1", Kind: learning.DiaryLong, Content: content,
		CreatedAt: startedAt(time.Now().Add(-time.Hour)),
	}
}

func embeds(context.Context, string) (learning.Vector, error) {
	return learning.Vector{Values: []float32{0.1, 0.2}, Model: "m"}, nil
}

func fetch(t *testing.T, src prefetch.Sources, r prefetch.Request) prefetch.Blocks {
	t.Helper()
	return prefetch.New(src).Fetch(t.Context(), r)
}

// ── every block degrades, and most of them to nothing ──

// A NIL SOURCE IS A SUPPORTED CONFIGURATION, not a degraded one: a company
// with reflection off or no knowledge backend has exactly this, and a turn
// must still start.
func TestTheZeroSourcesRenderNothingAndDoNotPanic(t *testing.T) {
	t.Parallel()
	blocks := fetch(t, prefetch.Sources{}, request(t))
	if !blocks.Empty() {
		t.Fatalf("blocks = %+v, want all empty", blocks)
	}
}

func TestASeatlessRequestRendersNothing(t *testing.T) {
	t.Parallel()
	blocks := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil), Diary: diary{recent: []learning.DiaryEntry{
		memory("m1", "always use semantic commits")}}}, prefetch.Request{})
	if !blocks.Empty() {
		t.Fatalf("blocks = %+v, want all empty", blocks)
	}
}

// A STORE THAT RAISES COSTS ITS BLOCK, never the turn.
func TestEveryStoreFailureCostsOnlyItsOwnBlock(t *testing.T) {
	t.Parallel()
	failing := errors.New("the database is unhappy")
	blocks := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:          diary{err: failing},
		Episodes:       episodes{err: failing},
		Counterparties: counterparties{err: failing},
		Skills:         skills{err: failing},
		// A CHAT SURFACE THAT REFUSES is the same class of failure, and
		// on a trigger with no thread it must render nothing at all
		// rather than a hint: a seat woken by a webhook told its thread
		// could not be read goes looking for a thread that never
		// existed.
		Threads: &threads{refuse: true},
		Models:  models{provider: &aux{answers: []string{"[0]"}}},
		Embed:   embeds,
	}, request(t))
	if !blocks.Empty() {
		t.Fatalf("blocks = %+v, want all empty", blocks)
	}
}

// The SIX blocks run CONCURRENTLY, so a panic in any one of them would take
// the process down rather than the turn — and these renderers decode model
// output and index with numbers an LLM produced.
//
// EVERY SOURCE, because the guard is per BLOCK: one goroutine each with its own
// deferred recover, so a case covering one source says nothing about the other
// five. The sixth is the chat thread, in
// TestAPanickingThreadReaderCostsOnlyItsOwnBlock next door, where it sits with
// the three extra facts its block carries and that its recover has to clear
// alongside the prose.
func TestAPanickingSourceCostsOnlyItsOwnBlock(t *testing.T) {
	t.Parallel()
	// TWO healthy neighbours, so whichever one a case replaces there is
	// still a sibling left to prove the turn kept the rest of its context.
	healthy := func() prefetch.Sources {
		return prefetch.Sources{
			Skills: skills{rows: []learning.Skill{
				{Name: "ship-a-fix", Description: "the release checklist"}}},
			Counterparties: counterparties{byExternal: map[string]learning.Profile{
				"U1": {Subject: learning.Subject{ExternalID: "U1", Platform: "chat", Name: "Ana Ruiz"},
					InteractionCount: 3, Traits: map[string]any{"tone": "terse"}},
			}},
			Models: models{provider: &aux{answers: []string{"[0]"}}},
			Embed:  embeds,
		}
	}
	cases := []struct {
		name    string
		install func(*prefetch.Sources, *reached)
		block   func(prefetch.Blocks) string
		// sibling is the neighbour that must have survived. Nil takes the
		// skills block, which is every case but the skills one's own.
		sibling func(prefetch.Blocks) string
	}{{
		name:    "diary",
		install: func(s *prefetch.Sources, r *reached) { s.Diary, s.Fleet = panickingDiary{r}, fleettime.New(nil, nil) },
		block:   func(b prefetch.Blocks) string { return b.PersonalMemory },
	}, {
		name:    "knowledge",
		install: func(s *prefetch.Sources, r *reached) { s.Knowledge = panickingSearcher{r} },
		block:   func(b prefetch.Blocks) string { return b.RelevantKnowledge },
	}, {
		name:    "episodes",
		install: func(s *prefetch.Sources, r *reached) { s.Episodes = panickingEpisodes{r} },
		block:   func(b prefetch.Blocks) string { return b.EpisodeRecall },
	}, {
		name:    "counterparties",
		install: func(s *prefetch.Sources, r *reached) { s.Counterparties = panicking{r} },
		block:   func(b prefetch.Blocks) string { return b.CounterpartyProfile },
	}, {
		name:    "skills",
		install: func(s *prefetch.Sources, r *reached) { s.Skills = panickingSkills{r} },
		block:   func(b prefetch.Blocks) string { return b.SynthesizedSkills },
		sibling: func(b prefetch.Blocks) string { return b.CounterpartyProfile },
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := healthy()
			var asked reached
			tc.install(&src, &asked)
			blocks := fetch(t, src, request(t))
			// THE SOURCE WAS ACTUALLY REACHED. An empty block is what a
			// source nobody asked renders too, so without this a case
			// passes by never exercising the guard it is named for — a
			// gate moving in front of one of these sources would leave
			// six green tests covering nothing.
			if !asked.hit.Load() {
				t.Fatalf("the %s source was never asked, so no panic was recovered",
					tc.name)
			}
			if got := tc.block(blocks); got != "" {
				t.Fatalf("the panicking %s source rendered %q", tc.name, got)
			}
			sibling := blocks.SynthesizedSkills
			if tc.sibling != nil {
				sibling = tc.sibling(blocks)
			}
			if sibling == "" {
				t.Fatalf("a sibling block was lost to the panicking %s source: %+v",
					tc.name, blocks)
			}
		})
	}
	// AND THE SKILLS BLOCK'S IDS GO WITH ITS PROSE, which is the one output
	// besides the thread's that a recover has to clear as well: ids naming a
	// menu that never rendered are reported to the curator as skills the
	// turn used.
	var asked reached
	blocks := fetch(t, prefetch.Sources{Skills: panickingSkills{&asked}}, request(t))
	if !asked.hit.Load() {
		t.Fatal("the skills source was never asked, so no panic was recovered")
	}
	if len(blocks.SkillIDs) != 0 {
		t.Errorf("the panicking skills source reported %v as offered", blocks.SkillIDs)
	}
}

// reached records that a panicking source was actually asked.
//
// ATOMIC because the blocks render on their own goroutines, and the whole
// suite runs under the detector. It is what keeps each case two-sided: an
// empty block is also what a source nobody consulted produces.
type reached struct{ hit atomic.Bool }

// mark records the call and hands back the panic value, so the fake below can
// still end in a panic statement.
func (r *reached) mark(what string) string {
	r.hit.Store(true)
	return what
}

type panicking struct{ *reached }

func (p panicking) Get(context.Context, string, learning.Subject) (learning.Profile, bool, error) {
	panic(p.mark("a malformed profile"))
}

type panickingDiary struct{ *reached }

func (p panickingDiary) Recall(context.Context, string, learning.RecallQuery,
	fleettime.Clock) ([]learning.DiaryHit, error) {
	panic(p.mark("a malformed diary row"))
}

func (p panickingDiary) RecentHeldTo(context.Context, string, learning.Currency, fleettime.Clock,
	int) ([]learning.DiaryEntry, error) {
	panic(p.mark("a malformed diary row"))
}

func (p panickingDiary) Hold(context.Context, string, learning.Currency, fleettime.Clock,
	time.Time) (int, error) {
	panic(p.mark("a malformed diary row"))
}

func (panickingDiary) MarkRetrieved(context.Context, []string, fleettime.Started) {}

// panickingSearcher fails where a knowledge backend actually can: the search
// itself, past the two gates that decide whether to make one.
type panickingSearcher struct{ *reached }

func (panickingSearcher) Backend() string { return "fake" }

func (panickingSearcher) CanSearch(*org.Role, *org.Organization) bool { return true }

func (p panickingSearcher) Search(context.Context, knowledge.Query) knowledge.Result {
	panic(p.mark("a malformed hit"))
}

type panickingEpisodes struct{ *reached }

func (p panickingEpisodes) Recall(context.Context, learning.RecallQuery) ([]learning.Hit, error) {
	panic(p.mark("a malformed episode"))
}

func (p panickingEpisodes) Unsearchable(context.Context, string, string) (int, error) {
	panic(p.mark("a malformed episode count"))
}

type panickingSkills struct{ *reached }

func (p panickingSkills) List(context.Context, string, learning.ListOptions) ([]learning.Skill, error) {
	panic(p.mark("a malformed skill"))
}

// ── personal memory ──

func TestTheFilterDecidesWhichMemoriesReachThePrompt(t *testing.T) {
	t.Parallel()
	model := &aux{answers: []string{"[1]"}}
	blocks := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{recent: []learning.DiaryEntry{
			memory("m1", "Sam prefers very short replies"),
			memory("m2", "always use semantic commit messages"),
		}},
		Models: models{provider: model},
	}, request(t))

	if !strings.Contains(blocks.PersonalMemory, "semantic commit") {
		t.Fatalf("the selected memory is missing:\n%s", blocks.PersonalMemory)
	}
	if strings.Contains(blocks.PersonalMemory, "Sam prefers") {
		t.Fatalf("an unselected memory reached the prompt:\n%s", blocks.PersonalMemory)
	}
	// Every auxiliary pass here is a filter, a rewrite or a summary, and it
	// wants text back: a tool on the surface invites a model to call it and
	// answer nothing, which renders as an empty block with no error.
	model.mu.Lock()
	defer model.mu.Unlock()
	if len(model.asked) != 1 || model.asked[0].Tools != nil {
		t.Errorf("asked %+v, want one call offering no tools", model.asked)
	}
}

// THE SENDER IS NAMED IN THE FILTER PROMPT. Without it the filter has only
// whatever platform ids appear in the task body, and rule 3 — the one hard
// subject filter — becomes unenforceable.
func TestTheFilterIsToldWhoTriggeredTheTurn(t *testing.T) {
	t.Parallel()
	model := &aux{answers: []string{"[]"}}
	fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:  diary{recent: []learning.DiaryEntry{memory("m1", "a memory")}},
		Models: models{provider: model},
	}, request(t))

	prompts := model.prompts()
	if len(prompts) == 0 {
		t.Fatal("the filter was never asked")
	}
	// WITH THE IDENTITY, not the name alone: the post-turn classifier
	// writes a fact as "Ana Ruiz (chat:U1) prefers …", and rule 3 matches
	// this line against that form.
	if !strings.Contains(prompts[0], "Current sender: Ana Ruiz (chat:U1)\n") {
		t.Fatalf("the filter was not told the sender in the form a memory names them:\n%s", prompts[0])
	}
	// And its instructions point rule 3 at that line BY ITS LABEL: a line
	// the system prompt calls something else is a sender the model has no
	// reason to connect to the rule that needs one.
	if system := model.asked[0].Messages[0].Content; !strings.Contains(system, `"Current sender:"`) {
		t.Errorf("the filter's instructions never name the sender line:\n%s", system)
	}
}

// THE FILTER NAMES A SENDER AS THE DECIDER ATTRIBUTED THEM. The persist
// decider files a fact under its requester as [learning.Subject.Label] names
// them, and the filter's subject rule rejects a memory about somebody not party
// to the task, so the sender line must name each person the same way, and two
// people of one name on two surfaces must read as two people: a line that read
// "Sam" for both, beside memories filed under "Sam (slack:U1)" and "Sam
// (github:sam)", would apply a preference about one to the other.
func TestTheFilterNamesASenderAsTheDeciderAttributesThem(t *testing.T) {
	t.Parallel()
	senders := []learning.Subject{
		learning.SubjectOf(types.CanonicalIdentity{DisplayName: "Sam", ExternalID: "U1", Platform: "slack"}),
		learning.SubjectOf(types.CanonicalIdentity{DisplayName: "Sam", ExternalID: "sam", Platform: "github"}),
	}
	r := request(t)
	r.Senders = senders
	model := &aux{answers: []string{"[]"}}
	fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:  diary{recent: []learning.DiaryEntry{memory("m1", "a memory")}},
		Models: models{provider: model},
	}, r)
	prompts := model.prompts()
	if len(prompts) == 0 {
		t.Fatal("the filter was never asked")
	}
	want := "Current sender: " + senders[0].Label() + ", " + senders[1].Label() + "\n"
	if !strings.Contains(prompts[0], want) || senders[0].Label() == senders[1].Label() {
		t.Fatalf("the filter does not name each sender as the decider does (%q):\n%s", want, prompts[0])
	}
}

// NO UNFILTERED FALLBACK. Falling back to "the most recent eight" would leak
// a memory about one person into a turn triggered by another — the exact
// failure the filter exists to prevent, reappearing on the transient
// outages nobody watches for.
func TestAnUnavailableFilterSurfacesNoMemoryAtAll(t *testing.T) {
	t.Parallel()
	stored := diary{recent: []learning.DiaryEntry{
		memory("m1", "Sam prefers very short replies")}}

	for _, tc := range []struct {
		name string
		src  prefetch.Sources
	}{
		{"no model configured", prefetch.Sources{Fleet: fleettime.New(nil, nil), Diary: stored}},
		{"the model refused", prefetch.Sources{Fleet: fleettime.New(nil, nil), Diary: stored,
			Models: models{provider: &aux{err: errors.New("503")}}}},
		{"the model answered nothing", prefetch.Sources{Fleet: fleettime.New(nil, nil), Diary: stored,
			Models: models{provider: &aux{answers: []string{""}}}}},
		{"the model answered nonsense", prefetch.Sources{Fleet: fleettime.New(nil, nil), Diary: stored,
			Models: models{provider: &aux{answers: []string{"I think memory 1"}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := fetch(t, tc.src, request(t)).PersonalMemory
			if strings.Contains(got, "Sam prefers") {
				t.Fatalf("an unfiltered memory reached the prompt:\n%s", got)
			}
		})
	}
}

// A seat with memories and nothing selected gets the HINT; a seat with no
// memories gets nothing, because there is no filter to re-run.
func TestTheEmptyHintSeparatesNothingSelectedFromNothingStored(t *testing.T) {
	t.Parallel()
	selected := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:  diary{recent: []learning.DiaryEntry{memory("m1", "a memory")}},
		Models: models{provider: &aux{answers: []string{"[]"}}},
	}, request(t)).PersonalMemory
	if selected != prefetch.EmptyMemoryHint {
		t.Fatalf("a seat with memories and none selected got %q", selected)
	}

	fresh := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:  diary{},
		Models: models{provider: &aux{answers: []string{"[]"}}},
	}, request(t)).PersonalMemory
	if fresh != "" {
		t.Fatalf("a seat with no memories got %q", fresh)
	}
}

// AN INDEX OUTSIDE THE POOL IS NOT AN ANSWER. Acting on it would surface an
// unrelated memory or panic, both worse than an empty block.
func TestAnOutOfRangeSelectionIsRefused(t *testing.T) {
	t.Parallel()
	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{recent: []learning.DiaryEntry{
			memory("m1", "the only memory")}},
		Models: models{provider: &aux{answers: []string{"[0, 7, -1, 0]"}}},
	}, request(t)).PersonalMemory

	if strings.Count(got, "the only memory") != 1 {
		t.Fatalf("a duplicate or phantom selection rendered:\n%s", got)
	}
}

// A SHORT MEMORY RENDERS ITS EXPIRY. Read as permanent it is worse than not
// having it: an agent still honouring last quarter's deploy freeze is
// confidently wrong.
func TestAShortLivedMemoryRendersItsExpiry(t *testing.T) {
	t.Parallel()
	expiring := learning.DiaryEntry{
		ID: "m1", AgentID: "agent-1", Kind: learning.DiaryShort,
		Content: "we are in a deploy freeze", CreatedAt: startedAt(time.Now()),
		TTLUntil: lapseAt(time.Now().Add(72 * time.Hour)),
	}
	model := &aux{answers: []string{"[0]"}}
	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:  diary{recent: []learning.DiaryEntry{expiring}},
		Models: models{provider: model},
	}, request(t)).PersonalMemory

	if !strings.Contains(got, "short-lived") || !strings.Contains(got, "expires") {
		t.Fatalf("a short memory rendered without its expiry:\n%s", got)
	}
	if !strings.Contains(model.prompts()[0], "[short-lived]") {
		t.Fatalf("the filter was not told the memory expires:\n%s", model.prompts()[0])
	}
}

// An expired memory is not a candidate at all — the store may still hold it
// until the sweep runs.
func TestAnExpiredMemoryIsNeverACandidate(t *testing.T) {
	t.Parallel()
	expired := learning.DiaryEntry{
		ID: "m1", AgentID: "agent-1", Kind: learning.DiaryShort,
		Content: "last quarter's freeze", CreatedAt: startedAt(time.Now().Add(-90 * 24 * time.Hour)),
		TTLUntil: lapseAt(time.Now().Add(-24 * time.Hour)),
	}
	model := &aux{answers: []string{"[0]"}}
	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:  diary{recent: []learning.DiaryEntry{expired}},
		Models: models{provider: model},
	}, request(t)).PersonalMemory

	if strings.Contains(got, "last quarter") {
		t.Fatalf("an expired memory reached the prompt:\n%s", got)
	}
	if model.calls() != 0 {
		t.Fatal("the filter was asked about a pool with nothing in it")
	}
}

// THE POOL IS A UNION: similarity finds what the task is about, recency
// finds the standing rules that match no particular task. Either alone
// misses a whole category.
func TestTheCandidatePoolUnionsSimilarityWithRecency(t *testing.T) {
	t.Parallel()
	// THREE MEMORIES AND THREE ROUTES: one only similarity finds, one only
	// recency finds, one both do. Anything less and dropping a half of the
	// union costs nothing observable.
	both := memory("m1", "the staging redirect is behind the new proxy")
	vectorOnly := memory("m3", "the old redirect rule was retired in March")
	recentOnly := memory("m2", "always use semantic commit messages")

	model := &aux{answers: []string{"[0, 1, 2]"}}
	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{
			hits:   []learning.DiaryHit{{Entry: both}, {Entry: vectorOnly}},
			recent: []learning.DiaryEntry{both, recentOnly},
		},
		Models: models{provider: model},
		Embed:  embeds,
	}, request(t)).PersonalMemory

	for _, want := range []string{"new proxy", "retired in March", "semantic commit"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the pool missed %q:\n%s", want, got)
		}
	}
	// DEDUPED: a memory found both ways is one memory, and rendering it
	// twice would spend the budget saying it twice.
	if strings.Count(got, "new proxy") != 1 {
		t.Fatalf("a memory found both ways rendered twice:\n%s", got)
	}
	// And the filter was shown three candidates, not four: the memory
	// found both ways appears once in the pool it judges.
	if got := strings.Count(model.prompts()[0], "new proxy"); got != 1 {
		t.Fatalf("the filter saw the same memory %d times:\n%s",
			got, model.prompts()[0])
	}
}

// ── the thin-trigger gate ──

// A POINTER IS NOT A TASK. Judging relevance against "PR #42 got a comment"
// spends a call to filter against a sentence with no content, so the three
// searches skip and say re-searching later is worth it — which is true
// precisely because recon makes the trigger real.
func TestAThinTriggerSkipsTheSearchesAndSaysWhy(t *testing.T) {
	t.Parallel()
	model := &aux{answers: []string{"[0]", "redirect staging"}}
	pages := &searcher{hits: []knowledge.Hit{{Title: "Staging runbook"}}}

	r := request(t)
	r.RequiresRecon = true
	blocks := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:     diary{recent: []learning.DiaryEntry{memory("m1", "a memory")}},
		Knowledge: pages,
		Episodes:  episodes{hits: []learning.Hit{{Episode: learning.Episode{TaskSummary: "a past turn"}}}},
		Models:    models{provider: model},
		Embed:     embeds,
	}, r)

	if blocks.PersonalMemory != prefetch.EmptyMemoryHint {
		t.Fatalf("memory = %q", blocks.PersonalMemory)
	}
	if blocks.RelevantKnowledge != prefetch.EmptyKnowledgeHint {
		t.Fatalf("knowledge = %q", blocks.RelevantKnowledge)
	}
	if blocks.EpisodeRecall != prefetch.EmptyRecallHint {
		t.Fatalf("recall = %q", blocks.EpisodeRecall)
	}
	if model.calls() != 0 {
		t.Fatalf("a thin trigger spent %d auxiliary calls", model.calls())
	}
	if len(pages.asked()) != 0 {
		t.Fatal("a thin trigger searched the knowledge base")
	}
}

// ── relevant knowledge ──

func TestTheModelWritesTheSearchQuery(t *testing.T) {
	t.Parallel()
	model := &aux{answers: []string{"login redirect loop staging proxy"}}
	pages := &searcher{hits: []knowledge.Hit{
		{Title: "Staging runbook", Snippet: "how the proxy is wired"}}}

	got := fetch(t, prefetch.Sources{
		Knowledge: pages, Models: models{provider: model},
	}, request(t)).RelevantKnowledge

	asked := pages.asked()
	if len(asked) != 1 || asked[0].Text != "login redirect loop staging proxy" {
		t.Fatalf("the search ran as %+v", asked)
	}
	if !strings.Contains(got, "Staging runbook") ||
		!strings.Contains(got, "how the proxy is wired") {
		t.Fatalf("the hit did not render:\n%s", got)
	}
	// THE POINTER IS THE POINT: a seat acting on a snippet would be acting
	// on the first two hundred characters of a runbook.
	if !strings.Contains(got, "look it up by title") {
		t.Fatalf("the block does not say to open the page:\n%s", got)
	}
}

// A SEARCH THAT NEVER RAN IS SAID, never shown as an empty block: no copy of
// the knowledge base answered it, and "no team documents surfaced" — which a
// seat reads as the company having written nothing about the task — is a claim
// a search that ran nothing cannot make. A search that ran and matched nothing
// still says that.
func TestAKnowledgeSearchThatNeverRanSaysItCouldNotSearch(t *testing.T) {
	t.Parallel()
	got := fetch(t, prefetch.Sources{
		Knowledge: &searcher{unsearched: true},
		Models:    models{provider: &aux{answers: []string{"staging proxy"}}},
	}, request(t)).RelevantKnowledge
	if got != prefetch.UnsearchedKnowledgeHint {
		t.Fatalf("a search that never ran rendered %q, want %q rather than "+
			"\"nothing surfaced\"", got, prefetch.UnsearchedKnowledgeHint)
	}

	got = fetch(t, prefetch.Sources{
		Knowledge: &searcher{},
		Models:    models{provider: &aux{answers: []string{"staging proxy"}}},
	}, request(t)).RelevantKnowledge
	if got != prefetch.EmptyKnowledgeHint {
		t.Fatalf("a search that ran and matched nothing rendered %q, want %q",
			got, prefetch.EmptyKnowledgeHint)
	}
}

// A QUERY THE MODEL WROTE PAST THE SEARCH'S BOUND IS NOT SEARCHED, and the
// block says the search did not run. Every surface holds a query to that
// bound, so the model that ignored "2-8 keywords" is not the one caller that
// slips a paragraph past it — and a query cut to fit would search on wherever
// the cut fell.
func TestAQueryPastTheBoundIsNotSearched(t *testing.T) {
	t.Parallel()
	pages := &searcher{hits: []knowledge.Hit{{Title: "Staging runbook"}}}
	got := fetch(t, prefetch.Sources{
		Knowledge: pages,
		Models: models{provider: &aux{answers: []string{
			strings.Repeat("staging ", knowledge.MaxQueryBytes/8+1)}}},
	}, request(t)).RelevantKnowledge
	if got != prefetch.UnsearchedKnowledgeHint {
		t.Fatalf("an over-long query rendered %q, want %q", got, prefetch.UnsearchedKnowledgeHint)
	}
	if asked := pages.asked(); len(asked) != 0 {
		t.Fatalf("an over-long query was searched: %+v", asked)
	}
}

// A chatty model prefixes an explanation or wraps the query in quotes, and
// both would be searched verbatim — a quoted query matches nothing.
func TestAChattyQueryIsReducedToItsFirstRealLine(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{
		"\n\n\"login redirect staging\"\n",
		"login redirect staging\nThat should find the runbook.",
		"'login redirect staging'",
	} {
		pages := &searcher{}
		fetch(t, prefetch.Sources{
			Knowledge: pages,
			Models:    models{provider: &aux{answers: []string{answer}}},
		}, request(t))
		asked := pages.asked()
		if len(asked) != 1 || asked[0].Text != "login redirect staging" {
			t.Fatalf("%q searched as %+v", answer, asked)
		}
	}
}

// THE CHEAP GATE FIRST: CanSearch does no I/O, and its whole job is to let
// the query call be skipped when the search is a guaranteed no-op.
func TestAGuaranteedEmptySearchSpendsNoModelCall(t *testing.T) {
	t.Parallel()
	model := &aux{answers: []string{"a query"}}
	got := fetch(t, prefetch.Sources{
		Knowledge: &searcher{cannot: true}, Models: models{provider: model},
	}, request(t)).RelevantKnowledge

	if got != "" {
		t.Fatalf("knowledge = %q", got)
	}
	if model.calls() != 0 {
		t.Fatalf("a gated search spent %d model calls", model.calls())
	}
}

// AUTO-DRAFTS ARE HIDDEN. Those pages are unreviewed proposals a synthesis
// pass wrote; an executor cannot tell one from a ratified runbook, and
// following one is how a draft becomes policy without anyone agreeing to it.
func TestTheSearchHidesUnreviewedDrafts(t *testing.T) {
	t.Parallel()
	pages := &searcher{}
	fetch(t, prefetch.Sources{
		Knowledge: pages, Models: models{provider: &aux{answers: []string{"q"}}},
	}, request(t))

	asked := pages.asked()
	if len(asked) != 1 ||
		!strings.Contains(strings.Join(asked[0].ExcludeAncestors, ","),
			knowledge.AutoDraftedParent) {
		t.Fatalf("the search did not exclude drafts: %+v", asked)
	}
}

// THE TURN START'S SEARCH SAYS IT IS ONE. Its scan is held to the turn
// start's budget (statelog.PrefetchScanBudget, `prefetch_slow`) and a
// deliberate search's to the interactive target, and the query is the one
// thing the node timing the scan is handed: unmarked, every prefetch scan was
// counted as somebody's deliberate search, and the turn-start alarm had no
// input at all.
//
// Mutation: drop Prefetch from the prefetch's query, and this fails.
func TestTheTurnStartsKnowledgeSearchIsMarkedAsAPrefetch(t *testing.T) {
	t.Parallel()
	pages := &searcher{}
	fetch(t, prefetch.Sources{
		Knowledge: pages, Models: models{provider: &aux{answers: []string{"q"}}},
	}, request(t))

	if asked := pages.asked(); len(asked) != 1 || !asked[0].Prefetch {
		t.Fatalf("the turn start searched %+v, want one search marked as the prefetch's", asked)
	}
}

func TestASearchThatFindsNothingSaysToLookAgain(t *testing.T) {
	t.Parallel()
	got := fetch(t, prefetch.Sources{
		Knowledge: &searcher{}, Models: models{provider: &aux{answers: []string{"q"}}},
	}, request(t)).RelevantKnowledge
	if got != prefetch.EmptyKnowledgeHint {
		t.Fatalf("knowledge = %q", got)
	}
}

// THE COUNT IS NOT DERIVABLE FROM THE BLOCK, which is the whole reason it is
// carried out separately: a search that ran and matched nothing renders the
// hint, which is non-empty prose. Told only "the block has bytes in it", the
// prefetch telemetry cannot tell a wired-up knowledge base with nothing to
// say from one surfacing six runbooks — so an operator watching hit rate for
// a misconfiguration sees the same number either way.
func TestTheKnowledgeCountSeparatesPagesFromTheEmptyHint(t *testing.T) {
	t.Parallel()
	found := fetch(t, prefetch.Sources{
		Knowledge: &searcher{hits: []knowledge.Hit{
			{Title: "Staging runbook", Snippet: "how the proxy is wired"},
			{Title: "Rollback drill", Snippet: "who to page"},
		}},
		Models: models{provider: &aux{answers: []string{"q"}}},
	}, request(t))
	if len(found.RelevantKnowledgePages) != 2 {
		t.Errorf("two pages rendered as %d hits", len(found.RelevantKnowledgePages))
	}

	empty := fetch(t, prefetch.Sources{
		Knowledge: &searcher{}, Models: models{provider: &aux{answers: []string{"q"}}},
	}, request(t))
	if empty.RelevantKnowledge == "" {
		t.Fatal("the empty search rendered no hint, so this case proves nothing")
	}
	if len(empty.RelevantKnowledgePages) != 0 || empty.RelevantKnowledgeQuery != "" {
		t.Errorf("the empty hint reported a read of %d pages for %q",
			len(empty.RelevantKnowledgePages), empty.RelevantKnowledgeQuery)
	}
}

// ── episode recall ──

func TestRecallRendersWhatAPastTurnWasAndHowItWent(t *testing.T) {
	t.Parallel()
	got := fetch(t, prefetch.Sources{
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{
			TaskSummary:   "fixed a redirect loop on staging",
			ToolSequence:  []string{"read_file", "delegate"},
			ReviewOutcome: "done",
		}}}},
		Embed: embeds,
	}, request(t)).EpisodeRecall

	for _, want := range []string{"redirect loop", "outcome: done",
		"read_file → delegate"} {
		if !strings.Contains(got, want) {
			t.Fatalf("recall is missing %q:\n%s", want, got)
		}
	}
}

// WHAT A PAST TURN WAS ASKED AND WHAT IT DID RIDE BESIDE ITS LABEL, and the
// label is said as what WOKE it. The label is the kind of event — every chat
// turn's reads "Message from <someone>" — so a block of labels told a seat
// three times that somebody had sent a message, and nothing of what it was
// asked or did about it; unmarked, it read as the question.
func TestRecallShowsWhatAPastTurnWasAskedAndDidBesideItsLabel(t *testing.T) {
	t.Parallel()
	got := fetch(t, prefetch.Sources{
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{
			TaskSummary:   "Message from Ana: Slack message",
			Ask:           "The staging deploy\nkeeps failing.",
			PlanSummary:   "Rolled staging back to v41 and\nposted the runbook fix in #ops.",
			ReviewOutcome: "done",
		}}}},
		Embed: embeds,
	}, request(t)).EpisodeRecall
	want := "- woken by: Message from Ana: Slack message (outcome: done)\n" +
		"  asked: The staging deploy keeps failing.\n" +
		"  what it did: Rolled staging back to v41 and posted the runbook fix in #ops."
	if got != want {
		t.Fatalf("recall =\n%s\nwant\n%s", got, want)
	}
}

// A LONG ACCOUNT IS CONDENSED, NEVER CUT. A turn's account of what it did is
// its final answer when no review wrote one, and an answer can be pages; the
// block is in the system prompt and re-sent every round, so past its bound the
// seat's auxiliary model rewrites it — marked as a rewrite — and the opening
// of it is never passed off as the whole.
func TestALongAccountIsCondensedNotCut(t *testing.T) {
	t.Parallel()
	long := "OPENING-" + strings.Repeat("the deploy log said ", 200) + "and the fix was the cache key."
	model := &aux{answers: []string{"fixed the cache key that broke the staging deploy"}}
	got := fetch(t, prefetch.Sources{
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{
			TaskSummary: "Message from Ana: Slack message", PlanSummary: long,
		}}}},
		Embed:   embeds,
		Compact: compact.New(models{provider: model}, compact.NewCache()),
	}, request(t)).EpisodeRecall
	for _, want := range []string{"fixed the cache key that broke the staging deploy", "condensed by a model"} {
		if !strings.Contains(got, want) {
			t.Fatalf("recall is missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "OPENING-") {
		t.Fatalf("the account's opening was carried alongside its rewrite:\n%s", got)
	}
	if model.calls() != 1 || !strings.Contains(model.prompts()[0], "and the fix was the cache key.") {
		t.Fatalf("the rewrite was not shown the whole account (%d calls)", model.calls())
	}
}

// AND ONE NO MODEL CAN CONDENSE IS NAMED BY ITS SIZE, never shown in part: a
// fragment reads as the whole account.
func TestAnAccountNoModelCanCondenseIsNamedNotCut(t *testing.T) {
	t.Parallel()
	long := "OPENING-" + strings.Repeat("the deploy log said ", 200)
	got := fetch(t, prefetch.Sources{
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{
			TaskSummary: "Message from Ana: Slack message", PlanSummary: long,
		}}}},
		Embed: embeds,
	}, request(t)).EpisodeRecall
	if strings.Contains(got, "OPENING-") || !strings.Contains(got, "what it did: (") ||
		!strings.Contains(got, "not shown") {
		t.Fatalf("recall = %q, want the account named by its size", got)
	}
}

// NO FALLBACK TO RECENCY. Recall's whole claim is "this resembles what you
// are doing now"; the three most recent turns carry no such claim, and an
// executor told they are similar work will treat them as precedent.
func TestRecallWithNoEmbeddingSurfacesNothing(t *testing.T) {
	t.Parallel()
	got := fetch(t, prefetch.Sources{
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{
			TaskSummary: "something recent"}}}},
	}, request(t)).EpisodeRecall
	if got != "" {
		t.Fatalf("recall = %q, want nothing without a similarity search", got)
	}
}

// The summary is OPTIONAL and its failure is free: the raw bullets are
// already usable, so a slow model costs verbosity rather than the block.
func TestTheEpisodeSummaryIsOptionalAndFailsSoft(t *testing.T) {
	t.Parallel()
	hits := episodes{hits: []learning.Hit{{Episode: learning.Episode{
		TaskSummary: "fixed a redirect loop on staging"}}}}

	off := fetch(t, prefetch.Sources{Episodes: hits, Embed: embeds,
		Models: models{provider: &aux{answers: []string{"a summary"}}},
	}, request(t)).EpisodeRecall
	if !strings.Contains(off, "redirect loop") {
		t.Fatalf("with summarising off, recall = %q", off)
	}

	on := fetch(t, prefetch.Sources{Episodes: hits, Embed: embeds,
		SummarizeEpisodes: true,
		Models:            models{provider: &aux{answers: []string{"- fixed staging redirects before"}}},
	}, request(t)).EpisodeRecall
	if !strings.Contains(on, "fixed staging redirects before") {
		t.Fatalf("with summarising on, recall = %q", on)
	}

	failed := fetch(t, prefetch.Sources{Episodes: hits, Embed: embeds,
		SummarizeEpisodes: true,
		Models:            models{provider: &aux{err: errors.New("503")}},
	}, request(t)).EpisodeRecall
	if !strings.Contains(failed, "redirect loop") {
		t.Fatalf("a failed summary lost the block: %q", failed)
	}
}

// THE SUMMARY READS THE ACCOUNTS WHOLE, AND NOTHING CONDENSES THEM FIRST. With
// the summary on, its briefing replaces the bullets, so condensing each long
// account to the reader's 600 bytes before it was up to three rewrites spent
// on text the summary threw away — and a summary written from rewrites. The
// accounts are condensed only where the bullets are what the seat is shown: a
// summary that did not answer.
func TestTheEpisodeSummaryReadsTheAccountsWholeAndPaysNoRewrite(t *testing.T) {
	t.Parallel()
	long := "OPENING-" + strings.Repeat("the deploy log said ", 200) + "and the fix was the cache key."
	hits := episodes{hits: []learning.Hit{{Episode: learning.Episode{
		TaskSummary: "Message from Ana: Slack message", PlanSummary: long}}}}

	model := &aux{answers: []string{"- fixed the cache key that broke staging"}}
	seam := models{provider: model}
	got := fetch(t, prefetch.Sources{Episodes: hits, Embed: embeds, SummarizeEpisodes: true,
		Models: seam, Compact: compact.New(seam, compact.NewCache()),
	}, request(t)).EpisodeRecall
	if got != "- fixed the cache key that broke staging" {
		t.Fatalf("recall = %q, want the summary", got)
	}
	prompts := model.prompts()
	if len(prompts) != 1 {
		t.Fatalf("the summary path made %d auxiliary calls, want the summary alone", len(prompts))
	}
	if !strings.Contains(prompts[0], "OPENING-") || !strings.Contains(prompts[0], "and the fix was the cache key.") {
		t.Fatalf("the summary was not shown the account whole:\n%s", prompts[0])
	}

	// A summary that does not answer leaves the bullets, and THOSE are
	// condensed: they are what the seat reads.
	failing := &aux{err: errors.New("503")}
	rewriter := &aux{answers: []string{"fixed the cache key"}}
	got = fetch(t, prefetch.Sources{Episodes: hits, Embed: embeds, SummarizeEpisodes: true,
		Models:  models{provider: failing},
		Compact: compact.New(models{provider: rewriter}, compact.NewCache()),
	}, request(t)).EpisodeRecall
	if !strings.Contains(got, "what it did: fixed the cache key") || strings.Contains(got, "OPENING-") {
		t.Fatalf("after a failed summary, recall = %q, want the condensed bullet", got)
	}
}

// timedAux records the deadline every auxiliary call is handed, and answers
// it — or fails it, after a pause, with err.
type timedAux struct {
	mu        sync.Mutex
	pause     time.Duration
	err       error
	answer    string
	deadlines []time.Time
}

func (a *timedAux) Model() string { return "aux-model" }

func (a *timedAux) Complete(ctx context.Context, _ llm.Request) (*llm.Completion, error) {
	deadline, _ := ctx.Deadline()
	a.mu.Lock()
	a.deadlines = append(a.deadlines, deadline)
	a.mu.Unlock()
	select {
	case <-time.After(a.pause):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if a.err != nil {
		return nil, a.err
	}
	return &llm.Completion{Content: a.answer}, nil
}

func (a *timedAux) seen() []time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.deadlines)
}

// THE EPISODE BLOCK WAITS ONE AUXILIARY DEADLINE FOR EVERYTHING IT ASKS A MODEL
// — its summary and the rewrites of the bullets a failed summary falls back to
// share it — so it is never the block every turn's start waits on. The bullets
// after a summary that did not answer were handed thirty seconds of their own,
// from the same seat's auxiliary chain that had just not answered, which put
// the block at a minute past the summary's thirty seconds.
func TestTheEpisodeBlockHoldsItsSummaryAndItsRewritesToOneDeadline(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("the deploy log said ", 200)
	hits := make([]learning.Hit, 3)
	for i := range hits {
		hits[i] = learning.Hit{Episode: learning.Episode{TaskSummary: "Message from Ana",
			Ask: strconv.Itoa(i) + " asked " + long, PlanSummary: strconv.Itoa(i) + " did " + long}}
	}
	summary := &timedAux{pause: 80 * time.Millisecond, err: errors.New("503")}
	rewrites := &timedAux{answer: "condensed"}
	got := fetch(t, prefetch.Sources{Episodes: episodes{hits: hits}, Embed: embeds,
		SummarizeEpisodes: true, Models: models{provider: summary},
		Compact: compact.New(models{provider: rewrites}, compact.NewCache()),
	}, request(t)).EpisodeRecall
	if !strings.Contains(got, "what it did: condensed") {
		t.Fatalf("after a failed summary, recall = %q, want the condensed bullets", got)
	}
	asked, rewritten := summary.seen(), rewrites.seen()
	if len(asked) != 1 || len(rewritten) != 2*len(hits) {
		t.Fatalf("%d summary calls and %d rewrites, want one and %d", len(asked),
			len(rewritten), 2*len(hits))
	}
	for i, deadline := range rewritten {
		if deadline.IsZero() || deadline.After(asked[0].Add(time.Millisecond)) {
			t.Fatalf("rewrite %d was handed a deadline %v past the summary's: the bullets "+
				"waited a deadline of their own after the summary had spent one",
				i, deadline.Sub(asked[0]))
		}
	}
}

// EVERY TURN-START CALL IS THE TURN'S OWN, under its own purpose: the seam
// files each call's spend under the attribution it is handed, so a call
// handed the turn's identity without its purpose — or one handed none — is
// spend that every breakdown shows against the wrong line or refuses
// outright. The memory filter, the knowledge query, the episode summary and
// the rewrite of a long account each name themselves and carry the run, its
// work key and its tally.
func TestEveryTurnStartCallIsFiledUnderTheTurnAndItsPurpose(t *testing.T) {
	t.Parallel()
	uses := &useLog{}
	// PAST THE SUMMARY'S OWN INPUT BOUND, so even with the summary on the
	// account is rewritten before the summary reads it.
	long := strings.Repeat("the deploy log said ", 1200)
	model := &aux{answers: []string{"[0]"}}
	seam := models{provider: model, uses: uses}
	fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:     diary{recent: []learning.DiaryEntry{memory("m1", "always use semantic commits")}},
		Knowledge: &searcher{hits: []knowledge.Hit{{Title: "Staging runbook"}}},
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{
			TaskSummary: "fixed a redirect loop on staging", PlanSummary: long}}}},
		Embed:             embeds,
		SummarizeEpisodes: true,
		Models:            seam,
		Compact:           compact.New(seam, compact.NewCache()),
	}, request(t))

	seen := map[types.AuxPurpose]bool{}
	for _, use := range uses.all() {
		if err := use.Validate(); err != nil {
			t.Errorf("a turn-start call states an attribution the seam refuses: %v", err)
		}
		if use.Stage != types.AuxStageTurn || use.TurnID != "turn-1" || use.WorkKey != "wk-1" ||
			use.Tally != turnAux.Tally {
			t.Errorf("%s was filed as %+v, want the turn's own attribution", use.Purpose, use)
		}
		seen[use.Purpose] = true
	}
	for _, want := range []types.AuxPurpose{
		types.AuxMemoryFilter, types.AuxKnowledgeQuery, types.AuxEpisodeSummary,
		types.AuxCondense(string(compact.KindOutcome)),
	} {
		if !seen[want] {
			t.Errorf("no call was filed under %s (saw %v)", want, seen)
		}
	}
}

// ── counterparty ──

// ONE BLOCK PER DISTINCT SENDER: a coalesced trigger is several people
// speaking, and profiling only the latest hands the executor a profile of
// whoever spoke last while it answers all of them.
func TestEverySenderWithAProfileIsRendered(t *testing.T) {
	t.Parallel()
	r := request(t)
	r.Senders = []learning.Subject{
		{ExternalID: "U1", Platform: "chat", Name: "Ana Ruiz"},
		{ExternalID: "U2", Platform: "chat", Name: "Morgan Okafor"},
		{ExternalID: "U1", Platform: "chat", Name: "Ana Ruiz"},
		{ExternalID: "U3", Platform: "chat", Name: "A Stranger"},
	}
	// TWENTY TRAITS EACH, not one. With one trait apiece both blocks fit
	// inside any plausible character budget, so this guard passed for as
	// long as the budget was silently rendering only the FIRST sender —
	// a test that cannot fail on the bug it names.
	traits := func(prefix string) map[string]any {
		out := map[string]any{}
		for i := range 20 {
			out[prefix+"-trait-"+strconv.Itoa(i)] = strings.Repeat("a wordy observed value ", 4)
		}
		return out
	}
	u1 := traits("ana")
	u1["tone"] = "terse"
	u2 := traits("morgan")
	u2["timezone"] = "CET"
	got := fetch(t, prefetch.Sources{Counterparties: counterparties{
		byExternal: map[string]learning.Profile{
			"U1": {Subject: r.Senders[0], InteractionCount: 12, Traits: u1},
			"U2": {Subject: r.Senders[1], InteractionCount: 3, Traits: u2},
		}}}, r).CounterpartyProfile

	for _, want := range []string{"Ana Ruiz", "Morgan Okafor", "tone: terse", "timezone: CET"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the profile block is missing %q:\n%s", want, got)
		}
	}
	// A sender with no profile is silent — a first interaction is the
	// ordinary case and not worth a line saying so.
	if strings.Contains(got, "A Stranger") {
		t.Fatalf("an unprofiled sender rendered:\n%s", got)
	}
	// And a repeated sender is one block.
	if strings.Count(got, "Ana Ruiz") != 1 {
		t.Fatalf("a repeated sender rendered twice:\n%s", got)
	}
	// SEPARATED BY A BLANK LINE. Each profile is several lines, so joining
	// on a single newline runs the second sender's opening straight onto
	// the end of the first sender's last trait.
	if !strings.Contains(got, "\n\n") {
		t.Fatalf("two multi-line profiles were joined without a blank line:\n%s", got)
	}
}

// THE SUBJECT HEADER IS NOT OPTIONAL: this block arrives with no
// conversational context, so traits with no name attached invite applying
// them to whoever is asking.
func TestAProfileAlwaysNamesItsSubject(t *testing.T) {
	t.Parallel()
	r := request(t)
	got := fetch(t, prefetch.Sources{Counterparties: counterparties{
		byExternal: map[string]learning.Profile{
			"U1": {Subject: r.Senders[0], Traits: map[string]any{"tone": "terse"}},
		}}}, r).CounterpartyProfile

	if !strings.HasPrefix(got, "Subject: Ana Ruiz") {
		t.Fatalf("the profile does not lead with its subject:\n%s", got)
	}
}

// Traits render in a STABLE order: a map's order is randomised, and a
// profile that reorders itself between two otherwise-identical turns breaks
// the provider's prompt cache for nothing.
func TestTraitsRenderInAStableOrder(t *testing.T) {
	t.Parallel()
	r := request(t)
	src := prefetch.Sources{Counterparties: counterparties{
		byExternal: map[string]learning.Profile{
			"U1": {Subject: r.Senders[0], Traits: map[string]any{
				"tone": "terse", "timezone": "CET", "areas": []any{"auth", "billing"},
				"prefers": "bullet points", "notes": "reviews on Fridays",
			}},
		}}}
	first := fetch(t, src, r).CounterpartyProfile
	for range 6 {
		if got := fetch(t, src, r).CounterpartyProfile; got != first {
			t.Fatalf("the profile reordered:\n%s\n---\n%s", first, got)
		}
	}
	if !strings.Contains(first, "areas: auth, billing") {
		t.Fatalf("a list trait did not render:\n%s", first)
	}
}

// ── skills ──

func TestTheSkillsBlockIsAMenuWithItsVerb(t *testing.T) {
	t.Parallel()
	got := fetch(t, prefetch.Sources{Skills: skills{rows: []learning.Skill{
		{Name: "ship-a-fix", Description: "the release checklist", State: learning.SkillActive},
		{Name: "triage-a-page", Description: "what to do when paged", State: learning.SkillStale},
	}}}, request(t)).SynthesizedSkills

	for _, want := range []string{"ship-a-fix", "the release checklist",
		"triage-a-page", "Load any of these by name"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the skills block is missing %q:\n%s", want, got)
		}
	}
	// STALE IS MARKED, NOT HIDDEN: it still works and loading revives it,
	// and knowing it has gone unused is the context for deciding whether
	// to.
	if !strings.Contains(got, "_(unused lately)_") {
		t.Fatalf("a stale skill rendered without its marker:\n%s", got)
	}
}

// ── block assembly ──

// EVERY SKILL IS LISTED. The block is a menu of names and one-line
// descriptions, and the ids it reports back are what reset a skill's
// staleness clock — so a skill dropped from the menu is never offered, never
// used, and ages out of the catalogue on its own. It used to be cut twice:
// a 12-entry list cap and a character budget on top of it.
func TestEverySynthesizedSkillReachesTheMenu(t *testing.T) {
	t.Parallel()
	var rows []learning.Skill
	for i := range 40 {
		rows = append(rows, learning.Skill{
			ID:          "id-" + strconv.Itoa(i),
			Name:        "skill-" + string(rune('a'+i%26)) + strconv.Itoa(i),
			Description: strings.Repeat("a long description that used to eat budget ", 4),
		})
	}
	blocks := fetch(t, prefetch.Sources{Skills: skills{rows: rows}}, request(t))
	got := blocks.SynthesizedSkills
	for _, row := range rows {
		if !strings.Contains(got, row.Name) {
			t.Fatalf("the menu dropped %q:\n%s", row.Name, got)
		}
	}
	// The ids reported as OFFERED must match what actually rendered, or a
	// skill the model never saw has its staleness clock reset.
	if len(blocks.SkillIDs) != len(rows) {
		t.Fatalf("offered ids = %d, want %d — the reported set and the rendered "+
			"menu disagree", len(blocks.SkillIDs), len(rows))
	}
	if !strings.HasSuffix(strings.TrimSpace(got), "before doing the work it covers.") {
		t.Fatalf("the block did not end on a whole line:\n%s", got[max(0, len(got)-200):])
	}
	// Every rendered line is a WHOLE bullet: entries are dropped or kept,
	// never cut in half.
	for line := range strings.SplitSeq(got, "\n") {
		if strings.HasPrefix(line, "- ") && !strings.Contains(line, "**") {
			t.Fatalf("a bullet was cut mid-render: %q", line)
		}
	}
}

// A provider answering (nil, nil) violates its contract, and the recover is
// for what nobody foresaw — reaching it here would report a panic where the
// honest answer is "this backend returned nothing".
func TestAProviderThatAnswersNothingAtAllIsHandled(t *testing.T) {
	t.Parallel()
	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:  diary{recent: []learning.DiaryEntry{memory("m1", "a memory")}},
		Models: models{provider: nilProvider{}},
	}, request(t)).PersonalMemory
	if got != prefetch.EmptyMemoryHint {
		t.Fatalf("memory = %q", got)
	}
}

type nilProvider struct{}

func (nilProvider) Complete(context.Context, llm.Request) (*llm.Completion, error) {
	return nil, nil
}

func (nilProvider) Model() string { return "nil-provider" }

// WHAT THE FILTER PICKED IS A USE, and it is recorded.
//
// The trim that bounds a seat's durable memory orders by retrieval count
// first, so an unmarked recall makes it evict the OLDEST entries — exactly
// what a cap on worth rather than age exists to avoid. Nothing marked a
// retrieval before this, so retrieval_count was permanently zero in every
// deployment and the ordering was decorative.
func TestTheMemoriesTheFilterPickedAreMarkedRetrieved(t *testing.T) {
	t.Parallel()
	log := &retrievalLog{}
	picked := memory("m1", "the release train is Thursdays")
	passedOver := memory("m2", "the old redirect rule was retired in March")

	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:  diary{recent: []learning.DiaryEntry{picked, passedOver}, marked: log},
		Models: models{provider: &aux{answers: []string{"[0]"}}},
	}, request(t)).PersonalMemory

	if !strings.Contains(got, "release train") {
		t.Fatalf("the filter's pick never reached the block:\n%s", got)
	}
	ids, calls := log.seen()
	if calls == 0 {
		t.Fatal("the recall marked nothing: the trim will evict by age instead of by use")
	}
	if !slices.Contains(ids, "m1") {
		t.Errorf("marked %v, want the entry the filter picked", ids)
	}
	// A CANDIDATE IS NOT A USE. The pool is similarity union recency, so
	// counting candidates would move the counter for every entry a seat
	// owns on every turn and make the ordering meaningless the other way.
	if slices.Contains(ids, "m2") {
		t.Errorf("marked %v, which includes a candidate the filter passed over", ids)
	}
}

// AND THE MARK OUTLIVES THE TURN'S CONTEXT.
//
// The write happens after the seat already had the benefit of the recall,
// and a turn's context is routinely cancelled the moment its phase ends.
// Inheriting that cancellation would drop the count on exactly the turns
// that ran longest.
func TestARecallIsMarkedEvenWhenTheTurnsContextIsDone(t *testing.T) {
	t.Parallel()
	log := &retrievalLog{}
	ctx, cancel := context.WithCancel(t.Context())
	src := prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary:  diary{recent: []learning.DiaryEntry{memory("m1", "a memory")}, marked: log},
		Models: models{provider: &aux{answers: []string{"[0]"}}},
	}
	// Cancelled between the fetch's reads and the mark is not something a
	// test can time; cancelling before proves the stronger property, since
	// the mark must still land on an already-dead context.
	cancel()
	prefetch.New(src).Fetch(ctx, request(t))

	ids, calls := log.seen()
	if calls == 0 {
		t.Fatal("the mark inherited the turn's cancellation, so a recall on a " +
			"turn that is already finishing never moves the counter")
	}
	if !slices.Contains(ids, "m1") {
		t.Errorf("marked %v, want the entry the filter picked", ids)
	}
}

// A NODE STILL INDEXING SAYS SO, and says something different from "nothing
// surfaced".
//
// The two sentences send a seat to opposite places: "nothing surfaced"
// invites a focused re-search, which on a building index will also find
// nothing; this one says the search cannot answer yet, so ask a colleague.
// A seat on a freshly joined node reads the wrong one for the whole first
// index build — and then acts on it, by writing a page that already exists.
func TestABuildingIndexIsNotAnEmptyCompany(t *testing.T) {
	t.Parallel()
	model := &aux{answers: []string{"a query"}}
	pages := &searcher{building: true, hits: []knowledge.Hit{{Title: "a real page"}}}
	got := fetch(t, prefetch.Sources{
		Knowledge: pages, Models: models{provider: model},
	}, request(t)).RelevantKnowledge

	if got != prefetch.BuildingKnowledgeHint {
		t.Errorf("a building index rendered %q", got)
	}
	if got == prefetch.EmptyKnowledgeHint {
		t.Error("a building index is indistinguishable from an empty company")
	}
	// AND THE QUERY CALL IS NOT SPENT. The auxiliary round trip would
	// produce a query nothing can match, which is the same waste
	// CanSearch's gate exists to avoid.
	if model.calls() != 0 {
		t.Errorf("a search against a building index spent %d model calls", model.calls())
	}
	if len(pages.asked()) != 0 {
		t.Error("a building index was searched anyway")
	}
}

// A RECALL IS STAMPED AT THE FLEET'S LATEST EDGE: memsync carries
// last_retrieved_at to whichever node next trims the seat's notes by it, so it
// is a start minted on the fleet's time, never this node's raw clock.
//
// Mutation: mark the recall at the fetcher's own clock, and this goes red.
func TestARecallIsStampedOnTheFleetsTime(t *testing.T) {
	t.Parallel()
	log := &retrievalLog{}
	fleetNow := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	fleet := fleettime.New(func() time.Time { return fleetNow },
		func() (time.Duration, time.Duration, bool) { return 0, time.Minute, true })
	fetch(t, prefetch.Sources{
		Fleet:  fleet,
		Diary:  diary{recent: []learning.DiaryEntry{memory("m1", "a memory")}, marked: log},
		Models: models{provider: &aux{answers: []string{"[0]"}}},
	}, request(t))
	if ids, _ := log.seen(); len(ids) != 1 {
		t.Fatalf("marked %v, want the one recalled note", ids)
	}
	if got := log.stamped(); !got.Equal(fleet.Started()) {
		t.Errorf("the recall is stamped %v, want the fleet's latest edge %v", got.Shown(), fleetNow.Add(time.Minute))
	}
}

// startedAt is a start stamped at at, by a node no measure bounds.
func startedAt(at time.Time) fleettime.Started {
	return fleettime.New(func() time.Time { return at }, nil).Started()
}

// lapseAt is a lapse at at, by a node no measure bounds.
func lapseAt(at time.Time) fleettime.Lapse {
	return fleettime.New(func() time.Time { return at }, nil).LapseIn(0)
}
