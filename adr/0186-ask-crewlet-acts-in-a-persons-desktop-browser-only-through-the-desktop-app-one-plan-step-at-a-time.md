# ADR-0186: Ask Crewlet acts in a person's desktop browser only through the desktop app, one plan step at a time

- **Status:** accepted
- **Authority:** `internal/assistant`
- **Enforced-by:**
  - `internal/assistant.TestBrowserToolsAreOfferedOnlyOnATurnBoundToAPlanStepsScope`
  - `internal/assistant.TestABrowserStepsSitesComeOnlyFromTheVendorsAllowlist`
  - `internal/assistant.TestABrowserCallParksAndGoesToTheTabHoldingItsScope`
  - `internal/assistant.TestPageTextInTheBrowserCannotTriggerAnEngineWrite`
  - `internal/assistant.TestADownloadedFileReachesTheTurnByNameAndNeverItsBytes`
  - `internal/assistant.TestAnUnansweredBrowserCallEndsTheStepAndTheModelGuidesInWords`
  - `internal/assistant/proposal/approval.TestABrowserCallIsClaimedOnceAndItsReportResumesTheTurn`
  - `internal/assistant/proposal/approval.TestAnUnclaimedBrowserCallFailsCleanlyOnceItsWindowCloses`
  - `internal/assistant/proposal/approval.TestAStopTakesBackAnUnclaimedBrowserCall`
  - `internal/assistant/proposal.TestABrowserCallIsRecordedOnlyAsABridgeCallInItsScope`
  - `internal/assistant/catalog.TestABrowserStepNeverTakesAnAddressACredentialOrTheScope`
  - `internal/outside.TestABrowserStepsSitesAreTheVendorsOwnHosts`
  - `internal/assistantdomain.TestTheBackstopNominatesATurnWhoseBrowserCallNoTabClaimed`
  - `internal/assistantdomain.TestAnAnsweredBrowserCallNeverHoldsItsTurn`
  - `internal/assistantdomain.TestTheBackstopNominatesExactlyTheTurnsLapsedCloses`
  - `internal/assistant/evals.TestTheTwinHoldsATurnExactlyWhileLapsedSaysItWaits`
  - `internal/assistant.TestTheStepEndsWhereverTheTabLetsGoOfItsScope`
  - `internal/assistant/wire.TestTheTabEndsABrowserStepOnTheEnginesEndingCodes`
  - `internal/assistant.TestABoundTurnKeepsItsStepAcrossResumesUpToItsCallBudget`
  - `internal/assistantdomain.TestTheAssistantDomainIsACertifiedDomain`
  - `internal/assistantdomain.TestATurnNamesThePlanStepItWorkedInABrowser`
  - `internal/assistant.TestABrowserStepIsDoneOnlyOnAnEndTheEngineValidated`
  - `internal/assistant.TestAnAnswerLeavingItsBrowserStepOpenIsSentBack`
  - `internal/assistant.TestTheDesktopHintChangesTheWordsAndNeverOffersABrowserTool`
  - `internal/assistant.TestAReplacedPlanIsNotWorkedInTheBrowser`
  - `internal/assistant/plan.TestAGoalPlansBrowserStepHandsItsFileToTheStepWhosePageTakesIt`
- **Tag-status:** unreleased

## The decision

Ask Crewlet works an outside step of a plan (ADR-0183, ADR-0184) in the
browser the Crewlet desktop app shows beside the dashboard, and nowhere else.
The engine never drives a browser itself; the desktop app's bridge is the
only way in, and its own approvals, drawn by the app and never by a page, are
the person's say over every risky step there.

- **One step, started by the person.** A turn is bound to a browser only by a
  structured request naming a plan card, one outside step on it and the scope
  the person's click started in the app (`browser.begin`). The engine reads the
  plan as the person and binds the step itself: its sites are the vendor's own
  hosts (`internal/outside`), at most five, and its first page the step's
  engine-built page, on the conversation's active plan (the plan of its newest
  plan card). Only a bound turn is offered the browser tools, the scope is
  never an argument the model sees or writes, and no tool takes an address. A
  question asked from the desktop app may say so, which changes the words the
  model is given about the step's button and never its tools.
- **A browser call is the page's to run.** Each call is a browser-scope
  proposal the turn records and approves itself, sent once the turn has parked
  to the tab holding the scope, which claims it exactly once across tabs
  (ADR-0051's arbitrated claim), runs it through the bridge and reports. The
  report resumes the turn on a grant derived from the reporting request
  (ADR-0050). A call no tab claims within thirty seconds fails: a late claim or
  a tab's word that it cannot run it settles it, and the turn is told in the
  engine's words to guide the person instead. With no tab at all, the call
  stops holding its turn fifteen seconds after its window, and the expiry
  backstop, which runs once a minute, closes the turn 45 to 105 seconds after
  the call was made; a call already answered never holds its turn. A claimed
  call is reported within three minutes (fifteen for a hand-off to the
  person); past that the tab ends the step's scope in the app and reports the
  call `cancelled`. A tab that never reports leaves the backstop to close the
  turn. A Stop takes back a call no tab has claimed. A turn makes at most
  sixty browser calls across its resumes, and its model reads only the
  newest page it read.
- **The run is the step's.** The bound turn's record names its plan and step,
  so the drawer draws the run inside that step (its calls, a wait on the
  person, a change it prepares, how it ended), never as a question of the
  person's. A segment that answers while its step is still open is sent back
  once to hand the page over or end the step.
- **A step is done only on an end the engine validated.** `browser_end` says
  `done` or `not_done` with one line; the engine records it on the plan's
  state, and a step that yields a file is recorded done only once a file
  reached the person's tab during the run. Any other ending (a hand-off left,
  a refusal, a stop, an error) leaves the step current with its buttons.
- **The tab and the engine end a step together.** The step ends on any
  answer to `browser_end` and on a refusal whose code ends the scope
  (`unavailable`, `cancelled`, the dashboard's `ASSISTANT_BROWSER_ENDING_CODES`):
  the tab ends the scope in the app and lets it go, and the engine offers no
  browser tool after it. The tab also ends a step's scope when the turn is
  refused, when it leaves the step's conversation or a newer turn takes the
  step's place, when the engine never heard its report, and when it sees the
  turn end in any way; a call for a scope it saw end is answered as over.
- **Nothing on a page is the engine's.** What the browser reads is fenced as a
  browser page at external trust and taints the turn, so a change it proposes
  afterwards is held to what the person asked about, and every write is still
  a server-rendered approval card (ADR-0051). Sign-in, codes and secrets are
  the person's: the model hands the page over, and text shaped like a
  credential is never typed. The page's text reaches the model through the
  engine's secret redaction alone, so a token a vendor shows once in page text
  can reach the model; the vendor steps this targets deliver their secrets as
  downloads, which never reach it, and the app withholds password fields.
- **A file the step downloads goes to the plan's next page that takes it,
  never the model.** The engine names that step from the page's own setup as
  the person reads it (a setup form's file field, an agent's identity sheet),
  never from a step's words. The desktop app hands the file to the dashboard
  alone, which asks the app to keep its copy meanwhile and holds the file,
  for its plan and for at most the app's hold, until that step's own button
  opens its form or sheet with the file in place, as a person choosing it
  would; the person saves it with that
  page's own button (ADR-0183), and only then is the app told it was taken. A
  file no step takes stays with the app, which saves it to the person's
  Downloads, as it does a held one the person has not saved in time. The
  report names the file and where it went, and the model reads the name
  fenced as the site's.

## Why the obvious alternatives are wrong

**A browser the engine runs (a seat's box browser, ADR-0181).** The vendor
pages a setup needs are the person's own signed-in sessions; an engine-run
browser would need their credentials, which a setup never holds.

**Letting the model hold a browser for the whole conversation.** A scope per
plan step is what the person approved in the app, and it ends with the step;
a browser any question could reach is one an injected page could reach too.

**Approval cards in the dashboard for browser steps.** A browser step changes
nothing in the company, and a card for every click teaches the person to click
through cards. The desktop app asks before every risky step, where the step
happens, and the engine's own writes keep their cards.

## What this does not decide

The desktop app's own approval rules and its bridge, which the dashboard's
`lib/desktop` copies, and how the dashboard draws the step's button and its
progress (`dashboard/src/app/assistant`).
