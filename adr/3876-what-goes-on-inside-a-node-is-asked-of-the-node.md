# ADR-3876: What goes on inside a node is asked of the node

- **Status:** accepted
- **Authority:** `internal/nodelog`
- **Enforced-by:**
  - `internal/nodelog.TestTheNextProcessAnswersWithTheLastOnesLines`
  - `internal/nodelog.TestGoingOnFromAPageGivesEveryLineOnce`
  - `internal/logging.TestTheNodesOwnCopyIsTheSameWhateverTheLogIsSetTo`
  - `internal/logging.TestEveryLogLineIsRedacted`
  - `internal/engine.TestWhatANodeLoggedIsReadFromAnyOther`
  - `internal/engine.TestNoLogIsMadeUp`
  - `internal/api.TestAnAdminReadsADownNodesLogAtItsOwnAddress`
  - `internal/api.TestALogThatCantBeReadSaysWhy`
  - `internal/assistant/catalog.TestAGenericReadIsFencedAtTheTrustItsRouteEarns`
  - `internal/api/queries.TestTheAdvisorAsksForTheSentencesOfALog`
  - `internal/engine.TestWhatRunsOnANodeIsReadFromAnyOther`
  - `internal/engine.TestWhatAnEngineIsBusyWithIsReadFromAnyOther`
  - `internal/api.TestAnAdminReadsADownNodesProgramsAtItsOwnAddress`
  - `internal/machine.TestAProgramIsWhoseItRunsFor`
  - `internal/machine.TestTheMachineIsWatchedForItsTime`
  - `internal/api/queries.TestTheAdvisorsModelIsToldOfNobody`
- **Tag-status:** unreleased

## The decision

Whoever finds a node slow or failing, a person or a model, has its figures and its alarms, and
next wants to know what goes on inside it. They ask the node, through any node, the way
[an order reaches it](3395-a-node-restarts-when-the-fleet-can-spare-it.md), and it answers for
itself. Where its engine can't run, what stands in for it answers.

**An answer is a read with a name and a bound**: what the node logged, in a window, at a level,
so many lines at most. It is never a command, a path to a file or a shell. Asking changes nothing,
and it takes what seeing how the nodes are takes. Something else that a node knows of itself is
one more such read.

**What it answers from it keeps itself**, on the disk that its store is on, in a small part of it
that no setting changes. It says how far back that goes, and why where it can't answer: no answer
is ever one with nothing in it for that.

What an answer quotes may come from outside the company, a vendor's refusal for one. So a model
reads it as outside words. And a line can name who did something. The Advisor's model, which is told
of nobody, asks for less of it: what failed, and what the engine says of that.

## Why the obvious alternatives are wrong

**A shell on the machine**, over SSH or through a program of ours, answers any question. It also
does anything, and what a model does with it is held by nothing but its own judgement. It takes an
account on each machine, which somebody who runs Crewlet from the dashboard needn't have, and on a
container platform there may be no such machine to get in to.

**Every node's log in one place.** Whoever runs a log system sends it there already. For everybody
else it would be on the broker or in the store that the company's work runs on, thousands of
lines an hour, kept on every node. And a node that can't reach the others is the one that is asked
about.

**The last lines, in memory**, end with the process, and what it said before it ended is what
somebody wants to read.

**The log where the operator sends it** is a terminal, a journal, a file or a collector, in the
format and at the level they chose. A node can read some of these, and at `error` none of what led
up to it.

## What this does not decide

Where Ask Crewlet itself runs, and what it may do there. Nor what the machine keeps for itself, the
kernel's log or another program's: a node answers for what it knows.
