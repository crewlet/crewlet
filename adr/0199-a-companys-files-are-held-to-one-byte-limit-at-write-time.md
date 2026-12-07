# ADR-0199: A company's files are held to one byte limit at write time, counted from the rows

- **Status:** accepted
- **Authority:** `internal/objstore`
- **Enforced-by:**
  - `internal/objstore.TestAPutPastTheStorageLimitIsRefusedAsAFullStore`
  - `internal/objstore.TestPutsAtOnceStoreNoMoreThanIsLeft`
  - `internal/objstore.TestBytesThatSkipThePutAreHeldToTheStorageLimit`
  - `internal/objstore/references.TestTheStorageCountRunsOnTheReplicatedSchema`
  - `internal/engine.TestAStoreIsHeldToTheCompanysStorageLimit`
  - `internal/engine.TestPutsAtOnceOnOneNodeStoreNoMoreThanTheLimit`
  - `internal/engine.TestANodeKeepsNothingWhileNoLimitIsSet`
  - `internal/engine.TestAnUploadsReservationCountsAgainstTheLimit`
  - `internal/engine.TestACountRecordsTheFilesAndTheBackups`
  - `internal/artifactupload.TestAnIntentPastTheStorageLimitIsRefusedAsAFullStore`
  - `internal/artifactupload.TestIntentsAtOnceReserveNoMoreThanTheLimitLeaves`
  - `internal/artifactupload.TestIntentsOnTwoNodesReserveNoMoreThanTheLimitLeaves`
  - `internal/artifactupload.TestAnUploadsBytesAreCountedOnceFromIntentToVersion`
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
- **Taken as the bytes move.** Each node's room is the limit less the last
  count, the bytes it stored since the count read the rows, the bytes its
  puts are storing now, and the upload reservation ledger's live holds
  (ADR-0036). `objstore.Store` takes each read of a put from the room under
  the room's lock, so two puts never both take the last of it: a put at the
  limit is refused before a byte moves, one that would pass it at the byte
  past it, and either way as a `*Full`, so every surface answers it as it
  answers a store with no room. A refused put gives back what it took; a
  stored one counts at its size.
- **Reserved bytes are held once.** An upload intent, and a publish's own
  objects, take their room on the node against the ledger their write is
  built on, so intents on two nodes never both take the last of it. The room
  is taken before the hold standing for them is written and given back once
  the write is told to the room, which then counts the hold, so the engine's
  put of those bytes is not held again, and bytes a presigned put brings are
  held from the intent. A record that names reserved bytes counts them as
  stored on its node before the hold lets them go.
- **Rewrites are not held.** The Gitlet compactor's puts (a merge, an
  expunge's rewrite, a published layer) store what the rows already name, or
  a derived layer no count names, so a company over its limit still compacts
  and expunges what it deleted.
- **Nothing is kept without a limit.** A node with no limit set counts no
  put, so the default costs no memory.
- **Unknown refuses.** A limit, count or ledger that cannot be read refuses
  the put as unanswered.

A company may pass its limit only by what other nodes store or reserve
without this node seeing it: their puts since the last count, the holds
written since this node last read the ledger, and what any node stored
before the limit was set, until the next count. A lowered limit deletes
nothing. A backup is never refused by the limit.

## Why the obvious alternative is wrong

**The store's own quota** is what a bucket offers where it offers one, and
some S3-compatible stores offer none. Where one exists, its refusal arrives
after the bytes have moved, and from a party the engine cannot word for a
person.

**Listing the store** to measure it costs a full listing per measurement. It
also counts what nothing names or holds: objects the collector will delete,
and abandoned uploads past their hold. Those bytes are not the company's, so
the company would be refused for them. The rows and the reservations are
what the company holds, and the engine already reads both.

**Counting at every put** would read every reference table on every write,
from nodes that hold no estate at all. One count a minute, plus each node's
own puts since, bounds the overshoot to what other nodes store between two
counts.

**Checking the room once before a put** lets every put that starts while
room is left pass it: eight puts at once against room for one store eight.

**A node-local hold for an intent until its finalize** stays on the node that
took the intent, while the finalize may run on another, so the hold would
outlive its bytes there. The reservation ledger is the company's already.

## What this does not decide

The quotas inside the artifacts domain (`artifacts.limits`), which bound what
artifacts hold and are judged where a publish is decided (ADR-0036). Where
the bytes live (ADR-0026). The limits record itself, and who may write it
(`docs/guides/operate.md`).
