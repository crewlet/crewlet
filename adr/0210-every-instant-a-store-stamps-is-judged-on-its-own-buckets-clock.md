# ADR-0210: Every instant a store stamps is judged on its own bucket's clock

- **Status:** accepted
- **Authority:** `internal/coord`
- **Enforced-by:**
  - `coord.Stored[B]` and `coord.StoreNow[B]`, which make a stamp judged against another bucket's clock, or against a `time.Time`, a compile error
  - `internal/coord.TestAStampIsJudgedOnlyAgainstItsOwnBucketsClock`
  - `internal/coord.TestAMissingStampOrClockHasStoodForNothing`
  - `internal/coord/coordtest.TestTheSuiteCatchesAClaimThatDoesNotLapseAtItsOwnTTL`
  - `internal/engine.TestTheSpendsBucketIsOpenedAtTheLongestSpendClaimsLife`
  - `internal/api/setupapi.TestAStatesSpentClaimFitsTheSpendsBucket`
  - `internal/slack.TestALinksNonceClaimsFitTheSpendsBucket`
  - `internal/insights.TestASendClaimIsAgedOnTheStoresClock`
  - `internal/issuereport.TestASendClaimIsAgedOnTheStoresClock`
  - `internal/platformmail.TestNodesAnHourApartJudgeEveryMailOnTheRegistersClock`
  - `internal/platformmail.TestAnInvitationsMailIsAttemptedUntilItsLinksDeadline`
  - `internal/platformmail.TestAnInvitationsMailIsDroppedTwiceItsBoundAndALeadersSkewPastItsLink`
  - `internal/maintenance.TestANodeAnHourAheadJudgesEveryMarkOnTheRegistrysClock`
  - `internal/maintenance.TestAWorkerAnHourAheadJudgesEveryMarkOnTheBucketsClock`
  - `internal/maintenance.TestAMarkStampedOnOneNodeIsJudgedOnAnotherByTheRegistrysClock`
  - `internal/maintenance.TestAMarkStampedByOneWorkerIsJudgedByAnotherOnTheBucketsClock`
  - `internal/redeliver.TestABeatAfterAnHourWithNoNodeServingRecordsTheAbsence`
- **Tag-status:** unreleased

## The decision

**An instant the coordination store stamps is judged only against the same
bucket's clock, read now.** coord/kv's stamp is the stream message's
timestamp, which the bucket's stream leader puts on it; a record's life, its
absence mark, a mail's attempts and deadline, a mailbox's retirement and the
webhook edge's absence are each judged against that bucket's clock
(`coord.StoreNow[B]`), never the reading node's. The bucket is the type
parameter of both, so the declaration is the gate. A mark is written with no
stamp, resolved on read to its revision's, and carried forward on every write
after, so no writer's clock enters it.

**A claim carries a duration, not a deadline.** The record holds its ttl and
lapses at its revision's stamp plus the ttl, on the claims bucket's clock; the
caller passes no instant. A spend claim, which must outlive the thing it
spends, is held for at least that thing's life plus both sides' clock error
plus twice `objstore.AssumedClockSkew`, and its bucket keeps every message at
least that long.

ADR-0201 measures every node against the fleet and states the premise this
rests on: exact while one leader stamps and judges, off by two members'
disagreement across a failover.

## Why not

Judging a store's stamp on the reader's clock, with an allowance of twice
`AssumedClockSkew`, was the rule this replaces. It turned an hour's skew into
two hours of lateness at every site and still failed early wherever the
allowance was left out. A node an hour ahead took over a claim still held,
sent a mail twice, and silenced the webhook edge's beat for an hour. Reading the bucket's clock costs one read
per judgment, already on the path that read the record.

## What this does not decide

The identity log's retention sweep, whose horizons and expiry bound
(`Expired`) are judged against columns the log stamps rather than a
coordination bucket, is the next piece's.
