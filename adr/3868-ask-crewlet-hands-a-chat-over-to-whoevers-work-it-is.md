# ADR-3868: Ask Crewlet hands a chat over to whoever's work it is

- **Status:** accepted
- **Authority:** `internal/assistant`
- **Enforced-by:**
  - `internal/assistant.TestWorkThatIsNotAskCrewletsIsHandedOver`
  - `internal/assistant.TestAPlanStepsRunIsNobodyElsesWork`
  - `internal/assistant/catalog.TestAChatIsHandedOverToOneSeat`
  - `internal/assistant/catalog.TestTheHandoverNoteSaysWhatTheSeatsStateSupports`
  - `internal/assistant/catalog.TestAReceiptTakesThePersonWhereAHandOverSaid`
  - `internal/assistant/proposal/approval.TestAnApprovedHandOverTakesThePersonToItsConversation`
  - `dashboard/src/app/assistant/chunk/session.test.ts` (`a hand-over approved in this tab opens its conversation, once`)
  - `dashboard/src/app/assistant/chunk/session.test.ts` (`an applied change moves the page only in the tab that approved it, and only where it leads`)
  - `internal/agent/builtin.TestTheProjectToolSaysWhoMakesAProject`
  - `internal/api.TestTheAssistantReadsTheExampleCompanyWhole`
- **Measured:** the chart Ask Crewlet picks a colleague from was 32,263 bytes for the shipped example's eight seats, of which a model is handed 16,384. Who is who alone is 3,927.
- **Cost-when-tried:** Ask Crewlet was told to give work away only when it took a shell or hours, and then as a new task. It answered the rest itself, a plan for a product it had never read of included, and the task was one more thing for the person to go and find.
- **Tag-status:** unreleased

## The decision

**One question decides whose a request is: who knows enough to do it well.**
Crewlet itself, what the company's records say and a change the person has
described in full are Ask Crewlet's. Work that takes knowing the company's
product, code or customers is the agent's or the colleague's whose work it is.
The question stands in the prompt with no list of cases beside it, and the model
reasons from it over who is who.

**The chat goes on with them.** Ask Crewlet says whose work it is and why, and
proposes a direct message from the person to that one seat: the request in the
person's own words, and what it found. The plan is left to whoever does the work.
The person approves it like any write
([ADR-0051](0051-an-assistant-write-executes-only-from-its-owners-approval-of-a-server-rendered-preview.md)),
and its receipt opens that conversation in the tab they approved it in
(`wire.Receipt.Open`). No other receipt moves the page.

**The door is the one the person holds.** Where the company runs no chat of its
own, or the person may not write in it, the hand-over is a task that is the
colleague's to answer, the order the dashboard's **Message** on a seat takes.
With neither, Ask Crewlet names whom to go to and what to say.

**What only an administrator can change comes back.** An agent is given no tool
that makes a project. The one it would reach for says whose change that is, and
that Ask Crewlet prepares it while the company runs Ask Crewlet.

## Why the obvious alternatives are wrong

**A list of what is Ask Crewlet's.** It is wrong about the first request nobody
thought of, and grows by a line for each.

**A task for everything.** A request this open takes questions back and forth,
and a person asked them on a task has to notice it first.

**Ask Crewlet asking the agent and relaying the answer.** It speaks for somebody
else, two models are paid for each sentence, and the agent never meets the person
whose words it works from.

**Ask Crewlet doing the work.** It starts every conversation new. An agent knows
the work, remembers what was decided and answers for the result.

**Handing over with no card.** The message goes out in the person's name.

## What this does not decide

What Ask Crewlet may read and change
([ADR-0163](0163-ask-crewlet-runs-on-one-model-and-reads-the-engine-through-its-own-api.md)),
or whom an agent may pass work on to.
