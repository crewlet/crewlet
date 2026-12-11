# ADR-0206: A short-lived job's objects are named by its coordination record

- **Status:** accepted
- **Authority:** `internal/objstore/collect`
- **Enforced-by:**
  - `internal/objstore/collect.TestAnObjectARecordNamesIsKeptUntilTheRecordLetsItGo`
  - `internal/objstore/collect.TestRecordsThatCannotBeReadDeleteNothing`
  - `internal/objstore/collect.TestARecordsObjectIsNeitherAuditedNorCounted`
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
`objstore.RecordWithin` of its write, so no record comes to name a key the
collector judges.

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
is the job's own (the export's is `internal/coord`'s `companyexport.go`). A
build older than this one, holding the collector during a rolling upgrade,
does not read the records and collects a part a day after it was stored.
