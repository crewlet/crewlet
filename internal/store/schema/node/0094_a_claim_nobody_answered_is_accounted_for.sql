-- schedule_claims_open — the claims on a schedule's fire this node's scheduler has
-- asked the fleet for and not yet recorded an answer to.
--
-- WHO HAS TO AGREE ON THEM: this node alone. Which fires are claimed is the fleet's
-- answer and lives in coordination; these are the questions THIS node still has open.
--
-- A claim nobody answered may have landed, and then nobody else sends its fire. The
-- scheduler asks again under the same id for as long as it runs, and a restart
-- forgets the id. A row here is written before the claim is asked for and deleted
-- once its answer is in `scheduled_runs`, so one left behind is a fire this node
-- claimed, if the fleet holds it under that id, and never recorded. The scheduler
-- then records it as `outcome` says: a fire as `skipped_catchup`, a skip as itself.
--
-- Swept with `scheduled_runs`: the fleet keeps a claim no longer, so an older
-- question has no answer.
CREATE TABLE schedule_claims_open (
    claim_id      TEXT    NOT NULL PRIMARY KEY,
    scope_type    TEXT    NOT NULL,
    scope_id      TEXT    NOT NULL,
    schedule_name TEXT    NOT NULL,
    fire_label    TEXT    NOT NULL,
    target_handle TEXT    NOT NULL,
    scheduled_at  INTEGER NOT NULL,
    outcome       TEXT    NOT NULL
);
