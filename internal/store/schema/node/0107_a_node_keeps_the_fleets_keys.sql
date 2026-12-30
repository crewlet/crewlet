-- The fleet's own keys as this node last read them (internal/fleetkeys).
--
-- # What it is for
--
-- Whatever this node seals has to open for as long as its own disk is there, also where the coordination store lost the keys or
-- came back from an older copy: the node puts them back from here. And a command that is run while the engine is stopped has
-- nothing else to open the node's own rows with.
--
-- # The shape
--
-- One row an entry of the store: a key, or that one came into use. name is what the store has it under, and record is what it says
-- (coord.FleetKey), whose material is sealed under the keys in the nodes' files. The engine writes all of them anew at each change,
-- and no key that was there is missing then.
--
-- WHO HAS TO AGREE ON IT: this node alone. Which keys the fleet has is the company's to agree on, and lies in the positions
-- register; this is what one node had read of them before it last went by them.
CREATE TABLE fleet_keys (
    name   TEXT NOT NULL PRIMARY KEY,
    record TEXT NOT NULL
);
