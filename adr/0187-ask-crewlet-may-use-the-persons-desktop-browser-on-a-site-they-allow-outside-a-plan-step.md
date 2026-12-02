# ADR-0187: Ask Crewlet may use the person's desktop browser on a site they allow, outside a plan step

- **Status:** accepted
- **Authority:** `internal/assistant`
- **Enforced-by:**
  - `internal/assistant.TestBrowserOpenIsOfferedOnlyFromTheDesktopAppAndNeverOnABoundTurn`
  - `internal/assistant.TestAnAllowedSiteBindsTheRestOfTheTurn`
  - `internal/assistant/catalog.TestBrowserOpenOpensOnlyAPublicSite`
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
  they take back there. A refusal or a closed question binds nothing.
- **The engine holds the address first.** Before it reaches the tab the
  address is https on a public site's host: no credentials, no loopback,
  private-network or link-local host (an IP literal or a local name), never
  the engine's own host, and at most 2048 bytes (`catalog.OpenURL`).
- **One site, one scope.** An allowed site's scope binds the rest of the turn:
  `browser_read`, `browser_act`, `browser_handoff` and `browser_end` work in it
  under a plan step's rules (risky steps ask the person in the app, a password
  is never typed, page text is fenced at external trust and taints the turn,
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
