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
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/org"
)

// ── the fakes ──

// diary is the seat's notes, holding back what the real store's query does
// (an upgrade's, an access change's, a preference about none of the turn's
// senders) unless unfiltered, a store that hands back every row it holds.
type diary struct {
	hits       []learning.DiaryHit
	recent     []learning.DiaryEntry
	err        error
	unfiltered bool

	// marked collects the ids handed to MarkRetrieved. A POINTER because
	// the fake is used as a value in struct literals throughout, so a
	// plain slice field would record into a copy the test cannot see.
	marked *retrievalLog
}

// offered is whether the store's query would hand e to a turn held to c.
func (d diary) offered(e learning.DiaryEntry, c learning.Currency) bool {
	return d.unfiltered || (!e.HeldBack(c) && e.ShownTo(c.Senders))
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
		if d.offered(h.Entry, q.Held) {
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
		if d.offered(e, c) {
			out = append(out, e)
		}
	}
	return out, d.err
}

// CountHeldTo counts what RecentHeldTo would offer with no limit.
func (d diary) CountHeldTo(ctx context.Context, agentID string, c learning.Currency,
	fleet fleettime.Clock) (int, error) {
	offered, err := d.RecentHeldTo(ctx, agentID, c, fleet, 0)
	return len(offered), err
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

func request(t *testing.T) prefetch.Request {
	t.Helper()
	o, seat := company(t)
	return prefetch.Request{
		Seat: seat, AgentID: "agent-1", Org: o,
		Task: triageScaffold + "\n\n**Message:** " + theAsk,
		Ask:  prefetch.PlainAsk(theAsk),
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

// preference is a note about how person likes to work.
func preference(id, content string, person learning.Subject) learning.DiaryEntry {
	e := memory(id, content)
	e.About, e.Person = learning.AboutPreference, person
	return e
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
		Diary:    diary{err: failing},
		Episodes: episodes{err: failing},
		// A CHAT SURFACE THAT REFUSES is the same class of failure, and
		// on a trigger with no thread it must render nothing at all
		// rather than a hint: a seat woken by a webhook told its thread
		// could not be read goes looking for a thread that never
		// existed.
		Threads: &threads{refuse: true},
		Embed:   embeds,
	}, request(t))
	if !blocks.Empty() {
		t.Fatalf("blocks = %+v, want all empty", blocks)
	}
}

// The blocks run CONCURRENTLY, so a panic in any one of them would take the
// process down rather than the turn — and these renderers decode what other
// nodes wrote and index into slices whose length came from them.
//
// EVERY SOURCE, because the guard is per BLOCK: one goroutine each with its own
// deferred recover, so a case covering one source says nothing about the
// others. The chat thread is in
// TestAPanickingThreadReaderCostsOnlyItsOwnBlock next door, where it sits with
// the three extra facts its block carries and that its recover has to clear
// alongside the prose.
func TestAPanickingSourceCostsOnlyItsOwnBlock(t *testing.T) {
	t.Parallel()
	// TWO healthy neighbours, so whichever one a case replaces there is
	// still a sibling left to prove the turn kept the rest of its context.
	healthy := func() prefetch.Sources {
		return prefetch.Sources{Fleet: fleettime.New(nil, nil),
			Diary:    diary{recent: []learning.DiaryEntry{{ID: "m1", Content: "the release checklist"}}},
			Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{TaskSummary: "a past turn"}}}},
			Embed:    embeds,
		}
	}
	cases := []struct {
		name    string
		install func(*prefetch.Sources, *reached)
		block   func(prefetch.Blocks) string
		// sibling is the neighbour that must have survived.
		sibling func(prefetch.Blocks) string
	}{{
		name:    "diary",
		install: func(s *prefetch.Sources, r *reached) { s.Diary = panickingDiary{r} },
		block:   func(b prefetch.Blocks) string { return b.PersonalMemory },
		sibling: func(b prefetch.Blocks) string { return b.EpisodeRecall },
	}, {
		name:    "episodes",
		install: func(s *prefetch.Sources, r *reached) { s.Episodes = panickingEpisodes{r} },
		block:   func(b prefetch.Blocks) string { return b.EpisodeRecall },
		sibling: func(b prefetch.Blocks) string { return b.PersonalMemory },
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
			// green tests covering nothing.
			if !asked.hit.Load() {
				t.Fatalf("the %s source was never asked, so no panic was recovered",
					tc.name)
			}
			if got := tc.block(blocks); got != "" {
				t.Fatalf("the panicking %s source rendered %q", tc.name, got)
			}
			if tc.sibling(blocks) == "" {
				t.Fatalf("a sibling block was lost to the panicking %s source: %+v",
					tc.name, blocks)
			}
		})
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

type panickingDiary struct{ *reached }

func (p panickingDiary) Recall(context.Context, string, learning.RecallQuery,
	fleettime.Clock) ([]learning.DiaryHit, error) {
	panic(p.mark("a malformed diary row"))
}

func (p panickingDiary) RecentHeldTo(context.Context, string, learning.Currency, fleettime.Clock,
	int) ([]learning.DiaryEntry, error) {
	panic(p.mark("a malformed diary row"))
}

func (p panickingDiary) CountHeldTo(context.Context, string, learning.Currency,
	fleettime.Clock) (int, error) {
	panic(p.mark("a malformed diary count"))
}

func (p panickingDiary) Hold(context.Context, string, learning.Currency, fleettime.Clock,
	time.Time) (int, error) {
	panic(p.mark("a malformed diary row"))
}

func (panickingDiary) MarkRetrieved(context.Context, []string, fleettime.Started) {}

type panickingEpisodes struct{ *reached }

func (p panickingEpisodes) Recall(context.Context, learning.RecallQuery) ([]learning.Hit, error) {
	panic(p.mark("a malformed episode"))
}

func (p panickingEpisodes) Unsearchable(context.Context, string, string) (int, error) {
	panic(p.mark("a malformed episode count"))
}

// ── personal memory ──

// THE BLOCK IS RANKED IN CODE: the notes most like what the turn was asked
// first, by score, then the newest, each note once. A note both searches find
// is the similarity hit it is, not a second bullet further down.
//
// Mutation: put the recency half first, or append a note both halves found
// twice, and the order below breaks.
func TestTheBlockRanksSimilarityHitsFirstThenTheNewest(t *testing.T) {
	t.Parallel()
	closest := memory("h1", "the staging redirect is behind the new proxy")
	next := memory("h2", "the old redirect rule was retired in March")
	newest := memory("r1", "always use semantic commit messages")
	older := memory("r2", "the release train leaves on Thursdays")
	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{
			hits:   []learning.DiaryHit{{Entry: closest}, {Entry: next}},
			recent: []learning.DiaryEntry{newest, closest, older},
		},
		Embed: embeds,
	}, request(t)).PersonalMemory
	want := "- the staging redirect is behind the new proxy\n" +
		"- the old redirect rule was retired in March\n" +
		"- always use semantic commit messages\n" +
		"- the release train leaves on Thursdays"
	if got != want {
		t.Fatalf("memory =\n%s\nwant\n%s", got, want)
	}
}

// THE BLOCK SHOWS EIGHT NOTES AND COUNTS THE REST. Eight is a paragraph of
// standing instructions in front of the task; a note past the cut is one
// refresh_memory call away, and the line saying so is the seat's only word that
// it exists. The line is the engine's, never inside a note's bullet, and a seat
// with exactly eight notes is told of no more.
//
// Mutation: show nine, drop the line, or count the shown notes as more, and
// this goes red.
func TestTheBlockShowsAtMostEightNotesAndSaysHowManyMore(t *testing.T) {
	t.Parallel()
	notes := func(n int) []learning.DiaryEntry {
		var out []learning.DiaryEntry
		for i := range n {
			out = append(out, memory("m"+strconv.Itoa(i), "standing rule number "+strconv.Itoa(i)))
		}
		return out
	}
	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{recent: notes(12)}}, request(t)).PersonalMemory
	lines := strings.Split(got, "\n")
	if len(lines) != 9 {
		t.Fatalf("memory has %d lines, want eight notes and the line counting the rest:\n%s", len(lines), got)
	}
	for i, line := range lines[:8] {
		if line != "- standing rule number "+strconv.Itoa(i) {
			t.Fatalf("line %d = %q, want note %d", i, line, i)
		}
	}
	more := lines[8]
	if !strings.HasPrefix(more, "(4 more notes not shown here. ") ||
		!strings.Contains(more, "refresh_memory reads them") || strings.HasPrefix(more, "- ") {
		t.Fatalf("the last line = %q, want the engine's line counting the four more", more)
	}

	exact := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{recent: notes(8)}}, request(t)).PersonalMemory
	if strings.Count(exact, "\n") != 7 || strings.Contains(exact, "more note") {
		t.Fatalf("a seat with exactly eight notes was told of more:\n%s", exact)
	}
}

// A PREFERENCE NOTE IS SHOWN ONLY ON A TURN ITS PERSON SPEAKS IN. A note about
// how one person likes to work, read on a turn another person started, is
// applied to the wrong person; a company note applies to every turn.
//
// Mutation: drop the person filter from the block's own pass and the fake
// store's, and Morgan's preference reaches Ana's turn.
func TestAPreferenceNoteIsShownOnlyToATurnItsPersonSpeaksIn(t *testing.T) {
	t.Parallel()
	ana := learning.Subject{ExternalID: "U1", Platform: "chat", Name: "Ana Ruiz"}
	morgan := learning.Subject{ExternalID: "U2", Platform: "chat", Name: "Morgan Okafor"}
	src := prefetch.Sources{Fleet: fleettime.New(nil, nil), Diary: diary{recent: []learning.DiaryEntry{
		memory("c1", "always use semantic commit messages"),
		preference("p1", "Ana prefers very short replies", ana),
		preference("p2", "Morgan wants a summary table first", morgan),
	}}}

	r := request(t)
	r.Senders = []learning.Subject{ana}
	got := fetch(t, src, r).PersonalMemory
	if !strings.Contains(got, "semantic commit") || !strings.Contains(got, "Ana prefers") {
		t.Fatalf("Ana's turn lost a note it may read:\n%s", got)
	}
	if strings.Contains(got, "Morgan wants") {
		t.Fatalf("Morgan's preference reached a turn only Ana spoke in:\n%s", got)
	}

	r.Senders = []learning.Subject{morgan, ana}
	if got := fetch(t, src, r).PersonalMemory; !strings.Contains(got, "Ana prefers") ||
		!strings.Contains(got, "Morgan wants") {
		t.Fatalf("a turn both spoke in lost one's preference:\n%s", got)
	}

	r.Senders = nil
	if got := fetch(t, src, r).PersonalMemory; strings.Contains(got, "prefers") || strings.Contains(got, "wants") {
		t.Fatalf("a turn nobody spoke in was shown a preference:\n%s", got)
	}
}

// A PREFERENCE NOTE THAT NAMES NOBODY IS NEVER SHOWN, whatever the store hands
// back: a row carried in from a peer, or one an older build wrote, may name no
// person, and the block's own pass holds it back where the store's query did
// not. Neither half of the pool lets it through, nor does a turn with senders.
//
// Mutation: drop the block's ShownTo check, and the leaky store's note shows.
func TestAPersonlessPreferenceNoteIsNeverShown(t *testing.T) {
	t.Parallel()
	nobody := preference("p0", "prefers replies in French", learning.Subject{})
	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{
			unfiltered: true,
			hits:       []learning.DiaryHit{{Entry: nobody}},
			recent:     []learning.DiaryEntry{nobody, memory("c1", "always use semantic commit messages")},
		},
		Embed: embeds,
	}, request(t)).PersonalMemory
	if !strings.Contains(got, "semantic commit") {
		t.Fatalf("the company note is missing, so this case proves nothing:\n%s", got)
	}
	if strings.Contains(got, "French") {
		t.Fatalf("a preference naming nobody was shown:\n%s", got)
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
	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{recent: []learning.DiaryEntry{expiring}},
	}, request(t)).PersonalMemory

	if !strings.Contains(got, "short-lived") || !strings.Contains(got, "expires") {
		t.Fatalf("a short memory rendered without its expiry:\n%s", got)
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
	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{recent: []learning.DiaryEntry{expired}},
	}, request(t)).PersonalMemory

	if strings.Contains(got, "last quarter") {
		t.Fatalf("an expired memory reached the prompt:\n%s", got)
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

	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{
			hits:   []learning.DiaryHit{{Entry: both}, {Entry: vectorOnly}},
			recent: []learning.DiaryEntry{both, recentOnly},
		},
		Embed: embeds,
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
}

// ── the thin-trigger gate ──

// A POINTER IS NOT A TASK. Searching by "PR #42 got a comment" ranks against a
// sentence with no content, so both similarity searches skip: the memory block
// keeps its newest notes, which match no particular task anyway, and the
// recall block says re-searching later is worth it — which is true precisely
// because recon makes the trigger real.
func TestAThinTriggerSkipsTheSearchesAndSaysWhy(t *testing.T) {
	t.Parallel()
	embedder := &countingEmbed{}
	r := request(t)
	r.RequiresRecon = true
	blocks := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{
			hits:   []learning.DiaryHit{{Entry: memory("h1", "a note only a search finds")}},
			recent: []learning.DiaryEntry{memory("m1", "a standing rule")},
		},
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{TaskSummary: "a past turn"}}}},
		Embed:    embedder.embed,
	}, r)

	if blocks.PersonalMemory != "- a standing rule" {
		t.Fatalf("memory = %q, want the newest note alone", blocks.PersonalMemory)
	}
	if blocks.EpisodeRecall != prefetch.EmptyRecallHint {
		t.Fatalf("recall = %q", blocks.EpisodeRecall)
	}
	if asked := embedder.asked(); len(asked) != 0 {
		t.Fatalf("a thin trigger embedded %q", asked)
	}
}

// ── episode recall ──

func TestRecallRendersWhatAPastTurnWasAndHowItWent(t *testing.T) {
	t.Parallel()
	got := fetch(t, prefetch.Sources{
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{
			TaskSummary:   "fixed a redirect loop on staging",
			ToolSequence:  []string{"read_file", "run_report"},
			ReviewOutcome: "done",
		}}}},
		Embed: embeds,
	}, request(t)).EpisodeRecall

	for _, want := range []string{"redirect loop", "outcome: done",
		"read_file → run_report"} {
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

// A LONG ACCOUNT KEEPS BOTH ENDS, NEVER CUT. A turn's account of what it did
// is its final answer when no review wrote one, and an answer can be pages; the
// block is in the system prompt and re-sent every round, so past its bound it
// keeps its opening and its conclusion with a note where the rest was, and the
// turn's id for the read that shows it whole.
//
// Mutation: keep only the opening, and the conclusion is gone.
func TestALongAccountKeepsBothEndsAndNamesItsTurn(t *testing.T) {
	t.Parallel()
	long := "OPENING-" + strings.Repeat("the deploy log said ", 200) + "and the fix was the cache key."
	got := fetch(t, prefetch.Sources{
		Episodes: episodes{hits: []learning.Hit{{Episode: learning.Episode{ID: "ep-3",
			TaskSummary: "Message from Ana: Slack message", PlanSummary: long,
		}}}},
		Embed: embeds,
	}, request(t)).EpisodeRecall
	for _, want := range []string{"what it did: OPENING-", "and the fix was the cache key.",
		learning.EpisodeReadWhole, "id: ep-3"} {
		if !strings.Contains(got, want) {
			t.Fatalf("recall is missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "the deploy log said") == 200 {
		t.Fatalf("the account was carried whole:\n%s", got)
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

// ── block assembly ──

// A SIMILARITY HIT SHOWN IS A USE, and it is recorded.
//
// The trim that bounds a seat's durable memory orders by retrieval count
// first, so an unmarked recall makes it evict the OLDEST entries — exactly
// what a cap on worth rather than age exists to avoid.
func TestTheSimilarityHitsShownAreMarkedRetrieved(t *testing.T) {
	t.Parallel()
	log := &retrievalLog{}
	found := memory("m1", "the release train is Thursdays")
	newest := memory("m2", "the old redirect rule was retired in March")

	got := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Diary: diary{hits: []learning.DiaryHit{{Entry: found}},
			recent: []learning.DiaryEntry{newest}, marked: log},
		Embed: embeds,
	}, request(t)).PersonalMemory

	if !strings.Contains(got, "release train") || !strings.Contains(got, "redirect rule") {
		t.Fatalf("a note never reached the block:\n%s", got)
	}
	ids, calls := log.seen()
	if calls == 0 {
		t.Fatal("the recall marked nothing: the trim will evict by age instead of by use")
	}
	if !slices.Contains(ids, "m1") {
		t.Errorf("marked %v, want the similarity hit", ids)
	}
	// THE RECENCY FILL IS NOT A USE: counting it would move the newest
	// notes' counters on every turn whatever they are about, and make the
	// ordering meaningless the other way.
	if slices.Contains(ids, "m2") {
		t.Errorf("marked %v, which includes a note only recency found", ids)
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
		Diary: diary{hits: []learning.DiaryHit{{Entry: memory("m1", "a memory")}}, marked: log},
		Embed: embeds,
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
		t.Errorf("marked %v, want the similarity hit", ids)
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
		Fleet: fleet,
		Diary: diary{hits: []learning.DiaryHit{{Entry: memory("m1", "a memory")}}, marked: log},
		Embed: embeds,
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
