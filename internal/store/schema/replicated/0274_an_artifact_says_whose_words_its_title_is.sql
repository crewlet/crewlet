-- An artifact keeps whether an agent wrote its title at work that came with an
-- outsider's words, so the notice of a later remark, whoever's it is, takes that
-- title for something that was read and not for their order (ADR-0109).
--
-- WHO HAS TO AGREE ON IT: every data node, identically; only a create or a patch
-- that carries artifactsdomain's title_from_outside fills it, and a build that
-- doesn't read that field keeps the record back, so a row from before reads 0 on
-- every node. No index: it is read with its row.
ALTER TABLE artifacts ADD COLUMN title_from_outside INTEGER NOT NULL DEFAULT 0;
