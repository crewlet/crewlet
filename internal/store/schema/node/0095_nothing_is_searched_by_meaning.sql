-- Nothing is searched by its meaning any more (ADR-3368), and the vectors' log is
-- gone with it (replicated 0255).
--
-- WHO HAS TO AGREE ON IT: this node alone, as every row dropped here was: what its
-- embedding duty had compared with a restored log (0093), and whether it had found
-- that log diverged from its rows (0031).
DROP TABLE vectors_compared;

DELETE FROM statelog_diverged WHERE stream = 'CREWLET_TRACKER_VECTORS';
