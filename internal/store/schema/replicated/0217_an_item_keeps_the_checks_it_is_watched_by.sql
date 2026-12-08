-- An item keeps the checks the engine runs on its behalf until their result changes (ADR-0162, "a watch is a wait the engine checks").
-- WHO HAS TO AGREE ON IT: every data node, identically; written only by the tracker's applier from a `watch` record (worklet.KindWatch, record version 24), which a build before it retains rather than applies. A run's instants (the last, the next) are the coordination store's, so a run that finds nothing new writes no row.
-- One row per watch: its definition, the first and latest result kept (each a check.Result, JSON), and its end. Never a row of the item's own: the item waits through its own start and wait reason.
CREATE TABLE tracker_watches (
    id             TEXT    NOT NULL PRIMARY KEY,
    task_id        TEXT    NOT NULL,
    seat           TEXT    NOT NULL,
    spec           TEXT    NOT NULL,
    every_seconds  INTEGER NOT NULL,
    until          INTEGER NOT NULL,
    wake_on        TEXT    NOT NULL,
    said           TEXT    NOT NULL,
    first_result   TEXT,
    last_result    TEXT,
    last_at        INTEGER,
    ended_at       INTEGER,
    end_reason     TEXT    NOT NULL DEFAULT '',
    ended_by       TEXT    NOT NULL DEFAULT '',
    created_by     TEXT    NOT NULL DEFAULT '',
    created_at     INTEGER NOT NULL,
    log_seq        INTEGER NOT NULL,
    log_stream     TEXT    NOT NULL,
    log_generation INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX tracker_watches_task_idx ON tracker_watches (task_id, created_at DESC);             -- an item's watches, and a purge's reach
CREATE INDEX tracker_watches_running_idx ON tracker_watches (id) WHERE ended_at IS NULL;          -- the watch duty's pages
CREATE INDEX tracker_watches_seat_idx ON tracker_watches (seat) WHERE ended_at IS NULL;           -- a seat's running watches, for its cap
