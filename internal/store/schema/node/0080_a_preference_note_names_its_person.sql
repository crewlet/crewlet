-- A preference note names the person it is about.
--
-- `person_handle`, `person_external_id`, `person_platform` and `person_name`
-- are a learning.Subject, the identity a turn's senders carry: a colleague's
-- handle, anyone else's platform and id, and the name shown beside them. Set on
-- a `preference` note alone, '' on every other. A seat is shown a preference
-- note only on a turn where its person is one of the senders, matched by handle
-- or by platform and id; one naming nobody is never shown.
--
-- Every preference note kept before this migration names nobody, so none would
-- ever be read again, and they are deleted. Only cleanup: memsync carries no
-- deletes, so a peer's copy may arrive later without a person, and the read's
-- filter is what keeps it hidden.
--
-- WHO HAS TO AGREE ON IT: whichever node holds the seat, as every diary column;
-- memsync carries all four with the row.
ALTER TABLE agent_diary ADD COLUMN person_handle TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_diary ADD COLUMN person_external_id TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_diary ADD COLUMN person_platform TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_diary ADD COLUMN person_name TEXT NOT NULL DEFAULT '';
DELETE FROM agent_diary WHERE provenance = 'preference';
