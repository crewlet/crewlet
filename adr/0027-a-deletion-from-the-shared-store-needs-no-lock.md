# ADR-0027: A deletion from the shared store needs no lock

- **Status:** accepted
- **Authority:** `internal/objstore/collect`
- **Enforced-by:**
  - `internal/worklet.TestAPutNamingAnOldKeyIsRefused`
  - `internal/objstore/references.TestTheGraceOutlastsTheLongestUnrecordedUpload`
  - `internal/objstore.TestEveryPutMintsAKeyNeverWrittenBefore`
  - `internal/objstore/collect.TestAnObjectIsJudgedByBothItsInstants`
  - `internal/objstore/collect.TestAnIncompleteEstateDeletesNothing`
  - `internal/objstore/collect.TestAnUnfinishedUploadIsAbandonedOnlyAfterTheGrace`
  - `internal/objstore/collect.TestAnUploadStillNamedIsKeptAndReported`
  - `internal/objstore/collect.TestAnUploadWhoseNameCannotBeReadIsKeptAndReported`
  - `internal/objstore/collect.TestAnythingThisNodeCannotSeeDeletesNothing`
  - `internal/engine.TestTheEnginesCollectorKeepsWhatANewerBuildMayName`
  - `internal/engine.TestARolledBackCopyOfTheEstateIsUnseen`
  - `internal/executordomain.TestACarryNamesOnlyAnObjectItsTurnOrBaseNamesLive`
  - `internal/objstore/collect.TestACompanyAndItsCopyDeleteNothingOfEachOthers`
  - `internal/objstore/collect.TestHowLongAnotherCompanysMarkHoldsAPassBack`
  - `internal/objstore/collect.TestTheNodesOfOneCompanyAreNoOthersToEachOther`
  - `internal/objstore/collect.TestAMarkWhoseAnswerGotLostIsKnown`
  - `internal/objstore/collect.TestACompanyKnowsItsMarksWhateverTheStoreWasCalled`
  - `internal/objstore/collect.TestARestoredCompanyKeepsWhatItStoredSinceTheBackup`
  - `internal/engine.TestTheEnginesCollectorFindsAnotherCompanysInItsBucket`
- **Tag-status:** unreleased

## The decision

The object store's collector deletes an object only when all of these hold,
and the rule spans packages because no one of them can make it true alone:

- it was **stored more than a day ago** (`collect.PendingGrace`) — the grace
  an upload gets between storing its object and writing the row that names it
  — its stamp judged against the backend's own clock, read as the pass begins
  (`objstore.Backend.Clock`, ADR-0210), so no node's clock running ahead
  deletes it early, and a backend answering no time has nothing deleted;
- its **key was minted more than a day ago**, by the instant the key itself
  carries (a UUIDv7), against the collector's own clock;
- and **no row names it** in an estate the collector has pinned with a barrier
  and read **completely** — a node holding a record it could not apply deletes
  nothing, since that record may name any object.

It takes no lock, and it needs none, because of the rule that replaces one:
**a key is named only by the write that uploaded it, and that write is refused
once the key is older than `objstore.RecordWithin`** (twelve hours) by the
clock of the node deciding it (`worklet.ErrUploadStale`). A key is minted by
`objstore.Store.Put` for one upload, at random, and never derived from the
content, so no second writer can be re-using an object the collector is
deleting; and a key past the grace is one no write can name any more, however
late its record arrives. Two collectors at once are safe for the same reason —
deleting what the other already deleted is not an error.

The inequalities are pinned in one test: the grace exceeds `RecordWithin` by
more than any two nodes' clocks are assumed to disagree, and `RecordWithin`
outlasts the slowest upload the engine accepts (a file of
`worklet.MaxFileBytes` at the `objstore.MiBPace` floor, eight and a half
hours). What the rule rests on, then, is that the clocks of the node deciding a
write and the node running the collector disagree by less than the twelve hours
between the two figures: the minted half alone reads a node's clock.

Five packages carry it: `objstore` (the key, its minting, and `RecordWithin`),
`worklet` (the write that refuses an old key), `objstore/collect` (the
judgement by both instants), `objstore/references` (the constants test) and
every backend, whose stored instant is no earlier than its put began —
`objstoretest` certifies that, and that a backend lists every upload it began
and never finished.

One more deletion follows the same rule, because it is the same question asked
of bytes no listing of the objects shows: **an upload that never finished** —
an S3 multipart upload nobody completed or aborted, broker pieces no metadata
names — is abandoned once it BEGAN more than the grace ago, on the backend's clock as
a stored object's age is, and where it is
under a key, once that key was also minted more than the grace ago: every
upload in flight is pending too, and none takes as long as the grace. Where the
backend cannot rule out that the bytes are a finished object's
(`objstore.Pending.Leftover`), as the broker cannot once a copy has lost the
message that finished one, an upload under a key also needs the third
condition: still named, it is kept and reported. So is one that names its
object in a way this build cannot read (`objstore.Pending.Unreadable`), since a
newer build may have finished it.

## Why the obvious alternatives are wrong

**The grace alone**, by the backend's clock, leaves a window it cannot close: a
write naming an object can land after a collection pinned the estate and read
the object as nobody's, and the row then names bytes the collection just
deleted. The grace makes the window unlikely; the bound on the write makes it
impossible.

**A lock around the judgement and every re-put** is what this record decided
first, for content-addressed chunks a second writer could re-use. It costs a
coordination round trip per deletion and per re-put, a bucket of locks aged at
their own lifetime, and a rule a future gesture could forget to take. With a key
minted per upload there is no re-put to lock against.

**Refusing a key minted in the future**, beside one too old, buys nothing: the
collector deletes nothing whose minting instant is inside its grace, so a key a
fast clock minted ahead protects itself, and refusing it would only fail
uploads from a node whose clock runs ahead.

**Conditional deletes in the store** (delete-if-unmodified-since) are what an
S3 `If-Unmodified-Since` would give, and the JetStream object store has no
equivalent; a rule that holds on one backend only is a rule the default backend
breaks.

## What this does not decide

Which objects exist or where they are kept — that is
[ADR-0026](0026-the-estate-names-an-object-and-a-store-keeps-its-bytes.md).

## Amendment: a carry, and a put the client makes

[ADR-0036](0036-bytes-are-reserved-before-they-move.md) widens the one sentence
the rule above rests on. A key is named only by the write that uploaded it,
**or by a record of the same artifact whose apply finds it named**: an artifact
version may carry an object an earlier version of that artifact already names,
and the applier performs the carry only by finding that reference, live, in
its own apply transaction. Every record that adds or removes an artifact's
object reference is arbitrated on the artifact's own subject, both reference
tables belong to one domain, and no carry crosses an artifact or a domain, so
the invariant (once no row names a key at some applied prefix, no later record
names it) holds as before.

A presigned transfer writes a key the engine minted, under `if-none-match: *`
and a signed checksum, so a name is still put once when the client makes the
put. The upload's reservation outlives its object until the collector could
have deleted it.

## Amendment: a session's media, carried

A seat's executor session keeps each large payload apart, one object per
distinct member ([ADR-0073](0073-a-seats-executor-session-is-a-sealed-object-its-turns-row-names.md)'s
amendment "a session's large media is kept apart"), and a later capture of the
same session names it again rather than upload it again. So a key is also
named **by an executor capture whose apply finds it named, live, on that turn's
own row or on the base that row holds**: the same digest on the very object,
in the capture's own apply transaction. The base is held until the holder's
first landed capture, and the carry runs in that capture's apply, before any
release it makes; a later capture carries from the turn's own rows. A carry
found nowhere is refused (`executordomain.ErrCarryGone`) and names nothing.

Every such record is applied in log order on the seat's scope, which contains
every record that takes a media row off, so the invariant holds as before: once
no row names a key at some applied prefix, no later record names it. No count is
kept beside the rows: the collector already deletes what no row names, and a
count would be a second record of the same fact.

## Amendment: what a build cannot see

"An estate read completely" is read by one build, through the tables that
build declares, and a newer build can add a domain whose rows name objects. A
collector on an older build does not run that log at all, so none of its
records is one the collector met and failed to decode, and it would read every
object the newer domain names as nobody's. So the collector also asks, before
its first judgement, whether a row it cannot read may name an object, and
judges nothing while one may (`collect.Options.Unseen`):

- a data node the fleet counts runs a state log this build does not register,
  counted as the log trim counts a log's readers, so an evicted node holds
  nothing back and an offline one holds collection back as it holds the trim;
- this node's own copy of the estate carries a migration this build does not
  ship: a newer build migrated it before the node was rolled back, and the
  node's own row names only the logs it runs now.

An answer the node cannot get is a failed pass, never one that went ahead. A
move of the files to another store asks the same question before it lets go of
the one that they left, since a row that nobody here can read may name what only
that one has. This is the older-peer rule (`CLAUDE.md`) applied to the one duty whose
mistake cannot be undone: the next build's objects are not this build's to
delete.

## Amendment: another company in the same place

"No row names it" is judged by one company's rows, and one place may hold the
files of two: of companies whose settings name the same bucket and prefix, or
of a company and a copy of it that was started from its disks. Each one's
collector would delete what the other stored, a day after it was. The broker's
bucket is in the fleet's own broker, so this is asked only of a backend that
others reach (`objstore.Marked`).

So a collector **leaves a mark there at each pass, and deletes nothing while
the last mark that isn't its own company's is younger than thirty days**
(`collect.QuietFor`). Which are its company's stands in the coordination store
(`coord.CollectorMarks`), whatever the place was called when it left them, since
one may go by two addresses. No other company has that record, and a copy has it
only as it was when the copy was made.

- **The marks are listed before the record is read, and a mark is recorded
  before it is left.** So each of the company's own that is listed is known,
  whichever of its nodes left it, and also where the answer to its put got lost.
- **Both stop.** Nothing says which of the two is in the right. What waiting
  costs is the storage of files that nothing names.
- **Thirty days**, because a company that is stopped leaves no marks and has to
  find its files again when it is started.
- **An alarm only while both are at work**: while the other's last mark is no
  older than the oldest of the three that this company keeps there. One that was
  there before is gone, or stopped, or is this company itself, whose backup
  doesn't know the marks that it left since (a backup of the last few hours
  raises the alarm for as long). That wait is wanted: it keeps what was stored
  after the backup, should a newer one be restored.
- **Another's marks are never deleted.** Somebody's own folder may have the same
  name, and a company that is gone leaves three small objects at most.
- **A store without room takes no mark, and the pass goes on.** It took no file
  of anybody else's either, and what the pass deletes makes the room.

A copy goes on while it finds only marks that it knows. That is harmless while
the company it was made of runs: its collector leaves the next one within an
hour, and everything it stored since the copy was made is within the grace. A
copy that is started after that company was stopped may remove what was stored
between its last mark and the stop. So a copy is given a place of its own all
the same (`docs/guides/backup.md`).

**One object that each pass writes anew**, in place of marks of their own, hides
two companies from each other that work in step. **A lease, or an owner's name
in the store**, protects the files of the one that holds it alone, a copy has
the same name, and not every provider writes on a condition. **Numbered marks**
are counted on by a copy just as by the company it was made of. **Refusing to
start** would stop a company over somebody else's mistake.
