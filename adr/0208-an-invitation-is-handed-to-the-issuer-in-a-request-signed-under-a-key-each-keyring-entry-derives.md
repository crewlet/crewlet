# ADR-0208: An invitation is handed to the issuer in a request signed under a key each keyring entry derives

- **Status:** accepted
- **Authority:** `internal/api/authapi`
- **Enforced-by:**
  - `internal/oidc.TestAnInvitationsRequestCarriesTheContractsClaimsAndNoOther`
  - `internal/oidc.TestARequestLivesWithinTheIssuersBoundAndIsNeverRepeated`
  - `internal/oidc.TestAnInvitationTheIssuerWouldRefuseIsNeverSigned`
  - `internal/oidc.TestAnAddressIsFoldedAsTheIssuerFoldsIt`
  - `internal/oidc.TestAnInternationalizedAddressIsTakenAsTheIssuerNamesIt`
  - `internal/api/authapi.TestAnInvitationAPersonIssuedIsHandedToTheIssuerSigned`
  - `internal/api/authapi.TestTheIssuersFoldedAddressIsTheInvitationsOwn`
  - `internal/api/authapi.TestAnEndedInvitationIsSignedSoTheIssuerShowsItsExpiredPage`
  - `internal/api/authapi.TestAnInvitationNoPersonIssuedKeepsThePlainRequest`
  - `internal/api/authapi.TestTheKeySetPublishesAKeyPerKeyringEntryAndTheActiveOneSigns`
  - `internal/api/authapi.TestEachAnswerTheIssuerRefusesWithLandsOnWhatThePersonCanDo`
  - `internal/config.TestAnIssuersKeyringHoldsAtMostTheKeysTheIssuerReads`
- **Tag-status:** unreleased

## The decision

**An invitation a person here issued is handed to the issuer** (ADR-0185) in
a request object (RFC 9101, by value): `GET {authorization_endpoint}?client_id=
<id>&request=<JWS>`, an ES256 JWS typed `oauth-authz-req+jwt` holding the
flight's authorization parameters and `invitation`: who invited (the seat's
name in the chart and the address of the active person holding it), the role
(`admin` where the invitation confers `admin`, `member` otherwise), the
invited address and its end. It names no company and carries no other member:
the issuer refuses both, and shows the client's registered name. It lives five
minutes. An ENDED invitation is signed too, so the issuer shows its expired
page and asks the inviter for a new one; a redeemed one stays the link's
`410`. The issuer signs in only the invited address and returns it folded (NFC,
then Unicode case folding), and the engine compares the invitation's address
folded the same way (`oidc.FoldEmail`), taking an internationalized address
from the ID token.

**An invitation no person here issued keeps the plain request**: a Tier A
token's, a service account's, the founder's seed, or one whose inviter has
left, been suspended or whose address no key opens. It has no inviter the
issuer could ask for a new one; the engine alone compares the address that
returns, as for every redemption, and an ended one is the link's `410`.

**The signing key is derived from the keyring, one P-256 key per entry**
(`internal/runtoken`'s derivation under its own domain), never stored, so every
node given one keyring signs and publishes the same keys. The active entry's
key signs; every entry's is published at `api.external_url` +
`/auth/oidc/jwks`, the key set the company's client registers as its
`jwks_uri`, served on the admin listener because the issuer requires it on the
client's own host. Each key is named by its RFC 7638 thumbprint. The keyring's
rotation rotates it: an added key is published from the first restart, signs
from the flip, and is withdrawn when it leaves the ring, long after the five
minutes a request it signed lives. The issuer reads at most four keys, so a
node with an issuer holds at most four keyring entries (`internal/config`
refuses a fifth, and the sign-in surface a Vault keyring's at start).

**What the issuer answers lands where the person can act**: an invitation's
flight on the invitation's screen by its id (`/dashboard#/invite/<id>`, never
its secret), a sign-in on the sign-in. `access_denied` is `issuer_cancelled`
(cancelled, or a full company), `invalid_request_object` is
`issuer_invitation_refused` (this deployment's to fix, logged at `ERROR`),
`temporarily_unavailable` and `server_error` are `issuer_unavailable`, and any
other code is `issuer_refused`.

## Why the obvious alternatives are wrong

**A key the engine generates and stores**, sealed in the coordination store with
a rotation of its own. It needs a writer every node agrees on, a schedule, a
lease and a runbook beside the keyring's, for a key whose only reader is one
issuer. Derived from the keyring, it has no state and rotates by the runbook
operators already follow for everything else the keyring signs.

**Publishing the active key alone.** During the keyring's flip some nodes sign
with the old key and some with the new, and a request signed before a node
flipped would fail against that node's set: the issuer reads the set from any
node.

**Naming an inviter for an invitation no person issued** (the company, or the
node's own address). The issuer mails the inviter's address when a person asks
for a new invitation; an invented one mails nobody who can issue one.

**Putting the link's secret in the landing address**, so the invitation's
screen could reopen it at once. The secret rides only in a fragment the person
opened and in bodies, never in an answer this node writes; a screen that
reopens the invitation keeps the link in its tab for the flight's ten minutes.

## What this does not decide

The issuer's pages, its throttles and what it records, which are its own. The
dashboard's words for each outcome. Whether a machine-issued invitation could
name an inviter: that needs the issuer to take an invitation with no inviter
address first.
