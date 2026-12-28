# ADR-3846: A module's program decides, and the engine acts

- **Status:** accepted
- **Authority:** `internal/module/ask`
- **Enforced-by:**
  - `internal/module/ask.TestAQuestionSaysEveryAnswerAndNoSecret`
  - `internal/module/ask.TestWhatOnlyLooksChangesNothing`
  - `internal/module/ask.TestASecretIsSealedBeforeTheProgramReadsOn`
  - `internal/module/ask.TestARunThatWroteAndHasNoAnswerSaysSo`
  - `internal/module/ask.TestAPlanChangesNothing`
  - `internal/module/ask.TestAFileLeavesWithAPlansWritesAlone`
  - `internal/module/ask.TestATripLeadsWhereItsDefinitionSays`
  - `internal/module/ask.TestWhatATripBringsIsSealedBeforeTheProgramReadsOn`
  - `internal/module/plan.TestWhatACallSpendsIsHeldToTheCompanysCaps`
  - `internal/module/plan.TestAFileIsAllowedByItsBytes`
  - `internal/module/plan.TestAnIDIsTakenFromTheAnswer`
  - `internal/module/plan.TestAStagedPlanIsDoneOrItIsNot`
  - `internal/module/call.TestWhatAProgramMayNotSendStaysHere`
  - `internal/module/host.TestAStandInIsAskedAsAProgramIs`
  - `internal/engine.TestAModuleWhoseProgramCannotRunIsNotInstalled`
  - `internal/engine.TestAModulesProgramNeverKeepsANodeFromStarting`
  - `internal/module/connection.TestAModuleIsACodeHost`
  - `internal/module/connection.TestAModulesChatShowsThatAnAgentWorks`
  - `internal/module/connection.TestAModulesChatIsReadBack`
- **Measured:** sixteen of the engine's own integrations, each written out in the format of `module.yaml`: every one needed a program for something.
- **Tag-status:** unreleased

## The decision

A module's definition says `by: program` where it cannot say something itself: whether
what a company gave works, what a tool does. The engine then asks the module's program.

**The definition stays the contract.** The program is asked only what the definition
names, and what it may do is written there: the hosts, how each request is signed, which
answers bring something to keep, which tools write. So whoever installs a module reads in
its file all that the program can reach, without reading the program.

**The engine sends every request, and the program never holds a key.** It is told that
there is a secret. It says whose key a request goes out with, and the engine signs it.
A secret that an answer brings is taken out and sealed before the program reads the rest.
So a program that is wrong, or worse, has nothing to give away, and a run that ends early
loses nothing the app made.

**What only looks changes nothing.** The form's Test and a tool that says it reads may
send what reads, and any other request is refused before it leaves. A preview can then be
asked at any time, by anybody who may see the page.

**A change that somebody has to allow is planned, not made.** The program looks, and
answers what the call would change and the requests that change it. The engine shows
those, and sends them itself once they are allowed (ADR-0171), so what a person read is
what is sent. The program works out what a change spends, and the engine whether the
company's caps let it: no program is told what they are.

**A planned request may use an id that an earlier one brings, and nothing else of its
answer.** The program is not asked again between two of them, since it could then send what
nobody allowed. It names the id in the plan, and the engine puts it in. An id reads the same
in an address, in JSON and in a form, so it can't turn a request into another one. Where a
plan fills a draft at the app and its last request publishes it, the plan names what throws
the draft away too, and whoever allows it reads that as well.

**A file is sent by its content, and never by the program.** An agent names one of the
files it shares. The program hears what that is, and says where in a request it goes. The
engine reads it as it sends the request, and sends nothing where its content is no longer
the one that was planned.

**A person is sent where a request may go.** For a step that only a person can take at the
app, a program may send them there and have them back. Their browser is led to one of the
definition's hosts or pages, for the person who pressed the button and once. What they bring
back is the program's to ask about, and what the app hands over for it is sealed like any
other secret.

**A run without an answer says whether something may have changed.** The engine knows,
since each request passes it. Whoever asked looks at the app before asking again, and an
agent is told the same.

**Where an app answers for a part of the engine, nothing that asks knows it is a
module's.** An app that hosts the company's code is a `codehost.Service`, and one
suite holds every one. The program says how a change and its checks
stand, as the agent it is asked for; the engine decides a merge on that by the same
rules everywhere. What is asked of every link in a chat, whether it is a change of the
company's, stands in the file as an address, so no program runs for it.

An app that is the company's chat is a `notify.StatusPoster` and a `notify.ThreadReader`,
as Slack's client is. The program tells what was said in a thread. That an agent is at work
is shown by requests in the file, since one goes out every few seconds for each agent that is.

**A program never keeps a node from starting.** It is read, compiled and tried on the
node that installs it, and one that cannot run refuses the install. On a node that is too
small for all it holds, programs run in what is there and boxes wait for them.

## Why the obvious alternatives are wrong

**Handing the program its keys**, as an integration in the engine has them, is the least
code for its author: any vendor's own library would work. Every module then has to be
trusted with every key its form asks for, by somebody who has read none of its code, and
what it does with them is written nowhere.

**A program without a definition** could answer everything, and the engine would hold
nothing about it. The form, the store's page and the approval of a request would say what
the program says of itself.

**An answer that lists the requests to send**, so that a program needs no conversation,
does for one request and not for the next that depends on it: a list with pages, an
account and then its key. It is right only where a person reads the requests first.

**Refusing to start on a node too small for its modules**, as a node does for Gitlet's
transfers, would let an install made on one node stop another for good.

## What this does not decide

How the program is held, which is ADR-3795. The questions about each agent's account, a
check, the atlas and a webhook, which come under the same rules as they are added.
