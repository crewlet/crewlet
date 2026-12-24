-- The search index keeps its size.
--
-- WHO HAS TO AGREE ON IT: this node alone, as every keyword index: derived from replicated rows by its own walk.
--
-- A search is ranked by how many documents there are and how long they are on average, and it read both off every row of
-- kb_docs: 11 ms over 100 000 documents, where a rare word's own list is read in one. So the two totals stand in a row
-- of their own and move with the documents, in the transaction that writes them, as chat's do (0056). Totals, and no
-- average: a removal could not adjust one.
--
-- A migration that empties kb_docs empties this too.

CREATE TABLE kb_corpus (
    id     INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    docs   INTEGER NOT NULL,
    tokens INTEGER NOT NULL
);
INSERT INTO kb_corpus (id, docs, tokens) SELECT 1, COUNT(*), COALESCE(SUM(length), 0) FROM kb_docs;
