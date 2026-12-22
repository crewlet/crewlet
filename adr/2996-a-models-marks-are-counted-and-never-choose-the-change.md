# ADR-2996: A model's marks may be counted into a finding, and never choose its change

- **Status:** accepted
- **Authority:** `internal/advisor`
- **Enforced-by:**
  - `internal/advisor.TestAStepThatKeepsGoingWrongIsOneFindingWithItsSeats`
  - `internal/advisor.TestAMarkIsNeverAChangeToSend`
  - `internal/api/queries.TestTheAdvisorCountsMarksOffTheReviewsListing`
  - `internal/api/queries.TestTheStepsAFindingRestsOnAreReadOffItsTurns`
- **Measured:** 202 failed calls in 220 sessions were 95 problems. 74 of them were met in one session, 8 in two and 13 in three or more.
- **Tag-status:** unreleased

## The decision

ADR-0115 lets no detector call a model, because a model choosing what is
detected would let words in a comment steer what the owner is told. A review's
marks (ADR-2982) are a model's reading of what a tool printed. **The Advisor may
count them all the same, on these terms:**

- **The engine counts, by a rule of its own.** A step is a mark's only where the
  engine saw it fail or repeat. Which marks are of one problem is a digest of
  the step's own words (`runstep.Mark.Problem`), never the review's reason. One
  turn counts once, under the cause the newest of its reviews to mark the
  problem gave, and three turns in a week make a finding.
- **The finding says whose judgement it is**, and offers no change to send. Its
  fix asks Ask Crewlet to read the steps and draft one, which a person approves.
  It costs the company, and never blocks it.
- **Its record holds counts, seats and turn ids, and no word of a step.** What a
  step printed is read off the turns' own records when the finding's steps are
  asked for (`advisor_finding_steps`), so the words live as long as their turn
  does and Ask Crewlet is handed them fenced.

So what an outsider wrote can at most colour a step that did fail, in three
turns, on a finding that changes nothing.

## Why the obvious alternatives are wrong

- **Counting failed calls with no review's word.** Most are a run at work: a
  test that fails before its fix, a search that finds nothing. A rule that told
  those from a tool the box lacks would have to know every tool's wording. A
  reviewer has read the work, and is asked anyway.
- **Building the change from the cause a review gave.** A page that words its
  own error could then have a company grant an access.
- **Keeping the words on the finding.** The Advisor's log would hold what anybody
  wrote, past the turn it came from, in a record nothing seals or purges.
- **One finding per seat.** A tool every box lacks would be one finding for each
  agent, and one change ends them all.

## What this does not decide

What becomes of a step the reviews put down to Crewlet: no setting of the
company fixes it, and it counts for nothing here.
