# ADR-3395: A node restarts when the fleet can spare it

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestOfNodesToldAtOnceOneGoes`
  - `internal/engine.TestARestartTheBrokerCannotSpareIsRefused`
  - `internal/engine.TestANodeGoesOnlyWhileTheBrokerGoesOnWithoutIt`
  - `internal/engine.TestADrainedNodeGoesOnceTheFleetCanSpareIt`
  - `internal/engine.TestAStopIsNotHeldUpByTheFleet`
  - `internal/engine.TestAnOrderReplayedAfterTheNodeRestartedDoesNothing`
  - `internal/coord.TestOnlyANodeThatStandsAwayHoldsTheOthers`
  - `internal/engine.TestANodeStaysWhileAnothersCopyLacksMessages`
  - `internal/engine.TestANodeWhoseCopyStoppedGoesPastOneThatWaitsForIt`
  - `internal/engine.TestNoTwoNodesWaitForEachOtherForGood`
  - `internal/engine.TestNothingStartsTheLastWholeCopiesAgainByItself`
  - `internal/engine.TestANodeStaysForACopyThatStopsWhileItDrains`
  - `internal/shortcopy.TestAStoppedCopyIsTheLastWholeOneUntilAnotherHoldsAsMuch`
  - `internal/engine.TestNoWalkTakesTheLastOfAnything`
  - `internal/engine.TestTwoThatWaitedForWhatIsOverGoOneAfterTheOther`
  - `internal/engine.TestOfTwoThatWaitOneClaimsItsTurn`
  - `internal/engine.TestAStopGoesBeforeARestartThatWaits`
  - `internal/shortcopy.TestAMemberStaysWhileACopyCantBeCompared`
  - `internal/engine.TestANodeAsksByWhatItGoesFor`
  - `internal/engine.TestANodeIsRestartedBeforeItIsStoppedWhereItsListStopped`
  - `internal/shortcopy.TestWhatTheOthersLackIsFoundAtOnce`
  - `internal/engineparent.TestAProgramSaysWhetherItWouldStart`
  - `cmd/crewlet.TestACheckRefusesWhatTheStartWould`
  - `internal/engine.TestWhatRunsANodeIsWhatItsLeaseOrTheRecordNames`
  - `internal/engine.TestANodeThatDrainsIsAskedForItsBoxes`
  - `internal/engine.TestAStartNobodyOrderedIsOnTheRecord`
  - `internal/engine.TestAStartedNodeIsAwayUntilItHoldsItsPresence`
  - `internal/engine.TestANodeThatMovesAsItIsLookedForIsFound`
  - `internal/engine.TestABrokerNamesTheProcessItsEngineIs`
  - `internal/engine.TestANodeIsSeenByItsLeaseOrTheRecord`
  - `internal/engine.TestAnAdmissionIsJudgedByWhereItsNodeIs`
  - `internal/engine.TestANodeTakesBackWhatItsCrashedProcessLeft`
- **Tag-status:** unreleased

## The decision

A person tells any node to restart or drain, through any other. The node told
judges the order and carries it out itself.

It goes while no other node is away and, to go down, while the broker neither
stops nor loses a message without it: the other copies of everything the node
holds one of are a majority, and none of them lacks what the node's own holds.
And to go down it has its next start checked, by the program that will make it:
the one installed now, which another release may have replaced, says whether the
node's files, its flags and its keyring let it start.

It asks all of this when it is told, and again once it has drained, and waits for
the second answer still serving. A person can force either. Whatever runs the node
can stop it at any time: the rule holds up an order, never a machine.

Who is away is one record for the whole fleet, written by compare-and-set, with
an entry for every node that takes no work, whatever sent it away: a node that
crashed is on it from its next start until it takes work again. An entry
stands while the node's process renews it, and a restart's last write gives the
node ten minutes to come back.

A node's presence lease says that it takes work, and that record what the nodes
without one do. A drained node may stay up for days, serving and driving the boxes
its agents' jobs run in. So whatever is decided from a node having gone, or asked
of the process that runs it, reads both. A state that only a later build knows
counts as running, since a job that was given up can't be taken back.

What a node says counts for the process that says it. The lease of a process that was
killed stands until it lapses, and the next one is on the record before it asks for
that lease and until it holds it, so where the two name different processes the record
names the one that is there. And a member of the broker counts toward a majority only
where the process that runs it runs its node's engine: each broker's answer names it.

A majority refuses nothing where waiting wouldn't help: what is kept in one copy
or two stops without any one of them, whenever it goes. A node that is to stay down
doesn't go then ([ADR-3625](3625-a-stopped-node-stays-down-until-somebody-starts-it.md)).
And a copy that the node's own broker no longer writes counts for neither rule, since
only its next start mends that.

**That start can cut such a copy down to what the others hold.** So where it may be the
last whole one, nothing starts the node again by itself: a restart and a change of its
settings are refused, and a node that was told to restart before its copy stopped stays.
The node knows of the others' copies what it found while it still wrote its own. They are
known to lack messages where the last look found that, and whole where it did and their
node is up and has gone as far since. **Whole is a word on one copy, and any start can put
another in its place**, a short leader's: so one whose node was away since is whole only by
what it shows after that, unless no other copy was short or unknown. Of any other it can't
be told. A whole copy elsewhere lets the restart go. Without one the refusal says which of
the two it is, and a stop goes: after that nobody starts the node who wasn't told
([ADR-3625](3625-a-stopped-node-stays-down-until-somebody-starts-it.md)).

**Every such refusal names a way that works**, since it can stand until somebody acts. A
node that is down comes first, where its start can tell and can't cut its own copy down.
Then comes copying the node's store while it runs, which can be done because nothing writes
these copies any more, and forcing the restart after that. Force is named behind the copying
and never alone, so nothing offers it as a switch of its own. **It is a word on the copies
that had stopped when it was given**: for one that stops later the node stays, and is forced
anew. A forced restart leaves the same warning as a stop.

A copy that another node's broker no longer writes is none of the majority, though
the stream's leader calls it level: that node goes first. A node that has such a
copy itself doesn't wait for another's, nor for a node that was told to restart and
only waits, or the two would wait for each other. The one that waits still runs, so
one goes at a time all the same. So does one that somebody drained, whose own restart
may be waiting for this one's.

Of two that have drained and only wait, neither holds the other, to restart or to stay
down. What each waited for may be over by then, and they would wait for each other alone.
Each claims its turn in the one write that finds nobody else going. A stop may go before
a restart that way, which then waits for the stopped node's start.

Two kinds of pair still hold each other, for what one of them can't tell. Two that no
longer write the list and don't hear each other's broker can't tell whether the other runs
on, and a person ends that. And one whose copy lacks messages, beside one that no longer
writes the list, waits until it has found that the other's copy holds more. Measured on
three members, that took 13 seconds at most, with 1 or 3 messages lost and up to some 500
written a second, or 9 lost and up to 3,737. With 9 lost and some 10,000 written a second
without a pause, it wasn't found in 60 seconds: that lasts until the writing pauses or a
person forces the node.

Where copies can't be compared at all, that wait has no end of its own. The short node never
learns that the other holds what it lacks, and the other is held by the short copy. Not
knowing isn't a yes, so a person ends it: they start a node whose copy can be compared, or
force the short one, which its refusal offers. Where two others each lack what the other
holds, forcing is offered for neither, and may lose messages if the copy that can't be
compared lacks them too. A broker that no longer writes the list doesn't step aside either
while the others' copies can't be compared. No broker was seen whose copies never can, and
whether one can be is not known.

The cluster's list of streams counts as a stream does. A node whose broker no longer
writes it still writes its streams' copies, and may hold the only whole one of some.
So it is judged like any other. But no copy can be refilled meanwhile, except by its
own node's start. So a node whose copy lacks messages waits for none that holds them,
whatever that one no longer writes, since that one waits for it. Nor does it wait for a
node that starts, or whose engine failed, once that node's broker is up: that engine can't
run before the list is written again, which waits for just this node. The broker is
counted for its copies instead, so the majority stays the bound.

A copy that lacks what a third member still writes and holds whole keeps neither of the
two: a node with a copy that is no longer written, or one that only its own start fills.
Two that are short crosswise, or three in a ring, would wait for each other. It keeps
every other node.

A member that comes back after a crash can show a whole copy which its broker cuts seconds
later. So each says how the run before ended, and after any end but a clean stop its copy
counts as whole once looks half a minute apart found it so and none between found it short.
Until then no other node goes, two minutes at most after each such start: a copy that no
look could tell of by then is one that can't be compared. A member that keeps crashing has
the others wait anew each time, since any of its crashes may have cost it messages. Where a
start comes within ten minutes of the last the refusal says so and offers to force. **While
any member is on its first such start no refusal offers that**, whatever it is for: within
two minutes its copies are told of, or it has started again.

One found to lack messages holds the others until it is proven whole in that way, a filled
one too, however long it takes. A clean stop mends nothing: it ends a crash only for copies that were
proven whole beside every other member's by then. After any other the next start counts as
one after a crash, for all of that node's copies.

Of a mailbox no single look is sure. Its members drop what was acknowledged at different
moments: under steady load a whole copy looked short in up to a fifth of the looks, and a
short one whole in up to a third (measured). So one in doubt is looked at for ten seconds,
four times a second. It lacks messages where fewer than a quarter of the looks that could tell
showed it whole. It is whole only where six more that showed it short wouldn't change that,
since of slow answers a handful can tell. In between nothing is told. So 2 of 292 such spans
over whole copies were wrong, and none of 421 over copies that lacked four messages. A copy can
stay short for days, so the next look comes a minute after one that found it so, and at once
only while a member has just come back from a crash. So a refusal for a mailbox alone offers
to force, unless a member is on its first start. One for a log or a bucket never does.

Until that broker restarts, no node that starts gets up, since it is refused what a
start asks for. So the node with the stopped list waits only for what can finish
without its restart: not for one that is down or isn't up yet, nor for a copy that only
a leader whose own list stopped can take in, but for a copy that catches up. Of a node
that went to be started again it waits for the broker, ten minutes at most, or both
would be down at once. One that was told to stop owes no return, so it waits until that
one is down and no longer. The node with the stopped list waits for one whose broker has
switched its streams off, and so that one goes by the same rule for as long as another's
list is stopped.

A node that goes past others for any of this asks the broker's other members last of
all only whether another one goes too (`internal/brokerleave`): a majority of them may be
waiting for just its start.

All of this is for a restart, which mends what stopped. A stop mends nothing until
somebody starts the node, so it goes past nobody but one that only waits, once it has
waited itself. And a node whose own broker no longer writes the list isn't stopped at all
until it was restarted: that broker refuses what a stop is judged by, for as long as it
runs.

Nor do the leases say who runs meanwhile. A claim can't be read back, so nodes that run
lose their presence. Each member's own broker then says which process runs it, for the
majority and for whoever passes an order on.

How the copies stand is read from the brokers' own counts, asked of each member. The
listing comes from the one that leads the list: there may be none, and a member that
no longer writes the list refuses it before the leader answers, whoever asks.

## Why the obvious alternatives are wrong

**Leaving it to what runs the nodes** works until two things run them. A
Kubernetes disruption budget counts pods. It doesn't know which copies of a
stream are level, and nothing outside it knows what it is doing.

**A lock the restarting node takes** is held by nobody while a machine stops a
node, which is when a second one mustn't go. And once its holder dies, it either
stays held or is given up with the node still down.

**Counting who is present** isn't one step with going: of two nodes told at
once, each finds the other there and goes.

**Taking a node that holds no presence for one that is gone** gives up the jobs of
every node somebody drains, and runs them twice: a drain gives the lease up first, so
that no work comes while it waits for what it has.

**A drained node that keeps its lease** would be handed work by everybody who finds
work's next home by it.

**Leaving a start that nobody ordered off the record**, since nobody waits for that
one, lets a second node go while the first isn't back. A disruption budget counts a pod
that isn't ready yet for the same reason.

**Counting a broker that answers for a node that runs** has a node which is starting
free another to go. Its broker answers, and has caught up, well before its engine runs,
and goes with it where the start fails.

**One node that restarts the others** has to be running to do it, and has to be
restarted too.

**Letting the next start find out** leaves a node down over what it could have said
while it ran: a line somebody half edited, a key that is gone from Vault, a release
that reads the file another way. And a process that judged its own next start would
read the file as the release that goes does, not the one that comes.

**Asking once** isn't enough, since a drain takes as long as an agent's turn.

**Waiting for the alarm of a short copy** isn't either. It takes a minute from the
member's start, and in that minute the last node that holds a message can go. So
the node that would go compares the copies itself.

## What this does not decide

Who may give the order. What only a start can find: that its store doesn't open, its
log file isn't its own to write, or a port is taken. What a node does while its engine
can't start
([ADR-3451](3451-a-node-whose-engine-cannot-run-says-so-and-tries-again.md)). In what
order a fleet is upgraded.
