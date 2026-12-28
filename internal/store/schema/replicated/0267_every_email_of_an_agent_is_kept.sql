-- Agents' email lands: the state log's fourteenth domain, one row for every email an
-- agent gets or sends, what is used up of the limits on them, and the addresses nobody
-- writes to first. internal/emaildomain is the domain.
--
-- WHO HAS TO AGREE ON IT: every data node, identically, derived from the
-- CREWLET_EMAIL_LOG stream by its one applier. Any mail server takes the next step of any
-- email, so all of them decide on the same rows, one after another, on one subject of
-- that log.
--
-- ## Sealed, and found by a keyed hash
--
-- `sealed` holds every word that somebody else chose or that names them (addresses,
-- names, the subject, the ids of messages) as ONE envelope under the company's own key for
-- email (`email/content-key/1`), bound to its row's id. `reason` is one more, because the
-- steps of an email move it. Each `*_key` but `agent_key` is a hash under a second key
-- (`email/blind-index-key`): what an address or a message's own id is found by without
-- standing here. '' is "not found by it".
--
-- ## The rules every replicated table keeps
--
-- NO FOREIGN KEY. NO `UNIQUE` OUTSIDE A PRIMARY KEY. Every instant is one the record
-- names, on the log's own clock, as `store.EncodeTime` integers, 0 for none. No REAL
-- column. The applier judges nothing: the writer did, on these very rows.

-- email_messages: one row per email and agent. The columns up to `leaving` are what the
-- steps of an email move (internal/email/book has what each means), and the others are
-- written with the email and again when its words change.
CREATE TABLE email_messages (
    id          TEXT    NOT NULL PRIMARY KEY,
    -- An internal/email State, and why it is there, sealed: another mail server's answer
    -- names the address.
    state       TEXT    NOT NULL,
    reason      TEXT    NOT NULL,
    -- The handle of the agent whose email it is, '' once that agent has gone: whoever has
    -- the handle next has nothing to do with it. `agent` still says whose it was.
    agent_key   TEXT    NOT NULL,
    -- What the check said, when it was last asked, and how often in a row it gave no word.
    word        TEXT    NOT NULL,
    asked_at    INTEGER NOT NULL,
    silent      INTEGER NOT NULL,
    -- When somebody has to look at it again, and 0 at rest.
    due_at      INTEGER NOT NULL,
    -- When whoever wrote it has to have heard something, and 0 once nobody waits. A place
    -- among the emails that may be sent is held as long.
    answer_by   INTEGER NOT NULL,
    tries       INTEGER NOT NULL,
    rewrites    INTEGER NOT NULL,
    -- When it was counted as received, or as sent, and 0 before.
    counted_at  INTEGER NOT NULL,
    sent_at     INTEGER NOT NULL,
    -- Whom this email shut out: nobody, its writer or everybody at its domain.
    shuts       TEXT    NOT NULL,
    -- When its agent first had one that came in, and whether the agent of one that is to
    -- have other words was told so.
    handed_at   INTEGER NOT NULL,
    told        INTEGER NOT NULL,
    -- The claim that works on it, how many in a row nobody ended, how many copies may have
    -- arrived unsaid, and whether the claim that runs has let one of them go.
    claimed_by  TEXT    NOT NULL,
    claims      INTEGER NOT NULL,
    copies      INTEGER NOT NULL,
    leaving     INTEGER NOT NULL,

    thread      TEXT    NOT NULL,
    -- The email this one is an answer to, or '', and the ids of the others that it is for.
    answers     TEXT    NOT NULL,
    also        TEXT    NOT NULL,
    agent       TEXT    NOT NULL,
    -- 1 for one that goes out.
    out         INTEGER NOT NULL,
    kind        TEXT    NOT NULL,
    who         TEXT    NOT NULL,
    -- When it came, or was written.
    at          INTEGER NOT NULL,
    new         INTEGER NOT NULL,
    spf         INTEGER NOT NULL,
    same_key    TEXT    NOT NULL,
    word_key    TEXT    NOT NULL,
    message_key TEXT    NOT NULL,
    return_key  TEXT    NOT NULL,
    address_key TEXT    NOT NULL,
    writer_key  TEXT    NOT NULL,
    domain_key  TEXT    NOT NULL,
    -- The signs a refusal ended in, in the clear: its writer has them.
    ref         TEXT    NOT NULL,
    sealed      TEXT    NOT NULL,
    -- How much room it takes by the book's reckoning: its part of its file, which the rows
    -- of one email to several agents have between them.
    size        INTEGER NOT NULL,
    -- Its file in the object store, sealed too, and NULL without one: `object_hash` and
    -- `object_size` describe the sealed bytes, which every read is checked against. The
    -- rows of one email to several agents name the same file.
    object      TEXT,
    object_hash TEXT    NOT NULL,
    object_size INTEGER NOT NULL
);

-- What every email is found by, the newest first. Most emails have no key in most of
-- them, so each holds only those that do.
CREATE INDEX email_messages_thread_idx  ON email_messages (thread, at, id)      WHERE thread != '';
CREATE INDEX email_messages_answers_idx ON email_messages (answers, at, id)     WHERE answers != '';
CREATE INDEX email_messages_agent_idx   ON email_messages (agent_key, at, id)   WHERE agent_key != '';
CREATE INDEX email_messages_same_idx    ON email_messages (same_key, at, id)    WHERE same_key != '';
CREATE INDEX email_messages_word_idx    ON email_messages (word_key, at, id)    WHERE word_key != '';
CREATE INDEX email_messages_message_idx ON email_messages (message_key, at, id) WHERE message_key != '';
CREATE INDEX email_messages_return_idx  ON email_messages (return_key, at, id)  WHERE return_key != '';
CREATE INDEX email_messages_address_idx ON email_messages (address_key, at, id) WHERE address_key != '';
CREATE INDEX email_messages_writer_idx  ON email_messages (writer_key, at, id)  WHERE writer_key != '';
CREATE INDEX email_messages_domain_idx  ON email_messages (domain_key, at, id)  WHERE domain_key != '';
CREATE INDEX email_messages_ref_idx     ON email_messages (ref, at, id)         WHERE ref != '';
CREATE INDEX email_messages_state_idx   ON email_messages (state, at, id);                                -- lists and deletions by state
CREATE INDEX email_messages_at_idx      ON email_messages (at, id);                                       -- the list of them all, and deletions by age
CREATE INDEX email_messages_size_idx    ON email_messages (size, at, id)        WHERE size != 0;          -- the list of the largest
CREATE INDEX email_messages_due_idx     ON email_messages (due_at, id)          WHERE due_at != 0;        -- what has something to do
CREATE INDEX email_messages_held_idx    ON email_messages (agent_key, new)      WHERE answer_by != 0;     -- the places held, all and one agent's, and those of new writers
CREATE INDEX email_messages_object_idx  ON email_messages (object);                                       -- the collector, its audit and the backup

-- email_counts: what is used up, one row per counter of the company, of an agent or of
-- the sending domain, and calendar period. `label` names the window it counts, which a
-- decision in a later one replaces. A number that runs for ever has neither.
CREATE TABLE email_counts (
    scope   TEXT    NOT NULL,
    counter TEXT    NOT NULL,
    period  TEXT    NOT NULL,
    label   TEXT    NOT NULL,
    used    INTEGER NOT NULL,
    PRIMARY KEY (scope, counter, period)
);

-- email_blocked: an address nobody writes to first any more, by its keyed hash alone: who
-- it was said they want no email, or that their server knows no such address. It outlives
-- every email of that address, also a deletion.
CREATE TABLE email_blocked (
    address_key TEXT NOT NULL PRIMARY KEY,
    why         TEXT NOT NULL
);

-- email_evictions: a node's removal from THIS log, or its readmission.
CREATE TABLE email_evictions (
    node_id             TEXT    NOT NULL PRIMARY KEY,
    at                  INTEGER NOT NULL,
    by                  TEXT    NOT NULL DEFAULT '',
    from_position       INTEGER NOT NULL,
    readmitted_position INTEGER,
    version             INTEGER NOT NULL
);

-- email_log_generations: every reanchor's audit row.
CREATE TABLE email_log_generations (
    generation            INTEGER NOT NULL PRIMARY KEY,
    at                    INTEGER NOT NULL,
    by                    TEXT    NOT NULL DEFAULT '',
    new_stream_created_at INTEGER NOT NULL DEFAULT 0,
    prev_last_seq_seen    INTEGER NOT NULL DEFAULT 0,
    record_id             TEXT    NOT NULL DEFAULT ''
);

-- ---------------------------------------------------------------------------
-- The log's own machinery, whose statements the framework generates (0001 and
-- 0021).
-- ---------------------------------------------------------------------------

-- email_ops: what this node's applier has written. It TRAVELS in every donated snapshot
-- and stays out of the identity claim.
CREATE TABLE email_ops (
    op_id      TEXT    NOT NULL PRIMARY KEY,
    subject    TEXT    NOT NULL,
    position   INTEGER NOT NULL,
    applied_at INTEGER NOT NULL,
    stored_at  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX email_ops_swept_idx ON email_ops (applied_at); -- the ops retention sweep

-- email_log_deferred: a record this build could not decode, retained byte for byte at its
-- original position.
CREATE TABLE email_log_deferred (
    position     INTEGER NOT NULL PRIMARY KEY,
    subject      TEXT    NOT NULL,
    subject_kind TEXT    NOT NULL,
    subject_id   TEXT    NOT NULL,
    payload      BLOB    NOT NULL,
    stored_at    INTEGER NOT NULL
);
CREATE INDEX email_log_deferred_subject_idx ON email_log_deferred (subject_id, subject_kind); -- the applier's per-object deferral probe

-- One row per scope path of a deferred record.
CREATE TABLE email_log_deferred_scope (
    position INTEGER NOT NULL,
    path     TEXT    NOT NULL,
    PRIMARY KEY (position, path)
);
CREATE INDEX email_log_deferred_scope_idx ON email_log_deferred_scope (path, position); -- the read barrier's coverage probe and the writer's step 0
