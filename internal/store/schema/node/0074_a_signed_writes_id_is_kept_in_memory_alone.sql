-- The table of the signed writes a node took leaves the node.
--
-- `signed_request_taken` (0073) kept the id of every signed request whose
-- replay would write, so a request captured before a restart and replayed
-- after it was refused. Every such request now names the process it is for,
-- its node and boot, and only that process takes it (internal/signedask):
-- a replay after a restart names an earlier boot and runs nothing, so no id
-- need outlive the process that took it, and the table has nothing left to
-- refuse.
--
-- NOTHING IS CARRIED ACROSS: every row a node holds names a request asked of
-- a boot it no longer runs.
--
-- IF EXISTS, as the earlier drops of node tables are (0010, 0044, 0060). Its
-- index goes with it.

DROP TABLE IF EXISTS signed_request_taken;
