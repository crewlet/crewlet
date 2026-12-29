# ADR-4278: Every data node holds Worklet, Doclet and Chatlet, and the settings say which are used

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestEveryDataNodeHoldsAllThree`
  - `internal/engine.TestEveryReaderOfTheNativeHalvesAgrees`
  - `internal/engine.TestEverybodyWorksWhereTheCompanyDoes`
  - `internal/engine.TestANodeYetToApplyAMoveWakesTheAgents`
  - `internal/engine.TestTheEngineIsSilentInATrackerThatTheCompanyLeft`
  - `internal/engine.TestADataNodeReapsAPageOnlyOnceItsTermHasRunOut`
  - `internal/engine.TestOnlyGitletWaitsForARestart`
  - `internal/search.TestAnIndexFollowsOnlyWhatTheCompanyUses`
  - `internal/search.TestAChatIndexFollowsOnlyAChatInUse`
- **Measured:** 2026-12-29, one node of a company that uses none of the three, in two rounds, before and after a node built them all: 189 and 198 MiB, then 192 and 188 MiB; with 10,000 tasks and 10,000 messages that the company left, 231 and 245 MiB, then 244 and 229 MiB. At rest 2.6 to 2.8% of a core in every case. What it costs is less than what two rounds of one build differ by
- **Tag-status:** unreleased

## The decision

Worklet, Doclet and Chatlet are each a log that every data node applies whatever the company uses,
and what reads and writes it. A data node builds the second for all three as it meets its first
company, and never takes it down again. Which of them the company uses is asked of the settings that
the node has applied, each time, in one place (`usedHalves`): for what an agent is given and a person
is shown, for whether a node may take an agent, for the search and for all that the engine does there
by itself. So a revision that turns a service on or off holds from the apply.

**What a node holds is therefore no answer to "does the company use this?"**, and nothing may ask it
that way. Work that the engine does by itself in a service asks the settings first. That matters most
where it deletes: the pages of a company that left Doclet are still there, and its trash is not
emptied.

**What a record names is served whatever the settings say.** A cost that belongs to a task, a note
in a conversation, a close that a change already owed: each finds its service by its record. So work
that began before a move ends where it began.

**Gitlet stays outside.** Its git processes hold a share of the node's memory, and a node divides
that once, when it starts.

## Why the obvious alternatives are wrong

**Building only what is used**, as Gitlet is. A settings change that needs every node restarted is
one that somebody makes and then finds not to work. Until the last restart some nodes serve what the
others refuse, and a restart ends the turns that run.

**Building one when it is turned on, and taking it down when it is turned off.** Everything that
reads a service would have to stand for its going away in the middle of a read, and a node whose
build failed would refuse a revision that the others run. What it would save is small: see above.

**One switch for each reader.** Those that forgot to ask would go on in a tracker that the company
had left, and nothing would show it.

## What this does not decide

How long what is left in a service is kept, or who may delete it: nothing does so now. Nor what a
company with a connected app in a service's place is shown of the time before.
