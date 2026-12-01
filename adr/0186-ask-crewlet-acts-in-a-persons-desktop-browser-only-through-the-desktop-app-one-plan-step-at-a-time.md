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
  - `internal/assistant.TestABoundTurnKeepsItsStepAcrossResumesUpToItsCallBudget`
  - `internal/assistantdomain.TestTheAssistantDomainIsACertifiedDomain`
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
  engine-built page. Only a bound turn is offered the browser tools, the scope
  is never an argument the model sees or writes, and no tool takes an address.
- **A browser call is the page's to run.** Each call is a browser-scope
  proposal the turn records and approves itself, sent once the turn has parked
  to the tab holding the scope, which claims it exactly once across tabs
  (ADR-0051's arbitrated claim), runs it through the bridge and reports. The
  report resumes the turn on a grant derived from the reporting request
  (ADR-0050). A call no tab claims within thirty seconds fails: a late claim or
  a tab's word that it cannot run it settles it, and the turn is told in the
  engine's words to guide the person instead; with no tab at all, the expiry
  backstop closes the turn fifteen seconds later. A claimed call is reported
  within three minutes (fifteen for a hand-off to the person), or the tab
  reports it failed; a tab that never reports leaves the backstop to close
  the turn. A Stop takes back a call no tab has claimed. A turn makes at most sixty browser calls across its
  resumes, and its model reads only the newest page it read.
- **Nothing on a page is the engine's.** What the browser reads is fenced as a
  browser page at external trust and taints the turn, so a change it proposes
  afterwards is held to what the person asked about, and every write is still
  a server-rendered approval card (ADR-0051). Sign-in, codes and secrets are
  the person's: the model hands the page over, and text shaped like a
  credential is never typed.
- **A file the step downloads goes to the form, never the model.** The desktop
  app hands it to the dashboard alone, which puts it on the plan step's own
  hand-off field, as a person choosing it would, and tells the app it took it;
  the person saves it with the form's button (ADR-0183). A file no field of the
  tab takes stays with the app, which saves it to the person's Downloads. The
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
