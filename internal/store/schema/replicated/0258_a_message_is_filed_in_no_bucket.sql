-- A message is filed in no bucket.
--
-- WHO HAD TO AGREE ON IT: every data node, stamped by the chat applier from the message's id.
--
-- `shard` (0055) is the search bucket that would let the data nodes divide a chat search between them, as they do one of
-- the pages. None ever was divided: the node that answers one reads its own index, which files a message by its room and
-- its number there (node 0100), and nothing reads a bucket.
ALTER TABLE chat_messages DROP COLUMN shard;
