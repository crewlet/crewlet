-- Nothing is searched by its meaning any more (ADR-3368), so what the embedding
-- duty wrote and read goes.
--
-- WHO HAD TO AGREE ON IT: every data node, derived from the vectors' own log, a
-- compacted changelog of the embedding of every page and work item. No applier
-- and no search of this build reads it, so its eight tables go: the embeddings,
-- their 1-bit codes, the index trained over those, and what a node could not
-- read yet. The checkpoint, and the records and reanchors kept beside it, are
-- each copy's own and go with them. The stream itself is the broker's, and this
-- build neither reads nor deletes it.
DROP TABLE kb_ivf_lists;
DROP TABLE kb_ivf_rollout;
DROP TABLE kb_ivf_centroids;
DROP TABLE kb_ivf;
DROP TABLE kb_vectors_bin;
DROP TABLE kb_vectors;
DROP TABLE vectors_log_deferred_scope;
DROP TABLE vectors_log_deferred;

DELETE FROM statelog_cursor     WHERE stream = 'CREWLET_TRACKER_VECTORS';
DELETE FROM statelog_consumed   WHERE stream = 'CREWLET_TRACKER_VECTORS';
DELETE FROM statelog_reanchored WHERE stream = 'CREWLET_TRACKER_VECTORS';

-- The order the duty walked the live pages in (0065). No other statement walks it.
DROP INDEX pages_heads_live_updated_idx;

-- Which of a restored log's records were its own history (0247): only the duty,
-- which withdrew again the vectors the restore had lost, asked it.
ALTER TABLE statelog_cursor DROP COLUMN followed_from;
