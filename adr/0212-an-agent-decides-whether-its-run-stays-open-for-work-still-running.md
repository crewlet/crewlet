# ADR-0212: An agent decides whether its run stays open for work still running

- **Status:** accepted
- **Authority:** `internal/sandbox`
- **Enforced-by:**
  - `internal/sandbox.TestAnAgentThatNeverAnswersIsLeftToTheDefaultPolicy`
  - `internal/sandbox.TestAHoldEndsAtTheFirstCheckNobodyAnswers`
  - `internal/sandbox.TestAnAgentsOwnWaitNeverPutsTheCheckOff`
  - `internal/sandbox.TestAnAgentThatCannotAnswerIsNotAsked`
  - `internal/sandbox.TestARunWhoseBoxStopsReportingIsEnded`
  - `internal/api/mcpbridge.TestAHoldThatCannotBeAnsweredIsAskedAgain`
  - `internal/api/mcpbridge.TestTheChoiceIsListedOnlyToARunThatIsAsked`
  - `internal/engine.TestAHoldIsCheckedAsTheSeatSays`
  - `internal/config.TestAHeldRunIsAlwaysChecked`
- **Tag-status:** unreleased

## The decision

**A run whose main agent ends its turn with sub-agents or shells still running
is held open, or ended, by what that agent chose.** It chooses with
`finish_run`: `end` stops all of it, `keep_open` waits for the work it names.
The box asks the engine as its main agent comes to rest, naming what still
runs; the engine answers from the choice on the run's record: put this note to
the agent, hold, or end.

**Silence loses no more than it did.** An agent that chose nothing is asked
twice. Then the default policy applies, one rule for every harness: its
sub-agents are waited for, its shells end with the run. An agent with fewer
than the two requests an ask costs left under its cap is not asked.

**Nothing bounds a hold in all.** Every check interval (two hours unless the
company or the seat says otherwise) the agent is asked again, and the hold goes
on only while it answers that it should. A check nobody answers ends the run.
A limit on the whole hold would cut a long build its agent is right to wait
for, and one long enough not to would leave a hung command holding a seat for
most of a day.

**Waking later is no third choice.** A message, a colleague's answer, a watched
item and a schedule each start the seat's next turn already, so an agent that
wants one sets it and ends its run. A third value would be a second way to
write the same record.

## Why the engine answers, and not the box

The choice arrives over the run's bridge at whichever node holds the seat, and
a run outlives that node: state kept in the box would be read by nothing but
the box, and one answer per harness would be eleven copies of one rule. On the
run's record, any node answers the same, and the dashboard shows what a run is
held for from the same fields.

**An unreachable engine is never the agent's silence.** A box turned away, by a
store that did not answer or a seat on its way to another node, asks again. Only
an answer, or a run that is over, ends it.

**A silent box is the engine's to end.** It can ask its agent nothing, so no
check would end its run. The node that launched it times the silence in its own
memory, so a node that was itself away does not read its absence as the box's,
and ends the run past the bound on every other silence of a run's host.

## Consequences

- A runner asks only once it can list what runs, put a note in front of its
  resting agent and end its harness cleanly. Until then its run ends by the
  default policy in its own script, and `finish_run` is not listed to it.
- A held seat is busy: its next message waits or reaches the run as a note.
