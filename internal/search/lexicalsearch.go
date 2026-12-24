package search

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/textindex"
)

// LexicalQuery is one BM25 search over this node's own inverted list of pages
// and work items.
type LexicalQuery struct {
	// Text is plain language. Never a query grammar: see [textindex] for
	// why this package deliberately offers none.
	Text string

	// Containers narrows to these containers. Empty is every one, which on
	// Worklet and Doclet means the whole company: the engine IS the
	// boundary here, and there is no second account to launder a read
	// through.
	Containers []string

	// Sources narrows to "page", "item", or both. Empty is both.
	Sources []string

	// Limit caps the hits.
	Limit int

	// Shards is the bucket range this scan may read. The zero value is every
	// bucket ([Assignment]).
	Shards Assignment
}

// LexicalHit is one document as the index keeps it, read back by its key
// ([Indexer.Hydrate]). IT CARRIES NO SCORE: a BM25 weight means something only
// beside its own ranking's others, so what a hit is worth to a reader is its
// place.
type LexicalHit struct {
	Source    string
	ID        string
	Container string
	Title     string

	// Snippet and Matched are what the document shows of the query
	// ([textindex.Show]), read as text rather than as the Markdown it is.
	Snippet string
	Matched []string
}

// maxPostingScan bounds how many postings one term contributes to a query: those
// of the documents that hold it most often.
//
// Five thousand, half of a corpus at [FanOutFloor]. A term in nearly every
// document — a company's own name, or "the" — has a posting list the size of the
// corpus, and scanning all of it buys nothing: its IDF is near zero, so every one
// of those documents scores almost the same and the ranking is decided by the
// query's OTHER terms.
const maxPostingScan = 5000

// defaultSearchLimit is how many hits a query returns when it says nothing.
const defaultSearchLimit = 10

// Search ranks documents against a query, BM25 over the inverted list, best
// first. It answers KEYS AND SCORES alone, which is what a fan-out merges; what
// is shown of them is [Indexer.Hydrate]'s, read once, for the merged ranking.
//
// THE SCORES ARE COMPARABLE ACROSS PARTICIPANTS: every data node holds the
// whole corpus, so the statistics behind them are global however few buckets
// the scan read.
//
// IT RAISES rather than answering empty: "the store would not answer" and
// "nothing matched" are different facts, and the knowledge adapter above turns
// the first into an answer that covered nothing, which a turn renders as "could
// not be searched".
func (x *Indexer) Search(ctx context.Context, q LexicalQuery) ([]Scored, error) {
	terms := textindex.QueryTerms(q.Text)
	if len(terms) == 0 {
		return nil, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	}

	corpus, err := x.corpus(ctx)
	if err != nil {
		return nil, err
	}
	if corpus.Docs == 0 {
		return nil, nil
	}

	scores := map[string]float64{}
	for _, term := range terms {
		postings, docs, err := x.postings(ctx, term, q)
		if err != nil {
			return nil, err
		}
		idf := textindex.IDF(corpus.Docs, docs)
		for _, p := range postings {
			scores[p.DocID] += textindex.ProseProfile.Score(idf, p, corpus)
		}
	}
	top := topN(scores, limit)
	out := make([]Scored, 0, len(top))
	for _, id := range top {
		out = append(out, Scored{Key: id, Score: scores[id]})
	}
	return out, nil
}

// The lexical index's reads, named so its plan gate holds each to the index
// it was written for (TestEveryLexicalIndexServesARegisteredQuery): the text
// planned is the text run, where a gate registering a copy of each passed
// whatever the indexer came to issue.
const (
	// lexicalCorpusStatement is the collection statistics BM25 needs.
	lexicalCorpusStatement = `SELECT COUNT(*), COALESCE(AVG(length), 0) FROM kb_docs`

	// lexicalTermDocsStatement is how many documents hold one term, across
	// the whole corpus — see [Indexer.postings].
	lexicalTermDocsStatement = `SELECT COUNT(*) FROM kb_postings WHERE term = ?`
)

// lexicalPostingScanStatement is one term's posting list, filtered to as many
// containers and sources as the query names and, where shards is set, to a
// bucket range; its arguments are the term, the containers, the sources, the
// range's two ends and the scan's cap, in that order.
//
// THE SHARD IS ON THE DOCUMENT, not the posting, and a term's list is filtered
// through the join: on kb_postings it would be the document's own value written
// once per term it contains.
//
// CROSS JOIN KEEPS THE TERM'S LIST FIRST. Joined plainly, a source beside a
// container or a range makes the planner walk every document of the source, and
// all of each one's postings, for one word.
func lexicalPostingScanStatement(containers, sources int, shards bool) string {
	where := []string{"p.term = ?"}
	if containers > 0 {
		where = append(where, "d.container IN ("+binds(containers)+")")
	}
	if sources > 0 {
		where = append(where, "d.source IN ("+binds(sources)+")")
	}
	if shards {
		where = append(where, "d.search_shard >= ? AND d.search_shard < ?")
	}
	return `
		SELECT p.doc_id, p.freq, p.forms, d.length
		  FROM kb_postings p
		  CROSS JOIN kb_docs d ON d.id = p.doc_id
		 WHERE ` + strings.Join(where, " AND ") + `
		 ORDER BY p.freq DESC
		 LIMIT ?`
}

// corpus reads the collection statistics BM25 needs.
func (x *Indexer) corpus(ctx context.Context) (textindex.Corpus, error) {
	var (
		docs int
		avg  float64
	)
	err := x.db.SQL().QueryRowContext(ctx, lexicalCorpusStatement).Scan(&docs, &avg)
	if err != nil {
		return textindex.Corpus{}, fmt.Errorf("search: read index statistics: %w", err)
	}
	return textindex.Corpus{Docs: docs, AvgLength: avg}, nil
}

// postings reads one term's list, filtered to the query's scope, and the
// number of documents holding the term.
//
// THE DOCUMENT COUNT IS UNFILTERED, deliberately. It is the term's rarity
// across the whole corpus, which is what makes it a weight; counting only
// within a scope would make the same word rare in a small space and common in
// a large one, so a hit's rank would depend on which container it happened to
// be in rather than on how well it matched.
func (x *Indexer) postings(ctx context.Context, asked textindex.QueryTerm,
	q LexicalQuery) ([]textindex.Posting, int, error) {

	term := asked.Term
	var total int
	if err := x.db.SQL().QueryRowContext(ctx, lexicalTermDocsStatement,
		term).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("search: count postings for %q: %w", term, err)
	}
	if total == 0 {
		return nil, 0, nil
	}

	args := []any{term}
	for _, c := range q.Containers {
		args = append(args, c)
	}
	for _, s := range q.Sources {
		args = append(args, s)
	}
	if q.Shards.Covers() {
		args = append(args, q.Shards.From, q.Shards.To)
	}
	args = append(args, maxPostingScan)

	rows, err := x.db.SQL().QueryContext(ctx, lexicalPostingScanStatement(
		len(q.Containers), len(q.Sources), q.Shards.Covers()), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("search: read postings for %q: %w", term, err)
	}
	defer rows.Close()
	var out []textindex.Posting
	for rows.Next() {
		var p textindex.Posting
		var forms string
		if err := rows.Scan(&p.DocID, &p.Freq, &forms, &p.Length); err != nil {
			return nil, 0, fmt.Errorf("search: scan posting for %q: %w", term, err)
		}
		p.Typed = asked.Typed(p.Freq, forms)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("search: read postings for %q: %w", term, err)
	}
	return out, total, nil
}

// snippetBytes is the window a hit's snippet is cut to.
//
// Two hundred, matching [knowledge.SnippetLimit]: the block exists to tell an
// agent WHICH page to read, not to be the page, and it is re-sent on every
// round of the phase.
const snippetBytes = 200

// topN is the highest-scoring limit ids, best first.
//
// IN GO OVER THE SCORE MAP, not in SQL: the scores exist only here, and pushing
// them into a temporary table to sort them would cost a write transaction per
// query on a single-writer store. A partial selection rather than a full sort: a
// broad query touches every document holding a common term, and sorting the
// whole map to take ten is work proportional to the corpus on every search.
//
// SIZED BY WHAT IT CAN HOLD, never by the limit alone: a limit is the caller's
// number, and one sized straight into an allocation made a search asked for a
// billion hits over three matches allocate gigabytes before it ranked any.
func topN(scores map[string]float64, limit int) []string {
	if limit <= 0 || len(scores) == 0 {
		return nil
	}
	out := make([]string, 0, min(limit, len(scores)))
	for id := range scores {
		out = insertRanked(out, scores, id, limit)
	}
	return out
}

// insertRanked places id into a descending-by-score list capped at limit.
//
// Ties break on the id, so two documents with identical scores rank in a
// stable order rather than in map-iteration order — a search that returned
// different results for the same query on the same data would look broken
// long before anyone suspected the ranking.
func insertRanked(out []string, scores map[string]float64, id string, limit int) []string {
	better := func(a, b string) bool {
		if scores[a] != scores[b] {
			return scores[a] > scores[b]
		}
		return a < b
	}
	at := len(out)
	for at > 0 && better(id, out[at-1]) {
		at--
	}
	if at >= limit {
		return out
	}
	if len(out) < limit {
		out = append(out, "")
	}
	copy(out[at+1:], out[at:])
	out[at] = id
	return out
}

// binds renders an IN list of n placeholders.
func binds(n int) string {
	if n <= 0 {
		return "NULL"
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// Hydrate reads the documents behind a ranking's keys, best first and at most
// limit of them, each with what it shows of text.
//
// FROM THE DOCUMENTS, not the index, which keeps no copy of what one says: a
// query's words may stand anywhere in a page, and the page is current where a
// copy is only as current as the walk.
//
// THE FAN-OUT RETURNS KEYS, not rows (a kilobyte per candidate across the
// broker); rows are read here, locally, so hydrating a PEER's hit is an ordinary
// local read. A key whose document is gone, and one skip leaves out by its
// container, costs the answer that document and never a place: the ranking's
// next takes it. A nil skip leaves out none.
func (x *Indexer) Hydrate(ctx context.Context, keys []string, text string, limit int,
	skip func(container string) bool) ([]LexicalHit, error) {

	query := textindex.QueryTerms(text)
	var out []LexicalHit
	err := x.estate.Read(ctx, func(tx *sql.Tx) error {
		out = nil
		for rest := keys; len(rest) > 0 && len(out) < limit; {
			next := rest[:min(limit-len(out), len(rest))]
			rest = rest[len(next):]
			docs, err := x.documents(ctx, tx, next)
			if err != nil {
				return err
			}
			for _, key := range next {
				doc, held := docs[key]
				if !held || skip != nil && skip(doc.Container) {
					continue
				}
				shown := textindex.Show(doc.Title, readingText(doc.Title, doc.Body), query, snippetBytes)
				out = append(out, LexicalHit{Source: doc.Source, ID: doc.ID, Container: doc.Container,
					Title: doc.Title, Snippet: shown.Snippet, Matched: shown.Matched})
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("search: read the documents a search found: %w", err)
	}
	return out, nil
}

// documents reads the documents behind the index's keys, each from the source it
// is of, by key. One the source no longer has is absent.
func (x *Indexer) documents(ctx context.Context, tx *sql.Tx, keys []string) (map[string]Doc, error) {
	out := make(map[string]Doc, len(keys))
	for _, source := range x.sources {
		var ids []string
		for _, key := range keys {
			if id, ok := strings.CutPrefix(key, docKey(source.Source(), "")); ok {
				ids = append(ids, id)
			}
		}
		docs, err := source.Fetch(ctx, tx, ids)
		if err != nil {
			return nil, fmt.Errorf("the source %q: %w", source.Source(), err)
		}
		for _, doc := range docs {
			out[docKey(doc.Source, doc.ID)] = doc
		}
	}
	return out, nil
}

// Corpus reports how many documents this node's index holds, which is what the
// fan-out floor is decided against.
func (x *Indexer) Corpus(ctx context.Context) (int, error) {
	stats, err := x.corpus(ctx)
	if err != nil {
		return 0, err
	}
	return stats.Docs, nil
}
