# ADR-2982: A review's marks are evidence for a person, and never cost it its decision

- **Status:** accepted
- **Authority:** `internal/runstep`
- **Enforced-by:**
  - `internal/agent/runner.TestAReviewsMarksNeverCostItItsDecision`
  - `internal/agent/runner.TestAReviewsMarksAreOneAStepInTheListsOrder`
  - `internal/agent/runner.TestTheSchemaOfAMarkAsksForNothing`
  - `internal/tools.TestAToolRunsWithoutWhatItDropsAndCannotRead`
- **Tag-status:** unreleased

## The decision

A review may mark a step of the run it judged (a call that failed, or was made
over and over) as the agent's own mistake, a problem with the setup or a likely
bug in Crewlet, and say why (`runstep.Mark`).

**The marks ride in `submit_review` and are read apart from its decision.** The
decision is decoded first, without them. A mark the runner can't read, or one of
no step the review was shown, is then dropped and logged. The engine refuses no
submission for a mark, starts no round over one and changes nothing that was
decided. The arguments a tool may drop this way are named by the tool
(`tools.Dropping`), and a value the call acts on is never one of them.

**The tool's schema names a mark's parts and their types, and no more.** Most
harnesses hold a call to the schema before the engine sees it and answer the
model themselves on a mismatch. A cause held to a list there, or a part required,
would then cost the review a request, so the causes are named in words, and the
runner alone judges a mark. A part of another type may still be refused there.

**A mark is a model's opinion of what a tool printed.** It is kept on the
review's record and shown as the reviewer's. Nothing is changed, filed or sent
on one: what reads the marks proposes to a person, and a person decides.

## Why the obvious alternatives are wrong

- **Refusing the submission, as ADR-0059 refuses any other wrong type.** A
  review has four requests, and one that runs out of them sends its round back:
  a whole run of the executor, paid for a slip in something the turn does not
  need.
- **A tool of its own for marks.** Every review that marks a step then costs a
  request more, and one that runs out of requests after marking has decided
  nothing.
- **Acting on a mark.** The words a mark is drawn from are whoever's a command
  printed. A page that words its own error could then have the engine change a
  company's settings.

## What this does not decide

What repeated marks propose, and where a person sees it, is the Advisor's.
What the engine can prove from its own records keeps going out as issue reports
do, on a company's own opt-in.
