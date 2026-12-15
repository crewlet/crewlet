-- A seat keeps no memory of its own: the harness's own memory is the seat's
-- only memory, and the engine's episodes, diary and onboarding pass are gone.
--
-- `episodes`, `agent_diary` and `agent_onboarding_markers` have no writer or
-- reader left, and `memory_change_sequence` stamped only their rows for the
-- memory changelog, which is gone too. Dropped, every index and trigger on
-- them with them; the counter last, once no trigger writes it.
--
-- AND THE CHANGELOG'S STREAM IDENTITY: `stream_identity` held the memory
-- stream's creation instant for its hydrations, and no reader of that stream
-- is left. The stream itself is the broker's, and this build neither reads nor
-- deletes it.
--
-- WHO HAS TO AGREE ON IT: this node alone, as every row dropped here was.
DROP TABLE IF EXISTS episodes;
DROP TABLE IF EXISTS agent_diary;
DROP TABLE IF EXISTS agent_onboarding_markers;
DROP TABLE IF EXISTS memory_change_sequence;

DELETE FROM stream_identity WHERE stream = 'CREWLET_MEMORY';
