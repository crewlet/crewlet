-- What a node ran on, kept so it can say what is not what it was.
--
-- `node_last_start` is the node's release and the settings of its own file as its
-- last start found them, replaced whole at each one: `shown` is the value as a
-- person may read it, and `given` is 0 for a setting the file leaves to the build,
-- whose defaults are the build's to move. Where a credential is in it, `digest` is
-- a keyed digest of the whole value and `key_id` the keyring entry its key came
-- from, both empty otherwise. A credential itself is never here, nor any key of
-- the keyring in any form.
--
-- `harness_release_seen` is each release a harness's runs reported here, by the
-- kind of box they ran in, and when the newest run on it began. More than one is
-- kept, since a box kept for its conversation can stay on the release it began
-- with while new ones begin on another.
--
-- WHO HAS TO AGREE ON THEM: this node alone. Its file, its build and what is
-- installed where its boxes run are its own; what moved is said to the company's
-- event log as a `node_changed` record.
CREATE TABLE node_last_start (
    what   TEXT NOT NULL,
    name   TEXT NOT NULL,
    shown  TEXT NOT NULL,
    digest TEXT NOT NULL DEFAULT '',
    key_id TEXT NOT NULL DEFAULT '',
    given  INTEGER NOT NULL CHECK (given IN (0, 1)),
    PRIMARY KEY (what, name)
);

CREATE TABLE harness_release_seen (
    harness TEXT    NOT NULL,
    run_in  TEXT    NOT NULL,
    release TEXT    NOT NULL,
    began   INTEGER NOT NULL,
    PRIMARY KEY (harness, run_in, release)
);
