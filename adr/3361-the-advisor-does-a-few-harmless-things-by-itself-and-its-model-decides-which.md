# ADR-3361: The Advisor does a few harmless things by itself, and its model decides which

- **Status:** accepted
- **Authority:** `internal/advisor`
- **Enforced-by:**
  - `internal/authz.TestTheVerbsTheAdvisorTakesAloneAreExactlyTheIntendedSet`
  - `internal/authz.TestTheEnginesOwnRequestTakesReadsAndItsListAlone`
  - `internal/authz.TestTheEnginesOwnRequestSendsAWriteOnlyOnItsList`
  - `internal/authz.TestWhatTheAdvisorMayDoUnaskedIsAPersonsToChange`
  - `internal/api.TestWhatTheAdvisorMaySendIsExactlyTheIntendedSet`
  - `internal/api.TestALookActsThroughThisNodesOwnAPI`
  - `internal/api.TestTheAdvisorNamesOnlyWhatTheCompanyHas`
  - `internal/api.TestTurningItOffEndsWhatALookUnderWayMayDo`
  - `internal/api.TestNoRowHandsOverAPersonOrAnAccount`
  - `internal/api/auth.TestTheEnginesOwnRequestIsTheEngineAndNothingOffTheWireIs`
  - `internal/api/configapi.TestWhatTheAdvisorMayDoUnaskedIsChangedByAPersonAlone`
  - `internal/advisor/modelpass.TestALookSendsNothingItsFindingsCouldNotTellOf`
  - `internal/advisor/modelpass.TestWhatAnActAnswersIsReadAsAnyAnswerIs`
  - `internal/advisor/modelpass.TestFixedIsOnlyForWhatALookEnded`
  - `internal/advisor/duty.TestWhatALookDoesByItselfIsOnItsFindingsBeforeItIsSent`
  - `internal/advisor/duty.TestAHolderPastItsLeaseDoesNothingByItself`
  - `internal/advisor/duty.TestWhatALookSaysItEndedIsCheckedInItsFindingsOwnTime`
- **Tag-status:** unreleased

## The decision

ADR-0115 and ADR-0164 have a person send every change, and ADR-3210 has the Advisor's
model find causes and touch nothing. Much of what it finds ends with being asked once
more: a tool server that would start now, a vendor whose limit is over. Until somebody
read the finding and pressed the button, agents went on without it. **While it looks
into a finding, the model may now send a few requests with nobody asked, on these
terms:**

- **What it may send is a column of the authority table** (`alone`), and five verbs
  carry it: a model's check and retry, a tool server's check and retry, and the repair of
  the repository copies the Gitlet servers know are damaged. A verb may carry it when no
  choice of when or on what makes it harmful: it writes no document and no credential,
  stops nothing that serves, and only tests, tries again or repairs what the company
  itself runs. Every other write of the engine's own principal is refused `not_alone`,
  whatever permissions it holds.
- **It is sent as anybody's is**, through the API's own handler in the engine's process:
  the route's guard, the audit and the drain meet it. No credential off the wire can
  present that principal.
- **Whether one is worth sending is the model's to reason**, from what it read. It is
  handed each request's own documentation. Nothing in the tree, its instructions
  included, pairs a problem with a fix.
- **Nothing it does goes untold.** Each request is written on its findings before it is
  sent, and again with what it was answered. One that cannot be written is not sent.
- **Its word that a finding ended is checked** as a change a person applied is
  (ADR-0164): the finding closes once a run no longer finds it, and opens again if it
  still stands at its horizon. After two such endings in a row that did not last, the
  model may not claim a third, and says what a person has to do.
- **Whether it may act at all is a person's to say** (`advisor.acts_alone`), on a verb
  of its own asked beside every write that changes it: an administrator present, with a
  fresh proof, and never Ask Crewlet.
- **Only a look acts.** The daily pass and the investigation read, as before.

## Why a stranger's words cannot turn it to harm

A look reads what vendors and strangers wrote, and one of them may write to steer it.
Its instructions say whose words those are, and nothing rests on it heeding them. The
most any words can have it do is test, try again or repair something the company itself
runs, ten times in a look at the most, each on the record; the names it may give are those
the company's document holds, and a repair names nothing. The most a false "it ended" can
do is keep a finding off the list of what to change until its check, twice, and it is
shown as being checked.

## Why the obvious alternatives are wrong

- **A table from each problem to its fix.** It repairs what somebody foresaw and needs a
  row for every alarm after that. The engine already tries again on a schedule; what was
  missing is somebody reading why that did not help.
- **Telling the model what it must not do.** A rule in a prompt is words among a
  stranger's words. The table is asked whatever the model decided.
- **Functions of its own beside the API.** They would pass by the guard, the audit and
  the drain, and part from what a person's press does.
- **A person asked first wherever a finding rests on an error's text.** Nearly every
  finding a look takes does, so it would do nothing. What keeps such text harmless is how
  little is on the list, and every change to the company still asks.
- **Restarting, and clearing a model's sit-out, on the same terms.** A restart ends
  sessions that work, and a clear takes the caller's word against the vendor's.

## What this does not decide

Which verbs join the five later: each does in a reviewed change that says how it meets
the test above. Backups and their restore tests, which are duties of their own and ask no
model.
