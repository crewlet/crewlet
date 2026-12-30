# ADR-0206: A short-lived job's objects are named by its coordination record

- **Status:** accepted
- **Authority:** `internal/objstore/collect`
- **Enforced-by:**
  - `internal/objstore/collect.TestAnObjectARecordNamesIsKeptUntilTheRecordLetsItGo`
  - `internal/objstore/collect.TestRecordsThatCannotBeReadDeleteNothing`
  - `internal/objstore/collect.TestARecordsObjectIsNeitherAuditedNorCounted`
  - `internal/objstore/collect.TestTheRecordsAreReadOnceAPass`
  - `internal/objstore/collect.TestARecordThatBecomesARowMidPassKeepsItsObject`
  - `internal/coord.TestEveryObjectANewerBuildsRecordNamesIsKept`
  - `internal/coord.TestAWaitingRecordKeepsTheShapeAnOlderNodeReads`
  - `internal/coord/kv.TestAWaitingCaptureWhoseHeadDoesNotReadFailsTheListing`
  - `internal/engine.TestTheCollectorKeepsAWaitingDatabaseWhileItsRecordWaits`
  - `internal/engine.TestAFinalPassMovesTheDatabasesThatWait`
  - `internal/engine.TestAFinalPassWaitsForEveryProcessThatMayStillFile`
- **Tag-status:** unreleased

## The decision

An object that is a short-lived job's output, which the whole company agrees
on now rather than through an ordered log, is named by the job's record in the
coordination store, not by a replicated row. Two are:

- **A company export**: its archive is cut into parts in the object store, and
  the `company_export` record that tracks the export names them.
- **A harness memory that waits**: what a run changed while no node could apply
  it is a `harness_pending` record, which names the object each changed database
  is sealed in. Its row names that object once a node applies it. The record's
  head lists every object it names, whatever each is for, and the collector
  reads that list alone, so an older build keeps what a newer one's record names.
  A node removes a record whose key or head it cannot read, so neither changes
  shape under this class: a build that needs another shape files another class of
  record. A head it reads, of a newer version or naming a format it does not know,
  waits for a node that can apply it.

The object collector reads those records beside the declared reference tables
(`collect.Records`): an object a record names is kept from collection, and goes
at the first pass after no record names it. It is nothing else's: never
audited, carried by a backup or counted against the company's storage limit.
Records that cannot be read fail the pass, which deletes nothing, and so does one
waiting memory whose head does not read, which the engine's sweep removes a day
after it was taken: no node can apply it. ADR-0027's rule holds as for a row: a
record names only a key minted within `objstore.RecordWithin` of its write, so no
record comes to name a key the collector judges.

A pass reads the records once, before it pins the tables. A waiting memory's
record goes only after its row is committed, so a record already gone when the
pass read them has its row in every table read after.

A move to another object store leaves an export behind, which the company can ask
for again, and copies what a waiting memory names. That memory is applied after
the move as before it, so the row it becomes names the object in the store the
fleet moved to, and by then the one it left may be gone. The final pass reads the
records twice, the second time once the store it leaves is sealed and no process
holds a seat or still keeps what a run left, since filing needs none of the
admissions a move waits out. An unread list fails it.

The memory that waits is held to 256 MiB, which its bucket reserves whole, so the
broker refuses every node past it, one that cannot read the broker's room
included. A data node makes the bucket after the logs and the files bucket, and
only where the other coordination records keep 768 MiB; without it nothing waits,
no record names an object, and the pass reads none. **One narrow case follows**: a
host with 1 to 1.25 GiB to spare keeps the queue, and a later build that adds a
1 GiB log finds up to 256 MiB too little for it. That node refuses to boot and
names the log, what it needed and what was left. The operator gives the broker
more room (a larger volume, or a higher `stream.store_max_bytes`) and starts it
again.

## Why the obvious alternative is wrong

The obvious alternative is a replicated table, declared in
`internal/objstore/references`, as every other object is named. A table is
written only by a state log's applier, so an export would need a domain of its
own, every data node applying a log for records that live a week, and a site in
every per-domain list. What the job needs is what the coordination store gives:
one current value the whole company agrees on, written by compare-and-set, so
one export builds at a time and one node holds its build.

## What this does not decide

What a job's record holds beyond the objects it names, and how long it lives,
is the job's own (`internal/coord`'s `companyexport.go` and
`harnesspending.go`). A build older than this one, holding the collector during
a rolling upgrade, does not read the records and collects an object they name a
day after it was stored.

## Amendment: a move brings an export too

[ADR-4272](4272-where-the-files-are-is-a-record-and-one-node-copies-them-while-the-others-work.md)
moves the files while the company works. It copies whatever the old store lists, so an export's parts
come along with the rest. Before it lets that store go it asks these records for what the new one
lacks, and an unread list holds it up.
