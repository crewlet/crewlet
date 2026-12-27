-- The package of every module the company's settings name, or named
-- (internal/artifactsdomain/module.go).
--
-- WHO HAS TO AGREE ON IT: every data node, identically; written by the
-- artifacts log's applier alone. The bytes are one object of the object store.
--
-- KEPT PAST ITS USE: `released_at` is when the current settings stopped naming
-- the package, NULL while they do. The row goes, and its object with it, once
-- no settings revision a company can go back to names it.
CREATE TABLE module_packages (
    -- The archive's SHA-256 in hex: what the settings pin, and the row's name.
    hash        TEXT    PRIMARY KEY,
    object      TEXT    NOT NULL,
    size        INTEGER NOT NULL,
    kept_at     INTEGER NOT NULL,
    released_at INTEGER
);
CREATE INDEX module_packages_object_idx ON module_packages (object);    -- the collector, the audit and the backup
