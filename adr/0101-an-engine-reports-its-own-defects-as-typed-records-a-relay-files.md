# ADR-0101: An engine reports its own defects as typed records a relay files

- **Status:** accepted
- **Authority:** `internal/issuereport`
- **Enforced-by:**
  - `internal/issuereport.TestEveryWiredSignalBuildsAReportTheExportAccepts`
  - `internal/issuereport.TestAPublishedClassShapeIsImmutable`
  - `internal/issuereport.TestEveryCatalogueSiteMapsToAFunctionInTheSource`
  - `internal/issuereport.TestAnIdentityIsSmallAndClosed`
  - `internal/issuereport.TestAReportHoldsNoPlainString`
  - `internal/issuereport.TestNoAdversarialValueReachesAReport`
  - `internal/issuereport.TestAFingerprintIsSentOncePerWindowAcrossTheFleet`
  - `internal/issuereport.TestTurningItOffSendsNoMoreAndLosesNothing`
  - `internal/issuereport.TestAnInertBuildSendsNothingWhateverTheSetting`
  - `internal/issuereport.TestAnExposedPanicSendsItsSiteAlone`
  - `internal/panics.TestTheSiteIsTheFunctionThatPanickedThroughARaise`
  - `internal/api.TestEveryUnauthenticatedRouteIsServedByAnExposedPackage`
  - `internal/api.TestTheAPIReportsAPanicByWhetherItsRouteIsGuarded`
  - `internal/issuereport.TestTheCrashThisToolchainWritesIsRead`
  - `internal/issuereport.TestACrashOnAnExposedPathIsHeld`
  - `internal/issuereport.TestEveryPackageThatDeclaresAToolExecutesToolCalls`
  - `internal/issuereport.TestAFailedMigrationIsReportedByTheNextStart`
  - `internal/store.TestAFailedMigrationSaysWhichAfterWhichAndHow`
  - `internal/issuereport.TestTheExportCarriesWhatTheRelayEnforces`
  - `internal/api/configapi.TestOnlyAnAdministratorMayTurnIssueReportsOn`
  - `cmd/crewlet.TestTheCheckedInIssueReportCatalogueIsWhatTheGeneratorEmits`
  - `internal/issuereport.TestADefectIsRecordedForACompanyThatSendsNone`
  - `internal/issuereport.TestANewReporterCountsAndSendsNothing`
  - `internal/issuereport.TestTheLastCrashIsHandedOverOnce`
  - `internal/issuereport.TestOnceHeldAlwaysHeld`
  - `internal/issuereport.TestAFullRecordLetsGoOfTheOldest`
  - `internal/advisor.TestABugOfCrewletsOwnIsTheOwnersToTell`
- **Tag-status:** unreleased

## The decision

Every engine looks for defects in itself and keeps a typed record of each for its
company, whose Advisor makes a finding of it. The project hears of one only where
the company opted in (`diagnostics.issue_reports.enabled`, off by default, an
administrator's to change): the engine then posts that record to a relay at a
constant address, and the relay files an issue on the project's public tracker as
a GitHub App of its own. Anywhere else a person files it, from a draft the
dashboard makes of the record. The engine holds no credential, and none may ever
ship in the binary: it is open source and extractable.

A report is an allowlist, and the type is what holds it: `issuereport.Report`
has no plain string. Each is a named type that only a validating constructor
makes: an enum of the catalogue, a version matched by a strict pattern, or a
function of the engine's own public source. No redactor is relied on, because
nothing is left to redact.

One Go table, `issuereport.Catalogue`, names every class: its fixed title and
summary, its component and function, the facts it may carry and its threshold. A
generated export (`schema/issue-report-catalogue.json`) is what the relay
vendors, so both ends refuse the same unknowns, and a fact the class does not mark
optional is required on both. A fingerprint is a digest of the class, the component
and the function: no version and no company's value, so one defect is one issue on
every engine. A class whose function varies reports the package of the function
found as its component, and the file that declares it, so the relay can verify it.
A class may declare identity facts, closed-enum or boolean and never a number, a
version or a pattern, that feed the fingerprint too, when one class is several
defects. Each class has at most 16 combinations of them.

A panic is reported wherever the engine contains one: every such `recover()` hands
its value to `panics.Recovered`, the one reader, which names the function under the
original panic. Its report carries up to five of the engine's own frames under it,
each a function, its file as the package and base name and a line, so a stack is
no longer only the node's: a frame names public source and nothing of the input,
and it never feeds the fingerprint. A panic in a package that parses input from
outside the company's principals before authenticating it
(`issuereport.BeforeAuthentication`), or one served on a route the guard exempts,
is reported with its site alone, since frames there would show anybody how to
reach the defect.

A crash the process cannot survive is recorded by the next one. The runtime writes
its crash output beside the node's database, the next start moves that aside, and
the first revision it applies says who is told: the output is read once and
deleted. A migration that stops a release tag's build starting leaves its closed
values there in the same way, for the next start that succeeds, and a node that
ends itself because it hung leaves the duty and the function. So a crash in
early boot is covered, and none is sent before the company's document has said it
may be. A crash, or a hang, with any frame in a package that parses outside input before
authentication or runs a tool call on a model's arguments
(`issuereport.ExecutesToolCalls`) is never filed, whatever is found of that defect
later: it is held in the company's own record, for a person to report through
`SECURITY.md`.

A class's shape is immutable after a reporting tag, which is any `v*` tag: its
id, component, site, facts, identity and harness flag, at the report schema that
tag published. A later change is a new class id or a schema bump. A tag freezes the
export it publishes in `schema/issue-report-history/`, and the relay keeps every
frozen catalogue and validates a report against the one its `schema` names, so an
older release's reports stay valid. A site is a stable token, which a test maps to
today's function, so renaming a function does not orphan its issue.

A schema change after the first reporting tag keeps the classes it changes off
until an administrator accepts it again, in Settings, Diagnostics, where the switch
is and with one action, so that an administrator's consent always covers what is
sent. No tag has shipped yet, so this binds from the first reporting tag: the first
consent covers the format as that tag publishes it.

Only a build whose code anybody can read sends: `issuereport.Origin` holds the
binary to a release tag, a `main-` stamp or a module pseudo-version, an unmodified
tree and a commit its version agrees with, or to a module checksum where
`go install` records no commit, and any other binary stays inert whatever the
setting says. The exported pattern refuses the same versions, so the relay does too,
and the relay holds each report's commit to this repository's history.

The record of a defect answers "who has to agree" with the whole company, now: one
compare-and-set record per fingerprint in the coordination store
(`coord.IssueReports`). Of any number of nodes that detect one defect, one sends,
at most once in seven days. A store that cannot be read sends nothing. A company
keeps at most 256 records, and the oldest makes room for a new defect.

## Why the obvious alternative is wrong

The obvious alternative is an error message with a redactor over it: the message
says what went wrong, and a scrubber takes out what looks private. A scrubber
fails open. It knows the shapes of the secrets it was told about and none of the
words a company writes, and the engine's own errors quote seat names, item keys,
paths, hosts and what a model said. Once one such word is in a public issue it
cannot be taken back.

Looking for defects only where a company sends reports would leave every other one
with a bug it can see but not name: its owner would be the last to learn that no
setting of theirs is at fault.

The second alternative is a token in the binary, so the engine files issues
itself. It is one `strings` away from anybody, and it would identify the company
to GitHub on every report.

Each node's own record of what it sent would send once per node, and the relay's
search would have to absorb what the promise says never leaves.

Reporting from every build would file a development build's defect, which is
often its developer's own unmerged change, as a public issue about code nobody
else has. Reporting only from tags would leave out what Kubernetes users run, the
image of `main`, and the pre-tag regressions a maintainer most wants to hear of.

## What this does not decide

It does not collect anything about usage: a report is a defect, and there is no
telemetry here to widen. An exploitable defect never enters the catalogue, and
goes through `SECURITY.md`. It does not decide how a defect is fixed: detecting a
loop leaves the loop running. It does not decide how the relay filters, caps or
deduplicates, which are the relay's, beyond that it recomputes the fingerprint
and refuses what the catalogue does not name.
