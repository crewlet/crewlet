-- A person's reset of a conversation's plans sticks on every node (ADR-0073's
-- amendment "a session's plans and task lists travel with it").
--
-- WHO HAS TO AGREE ON IT: every data node, identically, derived from the
-- CREWLET_EXECUTOR_LOG stream by its one applier, as 0073 states for the rest of
-- the executor tables. It names no object.
--
-- One row per conversation, its newest reset: `position` is the packed log
-- position the reset landed at, and every session a turn of the conversation
-- read before it (its row's `read_through` below it) restores without its
-- plans. `by_kind` and `by_id` are the person who reset them, `at` the broker's
-- instant. The row goes with the conversation's last turn row, and with the
-- seat's removal.
CREATE TABLE executor_plan_resets (
    agent_handle     TEXT    NOT NULL,
    conversation_key TEXT    NOT NULL,
    position         INTEGER NOT NULL,
    by_kind          TEXT    NOT NULL,
    by_id            TEXT    NOT NULL,
    at               INTEGER NOT NULL,
    PRIMARY KEY (agent_handle, conversation_key)
);
