# ADR-4137: A node's removal is one wish on record that one duty carries out

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/coord/kv.TestFleetContract`
  - `internal/coord.TestANodeIsGoneOnceItIsOutAndUntilItWritesAgain`
  - `internal/coord.TestANodeThatLeftIsToStayOut`
  - `internal/coord.TestWhatARemovalGivesUpIsWhatWasNamed`
  - `internal/queue/jetstream.TestAMemberAsksOnlyWhereAnotherListens`
  - `internal/queue/jetstream.TestWhomAGroupDecidesWithout`
  - `internal/queue/jetstream/jetstreamtest.TestAServersCopiesMoveWhileTheyAreWritten`
  - `internal/queue/jetstream/jetstreamtest.TestACopyThatNobodyElseCanTakeStays`
  - `internal/queue/jetstream/jetstreamtest.TestAServerThatPromisedTooMuchCanBeEmptied`
  - `internal/queue/jetstream/jetstreamtest.TestAServerAsksWhetherItMayJoin`
  - `internal/queue/jetstream/jetstreamtest.TestAMemberThatHearsOfItsRemovalStartsOver`
  - `internal/queue/jetstream/jetstreamtest.TestAMemberIsReadyOnceItKnowsWhatChangedWhileItWasAway`
  - `internal/engine.TestARemovalGoesItsWholeWay`
  - `internal/engine.TestAnotherHolderGoesOnFromTheRecord`
  - `internal/engine.TestWhatARemovalWaitsForIsOnItsRecord`
  - `internal/engine.TestARemovalUnderWayGoesPastALossOnceSomebodySaysSo`
  - `internal/engine.TestARemovalThatWentGivesNothingUpThatWasOnlyToBeMadeSureOf`
  - `internal/engine.TestARoleThatOnlyTheNodeHasSinceIsGivenUpByItself`
  - `internal/engine.TestANodeGoesWithoutTheRolesThatItsRemovalGivesUp`
  - `internal/engine.TestWhatWasGivenUpOfADeadNodeIsNotOnceItRunsAgain`
  - `internal/engine.TestRemovalsGoOneAfterAnother`
  - `internal/engine.TestTheRemovalOfADeadNodeWaitsForNoOther`
  - `internal/engine.TestWhoSeesToTheRemovalsKnowsWhomTheLogsCount`
  - `internal/engine.TestANodeThatGoesForGoodKeepsNothingThatTheOthersLack`
  - `internal/engine.TestANodeIsKeptOutFromWhenItWent`
  - `internal/engine.TestARemovedNodeEndsAsItStarts`
  - `internal/engine.TestARemovedNodeWhoseEngineFailsStaysDown`
  - `internal/engine.TestOneThatCannotRunIsKeptUntilItWasRemoved`
  - `internal/engine.TestNobodyIsBackWhileTheLogsCannotBeRead`
  - `internal/engine.TestOneThatWasOutGoesOnceMoreWhereItCameBack`
  - `internal/engine.TestOneThatGoesOnceMoreStaysOut`
  - `internal/engine.TestANodeThatIsHadBackAsItGoesDownRestarts`
  - `internal/engine.TestWhatComesNextForANodeThatGoes`
  - `internal/engine.TestWhatComesNextForANodeThatComesBack`
  - `internal/engine.TestWhatRemovingANodeComesTo`
  - `internal/engine.TestNoNodeGoesByWhoseCopyAnotherGoes`
  - `internal/engine.TestWhatARemovedServerLeavesIsSeenToAtOnce`
  - `internal/engine.TestNobodyStartsANodeThatIsToStayOut`
  - `internal/engine.TestARemovedNodeIsNotReadmittedToTheLogsAlone`
  - `internal/engine.TestOnlyARemovalThatSomebodyCanSeeToIsSaidToWait`
  - `cmd/crewlet.TestAnEngineOfARemovedNodeStaysDown`
  - `internal/e2e.TestAFleetOfThree`
- **Measured:** four of the broker's servers in one process, with four writers. Each of twelve streams was with another server 0.73 to 7.8 s after it was asked to, one of 300 MB after 6.9 to 7.6 s, and nothing acknowledged was lost. A start that asks first whether it may join took 62 ms with the question, one that was told to stay out ended after 42 ms, and one beside servers that couldn't answer went on after 4.05 s.
- **Tag-status:** unreleased

## The decision

A node that was gone for good went on counting. The broker's servers needed its vote, and every
state log kept what it hadn't read yet, as did whatever else is kept until each node has read it.
Each of these had a command of its own, in an order that only a guide gave, and what nobody but
that node had a copy of was lost with its machine.

Now somebody says once that a node is no part of the fleet any more. That is one record in the
coordination store, with who said it and when. One node at a time, which holds the duty
`node-removals`, carries it out: the others are given the copies that the node keeps, it finishes
its work and goes down, and neither the broker's servers nor a state log counts it.

**Each look goes by what is so, not by the step.** The step on the record is for people, and for
the node itself. What comes next is worked out at every look, from where the node, its copies, the
broker's servers and the logs stand. So whoever takes the duty over goes on, and a step that was
done already costs nothing. It can go back too: a new stream lands on the server that was just
emptied, and is moved in its turn. Only a node that knows whom the logs count has the duty: one
whose copy of them hasn't caught up, or which they count no more, leaves it to another.

**The copies move one stream at a time, the smallest first.** Each waits until every other copy
that may lead is known to be whole, and until each server that could be given it keeps a tenth of
what it may store free, as a copy that is made does
([ADR-3988](3988-what-the-whole-fleet-has-one-value-of-is-a-record-and-one-duty-brings-the-streams-to-it.md)).
One that nobody else can take, as in a fleet of three, stays until the node goes down. Its stream is
kept in one copy less from then on, until there is another server.

**What the company can't do without is refused, and looked at again at each step**: a node without
which fewer than two are left to keep the company's data, or fewer copies of it than one of them
needs, too few of the broker's servers run to decide anything, or none does the fleet's own work.
Nothing gets past that, since nobody would be left to finish the removal or to take it back. Whoever
is being removed counts as gone already.

**What the company would lose with it takes a word for that loss.** There are two. A role that only
this node has is given up by `without_roles`, and what a node that is down may have alone, a stream
or all of the company's data, by `without_copies`. A node that runs loses neither: whatever only it
has is waited for, until others have it. The check names each thing that is lost, and just that goes
on the record: a role by its name, and copies for as long as the node is down. So nobody gives up
what they weren't told of, then or later.

**The node judges for itself before it goes**, as one that is stopped does, and by its own copies:
all that it has, others have too. It is kept out from then on, and not from when it was told.

**Those that run go one after another, and one that is down waits for none of them.** Of two that
went at once each would be given the other's copies. But one that runs may have to wait for just the
dead one, which the broker's servers still count.

**A removal stands until somebody takes it back.** What is kept until each node has read it waits
for every id that ever wrote its position, so the record is what says that this one is waited for
no longer.

**The removed node keeps itself out, by asking.** Its file names the others still, so whatever starts
it again would have it join them, and a server that joins counts. So each start asks those that
listen, before it joins, and one that is to stay out goes down and stays there. Where nobody answers
within four seconds the start goes on: all of a fleet's nodes may be starting at once. It asks again
once the broker's servers can answer, and stays up only while those that are to stay could decide
nothing without it: of two removed nodes that start together neither counts on the other. A node whose
engine fails before it can ask would be started on and on, so what stands in for the engine asks too.

**Having it back is the same record**, which says then that the node returns. It may start, restarts
where it was still going down, and is counted again once it has caught up with what the logs keep.
The record goes only once it runs, though no log may have evicted it: what stands in for a server that
went stays down until it is told to start, and may reach nobody just then.
For up to a minute the broker's other servers may tell it once more that it was taken out, and it
leaves them then as if that were new. Its broker starts over until they no longer do.

## Why the obvious alternatives are wrong

**One word that forces it**, whatever is in the way. What that gives up is only known at each step,
so whoever accepted that a role is missing would also have thrown away a stream that another server
could have been given a moment later. A word for one loss that holds for good has the same fault:
what it was said of may run again meanwhile, and have something else to lose by the time it dies.

**Keeping it out from when it is told to go.** It may find that the fleet can't spare it, or its
machine may fail first. The others may be unable to decide anything without it then, and it couldn't
be started.

**Asking after the join** is too late. Beside a fleet of three with one down, a server that joins for
a second makes four that have to agree, and once it is down again two of them are up. Nothing is
written then, and nobody can take it out any more.

**The others turning it away.** A server that joins the broker's cluster gives the fleet's key and an
id made at random, so nobody can tell which one it is.

**Its own disk saying so.** Many a node is removed because it is down, and nothing can be written
there.

**Emptying the server in one sweep**, which the broker can do. It bars that server from each stream
that nobody else could take until that one has all its copies elsewhere. In a fleet of three that is
never, so a removal that somebody takes back would leave the server without its copies for good.

**Forgetting the id once it is out.** The next start would have it join, and all that is kept until
each node has read it would wait for it once more.

## What this does not decide

What becomes of its disk. Nothing is deleted there while the node stays out. A node that is only to
be down for a while is stopped
([ADR-3625](3625-a-stopped-node-stays-down-until-somebody-starts-it.md)). One that the state logs
alone are not to wait for is evicted from them (`crewlet retention evict`), and stays in the fleet.
