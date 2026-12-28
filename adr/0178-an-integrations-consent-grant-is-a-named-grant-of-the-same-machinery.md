# ADR-0178: An integration's consent grant is a named grant of the same machinery

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestAModulesSignInIsMadeKeptAndRenewed`
  - `internal/engine.TestSigningInAtAModuleAgainEndsNothingAtTheApp`
  - `internal/engine.TestAModulesSignInThatIsNotKeptEndsNoOther`
  - `internal/engine.TestADisconnectEndsAModulesSignIn`
  - `internal/api/setupapi.TestAConsentGestureIsRefusedACallerWithoutSecretsWrite`
  - `internal/fleetsecrets.TestAnOAuthGrantIsUnreachableFromTheOperatorsView`
  - `internal/api/configapi.TestADisconnectGivesUpTheIntegrationsConsentGrant`
- **Cost-when-tried:** not tried. Some vendors let nobody in but a person, AdSense and AdMob among them; without an engine-held grant, a person's token would have to be pasted, unrenewed, or put in an agent's box.
- **Tag-status:** unreleased

## The decision

**One grant implementation, many families.** ADR-0075's sealing, renewal lease, signed sign-in state, callback, revocation and refusal record serve a *named* grant of a family (`coord.GrantFamily`): an MCP server's (`mcp`) and an integration's consent grant (`integration`). Each family keeps its own records: its sealed row `<owner>/<name>/refresh` in `fleetsecrets.Estate`, its public half, its sign-in record and its renewal lease, so an MCP server and an integration of one name never share a grant, and MCP's classes (`mcp_oauth`, `mcp_sign_in`, `mcp_oauth_renewal`) are unchanged.

**An integration's grant is `integration/<kind>`.** It is sealed at `integration/<kind>/refresh` under the estate owner `integration`, which no `${VAR}`, listing, reveal or snapshot reaches. Its public half (`integration_grant`) holds who signed in on Crewlet and when, the scopes granted and the vendor's redacted words for the renewal it last refused; its sign-in (`integration_sign_in`) holds the sealed PKCE `S256` verifier; one node renews at a time under `integration_grant_renewal`.

**What a sign-in asks, and where, is its integration's.** An administrator at a fresh step-up starts it (a `consent` setup requirement), as the app the company registered. A module's file names the authorization server and the scopes, and what is kept of the answer is ADR-4038's.

**Renewal and refusal are ADR-0075's.** A refresh token the vendor returns replaces the sealed one at the version read; a 401 is one renewal and one retry; `invalid_grant` is recorded on the grant, reported as `credential_rejected`, and no node asks the vendor again until somebody signs in.

**Signing in again never revokes; giving up revokes only alone.** A vendor's revocation may end every grant the person made to the company's app, so revoking the replaced token could end the one just sealed: the new token replaces it and the old is held nowhere. A sign-out or a disconnect deletes the sealed row, the record and any sign-in, and revokes at the vendor only where no other live grant of the company's could end with it; otherwise it says how to end the access there.

## Why the obvious alternatives are wrong

**A copy of the MCP grant code for integrations** would be two implementations of the same security rules, which drift: a fix to one renewal path would leave the other spending refresh tokens twice.

**Reusing MCP's classes with an `integration/` server name** would put two families in one record set, so an MCP listing, alarm or removal would read integration grants, and a rolling upgrade would hand integration grants to nodes that do not know them.

**Revoking on every sign-out** would end a second connection's grant wherever the vendor ends all of a person's at once, which a person cannot see.

## What this does not decide

Per-seat consent grants, and which connections take one: a module's file says it.
