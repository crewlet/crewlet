-- A word is found in any of its forms.
--
-- WHO HAS TO AGREE ON IT: this node alone: each of the three keyword indexes is derived from replicated rows by this
-- node's own walk, and rebuilt from them.
--
-- The analyzer (internal/textindex) now indexes a word under the term its forms share ("deploys" and "deployed" under
-- "deploy") and a script written without spaces under each two neighbouring characters, so every posting written before
-- is under a word no query asks for. All three indexes are therefore built again: the knowledge base's by its own lap,
-- which finds every kb_docs row behind search.IndexDerivation and keeps its title and excerpt meanwhile; chat's and the
-- changes' from the start of their forward walks, which is what an emptied index and a state row of a new one ask for.
--
-- `forms` is which forms of its term a document wrote, each with its count, space-separated ('deployed 1 deploys 2'),
-- and '' where the term is written as itself alone, as most are. A ranked search counts the form that was typed in full
-- and any other for less. IT IS A LIST IN A COLUMN rather than a row for each form, since BM25 weighs a term by how many
-- DOCUMENTS hold it, counted from these rows, and a document with two forms would be two of them. `freq` is their sum.

DROP INDEX kb_postings_doc_idx;
DROP TABLE kb_postings;
CREATE TABLE kb_postings (
    term   TEXT    NOT NULL,
    doc_id TEXT    NOT NULL REFERENCES kb_docs(id) ON DELETE CASCADE,
    freq   INTEGER NOT NULL,
    forms  TEXT    NOT NULL,
    PRIMARY KEY (term, doc_id)
);
CREATE INDEX kb_postings_doc_idx ON kb_postings (doc_id);

DROP INDEX chat_postings_doc_idx;
DROP TABLE chat_postings;
DROP INDEX chat_docs_prune_idx;
DROP TABLE chat_docs;
DROP TABLE chat_index_rooms;
DROP TABLE chat_index_terms;

-- As 0056 made them, but for `forms`: it says why each is the shape it is.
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

DROP INDEX change_postings_term_idx;
DROP TABLE change_postings;
DROP INDEX change_docs_state_idx;
DROP INDEX change_docs_owner_idx;
DROP INDEX change_docs_repo_idx;
DROP INDEX change_docs_id_idx;
DROP TABLE change_docs;

-- As 0068 made them: a change's words are matched and never ranked, so its postings keep no forms.
CREATE TABLE change_docs (
    doc       INTEGER NOT NULL PRIMARY KEY,
    id        BLOB    NOT NULL,
    repo_id   TEXT    NOT NULL,
    owner     TEXT    NOT NULL,
    state     TEXT    NOT NULL,
    text_hash BLOB    NOT NULL
);
CREATE UNIQUE INDEX change_docs_id_idx ON change_docs (id);
CREATE INDEX change_docs_repo_idx ON change_docs (repo_id, doc);
CREATE INDEX change_docs_owner_idx ON change_docs (owner, doc);
CREATE INDEX change_docs_state_idx ON change_docs (state, doc);

CREATE TABLE change_postings (
    slot INTEGER NOT NULL PRIMARY KEY,
    term TEXT    NOT NULL
);
CREATE INDEX change_postings_term_idx ON change_postings (term, slot);

UPDATE change_index_state
   SET built_from = '', through_pos = 0, seen_pos = 0, back_pos = -1, back_floor = '', updated_at = 0
 WHERE id = 1;
