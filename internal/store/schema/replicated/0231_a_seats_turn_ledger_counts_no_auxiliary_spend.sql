-- A seat's turn ledger counts no auxiliary spend.
--
-- usage_turn_ledger kept a started turn's auxiliary calls apart (0155), off
-- the turn's ending record. No auxiliary call is part of a turn's own spend
-- any more: a wake triage, the one auxiliary call made for a turn, runs while
-- its run is parked and is the `auxiliary_spend` record's alone (ADR-0022), so
-- both columns could only ever hold zero. 0155 IS NOT EDITED: `schema_migrations`
-- keys on the filename, so a store that applied it would never see the change.
--
-- WHO HAS TO AGREE ON IT: every data node, identically, as 0155 states: the
-- usage applier writes the table from the usage log. It stays Divergent, and no
-- index names either column.
ALTER TABLE usage_turn_ledger DROP COLUMN aux_input;
ALTER TABLE usage_turn_ledger DROP COLUMN aux_output;
