-- A turn's end names the work item it was charged to and whom it worked for
-- (ADR-0176's amendment "a run carried on is told what its seat did meanwhile").
--
-- WHO HAS TO AGREE ON IT: every data node, identically, derived from the
-- CREWLET_EXECUTOR_LOG stream by its one applier, as 0073 states for the rest of
-- executor_sessions.
--
-- `work_item` is the item's reference (`backend:id`), '' for a turn charged to
-- none; `worked_for_kind` and `worked_for` are whom the turn worked for, '' where
-- its end did not say.
ALTER TABLE executor_sessions ADD COLUMN work_item TEXT NOT NULL DEFAULT '';
ALTER TABLE executor_sessions ADD COLUMN worked_for_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE executor_sessions ADD COLUMN worked_for TEXT NOT NULL DEFAULT '';
CREATE INDEX executor_sessions_work_item_idx ON executor_sessions (agent_handle, work_item, end_seq)
    WHERE work_item <> '';  -- the turns of a seat that ended on one work item since a position

-- The ended turns whose row on executor_sessions a later turn's end took, cut to
-- what a run of the seat that waited meanwhile is told of them: when and how each
-- ended, what it worked on and for whom, and its bounded words in `ending` and
-- `ask_excerpt`. No session. They go with the turn's tombstone, and with the seat.
CREATE TABLE executor_ended_turns (
    agent_handle     TEXT    NOT NULL,
    turn_id          TEXT    NOT NULL,
    conversation_key TEXT    NOT NULL,
    end_seq          INTEGER NOT NULL,
    ended_at         INTEGER NOT NULL,
    outcome          TEXT    NOT NULL,
    delivered        INTEGER NOT NULL DEFAULT 0,
    ending           TEXT    NOT NULL,
    ask_excerpt      TEXT    NOT NULL DEFAULT '',
    work_item        TEXT    NOT NULL DEFAULT '',
    worked_for_kind  TEXT    NOT NULL DEFAULT '',
    worked_for       TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (agent_handle, turn_id)
);
CREATE INDEX executor_ended_turns_conversation_idx
    ON executor_ended_turns (agent_handle, conversation_key, end_seq);
CREATE INDEX executor_ended_turns_work_item_idx ON executor_ended_turns (agent_handle, work_item, end_seq)
    WHERE work_item <> '';

-- The conversations an ended turn served beyond its own that no longer read it as
-- served: a later turn's end took it off them, or spent its session there.
CREATE TABLE executor_ended_serves (
    agent_handle     TEXT    NOT NULL,
    turn_id          TEXT    NOT NULL,
    conversation_key TEXT    NOT NULL,
    end_seq          INTEGER NOT NULL,
    ended_at         INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, turn_id, conversation_key)
);
CREATE INDEX executor_ended_serves_line_idx
    ON executor_ended_serves (agent_handle, conversation_key, end_seq);
