-- A seat learns only by its own hand: the model passes that learned for it are
-- gone, and so is what they kept.
--
-- `counterparty_profiles` (the profiler's), `synthesized_skills` and
-- `synthesized_skill_versions` (the synthesizer's, refiner's and curator's)
-- had no writer left, and `learning_health` read only the skills. Dropped, with
-- every index and trigger on them. memsync lists the three as retired, so a
-- peer's copy arriving later is purged on hydration rather than written.
--
-- The episode table loses its compacted rows and their columns: `kind`,
-- `count`, `exemplar_turn_ids`, `consolidated_into_skill_id`,
-- `common_task_pattern`, `common_outcome`, `success_rate`, `subjects_involved`
-- and `notable_patterns`. Retention is now three deletes (learning.Lifecycle),
-- so a compacted row, the summary of turns already deleted, is not a turn and
-- goes too. `skills_used`, the synthesized skills a turn was offered, goes with
-- the skills.
--
-- REBUILT RATHER THAN `ALTER TABLE … DROP COLUMN`, for 0045's reason: a DROP
-- COLUMN re-parses every trigger in the file, and the change-sequence triggers
-- name `NEW.rowid`, which that re-parse refuses. The rebuilt table is copied
-- with no trigger on it, so every row keeps its `change_seq` and memsync's
-- marks stay where they were; the indexes and the two change triggers 0002 and
-- 0041 declared are made again on it, less the two that served compaction.
--
-- WHO HAS TO AGREE ON IT: whichever node holds the seat, as every memory row.
DROP VIEW IF EXISTS learning_health;
DROP TABLE IF EXISTS synthesized_skill_versions;
DROP TABLE IF EXISTS synthesized_skills;
DROP TABLE IF EXISTS counterparty_profiles;

CREATE TABLE episodes_rebuilt (
    id               TEXT    NOT NULL PRIMARY KEY,
    agent_handle     TEXT    NOT NULL,
    agent_role       TEXT    NOT NULL,
    work_item        TEXT    NOT NULL DEFAULT '',
    turn_id          TEXT    NOT NULL,
    started_at       INTEGER NOT NULL,
    ended_at         INTEGER NOT NULL,
    plan_summary     TEXT    NOT NULL,
    task_summary     TEXT    NOT NULL,
    tool_sequence    TEXT    NOT NULL DEFAULT '[]',
    review_outcome   TEXT    NOT NULL,
    duration_ms      INTEGER NOT NULL,
    embedding        BLOB,
    work_key         TEXT,
    conversation_key TEXT,
    embedding_model  TEXT,
    change_seq       INTEGER NOT NULL DEFAULT 0,
    ask              TEXT    NOT NULL DEFAULT '',
    ask_provenance   TEXT    NOT NULL DEFAULT ''
);

INSERT INTO episodes_rebuilt (id, agent_handle, agent_role, work_item, turn_id,
    started_at, ended_at, plan_summary, task_summary, tool_sequence,
    review_outcome, duration_ms, embedding, work_key, conversation_key,
    embedding_model, change_seq, ask, ask_provenance)
SELECT id, agent_handle, agent_role, work_item, turn_id,
    started_at, ended_at, plan_summary, task_summary, tool_sequence,
    review_outcome, duration_ms, embedding, work_key, conversation_key,
    embedding_model, change_seq, ask, ask_provenance
FROM episodes WHERE kind = 'raw';

DROP TABLE episodes;

ALTER TABLE episodes_rebuilt RENAME TO episodes;

CREATE UNIQUE INDEX episodes_agent_work_key_idx ON episodes (agent_handle, work_key);
CREATE INDEX episodes_agent_ended_at_idx ON episodes (agent_handle, ended_at DESC);
CREATE INDEX episodes_outcome_ended_at_idx ON episodes (review_outcome, ended_at DESC);
CREATE INDEX episodes_agent_conversation_idx
    ON episodes (agent_handle, conversation_key)
    WHERE conversation_key IS NOT NULL;
CREATE INDEX episodes_agent_change_idx ON episodes (agent_handle, change_seq);

CREATE TRIGGER episodes_change_on_insert AFTER INSERT ON episodes
BEGIN
    UPDATE memory_change_sequence SET last = last + 1;
    UPDATE episodes SET change_seq = (SELECT last FROM memory_change_sequence)
     WHERE rowid = NEW.rowid;
END;

CREATE TRIGGER episodes_change_on_vector
AFTER UPDATE OF embedding, embedding_model ON episodes
BEGIN
    UPDATE memory_change_sequence SET last = last + 1;
    UPDATE episodes SET change_seq = (SELECT last FROM memory_change_sequence)
     WHERE rowid = NEW.rowid;
END;
