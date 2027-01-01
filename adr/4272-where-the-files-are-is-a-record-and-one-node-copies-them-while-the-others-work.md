# ADR-4272: Where the files are is a record, and one node copies them while the others work

- **Status:** accepted
- **Authority:** `internal/objstore/move`
- **Enforced-by:**
  - `internal/objstore/move.TestNothingIsLostOnTheWay`
  - `internal/objstore/move.TestWhatComesNextOfAMove`
  - `internal/objstore/move.TestAPassCopiesWhateverIsListed`
  - `internal/objstore/move.TestTheRowsAreAskedByTheLastPass`
  - `internal/objstore/move.TestWhoseFilesAStoreHolds`
  - `internal/objstore/move.TestAStoreIsSparedWhatAReaderGoesOnWithout`
  - `internal/objstore/collect.TestWhatAStoreLacksIsNeverGuessed`
  - `internal/objstore.TestAnObjectIsReadFromWhereverItIs`
  - `internal/objstore.TestAPutThatIsNotFoundIsRefused`
  - `internal/objstore/whereabouts.TestANodeGoesByTheNewestRecord`
  - `internal/objstore/whereabouts.TestTheNextStoreIsOpenedAhead`
  - `internal/coord/kv.TestFleetContract`
  - `internal/coord/kv.TestWhetherTheRecordStandsIsWhatMostOfTheMembersSay`
  - `internal/config.TestTheFleetsSettingsGoBeforeANodesOwn`
  - `internal/engine.TestTheFilesGoWhereTheWholeFleetIsTold`
  - `internal/engine.TestAStoreThatANodeCantUseTakesNoFile`
  - `internal/engine.TestTheFilesNeverGoAmongSomebodyElses`
  - `internal/engine.TestNoStoreOfTheFilesLiesInsideAnother`
  - `internal/engine.TestOnlyWhoHoldsTheDutyMovesTheFiles`
  - `internal/engine.TestWhomANodeLeavesTheFilesTo`
  - `internal/engine.TestWhereTheFilesAreIsAPersonsToSay`
  - `internal/engine.TestARestoredCompanysFilesAreToldNowhereElse`
  - `internal/e2e.TestAFleetOfThree`
  - `internal/objstore/move.TestAStoreThatWasGivenUpIsAskedSoManyTimes`
  - `internal/engine.TestTheFilesGoOnWithoutAStoreThatWasGivenUp`
  - `internal/objstore/move.TestNothingIsTakenAwayThatMayBeNeeded`
  - `internal/objstore/move.TestTheFilesGoBackToTheStoreThatTheyLeft`
  - `internal/queue/jetstream.TestAStreamIsEmptiedAsFarAsSomebodySays`
  - `internal/engine.TestTheBrokersBucketTakesFilesOnceEachServerHasRoom`
  - `internal/engine.TestTheBrokersBucketIsEmptiedAndTakesFilesAgain`
  - `internal/objstore/move.TestTheStoreStaysForANodeThatCantUseTheOther`
  - `internal/engine.TestTheFilesGoToTheBrokerOnceEachServerWritesItsCopy`
  - `internal/objstore/whereabouts.TestANodeGoesByTheRecordOfAStoreThatWentBack`
  - `internal/objstore/whereabouts.TestARecordStandsForNoOtherAtItsVersion`
  - `internal/objstore/move.TestWhatAPassFoundIsForgottenWhereTheStoreWentBack`
  - `internal/objstore/move.TestAFileThatWentIntoANewerStoreIsNotLost`
- **Cost-when-tried:** `crewlet objects migrate` copied for the last time with every node in maintenance mode, and each was then started again with another file. The company stood still for as long as that pass took to list and compare all its files, and a node whose file still named the old store didn't start.
- **Measured:** 200 simulated worlds made 512 moves while 4,211 files were named, 251 stores were given up and the fleet's own was emptied 200 times: none was lost, 1,814 were put too late and refused, and 1,054 were asked for by the rows alone. 301 requests to empty it came when no mark stood any more, and files went there again 89 times. The write that a put asks by took, on three broker members in one process on a GitHub runner, 0.22 to 0.31 ms at the median and at most 0.42 ms at the 99th percentile one at a time, and 0.23 to 0.39 ms and 138 to 193 ms with 32 at once.
- **Tag-status:** unreleased

## The decision

Every node's file named the store of the company's files, so all of them had to agree, and the files
went elsewhere only while the whole company stood still.

Now three records in the coordination store hold it. **What is wanted** is a setting of the whole
fleet ([ADR-3988](3988-what-the-whole-fleet-has-one-value-of-is-a-record-and-one-duty-brings-the-streams-to-it.md)):
one request changes it. **Where the files are** says which store takes the new ones, which others may
still hold some, and which one is to come. **How far they have come**, and what the rest waits for, is
there to be shown. One node at a time, which holds the duty `files-move`, brings the second to the
first. What comes next it reads from that record, from what each node says of itself and from its last
pass, so another goes on wherever it ended, and taking a move back is another request. A node that
can't use one of the stores leaves the duty to one that can.

**Every node goes by the record for as long as it runs**, whatever its own file says. It opens each
store that the record names, with the credentials that it finds by their names in the company's own
secret store or in its environment. So no node is started again.

**Only that one node copies.** Every other puts a file once, into the store that takes the new ones,
and asks the record afterwards whether a file is found there. The copier closes a store in the record
first and lists it afterwards. One of the two always sees the other, whatever a node has heard by
then, and whatever its clock says.

**A new store takes files once every node that runs can use it**, one that takes no work too, since
files go through it until its engine ends. Until then they only open it, so a bucket with a mistyped
name is taken back without a trace.

**No file goes into a store that holds another company's.** The collector deletes where new files go,
and what none of the company's records names is a leftover to it. So the first files there are looked
up in the records, before the request is taken and at the turn itself. Nor does one go into a place
inside the store that it is copied from, or around it, where a copy would be found and copied again.
One bucket by two addresses is two stores to the record, which no address can tell: a move from the
one to the other copies nothing, and the check says that they are one, by a mark of the collector's.

**A store is let go by proof.** The last pass begins after nothing is put there any more, and copies
all that it lists. Then the rows and the coordination store's records are asked what the new one lacks
of all that they name.

**It is a person's to say.** Where the company's data goes on another machine isn't for Ask Crewlet,
an agent or a machine's token to change. Nor is the check of such a change, which opens the bucket with
the company's credentials.

**A restored company isn't told it.** The copy would move its files among those of the company that
still runs, and its collector would delete there what was stored since the backup.

## Why the obvious alternatives are wrong

**Every node putting each file into both stores.** One that only one of them took has no good answer.
Refused, the company depends on both; kept, somebody has to find the difference later. And a node that
hasn't heard of the second store puts into one alone anyway.

**The store's name in each row beside the object's key.** The move is then a write through the log for
each file, and every reader of every table needs it. What it would spare is a second question for a
file that isn't there yet.

**Copying what the rows name.** A node's own may be behind, a newer build keeps some in a table that
this one doesn't know, and a file is stored before any row names it. **What the stores list, alone**:
a gateway that leaves out a name leaves it out every time.

**Waiting until every node has said that it heard.** One that is cut off says nothing, and neither
does one that is gone. The move would hang for the second, or lose what the first has just put.

**The provider's own replication.** It goes from one bucket to another, never from the broker's.

**Checking better that the files agree.** What costs is the restart of every node, not the check.

## What this does not decide

What becomes of a provider's bucket that the files have left. What each kind of reference is owed there
([ADR-0081](0081-a-retired-reference-keeps-its-object-for-a-grace.md)), and when an object that nothing
names may go ([ADR-0027](0027-a-deletion-from-the-shared-store-needs-no-lock.md)).

## Amendment: a store that is gone for good is given up

A store that doesn't answer holds up the files that were to come out of it, and nothing tells one that
is down from one that is gone. So somebody says it, and the word is a mark on that store in the record
of where the files are: whoever holds the duty goes by it, and having the files go there again takes
it off.

**The word ends the waiting and not the asking.** The store is still asked, after every other, by
three whole passes, each ten minutes after the one before. What it gives back is copied, and what it
left open in all three is as good as not there: it is listed as lost, and the store is let go. So
whoever gives up one that works, or that was away for a while, loses nothing by it.

**What calls a file lost sooner is wrong each time.** One failure is a request that got no answer. So
many in a row are the bad files that lie beside each other, with good ones behind them. A silence of
some minutes is one that the four copiers share when their connections hang.

**It isn't a person's alone**, as where the files go is: it sends nothing anywhere. It loses data, as a
node's removal without its copies does, so it takes the same step-up, and Ask Crewlet may bring it to
somebody to approve.

## Amendment: what the files leave on the broker is deleted a day later

A bucket of a provider is its owner's. The fleet's own is a stream that keeps its room on the broker
for as long as it is there, and nobody needs what is in it once the files are elsewhere. So whoever
holds the duty deletes it a day after the files have left, and has the stream keep 1 MiB until files
go there again. For that day somebody who changes their mind has the files back at once, and only what
is new is copied. A server that may store less than its streams may take refuses the smaller size as it
does any, and has the room back once it restarts: nothing is left there by then all the same.

**How far a deletion goes stands in the record first.** The broker takes no condition with it, and one
may reach it late, when files are back. So the mark is the number of a message in the stream, up to
which everything goes. While it stands nobody names that store again, and it comes off once nothing up
to there is left. What is put there later has a higher number, and no late deletion takes it.

**That number is taken at a moment when nothing is on its way there.** Then the rows and the records are
asked once more what the new store lacks, which is copied, and only then is it the mark. A file is on
its way until it is a day old by the store's own clock: a node that heard nothing may have put it there,
and no row is taken any more that would be the first to name a key minted twelve hours ago.

**It stays while something keeps it there**, which is said by name: a node that runs and can't use the
store that the files are in, since going back is what helps it; an object that isn't the company's, which
is its owner's to delete; an upload that only a newer build can read. For each look the broker reads about
the whole bucket from disk, so the next one comes an hour later. What still keeps it there a day past its
time won't go by itself, and an alarm says so.

**Each server of the broker gives the room again for its own copy.** One that lacks it keeps a copy that
takes no file from the moment that it leads. So no file goes there while one of them says that it has
none, and no first one while one runs and doesn't write its copy at all. They are asked at each look, and
nothing is remembered: another node may have taken the room away since.

**Deleting the stream**, or each file by its name, has no such number: a deletion that comes late takes
the files that are back. **A bucket of another name for each return** is one more that a backup, a
restore and whoever reads the broker have to be told of.
