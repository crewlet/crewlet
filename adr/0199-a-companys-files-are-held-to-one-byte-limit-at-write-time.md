# ADR-0199: A company's files are held to one byte limit at write time, counted from the rows

- **Status:** accepted
- **Authority:** `internal/objstore`
- **Enforced-by:**
  - `internal/objstore.TestAPutPastTheStorageLimitIsRefusedAsAFullStore`
  - `internal/objstore.TestBytesThatSkipThePutAreHeldToTheStorageLimit`
  - `internal/objstore/references.TestTheStorageCountRunsOnTheReplicatedSchema`
  - `internal/engine.TestAStoreIsHeldToTheCompanysStorageLimit`
  - `internal/engine.TestACountRecordsTheFilesAndTheBackups`
  - `internal/artifactupload.TestAnIntentPastTheStorageLimitIsRefusedAsAFullStore`
- **Tag-status:** unreleased

## The decision

**Whatever runs the engine may hold all of a company's files to one byte
limit (`max_storage_bytes` on the operate limits record). The engine enforces
it at write time, against a count of its own rows.**

- **Counted from the rows.** One data node at a time (the `storage-count`
  duty) counts every minute the bytes that the objects named by required
  reference tables take (`internal/objstore/references`), each object once.
  With `storage_counts_backups` set, the count adds each node's newest backup
  as its taker measured it. The count goes into the coordination store.
- **Held at every put.** `objstore.Store` asks its `Room` before a byte moves.
  The room is the limit, less the last count, less what this node has stored
  since the count read the rows. A put at the limit is refused, and one that
  would pass it is cut at the byte past it. Either way it is refused as a
  `*Full`, so every surface answers it as it answers a store with no room.
  Bytes that never pass through the store's put (an artifact's presigned
  upload) are checked at the intent, before any key is minted.
- **Unknown refuses.** A limit or a count that cannot be read refuses the put
  as unanswered.

A lowered limit deletes nothing. A backup is never refused by the limit.

## Why the obvious alternative is wrong

**The store's own quota** is what a bucket offers where it offers one, and
some S3-compatible stores offer none. Where one exists, its refusal arrives
after the bytes have moved, and from a party the engine cannot word for a
person.

**Listing the store** to measure it costs a full listing per measurement. It
also counts what no row names: uploads in flight and objects the collector
will delete. Those bytes are not the company's, so the company would be
refused for them. The rows are what the company holds, and the engine
already reads them for every audit.

**Counting at every put** would read every reference table on every write,
from nodes that hold no estate at all. One count a minute, plus each node's
own puts since, bounds the overshoot to what other nodes store between two
counts.

## What this does not decide

The quotas inside the artifacts domain (`artifacts.limits`), which bound what
artifacts hold and are judged where a publish is decided (ADR-0036). Where
the bytes live (ADR-0026). The limits record itself, and who may write it
(`docs/guides/operate.md`).
