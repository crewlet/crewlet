package search

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"strconv"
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

// defaultSearchLimit is how many hits a query returns when it says nothing.
const defaultSearchLimit = 10

// Search ranks documents against a query, BM25 over the inverted list, best
// first. It answers KEYS AND SCORES alone, which is what a fan-out merges; what
// is shown of them is [Indexer.Hydrate]'s, read once, for the merged ranking.
// EVERY DOCUMENT THAT HOLDS A TERM IS WEIGHED (package doc).
//
// THE SCORES ARE COMPARABLE ACROSS PARTICIPANTS: every data node holds the
// whole corpus, so the statistics are global however few buckets a scan reads.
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
	var found tally
	// ONE SNAPSHOT, so a document indexed again meanwhile is weighed by one of
	// its texts, never by a term of each.
	err := x.db.Read(ctx, func(tx *sql.Tx) error {
		// FRESH PER ATTEMPT: the store runs this again for a read that lost a
		// snapshot race.
		found = tally{}
		corpus, err := readCorpus(ctx, tx)
		if err != nil || corpus.Docs == 0 {
			return err
		}
		for _, term := range terms {
			if err := weigh(ctx, tx, term, q, corpus, &found); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return found.best(cmp.Or(max(q.Limit, 0), defaultSearchLimit)), nil
}

// The lexical index's reads, named so its plan gate holds each to the index
// it was written for (TestEveryLexicalIndexServesARegisteredQuery): the text
// planned is the text run, where a gate registering a copy of each passed
// whatever the indexer came to issue.
const (
	// lexicalCorpusStatement is the collection statistics BM25 needs.
	lexicalCorpusStatement = `SELECT COUNT(*), COALESCE(AVG(length), 0) FROM kb_docs`

	// lexicalTermDocsStatement is how many documents hold one term, across
	// the whole corpus — see [weigh].
	lexicalTermDocsStatement = `SELECT COUNT(*) FROM kb_postings WHERE term = ?`
)

// lexicalPostingScanStatement is one term's whole list, narrowed to a range of
// buckets, to sources and to containers as the query names them: a row a bucket,
// each posting a line of it ([readPosting]). Its arguments are the term, the
// range's two ends, each source's first key and the one past its last
// ([sourceKeys]), and the containers.
//
// A ROW A BUCKET, not one a posting: handing a row to Go costs ten times what
// reading the posting does, and one row for the whole list would hold it twice.
//
// THE INDEX ANSWERS IT ALONE (kb_postings_term_idx holds the whole posting),
// but for a container, which is the document's and joined. CROSS JOIN keeps the
// term's list first: joined plainly, the planner may walk every document of the
// container, and all of each one's postings, for one word.
func lexicalPostingScanStatement(containers, sources int, shards bool) string {
	from, where := "kb_postings p", []string{"p.term = ?"}
	if shards {
		where = append(where, "p.search_shard >= ? AND p.search_shard < ?")
	}
	if sources > 0 {
		where = append(where, "("+strings.TrimSuffix(
			strings.Repeat("p.doc_id >= ? AND p.doc_id < ? OR ", sources), " OR ")+")")
	}
	if containers > 0 {
		from += " CROSS JOIN kb_docs d ON d.id = p.doc_id"
		where = append(where, "d.container IN ("+binds(containers)+")")
	}
	return `
		SELECT group_concat(p.freq || ' ' || p.length || ' ' || p.doc_id || ' ' || p.forms, char(10))
		  FROM ` + from + `
		 WHERE ` + strings.Join(where, " AND ") + `
		 GROUP BY p.search_shard`
}

// readPosting reads one line [lexicalPostingScanStatement] writes: how often the
// document holds the term, its length, its key, and to the line's end the forms
// it holds the term in.
func readPosting(line string, asked textindex.QueryTerm) (textindex.Posting, error) {
	freq, rest, _ := strings.Cut(line, " ")
	length, rest, _ := strings.Cut(rest, " ")
	id, forms, whole := strings.Cut(rest, " ")
	held, err := strconv.Atoi(freq)
	long, bad := strconv.Atoi(length)
	if err != nil || bad != nil || !whole {
		return textindex.Posting{}, fmt.Errorf("search: a posting of %q reads %q", asked.Term, line)
	}
	return textindex.Posting{DocID: id, Freq: held, Typed: asked.Typed(held, forms), Length: long}, nil
}

// rowQuerier is what reads the collection statistics: a snapshot, or the store
// itself.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readCorpus reads the collection statistics BM25 needs.
func readCorpus(ctx context.Context, from rowQuerier) (textindex.Corpus, error) {
	var c textindex.Corpus
	if err := from.QueryRowContext(ctx, lexicalCorpusStatement).Scan(&c.Docs, &c.AvgLength); err != nil {
		return textindex.Corpus{}, fmt.Errorf("search: read index statistics: %w", err)
	}
	return c, nil
}

// weigh reads one term's list, narrowed to the query's scope, and adds to found
// what each document on it scores.
//
// THE DOCUMENT COUNT IS NOT NARROWED, deliberately. It is the term's rarity
// across the whole corpus, which is what makes it a weight; counting only
// within a scope would make the same word rare in a small space and common in
// a large one, so a hit's rank would depend on which container it happened to
// be in rather than on how well it matched.
func weigh(ctx context.Context, tx *sql.Tx, asked textindex.QueryTerm, q LexicalQuery,
	corpus textindex.Corpus, found *tally) error {

	var holding int
	if err := tx.QueryRowContext(ctx, lexicalTermDocsStatement, asked.Term).Scan(&holding); err != nil {
		return fmt.Errorf("search: count postings for %q: %w", asked.Term, err)
	}
	if holding == 0 {
		return nil
	}
	idf := textindex.IDF(corpus.Docs, holding)

	args := []any{asked.Term}
	if q.Shards.Covers() {
		args = append(args, q.Shards.From, q.Shards.To)
	}
	for _, source := range q.Sources {
		from, to := sourceKeys(source)
		args = append(args, from, to)
	}
	for _, c := range q.Containers {
		args = append(args, c)
	}
	rows, err := tx.QueryContext(ctx, lexicalPostingScanStatement(
		len(q.Containers), len(q.Sources), q.Shards.Covers()), args...)
	if err != nil {
		return fmt.Errorf("search: read postings for %q: %w", asked.Term, err)
	}
	defer rows.Close()
	for rows.Next() {
		var bucket string
		if err := rows.Scan(&bucket); err != nil {
			return fmt.Errorf("search: scan postings for %q: %w", asked.Term, err)
		}
		for line := range strings.SplitSeq(bucket, "\n") {
			p, err := readPosting(line, asked)
			if err != nil {
				return err
			}
			found.add(p.DocID, textindex.ProseProfile.Score(idf, p, corpus))
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("search: read postings for %q: %w", asked.Term, err)
	}
	return nil
}

// snippetBytes is the window a hit's snippet is cut to.
//
// Two hundred, matching [knowledge.SnippetLimit]: the block exists to tell an
// agent WHICH page to read, not to be the page, and it is re-sent on every
// round of the phase.
const snippetBytes = 200

// tally sums what each document scores over a query's terms.
//
// IN GO, not in SQL: the scores exist only here, and pushing them into a
// temporary table to sort them would cost a write transaction per query on a
// single-writer store.
type tally struct {
	at     map[string]int
	scored []Scored
}

// add adds one term's score to a document's.
//
// THE KEY IS COPIED the first time it is seen: it comes as a piece of a list of
// thousands, and kept as it came would hold the whole list for as long as the
// search runs.
func (t *tally) add(key string, score float64) {
	at, held := t.at[key]
	if !held {
		if t.at == nil {
			t.at = map[string]int{}
		}
		at, key = len(t.scored), strings.Clone(key)
		t.at[key] = at
		t.scored = append(t.scored, Scored{Key: key})
	}
	t.scored[at].Score += score
}

// best is the highest-scoring limit documents, best first.
//
// A PARTIAL SELECTION rather than a full sort: a broad query touches every
// document holding a common term, and sorting them all to take ten is work
// proportional to the corpus on every search.
//
// SIZED BY WHAT IT CAN HOLD, never by the limit alone: a limit is the caller's
// number, and one sized straight into an allocation made a search asked for a
// billion hits over three matches allocate gigabytes before it ranked any.
func (t *tally) best(limit int) []Scored {
	if limit <= 0 || len(t.scored) == 0 {
		return nil
	}
	out := make([]Scored, 0, min(limit, len(t.scored)))
	for _, one := range t.scored {
		at := len(out)
		for at > 0 && byScore(one, out[at-1]) < 0 {
			at--
		}
		if at >= limit {
			continue
		}
		if len(out) < limit {
			out = append(out, Scored{})
		}
		copy(out[at+1:], out[at:])
		out[at] = one
	}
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
	stats, err := readCorpus(ctx, x.db.SQL())
	if err != nil {
		return 0, err
	}
	return stats.Docs, nil
}
