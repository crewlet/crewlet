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
- **Tag-status:** unreleased

## The decision

ADR-0186 let Ask Crewlet act in the person's desktop browser only on a plan's
outside step. This record amends that rule: **Ask Crewlet may also use the
browser on one site the person allows, outside any plan step**, through the
desktop app's own question (`browser.request`), and everything else ADR-0186
holds for a browser run holds for it.

- **Offered only where the app can ask.** `browser_open {url, why}` is offered
  on a question asked from the desktop app whose browser takes a site (the
  request's `desktop_open`), and never on a turn a plan step's press bound.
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
- **Text from outside asks again.** A turn that has read text the company
  cannot vouch for (a page, a vendor's answer) sends its request marked
  `untrusted`: the app then asks the person even for a site they always
  allow, and shows them the whole address, since the text may have chosen it
  and put data in it.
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
- **Drawn in its turn.** A site's run has no plan step to draw it, so the chat
  turn draws it with the same pieces: what it needs from the person, its page
  with a still the tab took, and what it did, one row per action. It reads as
  one state until it ends, in the drawer and in a conversation's listing.

## Why the obvious alternatives are wrong

**Only plan steps.** A person in the desktop app who asks to open a site was
told Ask Crewlet could not control their browser, which was false: the app's
browser was right there, and a one-off site has no plan to bind it to.

**A browser the engine runs.** The sites a person means are the ones signed in
in their own browser; an engine-run browser would need their credentials.

**A dashboard card to approve each site.** The app asks where the browser is,
and a card in the drawer would teach the person to approve sites they cannot
see.

## What this does not decide

The app's own question, its Allowed sites and how it rules a risky step, which
the desktop app owns and the dashboard's `lib/desktop/bridge.ts` copies.
