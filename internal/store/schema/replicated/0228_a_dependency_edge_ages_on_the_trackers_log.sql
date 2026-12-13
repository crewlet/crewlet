-- A dependency edge keeps the instant the tracker log took it, and the one-sided repair ages it on that log's clock, never on a writer's or the duty node's (worklet.OneSidedRepairAge; ADR-0210).
-- WHO HAS TO AGREE ON IT: every data node, identically; written by the tracker applier from the broker instant of the first record that carried the edge, kept by every later record that still carries it (a function of the log prefix), and stamped anew on an edge removed and added again. The stamp is the broker's, not the record's, so no record version moves.
ALTER TABLE tracker_relations ADD COLUMN broker_at INTEGER NOT NULL DEFAULT 0;

-- THE ROWS ALREADY KEPT take the newest broker instant of their dependent's history, which is at or after the instant of the record that wrote the edge, so the repair judges them late, never early. Every task apply writes its own history row with its record's broker instant, and history has no retention sweep: its one delete is a purge's, which deletes the task's relation rows too. So every edge has its writing record's history row under its dependent.
-- A row with no history beside it makes the subquery NULL, which the NOT NULL column refuses, and this file aborts in its own transaction naming tracker_relations.broker_at: loud, never a guess.
-- The MAX depends on how far a node had applied when it migrated, so two nodes migrating at different positions may keep different values for an edge both held before; each is at or after the edge's instant, so neither judges early, as 0227's backfill accepts.
UPDATE tracker_relations SET broker_at = (
    SELECT MAX(h.broker_at) FROM tracker_history h WHERE h.subject_id = tracker_relations.task_id);

-- THE AUTHORED INSTANT GOES: the repair was its one reader, and the edge's document keeps it for whoever shows it.
ALTER TABLE tracker_relations DROP COLUMN created_at;
