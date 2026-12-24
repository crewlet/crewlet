-- A name is found as it is written.
--
-- WHO HAS TO AGREE ON IT: this node alone, as every keyword index: derived from replicated rows by its own walk.
--
-- The analyzer (internal/textindex, "Names written whole") now keeps a path, a metric or a work item's key as a term of
-- its own beside its words, so a text indexed before is under its words alone. Chat's index is built again, from the
-- start of its forward walk, which is what an emptied index and a state row of a new one ask for. The knowledge base's
-- is by its own lap, which finds every kb_docs row behind search.IndexDerivation; the changes' keeps words alone, and
-- stands as it is.
--
-- DROPPED AND MADE AGAIN, as 0094 made them, rather than emptied: a company's chat is millions of postings, and a
-- DELETE takes each out of the table and its index.

DROP INDEX chat_postings_doc_idx;
DROP TABLE chat_postings;
DROP INDEX chat_docs_prune_idx;
DROP TABLE chat_docs;
DROP TABLE chat_index_rooms;
DROP TABLE chat_index_terms;

CREATE TABLE chat_docs (
    id           TEXT    NOT NULL PRIMARY KEY,
    channel_id   TEXT    NOT NULL,
    author       TEXT    NOT NULL,
    search_shard INTEGER NOT NULL,
    length       INTEGER NOT NULL,
    created_at   INTEGER NOT NULL
);
CREATE INDEX chat_docs_prune_idx ON chat_docs (channel_id, created_at);

CREATE TABLE chat_postings (
    term   TEXT    NOT NULL,
    doc_id TEXT    NOT NULL REFERENCES chat_docs(id) ON DELETE CASCADE,
    freq   INTEGER NOT NULL,
    forms  TEXT    NOT NULL,
    PRIMARY KEY (term, doc_id)
);
CREATE INDEX chat_postings_doc_idx ON chat_postings (doc_id);

CREATE TABLE chat_index_rooms (
    channel_id TEXT    NOT NULL PRIMARY KEY,
    docs       INTEGER NOT NULL,
    tokens     INTEGER NOT NULL
);
CREATE TABLE chat_index_terms (
    term       TEXT    NOT NULL,
    channel_id TEXT    NOT NULL,
    docs       INTEGER NOT NULL,
    PRIMARY KEY (term, channel_id)
);

UPDATE chat_index_state
   SET through_rev = 0, erased_through = 0, rebuilding = 0, built_from = '', updated_at = 0
 WHERE id = 1;
