-- vectors_compared — the generation of the vectors' log, and the copy of the
-- replicated estate, at which this node's embedding duty last found nothing left
-- that the log had lost.
--
-- WHO HAS TO AGREE ON IT: this node alone. Which rows it holds that a restored log
-- lost is a fact about its own copy of them.
--
-- A broker restored from an older copy loses the newest vectors, and a node that
-- had not applied them yet never sees them. The duty compares its rows with the
-- log and publishes what is missing again (internal/search). That walks the whole
-- log, so it is done once per restore: a restore raises the generation, and an
-- adopted snapshot is another copy, whose rows may hold what these did not.
--
-- WRITTEN ONLY ONCE NOTHING IS LEFT, so a node stopped part-way compares again and
-- finds what is still missing. No row is generation 0, a log nobody restored,
-- where nothing is ever compared.
--
-- ONE ROW, `id = 1`. No sweep: it is one row.
CREATE TABLE vectors_compared (
    id              INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    generation      INTEGER NOT NULL,
    estate_instance TEXT    NOT NULL
);
