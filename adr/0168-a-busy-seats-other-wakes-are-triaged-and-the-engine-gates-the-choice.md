# ADR-0168: A busy seat's other wakes about its work are triaged, and the engine gates the choice

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestOnlyTheRequestersOrALeadsWakeAboutTheRunIsTriaged`
  - `internal/engine.TestTheEngineGatesTheTriagesChoice`
  - `internal/engine.TestTheTriagesDecisionsAreClosedAndItsPromptNamesEach`
  - `internal/engine.TestATriagePlaysOverTheRealToolSessionAndFencesTheWake`
  - `internal/engine.TestALeadsBurstIsOneNoteAndPastTheCapItStays`
  - `internal/engine.TestAnInputWakeFromALeadJoinsAsInformationAndBindsTheTurn`
  - `internal/engine.TestATurnNobodyWokeIsJoinedOnlyByALead`
  - `internal/engine.TestNoiseIsAbsorbedOnlyOwingNothingAndAFailedTriageStays`
  - `internal/engine.TestASteerNoteHoldsWholeWakesWithinANotesBound`
  - `internal/engine.TestAWaitingPersonIsToldWhyOncePerWake`
  - `internal/notify.TestAWaitingMessageIsToldWhyItWaits`
  - `internal/agent/prompts.TestATriageReadsTheWakeAndTheTaskInTheirFences`
  - `internal/agent/prompts.TestAWakeItemStatesItsWriterTheirRelationAndWhoseAppsTheRunHolds`
  - `internal/engine.TestTheRequestersWakeAboutWhatTheRunWroteJoinsAndAnyoneElsesIsTriaged`
  - `internal/engine.TestAWakeAboutARecordTheRunWroteReachesTheRunningRun`
  - `internal/engine.TestTheSameWordsFromAnotherConversationAreNeverAbsorbed`
  - `internal/engine.TestAPersonsMessageTakenByARunningTurnSaysSoOnItsReceipt`
  - `internal/engine.TestOnlyNoiseFromTheRunsOwnConversationThatCanSaySoIsAbsorbable`
  - `internal/engine.TestASameThreadDuplicateStillJoinsTheRunningRun`
  - `internal/agent/prompts.TestATriageIsToldWhereTheMessageWasWrittenAgainstTheTask`
  - `internal/chatlet.TestAReceiptSaysARunningTurnTookItsMessage`
- **Cost-when-tried:** under ADR-0167 alone a colleague's fact about a running run's work ("the customer is on the EU region"), a lead's "stop, roll back" in chat and a "thanks!" in the run's room all waited for the run to end: the run worked on without the fact or the correction, and each message then started a turn of its own over a finished result, the thanks included.
- **Tag-status:** unreleased

## The decision

**A wake the requester rule (ADR-0167) leaves on a busy seat's inbox is weighed only where it is a candidate from the run's requester or a lead of the seat**: a candidate is written in the run's conversation, about the run's work item, or by a lead, a person or a seat the chart says leads the seat (`Chart.Leads`, as `steer_turn` decides it; a chart that cannot tell is no). A seat writing for someone else writes as that person, as ADR-0109's amendment "another writer's request is a turn of its own" composes it. Another writer's candidate waits on the run with no model call (the amendment below). A type a run never takes, a schedule's fire, a wake already worked and one with no words stay excluded, and every other wake waits with no model call.

**A candidate is triaged once per wake and job** by one call on the role's `triage` chain (`llm_triage`, else `llm`, else `default`): a one-tool pass whose `decide_wake` takes a closed `decision` (`input`, `steer`, `request`, `noise`) and a reason, reading the running turn's task and the wake each in its writer's fence. Two rounds, ninety seconds, at most sixteen triages a job and four a read; spent on the running turn's seat meter as `wake_triage`.

**The engine gates the description; the model never decides whom anything is for.** `input` joins as a wake item: the requester's as theirs, a lead's told as information about the work from somebody the turn does not work for that may also be a request, which the run answers, escalates or hands back (ADR-0167), under the trust [ADR-0109](0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md)'s amendment "another writer's request is a turn of its own" states for leads. `steer` joins only from a person who leads the seat (the chart asked again at the gate, a human seat), filed as their steer note through the person's path, under its seal and bounds: a burst of their wakes is one note, oldest first within a note's length and owing one answer (`steer.MaxNoteAnswers`; a wake owing another surface or item waits to begin the next), and a burst arriving while a note of theirs waits unread waits to become the next one, since a sealed note is never rewritten; past the turn's note cap it stays. Anybody else's `steer` is a `request`, and a request waits for a turn of its own. `noise` is absorbed, recorded worked by the running turn and skipped `absorbed` naming it, only when the wake owes nothing (no answer owed, not addressed to the seat, no question put to it; ADR-0120); one that owes anything waits. A triage that decides nothing (no chain, a refusal, a timeout, an invalid answer) leaves the wake waiting, said once and counted.

**A lead's note claims its messages at the filing**, unlike a wake item: a note on a running turn's record is read by its run or, at the latest, its review, so its delivery is dropped `joined` naming the turn, and an answer the messages were owed binds the turn (`steer.Note.Owes`). **An input wake is claimed at its read**, as ADR-0167's are, and its owed answer binds the turn ([ADR-0109](0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md)'s amendment "a turn may read another writer's input").

## Why the obvious alternatives are wrong

**A model deciding whether the writer may steer, or whom a call is for.** The words are the writer's, and a model reading them can be told anything; whose authority a message carries is the chart's to say and whose request a turn works for is ADR-0109's, so the model's answer only ever picks among the actions the engine already allows that writer.

**Triaging every wake.** A chatty room would buy a call per message for words that cannot touch the run; the candidate rule spends one only where the wake can change the work.

**Rewriting the lead's waiting note with a later message.** A note a harness may already hold cannot be taken back, and a reseal would hand the run two versions of one note.

**Claiming a lead's note at its read.** A note is read on more paths than a wake (a box hand-over, a brief, a hook, a poll, the review), and a park between filing and read would let the message run again beside its note.

## Amendment: another writer's wake is a turn of its own

A wake from somebody other than the run's requester who is not a lead of the seat is never triaged: it
waits for a turn of its own, worked for its own writer, under
[ADR-0109](0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md)'s amendment "another writer's request
is a turn of its own", which states the rule and why a lead's message joins. The gate above weighs the
requester's wakes and a lead's alone, a turn nobody woke's included, so `input` joins as information only
from a lead, person or seat, and a lead's `request` waits for a turn of its own. A person whose wake waits is told why, once per wake and reason, on the
conversation's queued line.

## Amendment: a wake about a record the run wrote is a candidate

A wake about a record the run created or wrote (ADR-0167's amendment, the same exact identity) is a candidate whoever wrote it, beside one in the run's conversation, about its item or a lead's, and the triage's message says so in the engine's line before the wake's fence. The gate is unchanged: such a wake from the requester or a lead is weighed as above, any other writer's is a turn of its own (the amendment above), and noise is absorbed only owing nothing.

## Amendment: a person's message is never dropped unseen

**Noise is absorbed only from the run's own conversation.** A wake from another thread or room waits for a turn of its own whatever its words, since the run answers nothing there; the triage is told where the wake was written against the run's conversation (here, elsewhere in its room, or elsewhere), and that the same words there ask for that conversation's work. **A person's message to the seat** (one it owes an answer, or a reply in a thread it follows) **is absorbed only once its message says so**: the engine records the take on its Chatlet receipt first (`chatlet.OpTake`), and a wake whose receipt cannot say it, a vendor's chat's included, waits. **Every take of a person's Chatlet message by a running turn** (a wake read, a lead's note, an absorption) is recorded on that receipt, `joined` or `absorbed`, which its sender reads on the message; an answer still lands over it.
