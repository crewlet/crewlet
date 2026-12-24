package search

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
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
// NO DOCUMENT THAT COULD BE AMONG THEM IS LEFT OUT (package doc).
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
	limit := cmp.Or(max(q.Limit, 0), defaultSearchLimit)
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
		lists, err := readLists(ctx, tx, terms, corpus)
		if err != nil {
			return err
		}
		for i, one := range lists {
			var left float64
			for _, l := range lists[i:] {
				left += textindex.ProseProfile.Most(l.idf)
			}
			found.settle(limit, left)
			if err := one.weigh(ctx, tx, q, corpus, &found); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return found.best(limit), nil
}

// The lexical index's reads, named so its plan gate holds each to the index
// it was written for (TestEveryLexicalIndexServesARegisteredQuery): the text
// planned is the text run, where a gate registering a copy of each passed
// whatever the indexer came to issue.

// lexicalTermDocsStatement is how many documents hold each of n terms, across the
// whole corpus, as kept ([corpusMove]). A term none holds has no row.
func lexicalTermDocsStatement(n int) string {
	return `SELECT term, docs FROM kb_terms WHERE term IN (` + binds(n) + `)`
}

// lexicalLookUpStatement is one term's postings in the documents of a JSON list of
// [bucket, key], as one row of [lexicalPostingScanStatement]'s lines, or a NULL.
// Its arguments are the list and the term.
const lexicalLookUpStatement = `
		SELECT group_concat(p.freq || ' ' || p.length || ' ' || p.doc_id || ' ' || p.forms, char(10))
		  FROM json_each(?) AS j CROSS JOIN kb_postings AS p
		 WHERE p.term = ? AND p.search_shard = j.value ->> 0 AND p.doc_id = j.value ->> 1`

// lexicalPostingScanStatement is one term's whole list, narrowed to a range of
// buckets, to sources and to containers as the query names them: a row a bucket,
// each posting a line of it ([readPosting]). Its arguments are the term, the
// range's two ends, each source's first key and the one past its last
// ([sourceKeys]), and the containers.
//
// A ROW A BUCKET, not one a posting: handing a row to Go costs ten times what
// reading the posting does, and one row for the whole list would hold it twice.
//
// THE INDEX ANSWERS IT ALONE (kb_postings_term_idx holds the whole posting, and
// of its document what a query narrows by): one document looked up for each
// posting costs seven times what reading the list does.
func lexicalPostingScanStatement(containers, sources int, shards bool) string {
	where := []string{"term = ?"}
	if shards {
		where = append(where, "search_shard >= ? AND search_shard < ?")
	}
	if sources > 0 {
		where = append(where, "("+strings.TrimSuffix(
			strings.Repeat("doc_id >= ? AND doc_id < ? OR ", sources), " OR ")+")")
	}
	if containers > 0 {
		where = append(where, "container IN ("+binds(containers)+")")
	}
	return `
		SELECT group_concat(freq || ' ' || length || ' ' || doc_id || ' ' || forms, char(10))
		  FROM kb_postings
		 WHERE ` + strings.Join(where, " AND ") + `
		 GROUP BY search_shard`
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

// rowQuerier is what reads the index's size: a snapshot, or the store itself.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readCorpus reads the two statistics of the whole index BM25 needs, kept as the
// documents are written ([corpusMove]).
func readCorpus(ctx context.Context, from rowQuerier) (textindex.Corpus, error) {
	var docs, tokens int64
	if err := from.QueryRowContext(ctx, `SELECT docs, tokens FROM kb_corpus`).Scan(&docs, &tokens); err != nil {
		return textindex.Corpus{}, fmt.Errorf("search: read the index's size: %w", err)
	}
	return corpusOf(docs, tokens), nil
}

// termList is one of a query's terms as the index holds it: how many documents its
// list names, and what that makes the term worth.
type termList struct {
	textindex.QueryTerm
	docs int
	idf  float64
}

// readLists is a query's terms, the rarest first; one no document holds is left
// out.
//
// A TERM'S COUNT IS NOT NARROWED to the query's scope, deliberately. It is the
// term's rarity across the whole corpus, which is what makes it a weight; counting
// only within a scope would make the same word rare in a small space and common in
// a large one, so a hit's rank would depend on which container it happened to be in
// rather than on how well it matched.
func readLists(ctx context.Context, tx *sql.Tx, terms []textindex.QueryTerm,
	corpus textindex.Corpus) ([]termList, error) {

	args := make([]any, len(terms))
	for i, asked := range terms {
		args[i] = asked.Term
	}
	rows, err := tx.QueryContext(ctx, lexicalTermDocsStatement(len(terms)), args...)
	if err != nil {
		return nil, fmt.Errorf("search: read how many documents hold each word: %w", err)
	}
	defer rows.Close()
	holding := make(map[string]int, len(terms))
	for rows.Next() {
		var term string
		var docs int
		if err := rows.Scan(&term, &docs); err != nil {
			return nil, fmt.Errorf("search: scan how many documents hold a word: %w", err)
		}
		holding[term] = docs
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search: read how many documents hold each word: %w", err)
	}
	lists := make([]termList, 0, len(holding))
	for _, asked := range terms {
		if docs := holding[asked.Term]; docs > 0 {
			lists = append(lists, termList{asked, docs, textindex.IDF(corpus.Docs, docs)})
		}
	}
	slices.SortStableFunc(lists, func(a, b termList) int { return cmp.Compare(a.docs, b.docs) })
	return lists, nil
}

// lookUpCost is how many postings of a list are read in order in the time one is
// looked up by its document.
const lookUpCost = 8

// weigh adds to found what each document holding the term scores, narrowed to the
// query's scope: read off its whole list, or looked up for the documents found
// holds once it is settled, whichever is less to read.
func (l termList) weigh(ctx context.Context, tx *sql.Tx, q LexicalQuery,
	corpus textindex.Corpus, found *tally) error {

	var statement string
	var args []any
	if found.settled && len(found.scored)*lookUpCost < l.docs*q.Shards.Width()/SearchShards {
		keys, err := found.keys()
		if err != nil {
			return err
		}
		statement, args = lexicalLookUpStatement, []any{keys, l.Term}
	} else {
		statement = lexicalPostingScanStatement(len(q.Containers), len(q.Sources), q.Shards.Covers())
		args = append(args, l.Term)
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
	}
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("search: read postings for %q: %w", l.Term, err)
	}
	defer rows.Close()
	for rows.Next() {
		var lines sql.NullString
		if err := rows.Scan(&lines); err != nil {
			return fmt.Errorf("search: scan postings for %q: %w", l.Term, err)
		}
		if !lines.Valid {
			continue
		}
		for line := range strings.SplitSeq(lines.String, "\n") {
			p, err := readPosting(line, l.QueryTerm)
			if err != nil {
				return err
			}
			found.add(p.DocID, textindex.ProseProfile.Score(l.idf, p, corpus))
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("search: read postings for %q: %w", l.Term, err)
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

	// settled is a tally that takes in no document it does not hold.
	settled bool
}

// settle lets go of the documents that cannot be among the best limit when all the
// terms left can add is left, and takes in no other from then on: one not seen yet
// can gain no more than that either. The best it answers in the end, and what each
// scores, are what weighing every list whole answers.
func (t *tally) settle(limit int, left float64) {
	if len(t.scored) < limit {
		return
	}
	least := t.best(limit)[limit-1].Score
	if left >= least {
		return
	}
	t.settled = true
	t.scored = slices.DeleteFunc(t.scored, func(one Scored) bool { return one.Score+left < least })
	clear(t.at)
	for i, one := range t.scored {
		t.at[one.Key] = i
	}
}

// keys is the documents held, as [lexicalLookUpStatement] takes them.
func (t *tally) keys() (string, error) {
	list := make([][2]any, len(t.scored))
	for i, one := range t.scored {
		source, id, _ := strings.Cut(one.Key, ":")
		list[i] = [2]any{ShardOf(source, id), one.Key}
	}
	keys, err := json.Marshal(list)
	if err != nil {
		return "", fmt.Errorf("search: encode %d documents to look up: %w", len(list), err)
	}
	return string(keys), nil
}

// add adds one term's score to a document's.
//
// THE KEY IS COPIED the first time it is seen: it comes as a piece of a list of
// thousands, and kept as it came would hold the whole list for as long as the
// search runs.
func (t *tally) add(key string, score float64) {
	at, held := t.at[key]
	if !held {
		if t.settled {
			return
		}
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
