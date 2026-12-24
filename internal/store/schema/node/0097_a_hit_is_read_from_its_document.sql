-- A hit is read from its document.
--
-- WHO HAS TO AGREE ON IT: this node alone, as every keyword index: derived from replicated rows by its own walk.
--
-- The knowledge base's index kept each document's title and the opening of its body for a hit to show. A query's words
-- may stand anywhere in a page, so a hit reads both from the replicated row, whole and as current as it is
-- (internal/search, Indexer.Hydrate), and nothing reads these.
--
-- `ALTER TABLE … DROP COLUMN`, as 0085: no trigger is left in this file, and no index names either column.

ALTER TABLE kb_docs DROP COLUMN title;
ALTER TABLE kb_docs DROP COLUMN excerpt;
