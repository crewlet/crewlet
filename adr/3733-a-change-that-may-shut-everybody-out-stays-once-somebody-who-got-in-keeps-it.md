# ADR-3733: A change that may shut everybody out stays once somebody who got in keeps it

- **Status:** accepted
- **Authority:** `internal/settingsfile`
- **Enforced-by:**
  - `internal/config.TestTheGuideNamesWhatMayShutEverybodyOut`
  - `internal/settingsfile.TestAChangeSaysByWhenItHasToBeKept`
  - `internal/engine.TestAChangeThatMayShutEverybodyOutNeedsKeeping`
  - `internal/engine.TestANodeSaysWhichChangeHasToBeKept`
  - `internal/engine.TestANodeKeepsAChangeForWhoeverMayMakeIt`
  - `internal/engine.TestANodeGoesBackFromAChangeThatNobodyKeeps`
  - `internal/engine.TestANodeThatGoesBackKeepsWhatItsCopiesAloneHold`
  - `internal/engine.TestANodeThatGoesBackStaysForItsLastWholeCopies`
  - `internal/engine.TestANodeThatWasToldToGoIsLeftToThat`
  - `internal/engine.TestARestartIsCheckedWithTheFileItGoesBackTo`
  - `internal/api.TestANodeIsToldToKeepItsSettings`
  - `internal/api.TestWhoGetsInToANodeIsAPersonsToChange`
  - `cmd/crewlet.TestAChangeThatMayShutEverybodyOutWaitsForSomebody`
  - `cmd/crewlet.TestOnlyAChangeThatIsSettledIsKept`
  - `cmd/crewlet.TestWaitingForAChangeEndsAsItIsKeptOrNot`
  - `cmd/crewlet.TestACommandFollowsANodeToItsNewPort`
  - `cmd/crewlet.TestANodeThatIsMovedWaitsForSomebodyWhoGetsIn`
- **Tag-status:** unreleased

## The decision

A node keeps a change of its settings once it is at work with it
([ADR-3714](3714-a-node-keeps-changed-settings-only-once-it-is-at-work-with-them.md)). For a
change of who gets in to it, or where, that proves nothing: with a wrong sign-in, or an address
that nobody reaches, the node is at work and everybody is outside. Then only whoever has an
account on its machine could take the change back.

So such a change of the only node that takes requests stays once somebody who got in with it has
the node keep it. They have ten minutes from the moment the node is at work with it, as long as
the node has to get there. Where nobody does, it restarts by itself with what its file held
before. A restart, a stop or a crash before that goes back as well.

**The word is a request of its own**, and passes all that a change back would have to: the same
permission, the same recent proof of who asks, and a person or the node's own token where the
change moved what only they may change. That is what has to hold, since whoever can send it could
take the change back too. Nothing else is taken for it.

**A node that has company asks nobody.** Whoever gets in to another one can change this one back.
Who else takes requests is read as the change is judged, and again as the node is at work with
it: one that was stopped tries it whenever somebody starts it, and may be alone by then. Where
either finds nobody, or can't be told, the node asks.

**Going back is a restart like any other**: the rest of the fleet has to spare the node, and the
file has to be one it would start with. For the rest of the fleet it waits ten more minutes and
then goes all the same, since nobody may get in to end what holds it, a node that was stopped for
a week say. A start that would fail holds it for good. A node that nobody gets in to still does
the work of its agents, and one that is down does nothing.

**So does another node's copy that is known to lack messages** which this node's own copy holds,
where no third member still writes and holds that stream whole: going could lose them, and nobody
was asked. For a node that has just come back from a crash it
waits too, since its copies may still turn out to lack some: two minutes after each crash, and four
minutes past its own ten at most, or two nodes that crash in turn would hold it for hours. Where no
look can tell any more, the node goes ten minutes after the last one that could, and logs that
messages may be lost. A copy that nobody can look at may be one of a node that never comes back,
and would hold this one for good.

**And so do copies of its own that it no longer writes and that are known to be the last whole
ones**, which the restart would start again ([ADR-3395](3395-a-node-restarts-when-the-fleet-can-spare-it.md)).
No other copy will ever make up for them, so the node stays on the changed settings until somebody
comes, and its alarm says so on every node. Where they only may be the last ones it goes after the
ten minutes. A copy that stops once the node is on its way down holds it in neither case, however
soon it went: nobody may get in to force a node that stands drained.

## Why the obvious alternatives are wrong

**Taking any request that gets in for the word** asks nobody for anything. But a monitor, a
script with its own token and a browser that was signed in before all get in where the changed
sign-in lets no person in, and the change would stay because of them.

**The node trying its own address** sees the way from its own machine. What shuts people out is
mostly between them and the node: a name, a proxy, a firewall, a certificate.

**A warning beside the change** is read before it, by somebody who takes the change to be right.

**Asking for every change** has somebody wait for each, where a node can tell by itself whether it
does its work.

**Another time.** Ten minutes is what a router gives for the same word by default
([Junos](https://www.juniper.net/documentation/us/en/software/junos/netconf/topics/task/netconf-configuration-committing-with-confirmation.html)).
Two, as [`netplan try`](https://netplan.readthedocs.io/en/latest/netplan-try/) gives, are for
somebody at the terminal of that machine, and not for one who has to find out why a sign-in
fails.

## What this does not decide

A wrong change that somebody makes on every node, one after another, and tries on none: each of
them had company as it was changed. The guide has them sign in at the first before the next.

How a page asks for the word, and whether a node is reached by everybody who should reach it: one
person who gets in is enough.
