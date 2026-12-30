package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/textindex"
)

var log = logging.Get("search")

// Doc is one document offered to the index — a page or a work item.
//
// The SOURCE ROWS ARE NOT INDEXED IN PLACE, and that separation is the point:
// the index is a different lifecycle from the rows it covers. They land with
// their record's own commit; the index is built asynchronously behind them,
// can be dropped and rebuilt wholesale when the analyzer changes, and is what
// a search reads so that a query is one scan over postings rather than a UNION
// over two schemas.
type Doc struct {
	// Source is "page" or "item".
	Source string

	// ID is the source record's own id.
	ID string

	// Container scopes the document — a page's space, an item's project —
	// so a scoped search filters without joining back to the source table.
	Container string

	Title string
	Body  string

	// Version is the source's own version, so the indexer can tell a stale
	// row from a current one without re-tokenising the body.
	Version uint64
}

// docKey is the index's own primary key for a document.
//
// SOURCE-QUALIFIED, because a page and a work item can share an id-shaped
// string and the index is one table over both. It is deterministic so an
// upsert finds the existing row rather than accumulating one per re-index.
func docKey(source, id string) string { return source + ":" + id }

// sourceKeys is the first key a document of a source may have and the first past
// them all: ';' is the byte after ':'.
func sourceKeys(source string) (from, to string) { return docKey(source, ""), source + ";" }

// IndexBatch is how many documents one index transaction carries.
//
// Twenty. Tokenising a 20 KB page and writing its postings measured around
// 60 ms, so a batch is a little over a second of work — long enough to
// amortise the transaction, short enough that the writer's own applies are
// never behind an index batch for a noticeable time. A 5,000-page company
// therefore takes about five minutes to build, which is why [Indexer.Ready]
// exists and reports false meanwhile.
const IndexBatch = 20

// ScanBatch is how many ids and versions one lap reads at a time.
//
// FIFTY TIMES [IndexBatch], because it is a different kind of work: the scan
// reads two indexed columns and decides whether anything moved, where a batch
// reads bodies and tokenises them. Sized so a lap over a corpus of any
// realistic size is a handful of statements rather than a walk paced at the
// tokeniser's speed — which is what made a saved page take a full lap to
// become findable.
//
// It is also what bounds the `IN` list the index-side version lookup binds,
// and a thousand is comfortably inside every engine's parameter limit.
const ScanBatch = 1_000

// Indexer maintains the lexical index behind this node's own applied rows.
//
// SEPARATE FROM THE APPLIER, and it must be: an apply carries the checkpoint in
// its own transaction and has to be fast, while indexing a page tokenises tens
// of kilobytes and writes hundreds of posting rows. Inline, the build would sit
// inside the apply transaction (this store's only writer) and a node catching
// up on a large company would stop applying while it worked.
//
// It lives in a DIFFERENT ESTATE from what it indexes: the sources are
// replicated rows and the index is this node's own. No read joins the two, so
// every comparison is a batch from each side, never a JOIN.
type Indexer struct {
	// db is this node's own estate, where the index is kept, and estate the
	// replicated estate whose documents it indexes — read only, because the
	// documents are an applier's rows and the index is not.
	db     *store.DB
	estate store.ReplicatedReader

	// built is which sources have completed at least one lap since this
	// process started, which is what [Indexer.Ready] answers.
	//
	// IN MEMORY, beside the cursors: it is a fact about THIS process's walk,
	// not the index, and a restart re-establishes it on its first lap.
	//
	// ATOMIC, unlike the cursors, which only [Indexer.Run]'s one loop touches:
	// this is READ BY EVERY SEARCH, on every empty answer, from whichever
	// goroutine serves a turn. The map is built once at construction, so only
	// the flags move.
	built map[string]*atomic.Bool

	// cursor and orphanCursor are where the two reconciliation walks are.
	//
	// IN MEMORY rather than in a table, and that is deliberate: losing
	// them costs one extra cycle over rows that are already correct, which
	// is exactly what the walk is for. A durable cursor would be a second
	// piece of state to keep in step with an index that is itself
	// rebuildable.
	//
	// UNGUARDED because [Indexer.Run] is ONE loop, and every walk runs
	// inside it. A second caller would be a second indexer over one node's
	// tables, which is a race about the postings long before it is a race
	// about these.
	cursor       map[string]string
	orphanCursor map[string]string

	// sources is what this index covers. See [LexicalSource] for why the
	// SQL is theirs and the walk is this type's.
	sources []LexicalSource

	// uses is whether the company uses the service a source's documents are of
	// ([Indexer.WithUse]); nil where every source is walked.
	uses func(source string) bool

	// links reads the page ids a body links to (`doclet.Links`), handed in
	// by [Indexer.WithLinks] because `doclet` imports this package and the
	// grammar is theirs. Nil derives no backlinks, which is what an index
	// built for one question about RANKING is; the engine always wires it.
	links func(body string) []string
}

// IndexDerivation is what the indexer derives from a document's text, as a
// number a row records beside the source version it was built from.
//
// BUMPED WHEN THE DERIVATION CHANGES and the text did not. A row this node
// indexed under the one before still matches its source's version, so the
// version walk alone would never look at it again. A row below this is stale
// as a moved source is, and the next ordinary lap derives it again: the whole
// backfill. 1 is the backlinks, 2 the excerpt read as text, 3 a word under the
// term its forms share, 4 a name under itself, 5 a posting that repeats its
// document's bucket, length and container. A change to what the analyzer reads is
// one, and owes chat's index, and the changes' where a word is read otherwise, a
// node migration that empties it, as 0094 did: they walk only what moved.
const IndexDerivation = 5

// WithLinks has this index derive the backlinks from every body it indexes,
// through the grammar given (`doclet.Links`). Called once, at construction,
// before [Indexer.Run]: the field is read by the one loop that writes.
func (x *Indexer) WithLinks(links func(body string) []string) *Indexer {
	x.links = links
	return x
}

// WithUse has this index cover only the sources that uses names, ASKED AT EVERY
// PASS AND EVERY SEARCH: a node builds one index for good, and an apply moves
// the company to a service and off it. Of a source it does not use nothing is
// read; the rows indexed before stay, and its first lap after counts as its
// first build ([Indexer.Ready]). Called once, before [Indexer.Run].
func (x *Indexer) WithUse(uses func(source string) bool) *Indexer {
	x.uses = uses
	return x
}

// used is the sources this index covers now.
func (x *Indexer) used() []LexicalSource {
	if x.uses == nil {
		return x.sources
	}
	out := make([]LexicalSource, 0, len(x.sources))
	for _, source := range x.sources {
		if x.uses(source.Source()) {
			out = append(out, source)
		}
	}
	return out
}

// NewIndexer builds an indexer that keeps its index in a node's own store and
// reads the documents of the replicated estate, covering every corpus in
// [DefaultLexicalSources].
func NewIndexer(db *store.DB, estate store.ReplicatedReader) *Indexer {
	return NewIndexerOver(db, estate, DefaultLexicalSources())
}

// NewIndexerOver builds one over the sources given, which is what a test that
// is about ONE corpus uses.
func NewIndexerOver(db *store.DB, estate store.ReplicatedReader, sources []LexicalSource) *Indexer {
	built := make(map[string]*atomic.Bool, len(sources))
	for _, source := range sources {
		built[source.Source()] = &atomic.Bool{}
	}
	return &Indexer{
		db: db, estate: estate, sources: sources,
		built:        built,
		cursor:       map[string]string{},
		orphanCursor: map[string]string{},
	}
}

// Upsert indexes documents, replacing whatever each had before.
//
// REPLACE RATHER THAN MERGE. A page edit that removed a paragraph must remove
// its terms, and a merge would leave the document matching a word it no
// longer contains — which reads to a person as the search inventing a result.
func (x *Indexer) Upsert(ctx context.Context, docs []Doc) error {
	if len(docs) == 0 {
		return nil
	}
	now := store.EncodeTime(time.Now().UTC())
	// THE PARAMETER LIMIT is a property of the estate this indexer writes to.
	// Threading it in keeps [Indexer.upsertOne] free of the handle, so what it
	// writes depends only on its arguments.
	maxVariables := x.db.Caps().MaxVariables
	return x.db.Tx(ctx, func(tx *sql.Tx) error {
		// FRESH PER ATTEMPT: the store runs this again for a write that lost
		// a race.
		var moved corpusMove
		for _, doc := range docs {
			if err := x.upsertOne(ctx, tx, doc, now, maxVariables, &moved); err != nil {
				return err
			}
		}
		return moved.record(ctx, tx, maxVariables)
	})
}

func (x *Indexer) upsertOne(ctx context.Context, tx *sql.Tx, doc Doc, now int64,
	maxVariables int, moved *corpusMove) error {

	id := docKey(doc.Source, doc.ID)
	if err := moved.takeOut(ctx, tx, id); err != nil {
		return err
	}

	// THE TITLE IS INDEXED WITH THE BODY, and weighted by repetition rather
	// than by a field boost: a separate title field would need its own
	// posting table, its own IDF and a blending constant nothing could
	// justify, where repeating the title makes a title match worth about
	// three body mentions through the ordinary term-frequency path. That is
	// the effect a boost was reaching for, expressed in the arithmetic that
	// is already there.
	text := doc.Title + "\n" + doc.Title + "\n" + doc.Title + "\n" + doc.Body
	entries, length := textindex.Analyze(text)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO kb_docs (id, source, source_id, search_shard, container,
		                     length, source_rev, derivation, indexed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		-- THE SHARD IS NOT RE-STAMPED, and that is the invariant rather
		-- than an omission: the id column is derived from the same two
		-- source columns the bucket is, so a row's bucket cannot change
		-- while its key stays the same. Re-stamping it would do something
		-- only if the scheme itself changed -- and then it would
		-- re-bucket exactly the documents that happened to be re-indexed,
		-- leaving the corpus half in each scheme with searches silently
		-- missing whatever is on the other side. A scheme change costs a
		-- full index rebuild; repair-on-touch is not a cheaper version of
		-- one, it is a corpus nobody can reason about.
		ON CONFLICT (id) DO UPDATE SET
			container  = excluded.container,
			length     = excluded.length,
			source_rev = excluded.source_rev,
			derivation = excluded.derivation,
			indexed_at = excluded.indexed_at`,
		id, doc.Source, doc.ID, ShardOf(doc.Source, doc.ID), doc.Container,
		length, int64(doc.Version), IndexDerivation, now); err != nil {
		return fmt.Errorf("search: index %s: %w", id, err)
	}
	moved.docs++
	moved.tokens += int64(length)
	if err := x.writeLinks(ctx, tx, doc, id, maxVariables); err != nil {
		return err
	}
	// ONE STATEMENT, not one a term: a 600-word page is several hundred
	// terms, each a round trip and a plan inside the index transaction.
	list := make([][3]any, len(entries))
	for i, e := range entries {
		list[i] = [3]any{e.Term, e.Freq, e.Forms}
		moved.term(e.Term, 1)
	}
	postings, err := json.Marshal(list)
	if err != nil {
		return fmt.Errorf("search: encode %d postings for %s: %w", len(entries), id, err)
	}
	if _, err := tx.ExecContext(ctx, lexicalWritePostingsStatement, string(postings), id); err != nil {
		return fmt.Errorf("search: write %d postings for %s: %w", len(entries), id, err)
	}
	return nil
}

// writeLinks replaces one document's backlink rows with the page ids its body
// links to NOW.
//
// REPLACE RATHER THAN MERGE, for [Indexer.Upsert]'s reason: a link somebody
// deleted from a runbook must stop listing the runbook as "linked from", and
// the upsert above updates the document row in place, so the cascade from
// `kb_docs` does not fire here — this delete is what does it.
//
// A PAGE DOES NOT LINK TO ITSELF, in the sense a reader means: a page quoting
// its own address (a "permalink" line) is not somebody else pointing at it.
func (x *Indexer) writeLinks(ctx context.Context, tx *sql.Tx, doc Doc, id string,
	maxVariables int) error {

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM page_links WHERE doc_id = ?`, id); err != nil {
		return fmt.Errorf("search: clear the links of %s: %w", id, err)
	}
	if x.links == nil {
		return nil
	}
	targets := slices.DeleteFunc(x.links(doc.Body), func(target string) bool {
		return doc.Source == string(SourcePage) && strings.EqualFold(target, doc.ID)
	})
	if _, err := store.InsertRows(ctx, tx, maxVariables,
		`INSERT INTO page_links (doc_id, target_id) VALUES`, `(?, ?)`, "",
		len(targets), func(i int) []any { return []any{id, targets[i]} }); err != nil {
		return fmt.Errorf("search: write %d links for %s: %w", len(targets), id, err)
	}
	return nil
}

// corpusMove is what one write moves the index's statistics by, kept beside the
// documents ([readCorpus], [readLists]): they are too many to count at every
// search.
type corpusMove struct {
	docs, tokens int64
	terms        map[string]int
}

// term moves how many documents hold a term.
func (m *corpusMove) term(term string, by int) {
	if m.terms == nil {
		m.terms = map[string]int{}
	}
	m.terms[term] += by
}

// takeOut takes a document's postings off the index, and the document as it was
// indexed out of the statistics; one that is not indexed moves nothing.
func (m *corpusMove) takeOut(ctx context.Context, tx *sql.Tx, id string) error {
	var length int64
	err := tx.QueryRowContext(ctx, lexicalLengthStatement, id).Scan(&length)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("search: read how long %s is: %w", id, err)
	}
	m.docs--
	m.tokens -= length
	rows, err := tx.QueryContext(ctx, lexicalClearPostingsStatement, id)
	if err != nil {
		return fmt.Errorf("search: clear postings for %s: %w", id, err)
	}
	defer rows.Close()
	for rows.Next() {
		var term string
		if err := rows.Scan(&term); err != nil {
			return fmt.Errorf("search: clear postings for %s: %w", id, err)
		}
		m.term(term, -1)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("search: clear postings for %s: %w", id, err)
	}
	return nil
}

// record writes the move, in the transaction that made it.
func (m *corpusMove) record(ctx context.Context, tx *sql.Tx, maxVariables int) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE kb_corpus SET docs = docs + ?, tokens = tokens + ?`, m.docs, m.tokens); err != nil {
		return fmt.Errorf("search: record the index's size: %w", err)
	}
	var moved [][2]any
	var fewer []string
	for _, term := range slices.Sorted(maps.Keys(m.terms)) {
		if by := m.terms[term]; by != 0 {
			moved = append(moved, [2]any{term, by})
			if by < 0 {
				fewer = append(fewer, term)
			}
		}
	}
	if len(moved) == 0 {
		return nil
	}
	list, err := json.Marshal(moved)
	if err != nil {
		return fmt.Errorf("search: encode the counts of %d terms: %w", len(moved), err)
	}
	if _, err := tx.ExecContext(ctx, lexicalMoveTermsStatement, string(list)); err != nil {
		return fmt.Errorf("search: record how many documents hold %d terms: %w", len(moved), err)
	}
	for some := range slices.Chunk(fewer, max(1, maxVariables)) {
		if _, err := tx.ExecContext(ctx, lexicalForgetTermsStatement(len(some)), anys(some)...); err != nil {
			return fmt.Errorf("search: forget the terms no document holds: %w", err)
		}
	}
	return nil
}

// The index's own maintenance statements, named for the plan gate's reason
// ([lexicalTermDocsStatement]).
const (
	// lexicalLengthStatement is how long one document is, as indexed.
	lexicalLengthStatement = `SELECT length FROM kb_docs WHERE id = ?`

	// lexicalClearPostingsStatement clears one document's postings, and says
	// which terms it held.
	lexicalClearPostingsStatement = `DELETE FROM kb_postings WHERE doc_id = ? RETURNING term`

	// lexicalMoveTermsStatement moves how many documents hold each term of a JSON
	// list of [term, difference].
	lexicalMoveTermsStatement = `
		INSERT INTO kb_terms (term, docs)
		SELECT j.value ->> 0, j.value ->> 1 FROM json_each(?) AS j WHERE true
		ON CONFLICT (term) DO UPDATE SET docs = kb_terms.docs + excluded.docs`

	// lexicalWritePostingsStatement writes one document's postings, a JSON list
	// of [term, count, forms]. Its bucket, its length and its container are read
	// off its own row, so what a posting repeats of its document is what the
	// document says. The delete before it leaves none, and a document has one
	// entry a term.
	lexicalWritePostingsStatement = `
		INSERT INTO kb_postings (term, search_shard, doc_id, freq, length, forms, container)
		SELECT j.value ->> 0, d.search_shard, d.id, j.value ->> 1, d.length, j.value ->> 2, d.container
		  FROM json_each(?) AS j CROSS JOIN kb_docs AS d WHERE d.id = ?`

	// lexicalRemoveDocStatement drops one document; its postings cascade.
	lexicalRemoveDocStatement = `DELETE FROM kb_docs WHERE source = ? AND source_id = ?`

	// lexicalOrphanWalkStatement is the next batch of one source's index
	// rows past the orphan walk's cursor, in the order the walk resumes in.
	lexicalOrphanWalkStatement = `SELECT source_id FROM kb_docs WHERE source = ? AND source_id > ?
		  ORDER BY source_id LIMIT ?`

	// lexicalIndexedCountStatement is how many of one source's documents
	// the index holds.
	lexicalIndexedCountStatement = `SELECT COUNT(*) FROM kb_docs WHERE source = ?`
)

// lexicalForgetTermsStatement forgets those of n terms that no document holds any
// more. Each is named: a list read with json_each walks the whole vocabulary.
func lexicalForgetTermsStatement(n int) string {
	return `DELETE FROM kb_terms WHERE term IN (` + binds(n) + `) AND docs <= 0`
}

// lexicalHeldStatement reads what the index holds for n documents by their
// keys: the version and the derivation each was indexed at.
func lexicalHeldStatement(n int) string {
	return `SELECT source_id, source_rev, derivation FROM kb_docs WHERE id IN (` +
		binds(n) + `)`
}

var (
	// markdownBlockMark is what opens a line of a heading, a quote or a list.
	markdownBlockMark = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^\s{0,3}(?:#{1,6}\s+|>\s?|[-*+]\s+|\d{1,9}[.)]\s+)`)
	})
	// markdownRule is a line of marks alone: a thematic break or a table's rule.
	// One `^` before both: with one in each, Go tries them at every byte of a line.
	markdownRule = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^\s*(?:(?:[-*_]\s*){3,}|\|?(?:\s*:?-+:?\s*\|)+(?:\s*:?-+:?\s*)?)$`)
	})
)

// readingText is a Markdown body's block marks taken off, line by line.
//
// LINE BY LINE, BEFORE ANYTHING COLLAPSES THE WHITESPACE. A mark means what it
// means only at the start of a line, so a snippet cut from the body as it stands
// showed "## Why this matters" as words, and no reader downstream can tell it
// from text somebody wrote. A first line that only repeats the title goes too:
// every surface draws the snippet under the title. Inline marks stay, for a
// reader that renders them.
func readingText(title, body string) string {
	var out strings.Builder
	out.Grow(len(body) + 1)
	first := true
	for line := range strings.SplitSeq(body, "\n") {
		if markdownRule().MatchString(line) || isCodeFence(line) {
			continue
		}
		if mark := markdownBlockMark().FindStringIndex(line); mark != nil {
			line = line[mark[1]:]
		}
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "|") {
			text = strings.TrimSpace(strings.ReplaceAll(text, "|", " "))
		}
		if text == "" {
			continue
		}
		if first && strings.EqualFold(text, strings.TrimSpace(title)) {
			first = false
			continue
		}
		first = false
		out.WriteString(text)
		out.WriteByte(' ')
	}
	return out.String()
}

func isCodeFence(line string) bool {
	text := strings.TrimSpace(line)
	return strings.HasPrefix(text, "```") || strings.HasPrefix(text, "~~~")
}

// Remove drops a document from the index.
func (x *Indexer) Remove(ctx context.Context, source, id string) error {
	return x.db.Tx(ctx, func(tx *sql.Tx) error {
		// kb_docs has no foreign key back to the source tables,
		// and could not: it is in this node's own estate and the sources
		// are in the replicated one, which no statement joins across. The
		// applier deletes a source row, and the indexer's orphan pass
		// removes the index row after it.
		var moved corpusMove
		if err := moved.takeOut(ctx, tx, docKey(source, id)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, lexicalRemoveDocStatement, source, id); err != nil {
			return err
		}
		return moved.record(ctx, tx, x.db.Caps().MaxVariables)
	})
}

// Stale returns up to limit documents whose index row is missing or behind
// the source's version.
//
// THE INDEXER'S WHOLE INPUT. It polls rather than being notified, because the
// two sides are deliberately decoupled: an apply must never wait on an index
// batch, and a notification queue between them would be a second buffer with
// its own overflow rule for exactly no benefit — the poll is one indexed scan
// and the work it finds is the same work either way.
func (x *Indexer) Stale(ctx context.Context, limit int) ([]Doc, error) {
	if limit <= 0 {
		limit = IndexBatch
	}
	// ONE SOURCE PER CALL, in order, and the first with work wins. A pass
	// that read every corpus would make a batch mean "twenty pages AND
	// twenty items", which is two transactions of work behind one
	// [IndexBatch] — and the loop calls this until it finds nothing, so
	// nothing is starved by taking them in turn.
	for _, source := range x.used() {
		docs, err := x.staleIn(ctx, source, limit)
		if err != nil {
			return nil, err
		}
		if len(docs) > 0 {
			return docs, nil
		}
	}
	return nil, nil
}

// staleIn laps one source until it finds documents to re-index, or wraps.
//
// # The lap is the unit, not the batch
//
// It SCANS at [ScanBatch] and reads bodies only for what moved, so a pass over
// an unchanged corpus is a handful of two-column statements, not a walk paced
// at the tokeniser's speed: a saved page is findable after an idle tick rather
// than a full lap (about seventeen minutes at ten thousand documents).
//
// Returning inside the lap keeps the write side bounded: the scan is cheap and
// unbounded in reach, the fetch is [IndexBatch] documents, and the caller's
// loop comes straight back for the next.
func (x *Indexer) staleIn(ctx context.Context, source LexicalSource,
	limit int) ([]Doc, error) {

	name := source.Source()
	for {
		var moved []string
		var wrapped bool
		// THE CURSOR IS STAGED, NEVER ADVANCED INSIDE THE TRANSACTION.
		// The cursor is in-memory state and the transaction below can fail
		// after it is set (both reads are store reads); an in-memory write
		// is not rolled back with it. Advanced in place, one transient
		// failure would SKIP every document in that scan window until the
		// walk wrapped. Staged and committed only on success, a failed step
		// is retried over the same window.
		next, advance := x.cursor[name], false
		// ONE TRANSACTION PER SCAN STEP, scan and fetch together: a batch is
		// compared against one snapshot of the other side, and bodies read
		// in a second transaction could be a version the scan never saw.
		//
		// THROUGH THE HANDLE, NOT A POOL: an estate that is not open (an
		// adoption closes it between its rename and its reopen) has no pool,
		// and a statement on a closed one panics inside database/sql.
		// [store.ReplicatedReader.Read] answers [store.ErrNoEstate], which
		// every caller reads as an empty index pass.
		var out []Doc
		if err := x.estate.Read(ctx, func(tx *sql.Tx) error {
			scan, err := source.Versions(ctx, tx, x.cursor[name], ScanBatch)
			if err != nil {
				return err
			}
			if len(scan) == 0 {
				// THE WALK WRAPS: a cursor over ids, so reaching the end
				// is ordinary, and is the moment this source is BUILT.
				wrapped = true
				return nil
			}
			// A SCAN THAT DID NOT ADVANCE IS A SOURCE BREAKING ITS
			// CONTRACT, and must be an error, not another turn of the loop.
			// [LexicalSource.Versions] promises ids AFTER the cursor, ordered
			// by id; a source that ignores the cursor, or whose ordering
			// disagrees with the cursor's comparison (a collation question),
			// returns the same batch for ever. None of the loop's exits
			// (wrapped, found work, context ended) is reachable from there:
			// the indexer spins, never marks the source built, and the only
			// symptom is permanently scoped search with nothing logged.
			if last := scan[len(scan)-1].ID; last <= x.cursor[name] {
				return fmt.Errorf("search: source %s answered a scan after %q "+
					"with a batch ending at %q, which is not after it — the "+
					"source's Versions must return ids strictly after the "+
					"cursor, ordered by id, or this walk cannot terminate",
					name, x.cursor[name], last)
			}
			next, advance = scan[len(scan)-1].ID, true
			indexed, err := x.versions(ctx, name, scan)
			if err != nil {
				return err
			}
			for _, at := range scan {
				// CURRENT ON BOTH COUNTS: the text it was built from
				// and what was derived from that text. A row built
				// under an older derivation is re-derived here exactly
				// as a moved source is — see [IndexDerivation].
				if held, ok := indexed[at.ID]; ok && held.version == at.Version &&
					held.derivation >= IndexDerivation {
					continue
				}
				moved = append(moved, at.ID)
				if len(moved) == limit {
					// THE CURSOR STOPS WHERE THE BATCH DOES,
					// so the ids past it are read again on
					// the next call rather than skipped:
					// this scan reached further than one
					// batch of bodies, and everything
					// after this id is still to do.
					next = at.ID
					break
				}
			}
			if len(moved) == 0 {
				return nil
			}
			out, err = source.Fetch(ctx, tx, moved)
			return err
		}); err != nil {
			return nil, fmt.Errorf("search: read the next %s documents to "+
				"index: %w", name, err)
		}
		if advance {
			x.cursor[name] = next
		}
		if wrapped {
			x.cursor[name] = ""
			if flag := x.built[name]; flag != nil {
				flag.Store(true)
			}
			return nil, nil
		}
		if len(out) > 0 {
			return out, nil
		}
		if err := ctx.Err(); err != nil {
			// A CANCELLED LAP ESTABLISHED NOTHING, so it is reported
			// as the failure it is rather than as an empty pass. The
			// two honest exits from this loop are "it wrapped" and
			// "it found work"; answering (nil, nil) for a third makes
			// a stop look identical to a source with nothing stale in
			// it, which is precisely the licence [Indexer.Sweep] hands
			// its caller to stop asking.
			return nil, err
		}
	}
}

// heldRow is what the index already holds for one document: the source
// version its row was built from, and the derivation it was built under.
type heldRow struct {
	version    uint64
	derivation int
}

// versions is what the index already holds for one scan batch.
func (x *Indexer) versions(ctx context.Context, source string,
	scan []DocVersion) (map[string]heldRow, error) {

	ids := make([]any, 0, len(scan))
	for _, at := range scan {
		ids = append(ids, docKey(source, at.ID))
	}
	rows, err := x.db.SQL().QueryContext(ctx, lexicalHeldStatement(len(ids)), ids...)
	if err != nil {
		return nil, fmt.Errorf("search: read what the index holds: %w", err)
	}
	defer rows.Close()
	out := make(map[string]heldRow, len(scan))
	for rows.Next() {
		var id string
		var version int64
		var derivation int
		if err := rows.Scan(&id, &version, &derivation); err != nil {
			return nil, fmt.Errorf("search: scan an index version: %w", err)
		}
		out[id] = heldRow{version: uint64(version), derivation: derivation}
	}
	return out, rows.Err()
}

// orphanPass reads index rows whose source is gone, WITH the source they
// belong to, so the caller can drop them under the right name.
//
// Its own pass rather than a foreign key, for the reason [Indexer.Remove]
// gives: a cascade from the source table would delete a posting list while the
// indexer is writing it.
//
// IT CARRIES THE SOURCE because the index is ONE table over every corpus and a
// page and a work item can share an id-shaped string — removing by id alone
// would delete whichever row sorted first. An exported form that answered bare
// ids stood here after the walk became source-plural, with no caller and
// exactly the signature the new code could not use safely.
func (x *Indexer) orphanPass(ctx context.Context, limit int) (string, []string, error) {
	if limit <= 0 {
		limit = IndexBatch
	}
	for _, source := range x.used() {
		gone, err := x.orphansOf(ctx, source, limit)
		if err != nil {
			return source.Source(), nil, err
		}
		if len(gone) > 0 {
			return source.Source(), gone, nil
		}
	}
	return "", nil, nil
}

// orphansOf is one source's share of that walk, and it answers the ids to
// drop from the index under that source's own name.
func (x *Indexer) orphansOf(ctx context.Context, source LexicalSource,
	limit int) ([]string, error) {

	// THE SAME ESTATE BOUNDARY as [Indexer.Stale], and the same answer: a
	// batch of index rows read here, and their sources checked against the
	// replicated estate in a second read.
	rows, err := x.db.SQL().QueryContext(ctx, lexicalOrphanWalkStatement,
		source.Source(), x.orphanCursor[source.Source()], limit)
	if err != nil {
		return nil, fmt.Errorf("search: read the next index rows to check: %w", err)
	}
	var candidates []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("search: scan an index row: %w", err)
		}
		candidates = append(candidates, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("search: read the next index rows to check: %w", err)
	}
	_ = rows.Close()
	if len(candidates) == 0 {
		x.orphanCursor[source.Source()] = ""
		return nil, nil
	}
	x.orphanCursor[source.Source()] = candidates[len(candidates)-1]

	live := map[string]bool{}
	// THROUGH THE HANDLE, for [Indexer.nextBatch]' reason: a closed
	// estate's pool panics where the handle answers [store.ErrNoEstate].
	if err := x.estate.Read(ctx, func(tx *sql.Tx) error {
		held, err := source.Live(ctx, tx, candidates)
		live = held
		return err
	}); err != nil {
		return nil, fmt.Errorf("search: check which indexed %s documents "+
			"still exist: %w", source.Source(), err)
	}
	var out []string
	for _, id := range candidates {
		if !live[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

// Pending is how many documents are waiting to be indexed.
//
// A REPORTING NUMBER rather than the gate — see [Indexer.Ready] for why it
// stopped being one. It is what a nodes page renders beside the index's
// size, and it is one count per source per call.
// TWO COUNTS AND A SUBTRACTION, because the sources and the index are in
// different estates and no read joins them. It answers how many published
// pages are NOT represented in the index — which is what the gate below needs
// — and deliberately not how many are STALE: a page whose body moved is
// already searchable, just by its previous text, where a page with no row at
// all is a page a search reports as not existing.
func (x *Indexer) Pending(ctx context.Context) (int, error) {
	var published, indexed int
	sources := x.used()
	// SUMMED ACROSS SOURCES, because the gate is about the whole index: a
	// seat whose company has pages indexed and items not is one that would
	// be told its own Worklet holds nothing.
	// THROUGH THE HANDLE, for [Indexer.nextBatch]' reason.
	if err := x.estate.Read(ctx, func(tx *sql.Tx) error {
		for _, source := range sources {
			n, err := source.Count(ctx, tx)
			if err != nil {
				return err
			}
			published += n
		}
		return nil
	}); err != nil {
		return 0, fmt.Errorf("search: count the documents %s offers: %w",
			sourceNames(sources), err)
	}
	for _, source := range sources {
		var n int
		if err := x.db.SQL().QueryRowContext(ctx, lexicalIndexedCountStatement,
			source.Source()).Scan(&n); err != nil {
			return 0, fmt.Errorf("search: count the indexed %s documents: %w",
				source.Source(), err)
		}
		indexed += n
	}
	// NEVER NEGATIVE. The index can legitimately hold rows the sources no
	// longer have — a page trashed between the two reads, an orphan the
	// next sweep removes — and a negative "pending" would read as a gate
	// that is more than ready.
	return max(published-indexed, 0), nil
}

// Ready reports whether this node's FIRST INDEX BUILD has finished, over every
// corpus it covers. A search asks [Indexer.ReadyFor] for the ones it reads.
//
// THE SEARCH GATE: "no results" and "not indexed yet" differ, so until then a
// searcher says "index building" rather than tell a seat the company has written
// nothing down.
//
// It is the first LAP, not "nothing is pending" ([Indexer.Pending]): a page
// saved a moment ago would make every empty search answer "still building" and,
// on a company writing continuously, suppress the knowledge block every turn.
// After the first build a slightly stale index is a true answer, better than
// refusing. NO I/O: it is asked on every empty search.
func (x *Indexer) Ready() bool { return x.ReadyFor() }

// ReadyFor is [Indexer.Ready] narrowed to the sources a query actually asks
// for. No names means every source this index covers.
//
// PER SOURCE, because the corpora build independently and a query that names
// one of them must not be held back by the other's lap. A name this index does
// not cover is ignored rather than refused: the source filter crosses the
// broker, and a peer running a build that knows a corpus this one does not
// must narrow to what it can answer, or a rolling upgrade would turn a fleet's
// every answer partial. One of a service the company does not use is as one it
// does not cover ([Indexer.WithUse]).
func (x *Indexer) ReadyFor(sources ...string) bool {
	if x == nil {
		return false
	}
	for _, source := range x.used() {
		name := source.Source()
		if len(sources) > 0 && !slices.Contains(sources, name) {
			continue
		}
		flag := x.built[name]
		if flag == nil || !flag.Load() {
			return false
		}
	}
	return true
}

// covered is every source this index covers that a query naming sources reads
// — every one it covers when it names none — the selection [Indexer.ReadyFor]
// makes, so a scan asks about exactly the corpora it would read.
func (x *Indexer) covered(sources ...string) []Source {
	if x == nil {
		return nil
	}
	out := make([]Source, 0, len(x.sources))
	for _, source := range x.used() {
		name := source.Source()
		if len(sources) > 0 && !slices.Contains(sources, name) {
			continue
		}
		out = append(out, Source(name))
	}
	return out
}

// Run indexes in batches until the context ends.
//
// It sleeps only when it finds nothing, so a catch-up runs flat out and a
// steady state costs one indexed count per idle tick, or none where the company
// uses no service this index covers.
func (x *Indexer) Run(ctx context.Context) {
	announced := ""
	for {
		worked, err := x.Sweep(ctx)
		if ctx.Err() != nil {
			return
		}
		// THE FIRST LAP OF WHAT THE COMPANY USES IS ANNOUNCED ONCE, because it is the moment
		// search on this node stops saying "still building" — which is
		// otherwise a state an operator can only observe by asking a
		// seat and reading its answer. The pending count rides it: zero
		// is the healthy reading, and anything else names how far
		// behind this node started serving.
		if used := x.used(); len(used) == 0 {
			announced = ""
		} else if covers := sourceNames(used); covers != announced && x.Ready() {
			announced = covers
			pending, _ := x.Pending(ctx)
			log.InfoContext(ctx, "lexical_index_built",
				"sources", covers, "pending", pending)
		}
		switch {
		case err != nil:
			log.WarnContext(ctx, "lexical_index_step_failed",
				"error", err.Error(),
				"detail", "the lexical index is behind this node's own rows; "+
					"search reports itself as building until its first lap "+
					"finishes, and answers over slightly older rows after that")
		case worked:
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(indexIdle):
		}
	}
}

// forgetUnused has every source the company does not use build from the start
// once it is used again: nothing walks it meanwhile, so an empty answer over it
// would say that there is nothing where the index is behind.
func (x *Indexer) forgetUnused() {
	if x.uses == nil {
		return
	}
	for _, source := range x.sources {
		if name := source.Source(); !x.uses(name) {
			x.built[name].Store(false)
			x.cursor[name], x.orphanCursor[name] = "", ""
		}
	}
}

// indexIdle is how long the indexer waits when it found nothing to do.
//
// Two seconds, and "nothing to do" now means a whole LAP found nothing — so
// the index is behind this node's own rows by at most this plus one lap,
// which is a handful of two-column scans plus whatever actually moved.
//
// That was not true while the lap was paced at [IndexBatch] per idle tick: a
// ten-thousand-document company took about seventeen minutes to come round,
// so a page saved just behind the cursor was unfindable for that long and
// every empty search on the node reported itself as still building. The
// constant did not change; what changed is that a lap no longer reads bodies
// to establish that nothing moved.
const indexIdle = 2 * time.Second

// Sweep does ONE unit of index work, reporting whether it found any.
//
// A `false` means a whole LAP over every source found nothing — the walk
// wraps inside [Indexer.staleIn] rather than returning between batches — so
// it is the caller's licence to sleep rather than merely the end of a batch.
//
// EXPORTED because two callers need exactly this and neither should reach past
// it: [Indexer.Run] is the loop, and a test drives the index to a fixed point
// by calling this until it stops finding work. The alternative — a test that
// waited on [Indexer.Ready] — waits on the FIRST-BUILD gate, which counts rows
// the index is missing and is deliberately blind to a row that is merely
// stale.
func (x *Indexer) Sweep(ctx context.Context) (bool, error) {
	x.forgetUnused()
	// THE ORPHAN PASS NAMES ITS SOURCE, because the index is one table over
	// every corpus and a page and a work item can share an id-shaped
	// string: removing by id alone would delete whichever row sorted first.
	source, orphans, err := x.orphanPass(ctx, IndexBatch)
	if err != nil {
		return false, err
	}
	for _, id := range orphans {
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := x.Remove(ctx, source, id); err != nil {
			return false, err
		}
	}
	stale, err := x.Stale(ctx, IndexBatch)
	if err != nil {
		return len(orphans) > 0, err
	}
	if err := x.Upsert(ctx, stale); err != nil {
		return len(orphans) > 0, err
	}
	return len(orphans) > 0 || len(stale) > 0, nil
}
