-- What each of the fleet's machines did is kept (internal/advisordomain).
--
-- advisor_machines: one row per node, span and start, what the readings of its
-- machine from `start` for `span` seconds come to. Each minute's record is
-- added to one row of each span it names. `figures` is a machine.Summary as
-- JSON, whole numbers alone; `position` the newest record in the row, and
-- `logged_at` the broker's instant of the first, which the retention cuts on.
--
-- WHO HAS TO AGREE ON IT: every data node, identically. One node reads every
-- machine and writes the fleet's minute, so what a machine did outlives it.
--
-- 0193 states the rules every replicated table keeps.
CREATE TABLE advisor_machines (
    node      TEXT    NOT NULL,
    span      INTEGER NOT NULL,
    start     INTEGER NOT NULL,
    figures   TEXT    NOT NULL,
    logged_at INTEGER NOT NULL,
    position  INTEGER NOT NULL,
    PRIMARY KEY (node, span, start)
);
CREATE INDEX advisor_machines_logged_idx ON advisor_machines (logged_at); -- the retention
