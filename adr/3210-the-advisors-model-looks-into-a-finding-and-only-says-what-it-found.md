# ADR-3210: The Advisor's model looks into a finding by itself, and only says what it found

- **Status:** accepted
- **Authority:** `internal/advisor`
- **Enforced-by:**
  - `internal/advisor.TestAFindingIsLookedIntoOnceItStandsAndOffersNothing`
  - `internal/advisor.TestADaysLooksAreBounded`
  - `internal/advisor.TestALooksWordsAreCheckedAgainstWhatItWasShown`
  - `internal/advisor.TestALooksWordsLeadNowhere`
  - `internal/advisor.TestAModelsFindingLeadsNowhere`
  - `internal/advisor/modelpass.TestALookReadsEveryAnswerAsSomebodyElsesWords`
  - `internal/advisor/modelpass.TestADeepRunReadsEveryAnswerAsSomebodyElsesWords`
  - `internal/advisor/modelpass.TestThePassReadsAFindingAModelWroteAsSomebodyElsesWords`
  - `internal/advisor/modelpass.TestAnAnswerIsSentBackForItsWordsTwice`
  - `internal/api/queries.TestAFindingsPressesStartFromItsLook`
  - `internal/api/queries.TestTheAdvisorReadsOnlyItsAllowlists`
  - `internal/api/queries.TestTheAdvisorsModelIsToldOfNobody`
- **Tag-status:** unreleased

## The decision

ADR-0115 has the engine find problems with rules and send no fix, and ADR-0166
has the Advisor's model investigate the company at night. Between them stood the
findings no rule can build a change for: an alarm that stays, an error that keeps
coming back, a server that is gone. **The Advisor's model looks into each of these
by itself, soon after it opens, on these terms:**

- **A finding starts it, never a log line.** One fault writes thousands of lines
  and opens one finding. One that blocks the company is looked into at once, any
  other once it has stood a while, and each once.
- **What it may spend is fixed before it begins**: a share of what the company lets
  an investigation spend, and a few looks a day that cost anything, some of them kept
  for what blocks the company. A look that dies with its server counts as one that did.
- **It changes nothing of the company's.** It has the engine's own read questions and
  what Crewlet publishes of itself, and answers with one of a few outcomes and a few
  plain sentences. A change is drafted by Ask Crewlet and approved by a person, as
  before. What it may send by itself is ADR-3361's.
- **Whatever it read of the company is somebody else's words.** An error's line
  quotes a vendor, a configuration holds what people typed, and an earlier run's words
  are what a model made of those. So every answer reaches it fenced, and its own words
  are checked before they are kept: each number and id in a cause was read, and nothing
  in them is an address, a telephone number, a credential or a sentence of what it
  read. Words that keep failing are dropped, and the outcome is kept.
- **The Advisor's other runs on its model are held to the same**: words anybody may
  have written reach them fenced, and what they say of a finding, of a week or as they
  go leads nowhere.
- **A bug in Crewlet is drafted, never filed**, on the terms of ADR-2996.

## Why the obvious alternatives are wrong

- **Waking the model on the error.** The faults that log the most would spend the
  most, and most pass before anybody could act.
- **Letting the look build the change.** Its cause rests on words a stranger can
  write. A page that words its own error could then set a company's configuration,
  with one press between them.
- **Handing each finding to an agent of the company's.** An agent reads what its
  seat may, spends the seat's budget, and is stopped by the same faults it would
  look into.
- **Knowing an address by its looks.** A host can be written in any script, with any
  of several dots, and end in most words a sentence holds, some of them the names of
  settings and files. So a name with a dot in it is an address unless the engine knows
  it for something else, and an honest one it does not know is said another way.
- **Keeping what it read beside what it said.** The Advisor's log would hold a
  vendor's or a person's words for ninety days, in a record nothing seals.
