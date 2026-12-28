# ADR-3944: Ask Crewlet works in a box of its own, closed to everything but its model

- **Status:** accepted
- **Authority:** `internal/assistant`
- **Enforced-by:**
  - `internal/config.TestAskCrewletsBoxGoesWhereItsModelsEntrySays`
  - `internal/engine.TestAQuestionIsAnsweredWithABoxOrWithout`
  - `internal/engine.TestABoxThatCouldNotBeMadeIsNotTriedByEveryQuestion`
  - `internal/engine.TestAQuestionsBoxHasTheMemoryKeptForOne`
  - `internal/engine.TestABoxsImageIsFetchedAheadOfItsQuestions`
  - `internal/sandbox.TestAClosedBoxIsGivenNothing`
  - `internal/providers/llm/harness/webgate.TestAClosedRunReachesItsEntryAlone`
  - `internal/providers/llm/harness.TestWhatABoxSignsInWithIsNotRepeated`
  - `internal/e2e.TestARunInAClosedBoxReachesItsModelAlone`
  - `internal/assistant.TestWhatAModelDoesInItsBoxIsAStep`
  - `internal/assistant.TestFilesCarryTheCautionOfWhatTheyHold`
  - `internal/assistant.TestFilesOfAnAnswerThatReadAPageAreItsAlone`
  - `internal/assistant.TestFilesOfAnAppThatThePersonLostAreNotGivenBack`
- **Measured:** with Claude Code 2.1.358, Docker 28.0.4 on four cores and a stand-in for the model's address, a run made its first request after 0.12 s on the host and after 0.28 s in a box made for it. A trivial run took 0.14 s and 0.31 s whole. Through the whole engine a short answer took 0.44 to 0.53 s in a box and 0.25 to 0.37 s without one.
- **Cost-when-tried:** Ask Crewlet read a server's log or a long table 16 KiB at a time, with nothing to search or count the rest by, and none of an answer over 64 KiB.
- **Tag-status:** unreleased

## The decision

**Each run of an answer goes into a container of its own, where the harness has
its own shell and files.** It is the turn it always was: the same loop, tools,
grant and approval
([ADR-0050](0050-the-assistant-acts-only-through-a-grant-derived-from-the-persons-session.md),
[ADR-0051](0051-an-assistant-write-executes-only-from-its-owners-approval-of-a-server-rendered-preview.md)).
What changes is where the harness runs and what it has there. A brief, a title and
a summary need no box.

**The box is closed.** It has no network, a read-only image, no capability, nothing
of the machine's mounted and a user without rights there. One pair of pipes joins it
to the engine, which carries two things over it: what the harness sends to its
model's address, and its calls of the engine's tools. So Crewlet is read and
changed, and the web read, through the tools that do so without a box.

**It goes where the entry's runs go.** There is a box where
`providers.llm.<key>.run_in`, or the company's default, has seats' runs made in
containers. Whoever set that up said how far the engine's machine is trusted with
what this model runs, and a setting beside it could only repeat that or contradict
it. On `direct` there is none: anybody may ask a question, about words that people
outside the company wrote.

**Amended by [ADR-3957](3957-ask-crewlets-pod-shows-that-it-is-closed-and-one-stands-ready.md).**
Where they are made in pods there is a box too. A question waits for that one, for
five seconds at most.

**A question waits for none of it.** A node that answers questions keeps memory for
one box and fetches the image ahead. Wherever a box cannot be made now, the run is
made on the host with no tool of the harness's, as before, and the model is told
why. That is held against the box and never against the model's entry.

**What it leaves is something that was read.** The box is gone with the run. Its
working directory goes on to the conversation's next one, from the memory of the
node that answered, for an hour. It taints the turn that begins with it as it
tainted the one that left it, and it is not given back once the person has lost an
app that it was read through. What a turn left that had read a web page is not
handed on. An answer too long for the model goes there whole as a file.

**What the harness does there is on the record.** Each of its calls is a step of
the turn, with its answer, and what the box was given to sign in with is taken out
of all that it says.

## Why the obvious alternatives are wrong

**A second run with a shell, or a second agent for operations.** One person asks
one thing. Two runs are two prompts and two sets of rules, with a hand-over between
them, for what one can do. The first is what
[ADR-0054](0054-deep-work-runs-the-assistants-cli-with-its-own-tools-only-in-a-box.md)
was.

**An agent's own kind of box.** It is given the network, mounts and variables of
the agents' work, and is kept from run to run.

**A shell on the engine's host, held by the harness's own sandbox.** The engine's
data and keys are there, under the same user.

**A list of hosts that the box may reach.** A registry or a code host is a way out
for whatever was read. An agent at GitLab left a sandbox
[through a package proxy](https://about.gitlab.com/blog/ai-agent-sandbox/).

**One box for the length of a conversation.** It would sit idle on one node, and
something left running in it would act under the next question. A new one costs a
sixth of a second.

**The files on the company's record.** They are a working copy of what the person
read, which the next answer can read again.

## What stays open

The model's vendor is reachable, or there would be no answer, so a model that was
misled could send what it read there under another account. What the box signs in
with is taken out of its words as it is written, not as the model may have encoded
it.

## What this does not decide

Boxes in pods, and a question asked of a node that makes none. Whose work a request
is ([ADR-3868](3868-ask-crewlet-hands-a-chat-over-to-whoevers-work-it-is.md)).
