# ADR-0120: A wake a completed turn already read past starts no turn

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestAWakeACompletedTurnReadPastIsAbsorbed`
  - `internal/engine.TestACommentRunsThoughALaterMessageWentFirst`
  - `internal/engine.TestAMessageATurnWasShownStartsNoTurnUnlessItAsks`
  - `internal/agent/prefetch.TestTheThreadBlockNamesEveryMessageItShowed`
  - `internal/worklet.TestAChangeIsShownByAnyTurnOnlyWhereTheHeaderHoldsIt`
  - `internal/worklet.TestAKindThatSaysMoreThanItsFieldsIsShownByNoLaterTurn`
  - `internal/agent/ledger/ledgerstore.TestASeenThroughMarkMovesForwardOnly`
  - `internal/coord/kv.TestFleetContract`
  - `internal/engine.TestAHeldConversationStartsNoTurnUntilAPersonWritesOnIt`
  - `internal/store.TestTheTurnLedgerIsReadOffTheRecordsThatEndTurns`
- **Cost-when-tried:** not tried here. Before this record a wake was dropped only when a turn had been woken for that very event, or (in a chat thread) when a later turn's thread block showed the same writer's message waiting. A tracker notice that came round after a newer turn on the same item had run, a redelivery or a slow drain, started a turn of its own over a change the item's newer turn had already read, and the turn ledger counted it as started work.
- **Tag-status:** unreleased

## The decision

**A wake that asks the seat for nothing starts no turn where a turn of the seat
was shown what it says, and only there.** What a turn was shown is known in two
ways: a change of a work item's state is on the item, so every later turn on it is
shown it, and a mark of how far the seat's turns have read the conversation is
enough; a chat message was shown where the turn's thread block held it, which the
turn records message by message. Anything else, a comment, a review or a check's
result, was in no later turn's prompt, and runs.

1. **The position is the record's own.** Every first-party wake carries the
   log position of the record it was derived from (`trigger_position`, the
   same token the woken turn raises its read floor to). A vendor's wake
   carries none and is never absorbed.
2. **The mark is per seat, conversation and log, forward only.** Keyed on the
   conversation's stamped partition key, the thread and never the thread
   split by writer, so a colleague's later turn and a person's both move it;
   and on the log a position belongs to, since positions on two logs do not
   compare and one must never stand in for the other.
   It is written as a turn's first segment returns, for a run in a box at its
   launch, with the turn's own completion keys, by compare-and-set: a mark another
   node moved further is kept, a later position or generation of the log
   moves it. It lives in the
   completion ledger's bucket and ages with it, since a mark matters only to
   a redelivery the ledger itself would outlive.
3. **Only a state its item shows is dropped by position**: a Worklet state notice
   (the amendment below), and a change that moved nothing but what the prompt's
   header holds of the task on every wake (its title, project, status and
   assignee), with nobody's words beside it. Worklet's parser says so on the wake,
   from the list the header is rendered from, so a kind or field added later is not
   dropped until the header holds it.
4. **A chat message is dropped by what was shown, never by position.** A
   completed turn records a key for each message of another's its thread block
   held, and one for the version of an edited one. A block past its bound leaves
   older messages out, and those have none.
5. **An obligation is never absorbed.** A wake addressed to the seat, owing a
   chat surface, or putting a question to the room runs whatever its position.
   The test is the source's own routing decision carried on the wake, not a
   rule of this record's.
6. **The ledger counts it.** An absorbed wake is recorded as a
   `TurnTriggerSkipped` with the disposition `absorbed` and its wake key, and a
   wake a held conversation settled unrun
   ([ADR-0117](0117-a-failure-a-retry-cannot-cure-pauses-its-seat.md)) with
   `breaker_held`; the turn ledger counts both beside `started` and `held`.

## Amendment: a Worklet state notice is absorbed as its item's

A Worklet state notice, a wake under `assignee`, `blocking` or `unblocked`
that carries no comment, is addressed and is absorbed all the same: its
obligation is its item, which a completed turn on the item discharges
([ADR-0162](0162-an-item-in-progress-says-why-it-is-not-moving.md)).

So is the notice that a task was taken from the seat that held it, which is
addressed where that seat is also its reporter: it tells a state that the header
of every later turn on the task holds (rule 3), so one with somebody's words
beside it is not absorbed. Rule 5 holds for every other addressed wake.

## Why the obvious alternatives are wrong

**Absorbing whatever asks nothing at or below the mark** is what this record first
decided. A person's message goes first in the seat's inbox
([ADR-0109](0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md)), so its turn moved the mark past an
older comment of somebody else's that no turn had been shown, and the comment was
dropped unread.

**A wall clock** ("drop wakes older than the last turn") compares a writer's
clock with a reader's, and a minute of skew absorbs a change nobody read.

**Absorbing on the completion ledger's keys alone** is what was there: it
recognises the same event, not an older change in the same conversation.

**Moving the mark on every read a turn makes** would absorb what the turn
actually saw during its run, and needs every read path to report the position
it was served at. A run's read of a message handed to it while it works
([ADR-3065](3065-every-message-about-a-running-runs-work-joins-it.md)) moves none
either: one its record had no room for can stand below the one it read, and the
mark would drop it unread.

## What this does not decide

How the dashboard shows absorbed wakes, which detectors read them, or whether
a chat surface's own message sequence becomes a position.
