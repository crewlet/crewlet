# ADR-0187: Ask Crewlet may use the person's desktop browser on a site they allow, outside a plan step

- **Status:** accepted
- **Authority:** `internal/assistant`
- **Enforced-by:**
  - `internal/assistant.TestBrowserOpenIsOfferedOnlyFromTheDesktopAppAndNeverOnABoundTurn`
  - `internal/assistant.TestAnAllowedSiteBindsTheRestOfTheTurn`
  - `internal/assistant.TestARefusedSiteBindsNothingAndIsNotAskedAgain`
  - `internal/assistant.TestAQuestionClosedUnansweredIsANoForTheTurn`
  - `internal/assistant.TestASiteAskedAfterAPagesTextIsMarkedUntrusted`
  - `internal/assistant.TestTheDeploymentsOwnHostsIncludeEveryArtifactHost`
  - `internal/assistant/catalog.TestBrowserOpenOpensOnlyAPublicSite`
  - `internal/assistant/catalog.TestAHostKeyIsTheHostABrowserReads`
  - `internal/assistantdomain.TestAListingReadsABrowserRunAsOneStateUntilItEnds`
  - `internal/assistant.TestASiteOnlyAPageNamedIsNeverOpened`
  - `internal/assistant/catalog.TestASiteIsNamedOnlyByThePersonsOwnWordsForIt`
  - `internal/assistant/plan.TestASiteStepIsWorkedOnItsOneSite`
  - `internal/assistant.TestAGoalPlanWorksASiteThePersonNamed`
  - `internal/assistant.TestASiteStepIsHeldToTheRulesOfASiteAskCrewletAsksFor`
  - `internal/assistant/wire.TestAnOutsideCardIsAVendorsPageOrASite`
  - `internal/assistant.TestASiteStepAfterOutsideTextOpensTheSiteAlone`
  - `internal/assistant.TestASiteOnlyACardsQuestionNamedIsNeverOneThePersonNamed`
  - `internal/assistant.TestAResumedSegmentNeverTakesACardsQuestionAsThePersons`
  - `internal/assistant.TestASiteStepSeesTheOutsideTextAHistoryCarries`
  - `internal/assistant/plan.TestARevisionAfterOutsideTextKeepsASiteStepItLeavesAsItWas`
  - `internal/assistant.TestADesktopQuestionKnowsTheSiteInFrontAndNothingOfItsPage`
  - `internal/assistant.TestASiteInFrontTheEngineNeverUsesIsNeverNamed`
  - `internal/assistant.TestTheBrowserChipSendsThePageAsTheSitesWordsAndTaintsTheTurn`
  - `internal/assistant.TestABrowserContextIsHeldToItsShape`
  - `internal/assistant/wire.TestABrowserContextAndATabListAreHeldToTheirShape`
  - `internal/assistant.TestBrowserUseTabIsOfferedOnlyFromAnAppThatTakesIt`
  - `internal/assistant.TestAnAllowedPageInFrontBindsTheRestOfTheTurn`
  - `internal/assistant.TestAPageInFrontTheEngineNeverUsesBindsNothing`
  - `internal/assistant.TestAPageInFrontAskedAfterAPagesTextIsMarkedUntrusted`
  - `internal/assistant.TestATabIsNamedOnlyByAHandleTheEngineGave`
  - `internal/assistant.TestAValueFromAnotherTabCarriesTheEnginesRecordOfItsRead`
  - `internal/assistant.TestTheTabCallsAreOfferedOnlyFromAnAppThatNamesTabs`
  - `internal/assistant.TestEachTabKeepsItsNewestRead`
  - `internal/assistant.TestAnUnconfirmedActInATabWaitsForAReadOfThatTab`
  - `internal/assistant.TestARunNamesAtMostTheBrowsersTabs`
  - `internal/assistant.TestAnUnconfirmedActInATabThatClosedHoldsNoOtherTab`
  - `internal/assistant.TestAReadPastTheRunsHandlesIsNoLookAtAnotherTab`
  - `internal/assistant.TestAnUnconfirmedActPastTheRunsHandlesWaitsForAReadOfItsOwnTab`
  - `internal/assistant.TestAnUnconfirmedActInTheTabInFrontWaitsForAReadOfTheTabInFront`
- **Tag-status:** unreleased

## The decision

ADR-0186 let Ask Crewlet act in the person's desktop browser only on a plan's
outside step. This record amends that rule: **Ask Crewlet may also use the
browser on one site the person allows, outside any plan step**, through the
desktop app's own question (`browser.request`), and everything else ADR-0186
holds for a browser run holds for it.

- **Offered only where the app can ask.** `browser_open {url, why}` is offered
  on a question asked from the desktop app whose browser takes a site (the
  request's `desktop_open`), and never on a turn a plan step bound.
  Elsewhere the model says plainly that using a site needs the Crewlet desktop
  app, and never that it cannot use a browser the app offers.
- **The person's answer is the gate, in the app.** The call parks the turn like
  any browser call; the tab holding the conversation carries it out with
  `browser.request`, and the app asks the person in its own area (allow once,
  always for this site, or no), never in a page. A site the person always
  allows is granted without asking again, under the app's Allowed sites, which
  they take back there. A refusal or a closed question binds nothing, and
  after either (a "no", or the question closed or timed out unanswered)
  `browser_open` is neither offered nor taken again in that turn, so text a
  page put in the turn cannot keep asking the person.
- **Text from outside never chooses a site, and asks again.** A turn that
  has read text the company cannot vouch for (a page, a vendor's answer), is
  told a plan such text shaped, or carries such text in its history (ADR-0186's
  label, which lasts for the rest of the conversation) may ask only for a site
  the person's own words in the conversation name: a name they wrote as a
  site's, on a top-level domain the public suffix list lists, whose registrable domain
  is the site's (`catalog.NamedSite`). A path's segment names no site, and a
  bare name ending in a common file extension (README.md, install.sh) names
  one only with a scheme, a path, a port or an @. A question a card offered
  (a brief's Ask or follow-up, Prepare it again) is Ask Crewlet's words,
  never the person's. Any other site is refused before the app hears of it. Its request is sent marked `untrusted`: the app then asks the
  person even for a site they always allow, and shows them the whole
  address, since the text may have put data in it.
- **The address is held in layers.** The engine holds its FORM before it
  reaches the tab (`catalog.OpenURL`): https, no credentials, at most 2048
  bytes, and a host that, mapped as a browser maps it (UTS-46), names a site
  by name: no trailing dot, never a number in any form a browser reads as an
  address, never one label, never a local or reserved name, and never the
  engine's own host however it is written (port, case, trailing dots, width;
  the host the question was asked on and the deployment's configured
  addresses, every host of an origin per artifact included). The desktop app applies the same form rules and, when it asks,
  resolves the name and refuses an answer that is not a public address. What
  remains is a name whose DNS answer changes after that check.
- **One site, one scope.** An allowed site's scope binds the rest of the turn,
  and only a scope on the very site asked for:
  `browser_read`, `browser_act`, `browser_handoff` and `browser_end` work in it
  under a plan step's rules (risky steps ask the person in the app, a step
  that would leave the site is refused by the app and handed to the person, a
  password is never typed, page text is fenced at external trust and taints
  the turn,
  only a downloaded file's name reaches the model, at most sixty browser calls
  a turn, the report windows). Another site is another `browser_open`, and so
  another question; the tab ends the turn's earlier scope.
- **A site in a plan.** A goal plan's outside step may name a site in place
  of an integration's page (`site`), for work of several steps across
  Crewlet and a site no integration covers. Its address is held to the
  rules above (`Service.siteOf`, one rule for both): its form, and never the
  engine's own host. The app may begin a plan's step without asking (where
  the person allowed every step) and sends no untrusted request for it, so
  a site step is held further (`binder.Site`): always a site the person's
  own words name, and on a plan written after outside text, the site alone,
  with no path or query that text may have chosen. A revision after such
  text keeps a site step it leaves at its page, path and all, since text
  read later never chose it; a step whose page changes is bound anew. Each
  is refused before any card is drawn. It binds that one host, takes no file, and draws as an
  outside card marked a site. It is a plan step in all else (ADR-0186): the
  runner begins it with `browser.begin`, and its run is bound from the
  plan, never from a site's words.
- **Drawn in its turn.** A site's run has no plan step to draw it, so the chat
  turn draws it with the same pieces: what it needs from the person, its page
  with a still the tab took, and what it did, one row per action. It reads as
  one state until it ends, in the drawer and in a conversation's listing.

- **The tab in front, by its site alone.** A question from the desktop app
  carries `browser_context`: whether its browser is open, whether Ask Crewlet
  works in it now, and the site of the tab in front, which the app names only
  while this engine may read that site. The engine keys the site as a browser
  does and tells the model a local, numeric or own host only as the kind of
  page it is, never by name. The page's address (with no query, fragment or
  credentials), title and selection ride only while the person keeps the
  composer's "Browser: site" chip on the question; each passes the secret
  pass, is fenced at external trust, and the turn has read a page from its
  first round, so every site it asks for is marked `untrusted`. Its answer
  records the page as outside text, so the label lasts for the rest of the
  conversation: a later question is held to the site rule above, and the
  person's own typed words make only a resume, a check or a stop of a plan
  they started (ADR-0186).
- **Working in the page in front.** `browser_use_tab {why}` is offered where
  the app takes it (`desktop_use_tab`), and binds the turn as `browser_open`
  does. It names no address: the app asks the person to let Ask Crewlet work
  in the very tab in front (`browser.useTab`), loads nothing in it, and
  answers with a scope on its site, which binds the turn only on a public site
  that is not the engine's own. The tab stays the person's: the app asks once
  for each tab the person opened and each site in it, and after a yes works
  there without asking again, even on an `untrusted` request, since the
  person chose that very tab; "Always allow" covers only the tabs Ask Crewlet
  opens.
- **Several tabs, by the engine's handles.** Where the app names its tabs
  (`desktop_tabs`), a run is offered `browser_tabs` and names a tab on
  `browser_read`, `browser_act` and `browser_handoff` by a handle the engine
  gave it, t1 to t8 (the desktop browser's cap): the engine sends the app's
  own id, and a handle it never gave is refused before anything is sent. A
  value typed in one tab that was read in another carries `from`, the source
  tab and the address of the engine's own record of its read there, and the
  app asks the person before it is typed. The tab list is fenced as the
  sites' words, and each tab keeps its newest read across parks. An act the
  browser never confirmed holds every later act until a read of its own tab
  (by its handle; else, for an act that named no tab, by the app's id where
  it gave one, or a read naming no tab, of the tab in front), or a list of the
  tabs that no longer shows its handle's tab.

## Why the obvious alternatives are wrong

**Only plan steps.** A person in the desktop app who asks to open a site was
told Ask Crewlet could not control their browser, which was false: the app's
browser was right there, and a one-off site has no plan to bind it to.

**A browser the engine runs.** The sites a person means are the ones signed in
in their own browser; an engine-run browser would need their credentials.

**A dashboard card to approve each site.** The app asks where the browser is,
and a card in the drawer would teach the person to approve sites they cannot
see.

**The whole page in front with every question.** The address, title and
selection are what the person is looking at, and a question about something
else has no use for them; the site alone tells the model where the person is,
and the chip adds the rest when they want it.

**The app's tab ids in the model's hands.** An id a page's text could name
would let it point a call at another tab; the engine's handles name only the
tabs the run was shown.

## What this does not decide

The app's own question, its Allowed sites and how it rules a risky step, which
the desktop app owns and the dashboard's `lib/desktop/bridge.ts` copies.
