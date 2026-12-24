package search_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// refuseUnnested fails every registered statement whose plan answers a per-row
// aggregate from its whole child table: a correlated scalar subquery the
// planner unnested, by its cost guess over a database nobody has ANALYZEd,
// into one grouped read of every row of the table it counts or bounds
// ([storetest.Decorrelated], which states the rule). Whether a statement
// reads its answer's rows or the whole table is then decided by no line of
// it, and an index or a driver bump can flip it — so the plan is asked, as
// the tracker's and the knowledge base's gates ask it of theirs, and a
// statement it fires on is rewritten in a form the rule cannot reach: a
// minimum or maximum as `ORDER BY … LIMIT 1`, a count read for the rows
// already in hand by their keys.
func refuseUnnested(t *testing.T, plans map[string][]string) {
	t.Helper()
	for name, steps := range plans {
		if line, unnested := storetest.Decorrelated(steps); unnested {
			t.Errorf("%s answers a per-row aggregate from its whole child "+
				"table (%q):\n%s", name, line, strings.Join(steps, "\n"))
		}
	}
}

// EVERY INDEX ON THE LEXICAL TABLES SERVES A QUERY THIS PACKAGE ISSUES, and a
// term's postings are read off kb_postings_term_idx ALONE.
//
// A wrong plan is SILENT, since the answers stay correct: a list must be sought by
// its term and its buckets, never sorted, and be the whole of the plan, with no row
// of kb_postings visited and no document looked up, under every filter; one posting
// must be sought by its whole key. No plan answers a per-row aggregate from its
// whole child table ([refuseUnnested]). The statements planned are the indexer's own
// (search.Lexical…Statement), and every source fragment reading a lexical table must
// be one ([storetest.StatementLiterals]).
// Mutations, each red: narrow by a container through kb_docs; drop `forms` or
// `container` from the index; group by the length; read kb_docs inline.
func TestEveryLexicalIndexServesARegisteredQuery(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	// A TERM THAT IS NOT IN EVERY DOCUMENT. If the queried term appeared in
	// the whole corpus, the posting list and the bucket range would be the
	// same size and driving on either would be a defensible plan — which
	// would make this gate agree with a plan that is wrong on a real
	// corpus, where a term is in a small fraction of the documents.
	var rows []appliedPage
	for i := range 1_000 {
		container := "ENG"
		if i%3 == 0 {
			container = "OPS"
		}
		body := "this page is about retention and the sweep that enforces it"
		if i%20 == 0 {
			body = "the migration plan is here"
		}
		rows = append(rows, appliedPage{id: fmt.Sprintf("p.%04d", i),
			container: container, title: fmt.Sprintf("Doc %04d", i), body: body,
			version: 1})
	}
	writePages(t, db, rows...)
	indexAll(t, x)

	half := 32
	registered := map[string]struct {
		statement string
		args      []any
	}{
		"how many documents hold a term": {search.LexicalTermDocsStatement(1),
			[]any{"migration"}},
		"how many documents hold each term": {search.LexicalTermDocsStatement(2),
			[]any{"migration", "plan"}},
		"those counts moved": {search.LexicalMoveTermsStatement,
			[]any{`[["migration",1]]`}},
		"a count forgotten": {search.LexicalForgetTermsStatement(1),
			[]any{"migration"}},
		"counts forgotten": {search.LexicalForgetTermsStatement(2),
			[]any{"migration", "plan"}},
		"a term's postings looked up": {search.LexicalLookUpStatement,
			[]any{`[[3,"page:p.0001"]]`, "migration"}},
		"how long one document is": {search.LexicalLengthStatement,
			[]any{"page:p.0001"}},
		"what the index already holds": {search.LexicalHeldStatement(2),
			[]any{"page:p.0001", "page:p.0002"}},
		"the orphan walk": {search.LexicalOrphanWalkStatement,
			[]any{"page", "", 200}},
		"the indexed page count": {search.LexicalIndexedCountStatement,
			[]any{"page"}},
		"one document's removal": {search.LexicalRemoveDocStatement,
			[]any{"page", "p.0001"}},
		"one document's postings": {search.LexicalClearPostingsStatement,
			[]any{"page:p.0001"}},
		"one document's postings written": {search.LexicalWritePostingsStatement,
			[]any{`[["migration",1,""]]`, "page:p.0001"}},
		"what links to a page": {search.LinkedFromStatement, []any{"p.0001"}},
	}
	// THE POSTING SCAN IN EVERY SHAPE IT IS ISSUED IN: under each set of the
	// filters a query carries, since a plan that holds under each filter alone
	// can turn under two of them, and with one and two names in a list, since a
	// planner reads a list of one as an equality.
	scans := map[string]bool{} // by name, whether the scan is divided
	for containers := range 3 {
		for sources := range 3 {
			for _, divided := range []bool{false, true} {
				args := []any{"migration"}
				if divided {
					args = append(args, 0, half)
				}
				args = append(args, []any{"page:", "page;", "task:", "task;"}[:2*sources]...)
				args = append(args, []any{"ENG", "OPS"}[:containers]...)
				name := fmt.Sprintf("the posting scan (%d containers, %d sources, divided %t)",
					containers, sources, divided)
				scans[name] = divided
				registered[name] = struct {
					statement string
					args      []any
				}{search.LexicalPostingScanStatement(containers, sources, divided), args}
			}
		}
	}

	// EVERY READER IN THE SOURCE IS ONE OF THEM, matched whole.
	for _, literal := range storetest.StatementLiterals(t, "internal/search",
		"kb_docs", "kb_postings", "kb_terms") {
		planned := false
		for _, q := range registered {
			planned = planned || strings.Contains(q.statement, literal.Text)
		}
		if !planned {
			t.Errorf("%s reads a lexical table in a statement this test does not "+
				"plan — name it beside the indexer's others and register it:\n%s",
				literal.File, literal.Text)
		}
	}

	// TWO OF THE REGISTERED STATEMENTS ARE the index's own removals, which a
	// read transaction refuses even to plan (store.DB.Read runs with writes
	// refused); storetest.Plan plans each in a write transaction.
	plans := map[string][]string{}
	for name, q := range registered {
		plans[name] = storetest.Plan(t, db, q.statement, q.args)
	}
	refuseUnnested(t, plans)

	// THE LIST IS THE WHOLE PLAN, IN EVERY SHAPE. A key the planner can seek
	// instead, a sort or a second table would come in silently: the answers stay
	// correct and only the searches of a large corpus get slow.
	for name, divided := range scans {
		sought := "SEARCH kb_postings USING COVERING INDEX kb_postings_term_idx (term=?"
		if divided {
			sought += " AND search_shard>=? AND search_shard<?"
		}
		if plan := plans[name]; len(plan) != 1 || !strings.HasPrefix(plan[0], sought+")") {
			t.Errorf("%s does more than %s):\n%s\n\nA row or a document visited for each posting is a read "+
				"at a place of its own, and a list is thousands of them", name, sought, strings.Join(plan, "\n"))
		}
	}

	for name, sought := range map[string]string{
		"a term's postings looked up": "SEARCH p USING COVERING INDEX kb_postings_term_idx " +
			"(term=? AND search_shard=? AND doc_id=?)",
		"how many documents hold a term":    "SEARCH kb_terms USING INDEX sqlite_autoindex_kb_terms_1 (term=?)",
		"how many documents hold each term": "SEARCH kb_terms USING INDEX sqlite_autoindex_kb_terms_1 (term=?)",
		"a count forgotten":                 "SEARCH kb_terms USING INDEX sqlite_autoindex_kb_terms_1 (term=?)",
		"counts forgotten":                  "SEARCH kb_terms USING INDEX sqlite_autoindex_kb_terms_1 (term=?)",
	} {
		if plan := plans[name]; !slices.Contains(plan, sought) {
			t.Errorf("%s is not %s:\n%s", name, sought, strings.Join(plan, "\n"))
		}
	}

	// THE INVERSE: an index no registered plan reaches is a copy of the row
	// order nobody reads, and one the planner can still choose — read
	// through storetest, which fails on a schema that declares none.
	declared := storetest.IndexesOn(t, db, []string{"kb_docs", "kb_postings", "kb_terms"})
	all := ""
	for _, steps := range plans {
		all += strings.Join(steps, "\n") + "\n"
	}
	for _, index := range declared {
		if !strings.Contains(all, index) {
			t.Errorf("index %s serves no registered query — it is a second "+
				"copy of the row order nobody reads, and a trap the planner "+
				"can still choose over the primary key:\n%s", index, all)
		}
	}
	t.Logf("lexical indexes: %v", declared)
}
