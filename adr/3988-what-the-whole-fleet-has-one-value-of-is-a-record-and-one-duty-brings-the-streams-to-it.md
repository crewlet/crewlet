# ADR-3988: What the whole fleet has one value of is a record, and one duty brings the streams to it

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/coord/kv.TestFleetContract`
  - `internal/coord/kv.TestABucketKeepsItsCopiesWhateverANodesFileSays`
  - `internal/objstore/natsobj.TestABucketKeepsItsCopiesWhateverANodesFileSays`
  - `internal/config.TestTheFleetsSettingsGoBeforeANodesOwn`
  - `internal/queue/jetstream.TestWhatTheFleetHasOneValueOfRefusesNoNode`
  - `internal/queue/jetstream.TestFewerCopiesAreGoneByAtOnce`
  - `internal/queue/jetstream.TestCopiesAreMarkedUntilTheyAreThere`
  - `internal/queue/jetstream.TestAStreamsSizeChangesAlone`
  - `internal/queue/jetstream.TestAStartNeedsEveryMemberOnlyToPlaceAStream`
  - `internal/queue/jetstream/jetstreamtest.TestAStreamsCopiesChangeWhileItIsWritten`
  - `internal/queue/jetstream/jetstreamtest.TestAMemberThatIsAwayHoldsNoStreamUp`
  - `internal/queue/jetstream/jetstreamtest.TestAServerThatPromisedTooMuchTakesNoChange`
  - `internal/queue/jetstream/jetstreamtest.TestAReaderIsMadeOnceItsLogFitsItsServers`
  - `internal/engine.TestCopiesAreMadeOneStreamAtATime`
  - `internal/engine.TestCopiesCountWhoeverAskedForThem`
  - `internal/engine.TestNoServerIsFilledByACopy`
  - `internal/engine.TestAServerKeepsATenthOfWhatItMayStoreFree`
  - `internal/engine.TestNoCopyIsGivenUpThatMayBeTheLastWholeOne`
  - `internal/shortcopy.TestACopyIsVouchedForOnceItWasHeldAgainstEveryOther`
  - `internal/engine.TestAStreamAsksForNoMoreCopiesThanItHasServers`
  - `internal/engine.TestHowManyCopiesThereWereIsKeptBeforeAnyIsGivenUp`
  - `internal/engine.TestNoStreamAsksForFewerCopiesThanANodeGoesBy`
  - `internal/engine.TestNothingIsChangedThatAServerWouldRefuse`
  - `internal/engine.TestASettingIsThereOnceEachServerHasIt`
  - `internal/engine.TestNoStreamWaitsForOneThatCannotGoOn`
  - `internal/engine.TestAnotherHolderGoesOnFromWhatTheStreamsSay`
  - `internal/engine.TestEverySettingOfTheFleetIsBroughtAbout`
  - `internal/engine.TestAStreamIsMadeSmallerOnlyWhileItHoldsLittle`
  - `internal/engine.TestANodeMakesItsStreamsWithWhatTheFleetHasSet`
  - `internal/engine.TestASyncWindowNeedsTheFleetToKeepThreeCopies`
  - `internal/engine.TestNoNodeLosesTheCopiesItGoesBy`
  - `internal/engine.TestAChangeOfTheFleetsSettingsIsOneRecord`
  - `internal/e2e.TestAFleetOfThree`
- **Measured:** three members on one machine, twelve writers and four readers, 68 seconds in which a log's configuration was written 97 times: 358,877 records acknowledged, as many in the log and no gap in it, none of 20,000 looked up missing, an append's p99 at 2.9 ms. A stream has three copies 5.9 to 7.1 s after it had one, and one 0.76 s after it had three.
- **Tag-status:** unreleased

## The decision

How many copies the fleet's streams have, how long the company's events are kept, and how large
each log and the bucket of the company's files may get stood in every node's file, though a
fleet has one broker and each stream one configuration. So the files had to agree: a node whose
file gave another number of copies, or another age, was refused at its start, and another size
of a log did nothing. A change took a restart of every node, and for a log's size a stop of the
company's writes.

Now it is one record in the coordination store, written by compare-and-set, with who changed it
and when. One node at a time, which holds the duty `fleet-settings`, compares what each stream
has with what the record says and writes the difference: at once where the record changed, and
every half minute besides. A second record, which that node alone writes, says how far the
streams have come and what the rest wait for.

**What is kept is where the streams are to get to, never the steps there.** Whoever takes the
duty over begins with a look. A write that its last holder sent late is found at the next look
and put right. Taking a change back is another change.

**The record goes before a node's file, whose value is what a new stream is made with where
nothing is set.** No node is refused over it: an alarm names the file that asks for something
else, and the command that sets that for all. A record of more copies than there are servers
keeps no node from starting either: a stream it makes gets as many as the record's own bucket
has, and comes to the rest with the others.

**What can't be done yet is taken, and says what it waits for.** Only fewer copies than a
running node rests on are refused: one whose `stream.sync` lets its disk fall behind what it
has acknowledged has them make up for that.

**Copies are made one stream at a time, the smallest first.** They cross the links that the
company's work crosses, and most streams are small, so most of them are safe soon. One whose
copy comes no nearer holds up nobody else's.

**A number that was asked for is no copies yet.** The write that raises it marks on the stream
how many it surely has, and the mark goes up as each new copy holds everything, by its own
server's word and by the leader's. So a node that starts in the middle, or takes the duty over,
goes by the copies that are there.

**No copy fills a server.** The broker asks only of a stream with a ceiling whether a copy fits,
and most have none, while a server past its limit takes no write at all. So a copy waits until
each server that could be given it keeps a tenth of what it may store free with it.

**No copy is given up that may be the last whole one.** The broker keeps the copy that leads, whatever
it holds, and deletes the others for good, while a crash can leave any of them short. So a stream
keeps its copies until each that may lead is known to hold all that any other does, by the word of a
server that has held them against its own.

**No stream asks for more copies than it has servers.** One that lost a server for good takes no new
reader: the broker keeps a reader's place in as many copies as the stream asks for, and refuses it
where fewer servers have the stream. That holds until it counts another server, five minutes after a
removal at the earliest, and in a fleet of two for good. An agent that is hired would get no mailbox,
and a node that has to make its readers anew couldn't start. So each stream is made to ask for as many
as it has, which gives up nothing, and is raised again with the rest once there is room. What it comes
back to is the record's number. Where nobody ever gave one, that is written first, as the most that any
stream had and as Crewlet's own change, for nothing else would say it afterwards.

**No stream changes while one of its servers would refuse it.** Each server holds a change against its
own store, and what one refuses the others have all the same. One that lacks the room for a larger log
refuses that, and one that may store less than its streams may take refuses even a shorter age. It runs
its copy on as it was, and doesn't open it at its next start. So the change waits and names that server.
A setting is there once each server that runs says that its own copy has it.

**No stream is made smaller than leaves it room to write.** A full one refuses what is new, so
one that holds too much stays as it is until its trim, or the files' deletion, has brought it
down. Nobody has to do anything for that, and no alarm says it.

## Why the obvious alternatives are wrong

**The node that takes the request writing the streams itself.** It can end between two of
them, copies take minutes to be made, and a stream made later would be as its maker's file
says.

**A job whose steps are kept and gone on with after a crash.** Each step would have to be
looked up again anyway, since a write that nobody answered may have been carried out. How far
it is the streams say themselves.

**A write that only the duty's holder can make.** The broker takes no condition on a change of
a stream's configuration. What a late one takes back is found at the next look, as far as the
record has a value for it.

**Stopping the company's writes while a log gets another size.** It kept a late write of the old
size from landing after the new one. But such a write is put right at the next look, and nothing
is lost meanwhile: a log refuses what it has no room for, and never drops what it holds.

**Checking better that the files agree.** What costs is the restart of every node, not the
check.

**Taking the first node's value over into the record.** Nobody could tell it from what somebody
decided, and every other file would be wrong for a reason that nobody gave.

**Keeping on each stream how many copies it had** when it lost a server. That is a second place that
says what the streams are to come to, which nobody sees and no command changes.

**Asking for fewer copies of each new reader**, and leaving the streams as they are. Every reader ever
made meanwhile would have to be found and raised by itself later, and a new stream is refused as well.

**Refusing a removal that leaves fewer servers than copies.** A fleet of three whose machine died could
never be rid of it.

## What this does not decide

Which settings these are, and what a change of one may be (`go doc ./internal/config
FleetSettings`). What each node has for itself is its file's, and changes as
[ADR-3714](3714-a-node-keeps-changed-settings-only-once-it-is-at-work-with-them.md) has it.
