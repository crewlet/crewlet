-- usage_id: the start of this node that wrote an event or a schedule fire, numbered from
-- 1; 0 is a row from before this column. usage_start holds the number now, and usage_lives
-- which usage days a start's rows count in.
--
-- A FILE HAS LIVES. Restored from a backup, brought up empty or under another node id, it
-- no longer holds what the fleet has of its days, so its new rows, counted into those
-- days, would vanish behind the larger record already there. A life is a node id's days
-- under a name of their own (`node-a~5f0c9a1e2b3d`); a reader sums the names.
--
-- SAID BY THE ROW, because nothing else does: its time is a clock's, and its rowid may
-- change in a backup, which is a VACUUM INTO. BY THE START, not the life: a file put back
-- with its whole volume is found out only once the usage log is read, and rows are written
-- before. open_from is the first start that check has not decided, since when is open_since.
--
-- proof is a random number new at each start and after each copy of the file, which also
-- stands in a file of its own beside this one (`<file>.start`), where no backup takes it.
-- Where the two differ, another file ran here last, and a life begins at that start.
--
-- edition rises before each publish and goes out on its record, so a record of a higher
-- one than the file holds says the file is an older copy.
--
-- WHO HAS TO AGREE ON IT: this node alone, like the rows it is about. What the fleet
-- agrees on is the record each day is published as (internal/usage, life.go, ADR-0020).
CREATE TABLE usage_start (
    id         INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    start      INTEGER NOT NULL,
    open_from  INTEGER NOT NULL,
    open_since INTEGER NOT NULL,
    proof      TEXT    NOT NULL,
    edition    INTEGER NOT NULL
);
CREATE TABLE usage_lives (
    first_start INTEGER NOT NULL PRIMARY KEY,
    life        TEXT    NOT NULL CHECK (life != ''),
    since       INTEGER NOT NULL
);
ALTER TABLE crewlet_events ADD COLUMN usage_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE scheduled_runs ADD COLUMN usage_id INTEGER NOT NULL DEFAULT 0;
