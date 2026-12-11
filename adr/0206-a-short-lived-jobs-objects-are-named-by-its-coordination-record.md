# ADR-0206: A short-lived job's objects are named by its coordination record

- **Status:** accepted
- **Authority:** `internal/objstore/collect`
- **Enforced-by:**
  - `internal/objstore/collect.TestAnObjectARecordNamesIsKeptUntilTheRecordLetsItGo`
  - `internal/objstore/collect.TestRecordsThatCannotBeReadDeleteNothing`
  - `internal/objstore/collect.TestARecordsObjectIsNeitherAuditedNorCounted`
  - `internal/companyexport.TestAPartMintedTooLongAgoIsNeverNamed`
  - `internal/engine.TestTheDutysCollectorKeepsAPartAnExportRecordNames`
  - `internal/companyexport.TestNoExportStartsWhileTheFleetCannotKeepItsParts`
- **Tag-status:** unreleased

## The decision

An object that is a short-lived job's output, which the whole company agrees
on now rather than through an ordered log, is named by the job's record in the
coordination store, not by a replicated row. The first is a company export:
its archive is cut into parts in the object store, and the `company_export`
record that tracks the export names them.

The object collector reads those records beside the declared reference tables
(`collect.Records`): an object a record names is kept from collection, and goes
at the first pass after no record names it. It is nothing else's: never
audited, carried by a backup, counted against the company's storage limit or
copied by a store move, since the job's output is the company's to ask for
again. Records that cannot be read fail the pass, which deletes nothing.
ADR-0027's rule holds as for a row: a record names only a key minted within
`objstore.RecordWithin` of its write, and the writer refuses a later one, so
no record comes to name a key the collector judges.

A build older than this one does not read the records, and holding the
collector it would delete a part a day after it was stored. So each collection
report says whether the build that ran it reads them, and no job starts until
the last report on the fleet's store says so. That report alone is judged, not
every node's build: should the collector pass back to an older build (an
upgrade rolled back), it deletes a finished job's objects a day after they were
stored, and the job notices the loss when it next reads them, as after a store
move. A record a newer build wrote that
this build cannot decode fails every pass, which then deletes nothing; the
remedy is to run that build, and the pass's `objects_collected` warning names
the record.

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
is the job's own (the export's is `internal/companyexport`). A store move
leaves a job's objects behind; the job notices the loss when it next reads
them.
