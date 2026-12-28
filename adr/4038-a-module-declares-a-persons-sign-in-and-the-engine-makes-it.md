# ADR-4038: A module declares a person's sign-in and the engine makes it

- **Status:** accepted
- **Authority:** `internal/module`
- **Enforced-by:**
  - `internal/module.TestAWrongSignInIsRefused`
  - `internal/module/call.TestARequestGoesOutAsWhoeverSignedIn`
  - `internal/module/ask.TestAProgramIsToldThatSomebodySignedIn`
  - `internal/module/asks.TestAModuleIsAgreedToForItsSignIn`
  - `internal/module/connection.TestALookSaysHowTheSignInStands`
  - `internal/engine.TestAModulesSignInIsMadeKeptAndRenewed`
  - `internal/engine.TestAModulesFixedSignInIsSentUntilItEnds`
  - `internal/engine.TestAModulesSignInIsHeldBackOnceTheSetupChanged`
  - `internal/engine.TestAModulesSignOutLeavesTheOthersAtTheApp`
- **Tag-status:** unreleased

## The decision

Some vendors let nobody in but a person: AdMob and AdSense refuse service accounts, and
many smaller ones offer nothing but OAuth.

**The file says where somebody signs in, as which registered app and for what. Everything
between is the engine's**, on the grants of ADR-0075 and ADR-0178: a connection's sign-in
is a grant of the integration family, by the connection's name. So a module that is only a
file can have one, and no module's program sees a code, a refresh token or an access token.
It hears that somebody signed in.

**What was granted is kept, whatever that is.** Some vendors let a person leave something
out. What is missing is told on the connection's row, and only what needs it fails. The
engine's own Google products stay with ADR-0178's rule, which knows its one vendor.

**A vendor that issues no refresh token has its access token kept, sealed**, until it ends
or is refused. ADR-0075 refuses such a grant, since a tool server's page has no way to say
ahead that somebody has to sign in again. A connection's row has.

**A grant stays with the app and the authorization server it was made at.** An update of
the module, or another answer in its form, that changes either holds the grant back until
somebody signs in again. It is never sent to the new one.

**A grant is ended at the vendor only where no other live one of the company's is at the
same authorization server.** Whether ending one ends a person's every grant there is the
vendor's to know, and what was ended can't be brought back. Where another is live, the
person is told where to end this one by hand, in the file's words.

**A company agrees to the scopes before it installs the module**, with those that any
level of an agent can need later. The sign-in asks for what the levels in use need now.

## Why the obvious alternatives are wrong

**A question to the module's program**, as an agent's trips are. OAuth is the commonest way
into an app, so a file alone has to manage it. The state, the verifier, the exchange, the
renewal by one node and the revocation are the same everywhere, and each module's own copy
of them would be one more place for a refresh token to be lost or shown.

**A token that a person pastes.** It is tied to them just the same, is renewed by nobody,
and few vendors offer one with less than all their rights.

**The vendors' published metadata in place of addresses in the file.** Many of the vendors
that need this publish none, and an address found at run time isn't one that the company
agreed to.

## What this does not decide

A sign-in of each agent's own, which the trips of a module's program do. Registering the
app by request, and the device flow.
