-- A search reads a word's whole list.
--
-- WHO HAS TO AGREE ON IT: this node alone, as every keyword index: derived from replicated rows by its own walk.
--
-- A posting was found through (term, doc_id), then read from its row and weighed by its document's, two lookups each at
-- a place of its own. So a search read at most 5 000 of a word's, of the documents that held it most often, and a page
-- holding two common words once each was not found at all. The index a list is read through now holds all a search asks
-- of a posting, so a list is one read in order: 10 000 postings in 9 ms, where reading 5 000 took 80.
--
-- `search_shard`, `length` AND `container` ARE THE DOCUMENT'S, copied onto each of its postings. They change only when it
-- is indexed again, which writes all of them anew. The bucket stands before the document in the index, so a participant
-- of a divided search reads its own buckets of a list and nothing else.
--
-- NO PRIMARY KEY: its index would be a second copy of this one. A document's postings are written once its old ones are
-- gone, one a term.
--
-- Built again by the index's own lap, which finds every kb_docs row behind search.IndexDerivation.

DROP INDEX kb_postings_doc_idx;
DROP TABLE kb_postings;
CREATE TABLE kb_postings (
    term         TEXT    NOT NULL,
    search_shard INTEGER NOT NULL,
    doc_id       TEXT    NOT NULL REFERENCES kb_docs(id) ON DELETE CASCADE,
    freq         INTEGER NOT NULL,
    length       INTEGER NOT NULL,
    forms        TEXT    NOT NULL,
    container    TEXT    NOT NULL
);
CREATE INDEX kb_postings_term_idx ON kb_postings (term, search_shard, doc_id, freq, length, forms, container);
CREATE INDEX kb_postings_doc_idx ON kb_postings (doc_id);

-- kb_terms: how many documents hold each term, which is what the term is worth to a search. Kept as the postings are
-- written, since a common word's list is as long as the corpus and a question holds several. A count that reaches
-- nought is deleted, so it holds the vocabulary documents still use. It begins empty, as the postings above do.
CREATE TABLE kb_terms (
    term TEXT    NOT NULL PRIMARY KEY,
    docs INTEGER NOT NULL
);
