-- usage_owed: usage records this node's rows held and the usage log lost, or that a
-- snapshot was about to replace, kept until they are on the log again
-- (internal/usage, owed.go and putback.go, ADR-0020).
--
-- WHO HAS TO AGREE ON IT: this node alone. It is what this node still has to publish;
-- what the fleet agrees on is the record it then publishes.
--
-- object is the record's subject, and framed 1 for a record this build could not read,
-- kept as the signed bytes the log held and beside a readable one of the same object.
-- copy numbers the records of one object that could not be joined into one: a build that
-- was rolled back can't read what the newer one kept.
CREATE TABLE usage_owed (
    object TEXT    NOT NULL,
    framed INTEGER NOT NULL CHECK (framed IN (0, 1)),
    copy   INTEGER NOT NULL,
    body   BLOB    NOT NULL,
    PRIMARY KEY (object, framed, copy)
);

-- usage_saved: the generation of the usage log, and the copy of the replicated estate,
-- whose rows this node last looked through for records the log lost. One row, no sweep.
CREATE TABLE usage_saved (
    id              INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    generation      INTEGER NOT NULL,
    estate_instance TEXT    NOT NULL
);
