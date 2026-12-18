-- A seat keeps the follow-ups it schedules of its own seat, which the
-- scheduler's duty fires as ordinary turns (ADR-0212).
--
-- WHO HAS TO AGREE ON IT: every data node, identically, derived from the
-- CREWLET_EXECUTOR_LOG stream by its one applier, as 0073 states for the rest of
-- the executor tables: the duty moves between nodes, any node answers a
-- person's list, and a person cancels from any. It names no object.
--
-- One row per PENDING follow-up: a one-shot that fired, a recurrence past its
-- `until_at`, and a cancelled one are deleted, as are a removed seat's.
-- `at` is a one-shot's instant (0 for a recurrence), `cron` and `timezone` a
-- recurrence's ('' for a one-shot; a '' timezone is UTC). `next_fire` is the
-- next fire the writer computed and the record carries, `last_fire` and
-- `last_label` the newest fire recorded (0 and '' before the first), which a
-- repeated fire record is weighed against. `working_for` is the JSON of who the
-- scheduling turn worked for ('' for its own seat). `by_kind` and `by_id` are
-- the seat that scheduled it, `scheduled_at` the broker's instant and
-- `position` the packed log position of its record. Every instant is
-- store.EncodeTime's.
CREATE TABLE executor_followups (
    agent_handle     TEXT    NOT NULL,
    followup_id      TEXT    NOT NULL,
    turn_id          TEXT    NOT NULL,
    conversation_key TEXT    NOT NULL,
    task             TEXT    NOT NULL,
    at               INTEGER NOT NULL,
    cron             TEXT    NOT NULL,
    timezone         TEXT    NOT NULL,
    until_at         INTEGER NOT NULL,
    working_for      TEXT    NOT NULL,
    by_kind          TEXT    NOT NULL,
    by_id            TEXT    NOT NULL,
    scheduled_at     INTEGER NOT NULL,
    position         INTEGER NOT NULL,
    next_fire        INTEGER NOT NULL,
    last_fire        INTEGER NOT NULL,
    last_label       TEXT    NOT NULL,
    PRIMARY KEY (agent_handle, followup_id)
);

-- The duty's read: every follow-up due at or before an instant, oldest first.
CREATE INDEX executor_followups_due ON executor_followups (next_fire, agent_handle, followup_id);
