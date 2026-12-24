package store

import "testing"

// AN UPGRADED SEARCH INDEX KEEPS THE SIZE OF WHAT IT HOLDS (node migration 0099).
// A document is taken out of the size when it is indexed again, so a size that
// began at nought beside documents would stay short of them for good, and every
// search would weigh its words by it.
//
// Mutation: begin the size at nought.
func TestAnUpgradedSearchIndexKeepsItsSize(t *testing.T) {
	t.Parallel()
	pool, migrate := estateBefore(t, EstateNode, "0099_the_search_index_keeps_its_size.sql")
	if _, err := pool.ExecContext(t.Context(), `
		INSERT INTO kb_docs (id, source, source_id, search_shard, container, length, source_rev, derivation, indexed_at)
		VALUES ('page:one', 'page', 'one', 1, 'ENG', 3, 1, 4, 0), ('page:two', 'page', 'two', 9, 'ENG', 40, 1, 4, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(); err != nil {
		t.Fatal(err)
	}
	var docs, tokens int
	if err := pool.QueryRowContext(t.Context(), `SELECT docs, tokens FROM kb_corpus`).Scan(&docs, &tokens); err != nil {
		t.Fatal(err)
	}
	if docs != 2 || tokens != 43 {
		t.Errorf("an index of two documents, 3 and 40 words long, keeps %d documents of %d words after the upgrade",
			docs, tokens)
	}
}
