-- A change keeps whether an agent wrote its title at work that came with an
-- outsider's words, so a later notice, whoever's it is, takes that title for
-- something that was read and not for their order (ADR-0109).
--
-- WHO HAS TO AGREE ON IT: every data node, identically; only a record that
-- carries gitlet's title_from_outside fills it, and a build that doesn't read
-- that field keeps the record back, so a row from before reads 0 on every node.
-- code_changes stays reproducible (gitlet.ReproducibleTables). No index: it is
-- read with its row.
ALTER TABLE code_changes ADD COLUMN title_from_outside INTEGER NOT NULL DEFAULT 0;
