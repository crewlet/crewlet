package search_test

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/textindex"
)

// page writes an applied page row, which is the indexer's input.
//
// THE REPLICATED ESTATE, because that is where a page lives now: the index is
// this node's own and the sources are the fleet's, and the whole reason the
// indexer walks rather than joins is that no read crosses between them.
func page(t testing.TB, db *store.DB, id, container, title, body string, version int) {
	t.Helper()
	writePages(t, db, appliedPage{id: id, container: container, title: title, body: body,
		version: version})
}

// appliedPage is one applied page row, as [writePages] writes it.
type appliedPage struct {
	id, container, title, body string
	version                    int
}

// writePages writes many applied page rows in ONE transaction: nothing reads
// the estate between two of them, and a fixture of a thousand pages written a
// page at a time was a thousand synchronous commits before the case began.
func writePages(t testing.TB, db *store.DB, rows ...appliedPage) {
	t.Helper()
	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		for _, r := range rows {
			if _, err := tx.ExecContext(t.Context(), `
				INSERT INTO pages_heads (id, container, parent_id, title, title_norm,
				                         body, status, author, edit_version,
				                         created_at, updated_at, version,
				                         scoped_through, document)
				VALUES (?, ?, '', ?, lower(?), ?, 'published', '', 1, 0, 0, ?, 0, '{}')
				ON CONFLICT (id) DO UPDATE SET
					title = excluded.title, title_norm = excluded.title_norm,
					body = excluded.body, version = excluded.version`,
				r.id, r.container, r.title, r.title, r.body, r.version); err != nil {
				return fmt.Errorf("insert page %s: %w", r.id, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// indexAll drives the indexer to a fixed point.
//
// UNTIL IT FINDS NOTHING TWICE, not until [search.Indexer.Ready]. Ready is the
// first-build gate — it counts pages the index has no row for at all — and is
// deliberately blind to a row that is merely stale, so waiting on it would
// return the instant an edit's page was represented by its PREVIOUS text.
//
// Twice, because the reconciliation walk wraps: one empty sweep can be the end
// of a pass rather than the end of the work.
func indexAll(t testing.TB, x *search.Indexer) {
	t.Helper()
	quiet := 0
	// Bounded only so a broken sweep fails rather than hangs. One sweep
	// carries [search.IndexBatch] documents, so the ceiling has to clear
	// the largest fixture in this package with room for the orphan and
	// stale walks that share the tick.
	for range 500 {
		worked, err := x.Sweep(t.Context())
		if err != nil {
			t.Fatalf("index sweep: %v", err)
		}
		if worked {
			quiet = 0
			continue
		}
		if quiet++; quiet == 2 {
			return
		}
	}
	t.Fatal("the indexer never settled")
}

func titles(hits []search.LexicalHit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Title
	}
	return out
}

// find ranks q and reads its hits back, as every reader of the index does: the
// search answers keys and scores, and the documents behind them are a read of
// their own.
func find(t testing.TB, x *search.Indexer, q search.LexicalQuery) []search.LexicalHit {
	t.Helper()
	ranked, err := x.Search(t.Context(), q)
	if err != nil {
		t.Fatalf("search %q: %v", q.Text, err)
	}
	keys := make([]string, len(ranked))
	for i, hit := range ranked {
		keys[i] = hit.Key
	}
	hits, err := x.Hydrate(t.Context(), keys, q.Text, len(keys), nil)
	if err != nil {
		t.Fatalf("read back the hits of %q: %v", q.Text, err)
	}
	if len(hits) != len(ranked) {
		t.Fatalf("%q ranked %v and read back %v", q.Text, keys, titles(hits))
	}
	return hits
}

// THE RANKING PROPERTY A PERSON NOTICES: the short page that is ABOUT the
// subject comes above the long runbook that mentions it in passing. Without
// length normalisation the runbook wins every broad query, which is the
// failure that makes a knowledge search useless rather than merely imperfect.
func TestTheShortAnswerBeatsTheLongRunbook(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())

	page(t, db, "p.short", "ENG", "Rollback",
		"To roll back a deploy, run the rollback command against the release.", 1)
	page(t, db, "p.long", "ENG", "Platform Runbook",
		strings.Repeat("The platform has many procedures for many situations. ", 200)+
			"Rollback is mentioned once here.", 1)
	indexAll(t, x)

	hits := find(t, x, search.LexicalQuery{Text: "rollback"})
	if len(hits) != 2 {
		t.Fatalf("hits = %v, want both pages", titles(hits))
	}
	if hits[0].Title != "Rollback" {
		t.Errorf("ranked %v: the long runbook outranked the page about the subject",
			titles(hits))
	}
	if !strings.Contains(strings.ToLower(hits[0].Snippet), "rollback") {
		t.Errorf("the snippet does not show why it matched: %q", hits[0].Snippet)
	}
}

// A TITLE MATCH IS WORTH MORE THAN A BODY MENTION, which is how a person
// searching for a page by its name finds it rather than finding every page
// that happens to reference it.
func TestATitleMatchOutranksABodyMention(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())

	page(t, db, "p.named", "ENG", "Incident Response",
		"This describes what the team does when something breaks.", 1)
	page(t, db, "p.mentions", "ENG", "Weekly Notes",
		"We talked about incident response and then about incident response again.", 1)
	indexAll(t, x)

	hits := find(t, x, search.LexicalQuery{Text: "incident response"})
	if len(hits) == 0 || hits[0].Title != "Incident Response" {
		t.Errorf("ranked %v, want the page named for the query first", titles(hits))
	}
}

// A PAGE IS FOUND IN ANY FORM OF ITS WORDS, the one that writes a word as it was typed first; by a word inside
// text written without spaces; and without the accents it writes. The two that differ only in the form they
// write are otherwise alike, so nothing else can order them.
//
// Mutation: ask the index for words as they are typed, or count every form alike, and this goes red.
func TestAPageIsFoundInAnyFormOfItsWords(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	writePages(t, db,
		appliedPage{id: "p.other", container: "ENG", title: "Night shift",
			body: "Once deployed it takes an hour of quiet.", version: 1},
		appliedPage{id: "p.typed", container: "ENG", title: "Release train",
			body: "Once deploying it takes an hour of quiet.", version: 1},
		appliedPage{id: "p.zh", container: "OPS", title: "运维手册",
			body: "升级前请先重启集群管理器，再检查日志。", version: 1},
		appliedPage{id: "p.accent", container: "OPS", title: "Überwachung", body: "Søren hält den Dienst.", version: 1})
	indexAll(t, x)

	for query, want := range map[string][]string{
		"deploying":         {"Release train", "Night shift"},
		"deployed":          {"Night shift", "Release train"},
		"集群":                {"运维手册"},
		"重启集群":              {"运维手册"},
		"uberwachung soren": {"Überwachung"},
		"employment":        {},
	} {
		hits := find(t, x, search.LexicalQuery{Text: query})
		if got := titles(hits); !slices.Equal(got, want) {
			t.Errorf("%q finds %q, want %q", query, got, want)
		}
		if len(hits) == 2 && !strings.Contains(hits[1].Snippet, "deploy") {
			t.Errorf("%q: the snippet of the page in another form does not show it: %q", query, hits[1].Snippet)
		}
	}
}

// A NAME TYPED WHOLE FINDS THE PAGE THAT WRITES IT WHOLE FIRST, however long that page and however often others repeat
// the name's words; and a page that writes the words apart is still found.
//
// Mutation: rank a query by its words alone, and the long table falls behind both notes.
func TestANameTypedWholeFindsThePageThatWritesIt(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	var table strings.Builder
	for _, of := range []string{"queue", "store", "broker", "search", "chat", "budget", "lease", "alarm", "seat", "turn"} {
		for _, what := range []string{"depth", "wait", "errors", "bytes", "age", "transitions"} {
			fmt.Fprintf(&table, "| `crewlet.%s.%s` | what a node counts of its %s, and how it is read |\n", of, what, of)
		}
	}
	writePages(t, db,
		appliedPage{id: "p.table", container: "REF", title: "Metrics", body: table.String(), version: 1},
		appliedPage{id: "p.apart", container: "ENG", title: "Alarm transitions",
			body: "An alarm has transitions. Crewlet sends each alarm's transitions once.", version: 1},
		appliedPage{id: "p.notes", container: "ENG", title: "Crewlet alarm notes",
			body: "The alarm rang; two transitions of the alarm later it stopped.", version: 1})
	indexAll(t, x)

	hits := find(t, x, search.LexicalQuery{Text: "crewlet.alarm.transitions"})
	if len(hits) != 3 || hits[0].Title != "Metrics" {
		t.Errorf("the name finds %q, want all three pages and the one that writes it first", titles(hits))
	}
}

// A HIT SHOWS WHERE ITS DOCUMENT HOLDS THE QUERY, wherever in it that is and as the document stands now, and says
// what it matched there in the forms written. A page found by its title alone shows its opening.
//
// Mutation: cut the snippet from the opening of the body, or read the document from what the index was built of, and
// a check goes red.
func TestAHitShowsWhereItsDocumentHoldsTheQuery(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	opening := "## Before you start\n\n" + strings.Repeat("Read the whole of this page first. ", 80)
	writePages(t, db,
		appliedPage{id: "p.deep", container: "ENG", title: "Night shift",
			body: opening + "\n\n- Deploying is undone from the **release** page.\n", version: 1},
		appliedPage{id: "p.named", container: "ENG", title: "Deploys", body: opening, version: 1})
	indexAll(t, x)

	shown := map[string]search.LexicalHit{}
	for _, hit := range find(t, x, search.LexicalQuery{Text: "deploy"}) {
		shown[hit.ID] = hit
	}
	if deep := shown["p.deep"]; !strings.Contains(deep.Snippet, "first. Deploying is undone from the **release** page.") ||
		!slices.Equal(deep.Matched, []string{"Deploying"}) {
		t.Errorf("a match at the end of a long page shows %q and says it matched %q", deep.Snippet, deep.Matched)
	}
	if named := shown["p.named"]; !strings.HasPrefix(named.Snippet, "Before you start Read the whole") ||
		!slices.Equal(named.Matched, []string{"Deploys"}) {
		t.Errorf("a page found by its title shows %q and says it matched %q", named.Snippet, named.Matched)
	}

	// AN EDIT THE INDEX HAS NOT READ YET is what a reader opens, so it is what the hit shows.
	page(t, db, "p.deep", "ENG", "Day shift", "A deploy is undone by the desk on duty.", 2)
	hits, err := x.Hydrate(t.Context(), []string{"page:p.deep"}, "deploy", 1, nil)
	if err != nil || len(hits) != 1 || hits[0].Title != "Day shift" ||
		hits[0].Snippet != "A deploy is undone by the desk on duty." || !slices.Equal(hits[0].Matched, []string{"deploy"}) {
		t.Errorf("an edited page reads back as %+v, %v, want the page as it stands", hits, err)
	}
}

// A DOCUMENT AN ANSWER CANNOT HOLD COSTS IT NO PLACE: one trashed since it was indexed, one its caller leaves out by
// its container, and a key no source writes are walked past, and the ranking's next takes the place. The answer holds
// what it was asked for and no more, in the ranking's order, from every source.
//
// Mutation: read the first limit keys alone, or answer past the limit, and this goes red.
func TestADocumentLeftOutOfAnAnswerCostsItNoPlace(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	for _, id := range []string{"p.gone", "p.first", "p.second", "p.third"} {
		page(t, db, id, "ENG", "The page "+id, "How a release is rolled back.", 1)
	}
	page(t, db, "p.hidden", "SKILLS", "Hidden", "How a release is rolled back.", 1)
	item(t, db, "t.one", "ENG", "Roll back the release", "It is failing.", 1)
	if _, err := storetest.ReplicatedDB(t, db.Replicated()).SQL().ExecContext(t.Context(),
		`UPDATE pages_heads SET status = 'trashed' WHERE id = 'p.gone'`); err != nil {
		t.Fatalf("trash a page: %v", err)
	}
	ranked := []string{"page:p.gone", "page:p.hidden", "page:p.first", "nobody:x", "task:t.one", "page:p.second",
		"page:p.third"}
	for limit, want := range map[int][]string{
		0: nil, 1: {"p.first"}, 3: {"p.first", "t.one", "p.second"}, 50: {"p.first", "t.one", "p.second", "p.third"},
	} {
		hits, err := x.Hydrate(t.Context(), ranked, "release", limit, func(container string) bool { return container == "SKILLS" })
		if err != nil {
			t.Fatalf("read back %d of the ranking: %v", limit, err)
		}
		var got []string
		for _, hit := range hits {
			got = append(got, hit.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("an answer of %d holds %q, want %q", limit, got, want)
		}
	}
}

// AN EDIT THAT REMOVES A WORD REMOVES ITS TERM. A merge instead of a replace
// would leave the document matching a word it no longer contains, which reads
// to a person as the search inventing a result.
func TestAnEditRemovesTheTermsItRemoved(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())

	page(t, db, "p.edited", "ENG", "Deploy Notes", "we use kubernetes for this", 1)
	indexAll(t, x)
	if hits := find(t, x, search.LexicalQuery{Text: "kubernetes"}); len(hits) != 1 {
		t.Fatalf("the term never indexed: %v", titles(hits))
	}

	page(t, db, "p.edited", "ENG", "Deploy Notes", "we use nomad for this", 2)
	indexAll(t, x)
	if hits := find(t, x, search.LexicalQuery{Text: "kubernetes"}); len(hits) != 0 {
		t.Errorf("the removed word still matches: %v", titles(hits))
	}
	if hits := find(t, x, search.LexicalQuery{Text: "nomad"}); len(hits) != 1 {
		t.Errorf("the new word does not match: %v", titles(hits))
	}
}

// A DRAFT AND A TRASHED PAGE ARE NOT SEARCHABLE. A draft is somebody's
// unfinished thought and a trashed page is deleted as far as any reader is
// concerned; surfacing either puts content in front of an agent that no
// person considers current.
func TestOnlyPublishedPagesAreIndexed(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())

	page(t, db, "p.live", "ENG", "Live", "the migration plan is here", 1)
	for id, status := range map[string]string{"p.draft": "draft", "p.gone": "trashed"} {
		if _, err := storetest.ReplicatedDB(t, db.Replicated()).SQL().ExecContext(t.Context(), `
			INSERT INTO pages_heads (id, container, parent_id, title, title_norm,
			                         body, status, author, edit_version,
			                         created_at, updated_at, version,
			                         scoped_through, document)
			VALUES (?, 'ENG', '', 'Hidden', 'hidden',
			        'the migration plan is here', ?, '', 1, 0, 0, 1, 0, '{}')`,
			id, status); err != nil {
			t.Fatal(err)
		}
	}
	indexAll(t, x)

	hits := find(t, x, search.LexicalQuery{Text: "migration plan"})
	if len(hits) != 1 || hits[0].ID != "p.live" {
		t.Errorf("search returned %v, want only the published page", titles(hits))
	}

	// AND UNPUBLISHING REMOVES IT. A page a lead moved to draft must stop
	// being findable, or the retraction did nothing.
	if _, err := storetest.ReplicatedDB(t, db.Replicated()).SQL().ExecContext(t.Context(),
		`UPDATE pages_heads SET status = 'draft' WHERE id = 'p.live'`); err != nil {
		t.Fatal(err)
	}
	// THROUGH THE SWEEP, not by calling Remove directly: what has to hold
	// is that the indexer NOTICES an unpublished page on its own, and a
	// test that removed the row itself would pass with no orphan pass at
	// all.
	indexAll(t, x)
	if hits := find(t, x, search.LexicalQuery{Text: "migration plan"}); len(hits) != 0 {
		t.Errorf("an unpublished page is still findable: %v", titles(hits))
	}
}

// "NOT INDEXED YET" AND "NOTHING MATCHED" ARE DIFFERENT ANSWERS. A seat on a
// freshly joined node would otherwise be told the company has written nothing
// down for the whole first index build.
//
// THE GATE IS THE FIRST LAP, not "nothing is pending", and the difference is
// the whole of this case. Read from the pending count, a single page saved a
// moment ago made it false — so every empty search on the node answered "the
// index is still building, try again" rather than "nothing matched", and on a
// company writing continuously it never recovered.
func TestReadyDistinguishesABuildingIndexFromAnEmptyCompany(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())

	// A BUILD THAT HAS NOT RUN IS NOT READY, even over an empty company:
	// this node has established nothing, and answering "nothing matched"
	// from a walk that never ran is the claim the gate exists to prevent.
	if x.Ready() {
		t.Fatal("an indexer whose walk has never run reported ready")
	}
	page(t, db, "p.new", "ENG", "New", "something to index", 1)
	if n, _ := x.Pending(t.Context()); n != 1 {
		t.Errorf("pending = %d, want 1", n)
	}
	indexAll(t, x)
	if !x.Ready() {
		t.Error("the index never reported ready")
	}

	// AND A PAGE SAVED AFTER THE BUILD DOES NOT UN-READY IT. It is
	// ordinary staleness: a search over the index is a true answer about
	// slightly older rows, and the document that has not been indexed yet
	// is exactly the one the caller would not have found anyway.
	page(t, db, "p.later", "ENG", "Later", "written after the build", 1)
	if n, _ := x.Pending(t.Context()); n != 1 {
		t.Fatalf("pending = %d after a later save, want 1", n)
	}
	if !x.Ready() {
		t.Error("one page saved after the first build turned every empty " +
			"search on this node into \"still building, try again\" — which on " +
			"a company with people in it never clears")
	}
}

// A LAP DOES NOT READ BODIES TO ESTABLISH THAT NOTHING MOVED.
//
// This is what made freshness a function of corpus size: the walk's only
// query selected the BODY, so it was paced at the tokeniser's speed — twenty
// documents per idle tick — and a page saved just behind the cursor waited a
// full lap, which at ten thousand documents is about seventeen minutes rather
// than the "idle tick plus one batch" the pacing constant claims.
//
// Asserted on the SCAN COUNT rather than on a clock: what has to hold is that
// a quiet corpus costs one cheap scan per lap and no fetch at all, and a
// duration would measure this machine.
func TestALapOverAQuietCorpusReadsNoBodies(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	counted := &countingSource{LexicalSource: search.PageSource{}}
	x := search.NewIndexerOver(db, db.Replicated().Reader(), []search.LexicalSource{counted})
	var rows []appliedPage
	for i := range 45 { // more than one index batch
		rows = append(rows, appliedPage{id: fmt.Sprintf("p.%d", i), container: "ENG",
			title: fmt.Sprintf("Page %d", i),
			body:  "shared vocabulary across the whole company", version: 1})
	}
	writePages(t, db, rows...)
	indexAll(t, x)

	counted.scans, counted.fetches = 0, 0
	worked, err := x.Sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if worked {
		t.Fatal("a sweep over an already-indexed corpus found work")
	}
	if counted.fetches != 0 {
		t.Errorf("a lap over an unchanged corpus read bodies %d time(s) — "+
			"that is what paced the walk at the tokeniser's speed and made a "+
			"saved page wait a full lap to become findable", counted.fetches)
	}
	// One scan reaching the whole corpus, and one more that finds the end.
	if counted.scans > 2 {
		t.Errorf("a lap over 45 documents took %d scans, so the walk is still "+
			"paced per index batch rather than per scan batch", counted.scans)
	}

	// AND THE NEXT SAVE IS PICKED UP BY THE LAP AFTER IT, wherever it
	// sorts: the cursor wrapped, so there is no id it is already past.
	page(t, db, "p.zzz", "ENG", "Late", "a distinctive marmalade phrase", 1)
	indexAll(t, x)
	hits := find(t, x, search.LexicalQuery{Text: "marmalade"})
	if len(hits) != 1 || hits[0].ID != "p.zzz" {
		t.Errorf("the page saved after the build is not findable: %v", titles(hits))
	}
}

// countingSource counts what a lap actually asked the source for.
type countingSource struct {
	search.LexicalSource
	scans, fetches int
}

func (c *countingSource) Versions(ctx context.Context, tx *sql.Tx, after string,
	limit int) ([]search.DocVersion, error) {

	c.scans++
	return c.LexicalSource.Versions(ctx, tx, after, limit)
}

func (c *countingSource) Fetch(ctx context.Context, tx *sql.Tx,
	ids []string) ([]search.Doc, error) {

	c.fetches++
	return c.LexicalSource.Fetch(ctx, tx, ids)
}

// A LAP THAT WAS STOPPED IS NOT A LAP THAT FOUND NOTHING.
//
// [search.Indexer.Sweep]'s `false` is the caller's licence to stop asking — it
// says a whole lap over every source came back with no work — and the two
// honest ways out of the walk are "it wrapped" and "it found documents". A
// cancelled context is neither, so answering it as an empty lap tells a driver
// like [indexAll] that the index has caught up with a corpus it never finished
// reading, and tells [search.Indexer.Run] to go to sleep.
func TestACancelledLapIsNotAnEmptyLap(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	page(t, db, "p.one", "ENG", "Rollback", "roll back a deploy by release", 1)

	ctx, cancel := context.WithCancel(t.Context())
	// Cancelled from INSIDE the walk, after the scan has committed this
	// node to a batch: an already-dead context would be refused by the
	// first statement and would never reach the walk's own check.
	x := search.NewIndexerOver(db, db.Replicated().Reader(), []search.LexicalSource{
		&stoppingSource{LexicalSource: search.PageSource{}, stop: cancel},
	})
	worked, err := x.Sweep(ctx)
	if err == nil {
		t.Fatalf("a lap stopped part way answered worked=%v and no error, which "+
			"is exactly what a source with nothing stale in it answers", worked)
	}
}

// stoppingSource cancels the walk's context while the walk is inside it, and
// answers no documents — the shape that reaches the check at the bottom of the
// lap rather than failing a statement on the way there.
type stoppingSource struct {
	search.LexicalSource
	stop context.CancelFunc
}

func (s *stoppingSource) Fetch(context.Context, *sql.Tx, []string) ([]search.Doc, error) {
	s.stop()
	return nil, nil
}

// THE INDEXER RUNS ITSELF, and reaching ready through Run is the path a node
// actually takes.
func TestTheIndexerCatchesUpOnItsOwn(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	var rows []appliedPage
	for i := range 45 { // more than one batch
		rows = append(rows, appliedPage{id: fmt.Sprintf("p.%d", i), container: "ENG",
			title: fmt.Sprintf("Page %d", i),
			body:  "shared vocabulary across the whole company", version: i + 1})
	}
	writePages(t, db, rows...)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go x.Run(ctx)

	waitFor(t, x.Ready, "the indexer never caught up on its own")
	hits, err := x.Search(t.Context(), search.LexicalQuery{Text: "vocabulary", Limit: 5})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 5 {
		t.Errorf("hits = %d, want the limit", len(hits))
	}
}

// THE ONE PAGE THAT HOLDS TWO COMMON WORDS IS FOUND, however many others hold one
// of them more often. 5 200 pages hold each word twice here and one holds both once,
// so a search that reads a word only in the pages that hold it most often has no
// posting of that page at all. Neither word is rare, so both lists are read whole.
//
// Mutation: read at most 5 000 of a list, those that hold the word most often.
func TestTheOnePageThatHoldsTwoCommonWordsIsFound(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	docs := []search.Doc{{Source: "page", ID: "z", Container: "ENG", Body: "deploy rollback", Version: 1}}
	for i := range 10_400 {
		docs = append(docs, search.Doc{Source: "page", ID: fmt.Sprintf("p%05d", i), Container: "ENG",
			Body: []string{"deploy deploy", "rollback rollback"}[i%2], Version: 1})
	}
	for part := range slices.Chunk(docs, 400) {
		if err := x.Upsert(t.Context(), part); err != nil {
			t.Fatalf("index the pages: %v", err)
		}
	}
	got, err := x.Search(t.Context(), search.LexicalQuery{Text: "deploy rollback", Limit: 1})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(got) != 1 || got[0].Key != "page:z" {
		t.Fatalf("a search for both words answered %+v, want the page that holds both", got)
	}
}

// THE SCOPE FILTER NARROWS RESULTS, NEVER THE WEIGHTS. A term's rarity is a
// fact about the whole corpus; counting it per scope would make the same word
// rare in a small container and common in a large one, so a hit's rank would
// depend on which container it was in rather than on how well it matched.
func TestAScopeNarrowsResultsWithoutChangingTheRanking(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())

	page(t, db, "p.eng", "ENG", "Deploy", "the deploy pipeline runs here", 1)
	page(t, db, "p.prod", "PROD", "Launch", "the deploy pipeline is announced here", 1)
	var filler []appliedPage
	for i := range 20 {
		filler = append(filler, appliedPage{id: fmt.Sprintf("p.filler%d", i),
			container: "PROD", title: "Filler",
			body: "unrelated words about other things entirely", version: 1})
	}
	writePages(t, db, filler...)
	indexAll(t, x)

	all, err := x.Search(t.Context(), search.LexicalQuery{Text: "deploy pipeline"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("unscoped search returned %v", all)
	}
	scoped, err := x.Search(t.Context(), search.LexicalQuery{
		Text: "deploy pipeline", Containers: []string{"ENG"}})
	if err != nil {
		t.Fatalf("scoped search: %v", err)
	}
	if len(scoped) != 1 || scoped[0].Key != "page:p.eng" {
		t.Fatalf("scoped search returned %v", scoped)
	}
	// The SAME document scores the same either way, which is the property.
	if !slices.Contains(all, scoped[0]) {
		t.Errorf("p.eng scored %v scoped, and unscoped the ranking is %v — the weights "+
			"moved with the filter", scoped[0].Score, all)
	}
}

// A PAGE THAT MOVED IS FOUND WHERE IT IS, and no longer where it was: each of its
// postings carries its container, so a move writes them all again.
//
// Mutation: leave a page's postings as they are where its text did not change.
func TestAPageThatMovedIsFoundWhereItIs(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	page(t, db, "p.moved", "ENG", "Rollback", "undo the last deploy", 1)
	indexAll(t, x)
	in := func(container string) []string {
		t.Helper()
		return titles(find(t, x, search.LexicalQuery{Text: "deploy", Containers: []string{container}}))
	}
	if eng, ops := in("ENG"), in("OPS"); len(eng) != 1 || len(ops) != 0 {
		t.Fatalf("a page in ENG is found in ENG as %v and in OPS as %v", eng, ops)
	}
	execReplicated(t, db, `UPDATE pages_heads SET container = 'OPS', version = 2 WHERE id = 'p.moved'`)
	indexAll(t, x)
	if eng, ops := in("ENG"), in("OPS"); len(eng) != 0 || len(ops) != 1 {
		t.Errorf("a page moved to OPS is found in ENG as %v and in OPS as %v", eng, ops)
	}
}

// A SEARCH ANSWERS WHAT WEIGHING EVERY POSTING WOULD: the same documents, in the
// same order, at the same scores, whatever share of the documents its words are in
// and whatever it is held to. Each is compared with a plain sum over every posting.
//
// Mutations, each red: count half of what the terms left can add; let go of the
// documents behind the best without counting it; look a posting up in another
// bucket.
func TestASearchAnswersWhatWeighingEveryPostingWould(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	draw := rand.New(rand.NewPCG(7, 7))
	var docs []search.Doc
	for i := range 1_200 {
		var body []string
		for _, one := range []struct {
			word  string
			share float64
		}{{"the", .96}, {"a", .9}, {"is", .75}, {"when", .5}, {"we", .4}, {"how", .25},
			{"deploy", .1}, {"rollback", .06}, {"migration", .04}, {"filler", 1}} {
			if draw.Float64() < one.share {
				for range 1 + draw.IntN(4) {
					body = append(body, one.word+[]string{"", "s"}[draw.IntN(2)])
				}
			}
		}
		docs = append(docs, search.Doc{Source: []string{"page", "task"}[draw.IntN(2)], ID: fmt.Sprintf("d%04d", i),
			Container: []string{"ENG", "OPS"}[draw.IntN(2)], Body: strings.Join(body, " "), Version: 1})
	}
	for batch := range slices.Chunk(docs, 200) {
		if err := x.Upsert(t.Context(), batch); err != nil {
			t.Fatal(err)
		}
	}
	index := readIndex(t, db)

	for _, text := range []string{"how is the rollback when we deploy a migration", "the migration", "is the a",
		"when is a deploy", "rollback", "deploys and rollbacks", "nothing here holds this"} {
		for _, limit := range []int{1, 10, 100} {
			for _, shards := range []search.Assignment{search.Everything(), {From: 0, To: 21}, {From: 21, To: 64}} {
				for _, q := range []search.LexicalQuery{{}, {Sources: []string{"page"}}, {Containers: []string{"OPS"}}} {
					q.Text, q.Limit, q.Shards = text, limit, shards
					got, err := x.Search(t.Context(), q)
					if err != nil {
						t.Fatalf("%+v: %v", q, err)
					}
					if want := index.weighAll(q); !slices.Equal(got, want) {
						t.Errorf("%+v answers\n%v\nand weighing every posting answers\n%v", q, got, want)
					}
				}
			}
		}
	}
}

// heldPosting is one row of kb_postings.
type heldPosting struct {
	textindex.Posting
	shard     int
	container string
	forms     string
}

// heldIndex is the whole index as its tables hold it.
type heldIndex struct {
	corpus textindex.Corpus
	lists  map[string][]heldPosting
}

func readIndex(t *testing.T, db *store.DB) heldIndex {
	t.Helper()
	index := heldIndex{lists: map[string][]heldPosting{}}
	if err := db.SQL().QueryRowContext(t.Context(), `SELECT COUNT(*), AVG(length) FROM kb_docs`).
		Scan(&index.corpus.Docs, &index.corpus.AvgLength); err != nil {
		t.Fatal(err)
	}
	rows, err := db.SQL().QueryContext(t.Context(),
		`SELECT term, doc_id, freq, length, search_shard, container, forms FROM kb_postings`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var term string
		var p heldPosting
		if err := rows.Scan(&term, &p.DocID, &p.Freq, &p.Length, &p.shard, &p.container, &p.forms); err != nil {
			t.Fatal(err)
		}
		index.lists[term] = append(index.lists[term], p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return index
}

// weighAll is what a query answers when every posting in its scope is weighed: the
// rarest term first, as [search.Indexer.Search] adds them, so a sum of the same
// parts is the same number.
func (h heldIndex) weighAll(q search.LexicalQuery) []search.Scored {
	terms := textindex.QueryTerms(q.Text)
	slices.SortStableFunc(terms, func(a, b textindex.QueryTerm) int {
		return cmp.Compare(len(h.lists[a.Term]), len(h.lists[b.Term]))
	})
	scores := map[string]float64{}
	for _, asked := range terms {
		idf := textindex.IDF(h.corpus.Docs, len(h.lists[asked.Term]))
		for _, p := range h.lists[asked.Term] {
			source, _, _ := strings.Cut(p.DocID, ":")
			if !q.Shards.Contains(p.shard) || q.Sources != nil && !slices.Contains(q.Sources, source) ||
				q.Containers != nil && !slices.Contains(q.Containers, p.container) {
				continue
			}
			p.Typed = asked.Typed(p.Freq, p.forms)
			scores[p.DocID] += textindex.ProseProfile.Score(idf, p.Posting, h.corpus)
		}
	}
	var out []search.Scored
	for key, score := range scores {
		out = append(out, search.Scored{Key: key, Score: score})
	}
	slices.SortFunc(out, func(a, b search.Scored) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.Key, b.Key))
	})
	return out[:min(len(out), q.Limit)]
}

// A COMMON WORD'S LIST IS LEFT UNREAD ONCE IT CANNOT CHANGE THE ANSWER. A question
// in plain words holds several that nearly every document holds, so reading each
// whole costs the corpus many times over. A posting that does not read fails
// whatever reads it, which is how the list is seen to be read.
//
// Mutation: read every list whole.
func TestACommonWordsListIsLeftUnread(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	var docs []search.Doc
	for i := range 400 {
		body := "the queue and the workers"
		if i%40 == 0 {
			body = "the rollback"
		}
		docs = append(docs, search.Doc{Source: "page", ID: fmt.Sprintf("p%03d", i), Container: "ENG", Body: body, Version: 1})
	}
	if err := x.Upsert(t.Context(), docs); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(t.Context(),
		`UPDATE kb_postings SET freq = 'unread' WHERE term = 'the' AND doc_id = 'page:p001'`); err != nil {
		t.Fatal(err)
	}
	if got, err := x.Search(t.Context(), search.LexicalQuery{Text: "the", Limit: 5}); err == nil {
		t.Fatalf("a search of a list holding a posting that does not read answers %v, want an error", got)
	}
	got, err := x.Search(t.Context(), search.LexicalQuery{Text: "the rollback", Limit: 5})
	if err != nil {
		t.Fatalf("a search whose rare word settles it read the common word's list whole: %v", err)
	}
	if want := []string{"page:p000", "page:p040", "page:p080", "page:p120", "page:p160"}; !slices.Equal(keysOf(got), want) {
		t.Errorf("the search answers %v, want %v", keysOf(got), want)
	}
}

// A SEARCH IS STABLE, AND A TIE GOES TO THE LOWER KEY. Two runs of one query over
// unchanged data must return the same order, or it looks broken long before anyone
// suspects the ranking. The key decides rather than the order the pages were read
// in, which another division of the buckets changes.
//
// Mutation: leave a tie in the order the pages were read.
func TestTheSameQueryRanksTheSameWay(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	for i := range 12 {
		page(t, db, fmt.Sprintf("p.%d", i), "ENG", "Tied",
			"identical body for every one of these pages", 1)
	}
	indexAll(t, x)

	first, err := x.Search(t.Context(), search.LexicalQuery{Text: "identical", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"page:p.0", "page:p.1", "page:p.10", "page:p.11", "page:p.2"}
	if got := keysOf(first); !slices.Equal(got, want) {
		t.Errorf("of twelve pages as good as each other a search answers %v, want the lowest keys, %v", got, want)
	}
	for range 5 {
		again, err := x.Search(t.Context(), search.LexicalQuery{Text: "identical", Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(again, first) {
			t.Fatalf("a later run ranked %v and the first %v — ties are not broken stably",
				again, first)
		}
	}
}

// A query with nothing searchable in it returns nothing, and never an error
// or the whole corpus.
func TestAnEmptyQueryMatchesNothing(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	page(t, db, "p.any", "ENG", "Anything", "some words", 1)
	indexAll(t, x)

	for _, text := range []string{"", "   ", "- , !", "a"} {
		hits, err := x.Search(t.Context(), search.LexicalQuery{Text: text})
		if err != nil {
			t.Errorf("query %q errored: %v", text, err)
		}
		if len(hits) != 0 {
			t.Errorf("query %q returned %v", text, hits)
		}
	}
}

// openStore brings up one node's estates for the index tests.
//
// BOTH OF THEM, which is the whole shape of the indexer now: the sources it
// reads are replicated and the index it writes is this node's own, and a test
// over one estate would not exercise the boundary at all.
func openStore(t testing.TB) *store.DB {
	t.Helper()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})
	return db
}

// waitFor polls until want holds, or fails saying what it was waiting for.
func waitFor(t *testing.T, want func() bool, why string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if want() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal(why)
}

// A RESULT SET THAT FAILS PART WAY THROUGH IS AN ERROR, NEVER A SHORT ANSWER.
//
// # The branch, and why nothing else reaches it
//
// A query failing outright is reached by any technique. The result set failing
// DURING ITERATION decides between "nothing is known" and a silent PARTIAL
// answer, and only [storetest.FailReadsAfter] arms it. [Indexer.Search] RAISES
// rather than answering empty, so a missing rows.Err() check surfaces as a
// shorter list of hits, indistinguishable from a company that has written less
// down; a seat then writes a page that exists.
func TestAReadThatFailsPartWayThroughIsNotAShortAnswer(t *testing.T) {
	t.Parallel()
	fault := storetest.FailReadsAfter(2, errors.New("the result set gave up"))
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{WrapDriver: fault.Wrap}, 1)
	t.Cleanup(func() { _ = db.Close() })

	x := search.NewIndexer(db, db.Replicated().Reader())
	for i := range 12 {
		page(t, db, fmt.Sprintf("p.%02d", i), "ENG", fmt.Sprintf("Doc %02d", i),
			"the migration plan is here", 1)
	}
	indexAll(t, x)

	// THE CONTROL, on a healthy store and the same handle. Without it, an
	// assertion that a failed read answers nothing also passes for a store
	// that never found anything.
	healthy, err := x.Search(t.Context(), search.LexicalQuery{
		Text: "migration plan", Limit: 50,
	})
	if err != nil {
		t.Fatalf("the control search failed: %v", err)
	}
	if len(healthy) != 12 {
		t.Fatalf("the control found %d of 12 documents, so the assertion below "+
			"would hold for a corpus this test never wrote", len(healthy))
	}

	// AND IT NAMES THE READ THAT FAILED. One word has one count and a list of
	// more than two buckets; two words have as many counts as the fault lets by.
	fault.Arm()
	for text, read := range map[string]string{
		"migration": "read postings", "migration plan": "read how many documents hold each word",
	} {
		broken, err := x.Search(t.Context(), search.LexicalQuery{Text: text, Limit: 50})
		if err == nil {
			t.Fatalf("a result set that failed after 2 rows returned %d hits and no "+
				"error — a partial answer here is indistinguishable from a company "+
				"that has written less down, and a seat acts on it by writing a "+
				"page that already exists", len(broken))
		}
		if len(broken) != 0 {
			t.Errorf("a failed read returned %d hits beside its error", len(broken))
		}
		if !strings.Contains(err.Error(), read) {
			t.Errorf("a search for %q reports %q, and the read that failed is %q", text, err, read)
		}
	}

	// AND THE HYDRATION IS ITS OWN READ: the fan-out merges keys, and a
	// caller reads their rows here, so a dropped rows.Err() would turn a
	// partial answer into a short list of hits with no error anywhere.
	if _, err := x.Hydrate(t.Context(), []string{
		"page:p.00", "page:p.01", "page:p.02", "page:p.03", "page:p.04",
	}, "migration plan", 5, nil); err == nil {
		t.Error("hydrating five keys through a result set that fails after 2 " +
			"rows returned no error — the answer would be silently short")
	}

	// AND THE SAME HANDLE RECOVERS, so the failure was the fault rather
	// than a database this test broke.
	fault.Disarm()
	again, err := x.Search(t.Context(), search.LexicalQuery{
		Text: "migration plan", Limit: 50,
	})
	if err != nil {
		t.Fatalf("the store did not recover once the fault was disarmed: %v", err)
	}
	if len(again) != 12 {
		t.Errorf("after recovery the search found %d of 12", len(again))
	}
}

// item writes an applied work-item row, which is the tracker half of the
// indexer's input.
func item(t testing.TB, db *store.DB, id, project, title, body string, version int) {
	t.Helper()
	_, err := storetest.ReplicatedDB(t, db.Replicated()).SQL().ExecContext(t.Context(), `
		INSERT INTO tracker_tasks (id, key, project_key, root_id, type, title,
		                           status, status_group, rank, document,
		                           version, created_at, updated_at)
		VALUES (?, ?, ?, ?, 'task', ?, 'todo', 'not_started', 'a0',
		        json_object('body', ?), ?, 0, 0)
		ON CONFLICT (id) DO UPDATE SET
			title = excluded.title, document = excluded.document,
			version = excluded.version`,
		id, id, project, id, title, body, version)
	if err != nil {
		t.Fatalf("insert item %s: %v", id, err)
	}
}

// A WORK ITEM IS FINDABLE BY ITS OWN WORDS, its description's as much as its
// title's: a seat that half remembers an item has no other way to it, since
// every filter the tracker offers reads the item's fields.
func TestAWorkItemIsFoundByItsOwnWords(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())

	item(t, db, "i.retry", "ENG", "Flaky checkout",
		"the payment client retries with no backoff and hammers the gateway", 1)
	page(t, db, "p.runbook", "ENG", "On-call runbook",
		"pager rotation, escalation, and who to call at night", 1)
	indexAll(t, x)

	hits := find(t, x, search.LexicalQuery{Text: "backoff gateway"})
	if len(hits) != 1 || hits[0].ID != "i.retry" {
		t.Fatalf("search returned %v, and the words are in a work item's "+
			"DESCRIPTION — which no filter this engine offers can reach",
			titles(hits))
	}
	if hits[0].Source != string(search.SourceTask) {
		t.Errorf("the hit came back as source %q", hits[0].Source)
	}

	// AND A REMOVED ITEM LEAVES, through the sweep rather than by hand —
	// what has to hold is that the indexer NOTICES it, and the trash is
	// reachable by asking for it rather than by ranking above live work.
	if _, err := storetest.ReplicatedDB(t, db.Replicated()).SQL().ExecContext(t.Context(),
		`UPDATE tracker_tasks SET removed_at = 1 WHERE id = 'i.retry'`); err != nil {
		t.Fatal(err)
	}
	indexAll(t, x)
	if hits := find(t, x, search.LexicalQuery{Text: "backoff gateway"}); len(hits) != 0 {
		t.Errorf("a removed item is still findable: %v", titles(hits))
	}
}

// A SEARCH HELD TO ONE SOURCE ANSWERS NOTHING OF ANOTHER. A source is a range of
// the keys in a word's list, so a bound out of place answers a search for pages
// with work items.
//
// Mutation: begin a source's range before its first key, or end it past its last.
func TestASearchHeldToASourceAnswersNothingOfAnother(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	page(t, db, "1", "ENG", "Rollback", "undo the last deploy", 1)
	item(t, db, "1", "ENG", "Rollback", "undo the last deploy", 1)
	indexAll(t, x)

	for _, c := range []struct{ sources, want []string }{
		{nil, []string{"page:1", "task:1"}},
		{[]string{"page"}, []string{"page:1"}},
		{[]string{"task"}, []string{"task:1"}},
		{[]string{"page", "task"}, []string{"page:1", "task:1"}},
	} {
		got, err := x.Search(t.Context(), search.LexicalQuery{Text: "deploy", Sources: c.sources})
		if err != nil {
			t.Fatalf("a search held to %v: %v", c.sources, err)
		}
		if !slices.Equal(keysOf(got), c.want) {
			t.Errorf("a search held to %v answers %v, want %v", c.sources, keysOf(got), c.want)
		}
	}
}

// THE GATE WAITS FOR EVERY CORPUS. A node whose pages have been walked and
// whose items have not is one that would report itself ready and answer an
// item search empty — which is the "nothing written down" lie the gate exists
// to prevent, moved one corpus over.
func TestTheReadinessGateCountsEveryCorpus(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	pages := &countingSource{LexicalSource: search.PageSource{}}
	// A SECOND CORPUS THIS NODE CANNOT WALK, which is what a node still
	// building one while the other is done looks like from the gate.
	x := search.NewIndexerOver(db, db.Replicated().Reader(), []search.LexicalSource{pages, unreachableSource{}})

	page(t, db, "p.1", "ENG", "Something", "a body worth indexing", 1)
	if x.Ready() {
		t.Fatal("the index reports itself ready with a corpus it has never " +
			"walked, so a seat is told that corpus holds nothing")
	}
	// The page corpus indexes what it has and then laps; the second one
	// refuses every time it is reached.
	var refused bool
	for range 10 {
		if _, err := x.Sweep(t.Context()); err != nil {
			refused = true
			break
		}
	}
	if !refused {
		t.Fatal("the unreachable corpus was walked")
	}
	if pages.scans == 0 {
		t.Fatal("the page corpus was never scanned")
	}
	if x.Ready() {
		t.Error("one corpus finishing its lap made the whole index ready, so " +
			"a seat searching the other is told it holds nothing")
	}
}

// AN INDEX READS NOTHING OF A SERVICE THE COMPANY DOES NOT USE, and once it uses it
// again the index is building until a lap is through: nothing walked it meanwhile, so
// an empty answer would be a claim nobody established.
//
// Mutation: have a pass walk every source, or keep a source built that nobody walks.
func TestAnIndexFollowsOnlyWhatTheCompanyUses(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	pages := &countingSource{LexicalSource: search.PageSource{}}
	tasks := &countingSource{LexicalSource: search.TaskSource{}}
	var uses []string
	x := search.NewIndexerOver(db, db.Replicated().Reader(), []search.LexicalSource{tasks, pages}).
		WithUse(func(source string) bool { return slices.Contains(uses, source) })
	page(t, db, "p.1", "ENG", "Runbook", "marmalade on the pager", 1)
	item(t, db, "i.1", "ENG", "Flaky checkout", "marmalade in the gateway", 1)
	finds := func() []string { return titles(find(t, x, search.LexicalQuery{Text: "marmalade"})) }

	indexAll(t, x)
	if pages.scans+pages.fetches+tasks.scans+tasks.fetches != 0 || len(finds()) != 0 {
		t.Fatalf("for a company that uses neither, the pages were scanned %d times and the tasks %d, and a "+
			"search finds %v", pages.scans, tasks.scans, finds())
	}

	uses = []string{string(search.SourcePage)}
	if x.Ready() {
		t.Error("the index says that it covers the pages before it has read one")
	}
	indexAll(t, x)
	if got := finds(); !slices.Equal(got, []string{"Runbook"}) || tasks.scans != 0 || !x.Ready() {
		t.Fatalf("with the pages in use a search finds %v (ready: %v), and the tasks were scanned %d times",
			got, x.Ready(), tasks.scans)
	}
	if n, err := x.Pending(t.Context()); err != nil || n != 0 {
		t.Errorf("%d documents wait for the index (%v), want none: nobody uses the tasks", n, err)
	}

	uses, pages.scans, pages.fetches = nil, 0, 0
	page(t, db, "p.2", "ENG", "Postmortem", "marmalade once more", 1)
	indexAll(t, x)
	if pages.scans+pages.fetches != 0 {
		t.Errorf("after the company left, its pages were scanned %d times and read %d", pages.scans, pages.fetches)
	}

	uses = []string{string(search.SourcePage)}
	if x.Ready() {
		t.Error("back again, the index says that it covers pages that were written while it stood still")
	}
	indexAll(t, x)
	if got := finds(); len(got) != 2 || !x.Ready() {
		t.Errorf("back again, a search finds %v (ready: %v), want both pages", got, x.Ready())
	}
}

// unreachableSource is a corpus this node cannot read — the estate is not
// open, the table is not there yet — so its walk never laps.
type unreachableSource struct{}

func (unreachableSource) Source() string { return "unreachable" }

func (unreachableSource) Versions(context.Context, *sql.Tx, string,
	int) ([]search.DocVersion, error) {

	return nil, errors.New("this corpus cannot be read on this node")
}

func (unreachableSource) Fetch(context.Context, *sql.Tx, []string) ([]search.Doc, error) {
	return nil, nil
}

func (unreachableSource) Live(context.Context, *sql.Tx, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (unreachableSource) Count(context.Context, *sql.Tx) (int, error) { return 0, nil }

// A HIT READ BACK CARRIES NO SCORE: [search.Indexer.Hydrate] is handed keys, so
// a Score on what it answers would be a confident zero on every hit.
//
// Asserted by REFLECTION, because the claim is that the field is ABSENT: a test
// that read `hit.Score` and expected zero would pass on the shape this refuses.
func TestAHitReadBackCarriesNoScore(t *testing.T) {
	t.Parallel()
	if _, held := reflect.TypeFor[search.LexicalHit]().FieldByName("Score"); held {
		t.Fatal("a hit read back by its key carries a Score, which nothing sets — " +
			"a reader of it reads a zero that is not one")
	}
}

// EVERY POSTING CARRIES ITS OWN COUNT, AND ITS DOCUMENT'S BUCKET AND LENGTH.
//
// A document's postings are written in one statement, from one list. That is a
// shape that can give one term another's count and still look right on a few of
// them, so this document has thousands, each counted by its place, and every row
// is checked. What a posting repeats of its document is what a search weighs and
// divides by, and nothing reads it beside the document again.
//
// Mutations, each red: write a constant for the length; for the bucket; take
// every count from the first entry.
func TestEveryPostingCarriesItsCountAndItsDocument(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	want := map[string]int{}
	var body strings.Builder
	total := 0
	for i := range 12_000 {
		term := fmt.Sprintf("term%05d", i)
		freq := i%9 + 1
		want[term] = freq
		total += freq
		for range freq {
			body.WriteString(term)
			body.WriteByte(' ')
		}
	}
	// NO TITLE, which the indexer writes three times over. Straight through
	// Upsert rather than through a page and a sweep: this is about what one
	// document's postings ARE, not about how the walk finds it.
	if err := x.Upsert(t.Context(), []search.Doc{{
		Source: "page", ID: "wide", Container: "handbook",
		Body: body.String(), Version: 1,
	}}); err != nil {
		t.Fatalf("index the document: %v", err)
	}
	rows, err := db.SQL().QueryContext(t.Context(),
		`SELECT term, freq, search_shard, length, container FROM kb_postings WHERE doc_id = ?`, "page:wide")
	if err != nil {
		t.Fatalf("read the postings back: %v", err)
	}
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var term, container string
		var freq, shard, length int
		if err := rows.Scan(&term, &freq, &shard, &length, &container); err != nil {
			t.Fatalf("scan a posting: %v", err)
		}
		got[term] = freq
		if shard != search.ShardOf("page", "wide") || length != total || container != "handbook" {
			t.Fatalf("the posting of %q says bucket %d, length %d and container %q, and its document's are "+
				"%d, %d and %q", term, shard, length, container, search.ShardOf("page", "wide"), total, "handbook")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the postings back: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the index holds %d postings, want %d; first disagreement: %s",
			len(got), len(want), firstDisagreement(got, want))
	}
}

// THE INDEX'S STATISTICS ARE WHAT ITS DOCUMENTS ADD UP TO, after every write that
// moves them: a page new to it, one edited, one gone from the estate, and a batch
// that names one page twice. A search weighs a word by how many documents there are
// and how many of them hold it, and divides by how long they are on average, so a
// figure that drifts moves every score there is, and no answer looks wrong for it.
//
// Mutations, each red: leave in an edited page's old length, or its old words; leave
// in a removed page; read what a page was before its batch began; keep a word that
// no page holds any more.
func TestTheKeptStatisticsAreWhatTheDocumentsAddUpTo(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	adds := func(after string, docs int) {
		t.Helper()
		var kept, counted [2]int
		if err := db.SQL().QueryRowContext(t.Context(), `
			SELECT c.docs, c.tokens, (SELECT COUNT(*) FROM kb_docs), (SELECT COALESCE(SUM(length), 0) FROM kb_docs)
			  FROM kb_corpus c`).Scan(&kept[0], &kept[1], &counted[0], &counted[1]); err != nil {
			t.Fatal(err)
		}
		if kept != counted || counted[0] != docs {
			t.Errorf("after %s the index keeps %d documents of %d words and holds %d of %d, want %d documents",
				after, kept[0], kept[1], counted[0], counted[1], docs)
		}
		holding := func(statement string) []string {
			t.Helper()
			rows, err := db.SQL().QueryContext(t.Context(), statement)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var out []string
			for rows.Next() {
				var one string
				if err := rows.Scan(&one); err != nil {
					t.Fatal(err)
				}
				out = append(out, one)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			return out
		}
		terms := holding(`SELECT term || ' ' || docs FROM kb_terms ORDER BY term`)
		if want := holding(`SELECT term || ' ' || COUNT(*) FROM kb_postings GROUP BY term ORDER BY term`); !slices.Equal(terms, want) {
			t.Errorf("after %s the index keeps the terms %v and holds %v", after, terms, want)
		}
	}
	adds("nothing", 0)
	page(t, db, "one", "ENG", "Rollback", "undo the last deploy", 1)
	page(t, db, "two", "ENG", "Runbook", "check the queue and the workers", 1)
	indexAll(t, x)
	adds("two pages", 2)
	page(t, db, "one", "ENG", "Rollback", "undo the last deploy, then tell the room what broke and why", 2)
	indexAll(t, x)
	adds("a longer edit", 2)
	execReplicated(t, db, `DELETE FROM pages_heads WHERE id = ?`, "two")
	indexAll(t, x)
	adds("a page gone from the estate", 1)
	if err := x.Upsert(t.Context(), []search.Doc{
		{Source: "page", ID: "three", Container: "ENG", Body: "first text", Version: 1},
		{Source: "page", ID: "three", Container: "ENG", Body: "the second text of one batch", Version: 2},
	}); err != nil {
		t.Fatal(err)
	}
	adds("one batch naming a page twice", 2)
	for range 2 {
		if err := x.Remove(t.Context(), "page", "three"); err != nil {
			t.Fatal(err)
		}
	}
	adds("a page removed twice", 1)
}

// firstDisagreement names one term the two maps differ on, in term order, so a
// failure over several hundred postings reads as one fact rather than as two
// dumps.
func firstDisagreement(got, want map[string]int) string {
	terms := make([]string, 0, len(want))
	for term := range want {
		terms = append(terms, term)
	}
	for term := range got {
		if _, ok := want[term]; !ok {
			terms = append(terms, term)
		}
	}
	sort.Strings(terms)
	for _, term := range terms {
		g, held := got[term]
		w, wanted := want[term]
		switch {
		case held && wanted && g != w:
			return fmt.Sprintf("%q has freq %d, want %d", term, g, w)
		case !held:
			return fmt.Sprintf("%q is missing, want freq %d", term, w)
		case !wanted:
			return fmt.Sprintf("%q was written with freq %d and should not "+
				"be there at all", term, g)
		}
	}
	return "none"
}

// A FAILED STEP IS RETRIED OVER ITS OWN WINDOW, NOT SKIPPED PAST.
//
// The scan cursor is in-memory state and lives outside the transaction that
// produces it, so advancing it inside that transaction advanced it for a step
// that then failed — and every document in that window went unindexed until
// the walk wrapped, which at ten thousand documents was about seventeen
// minutes. It is the exact staleness this walk's scan-then-fetch design exists
// to remove, reintroduced on the error path.
func TestAFailedIndexStepDoesNotSkipItsWindow(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	for i := range 3 {
		page(t, db, fmt.Sprintf("p.%d", i), "ENG", fmt.Sprintf("Rollback %d", i),
			"roll back a deploy by release", 1)
	}
	src := &failingFetchSource{LexicalSource: search.PageSource{}, failuresLeft: 1}
	x := search.NewIndexerOver(db, db.Replicated().Reader(), []search.LexicalSource{src})

	if _, err := x.Sweep(t.Context()); err == nil {
		t.Fatal("the sweep whose fetch failed reported success")
	}
	// The SAME window, which is what says the cursor did not move: a second
	// scan starting after the first one's last id is a scan that has given
	// up on every document in between.
	src.scanned = nil
	if _, err := x.Sweep(t.Context()); err != nil {
		t.Fatalf("the retry after a failed fetch: %v", err)
	}
	if len(src.scanned) == 0 {
		t.Fatal("the retry scanned nothing at all")
	}
	if got := src.scanned[0]; got != "" {
		t.Fatalf("the retry resumed after %q, so the failed step's window was "+
			"skipped and those pages stay unfindable until the walk wraps", got)
	}

	// And the corpus really does become findable, which is the property the
	// cursor exists to serve rather than a restatement of the assertion.
	indexAll(t, x)
	hits := find(t, x, search.LexicalQuery{Text: "rollback deploy"})
	if len(hits) != 3 {
		t.Errorf("found %d of 3 pages after a failed step: %v", len(hits), titles(hits))
	}
}

// failingFetchSource fails its first N fetches and records where each scan
// resumed from.
type failingFetchSource struct {
	search.LexicalSource
	failuresLeft int
	scanned      []string
}

func (f *failingFetchSource) Versions(ctx context.Context, tx *sql.Tx, after string,
	limit int) ([]search.DocVersion, error) {

	f.scanned = append(f.scanned, after)
	return f.LexicalSource.Versions(ctx, tx, after, limit)
}

func (f *failingFetchSource) Fetch(ctx context.Context, tx *sql.Tx,
	ids []string) ([]search.Doc, error) {

	if f.failuresLeft > 0 {
		f.failuresLeft--
		return nil, errors.New("the replicated estate went away mid-batch")
	}
	return f.LexicalSource.Fetch(ctx, tx, ids)
}

// THE SCANNER IS WHAT KNOWS, and it has to say so before it scans.
//
// A node holds the whole corpus from the moment it opens its replicated file;
// its lexical index over that corpus is its own and is built by its own walk.
// Between those two moments the node can answer a bucket range with almost
// nothing and look exactly like a node whose range is almost empty.
func TestAScanOverAnUnbuiltIndexSaysItCoveredNothing(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	page(t, db, "p.one", "ENG", "Rollback", "roll back a deploy by release", 1)
	x := search.NewIndexerOver(db, db.Replicated().Reader(), []search.LexicalSource{search.PageSource{}})
	scanner := search.NodeScanner{Index: x}

	got, err := scanner.Scan(t.Context(), search.FanQuery{Text: "rollback"}, search.Everything())
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if !got.Building {
		t.Fatal("a scan before the index's first lap reported a covered range, " +
			"so its near-empty answer merges under complete coverage")
	}
	if len(got.Hits) != 0 {
		t.Errorf("a slice that says it covered nothing carried %d hits — a range "+
			"cannot be both scanned and unscanned", len(got.Hits))
	}

	indexAll(t, x)
	got, err = scanner.Scan(t.Context(), search.FanQuery{Text: "rollback"}, search.Everything())
	if err != nil {
		t.Fatalf("scan after the build: %v", err)
	}
	if got.Building {
		t.Fatal("a built index still reports itself building, which would make " +
			"every search in the company permanently scoped")
	}
	if len(got.Hits) != 1 {
		t.Errorf("the built index answered with %d hits", len(got.Hits))
	}
}

// PER SOURCE, so one corpus's lap does not hold the other's answers.
func TestReadyForNarrowsToTheSourcesAQueryNames(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	page(t, db, "p.one", "ENG", "Rollback", "roll back a deploy by release", 1)
	x := search.NewIndexerOver(db, db.Replicated().Reader(), []search.LexicalSource{search.PageSource{}})

	if x.ReadyFor(string(search.SourcePage)) {
		t.Error("a corpus that has not wrapped reported itself built")
	}
	// A NAME THIS INDEX DOES NOT COVER IS IGNORED, not refused: the source
	// filter crosses the broker, and a peer on a build that knows a corpus
	// this one does not must answer over what it has rather than declare
	// itself permanently unbuilt.
	if !x.ReadyFor("a-corpus-this-build-has-never-heard-of") {
		t.Error("an unknown source name made the index report itself building, " +
			"which would scope every search a newer peer's query reaches")
	}

	indexAll(t, x)
	if !x.ReadyFor(string(search.SourcePage)) {
		t.Error("the page corpus wrapped and still reports itself building")
	}
	if !x.Ready() {
		t.Error("every source wrapped and Ready() disagrees with ReadyFor()")
	}
}

// A SOURCE THAT IGNORES THE CURSOR FAILS THE WALK RATHER THAN SPINNING IN IT.
//
// The lap's three exits are "it wrapped", "it found work" and "the context
// ended". A source answering the same batch for ever reaches none of them, so
// before this guard the indexer span on one batch: it never indexed again,
// never marked the source built, and the only symptom was search permanently
// reporting scoped coverage with nothing in the log to say why. The realistic
// cause is not a hand-written fake but a collation under which the source's own
// ORDER BY disagrees with the comparison the cursor is carried through.
func TestASourceThatNeverAdvancesTheCursorFailsRatherThanHangs(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexerOver(db, db.Replicated().Reader(), []search.LexicalSource{
		stuckSource{LexicalSource: search.PageSource{}},
	})

	done := make(chan error, 1)
	go func() {
		_, err := x.Sweep(t.Context())
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a source answering the same batch for ever reported a clean sweep")
		}
		if !strings.Contains(err.Error(), "not after it") {
			t.Errorf("err = %v, want it to name what the source did wrong", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the walk never returned, which is the hang this guard exists for")
	}
}

// stuckSource answers every scan with the same id, whatever cursor it is given.
type stuckSource struct{ search.LexicalSource }

func (stuckSource) Versions(context.Context, *sql.Tx, string, int) ([]search.DocVersion, error) {
	return []search.DocVersion{{ID: "same", Version: 1}}, nil
}
