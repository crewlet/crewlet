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
  - `internal/oidc.TestAnIssuerThatAdvertisesNoRequestObjectsIsSentNone`
  - `internal/api/authapi.TestAnInvitationToAnAddressNoRequestCarriesIsRefusedByName`
- **Tag-status:** unreleased

## The decision

**An invitation a person here issued is handed to an issuer that reads
request objects** (ADR-0185), one whose discovery document advertises
`request_parameter_supported` and, where it lists
`request_object_signing_alg_values_supported`, ES256. It goes as a request
object by value (RFC 9101): `GET {authorization_endpoint}?client_id=<id>&
request=<JWS>`, an ES256 JWS typed `oauth-authz-req+jwt` holding the flight's
authorization parameters and `invitation`: who invited (the seat's name in the
chart and the address of the active person holding it), the role (`admin`
where the invitation confers `admin`, `member` otherwise), the invited address
and its end. It names no company and carries no other member, since an issuer
that reads invitations may refuse either and show the client's registered
name. It lives five minutes. An ENDED invitation is signed too, so such an
issuer may show an expired page that asks the inviter for a new one; a
redeemed one stays the link's `410`. The engine compares the returned address
folded as such an issuer folds it (NFC, then Unicode case folding,
`oidc.FoldEmail`), taking an internationalized address from the ID token.

**Every other invitation keeps the plain request**: one to an issuer that
advertises no request objects, a Tier A token's, a service account's, the
founder's seed, or one whose inviter has left, been suspended, or holds an
address no key opens or no request carries. The engine alone compares the
address that returns, as for every redemption, and an ended one is the link's
`410`. An invitation to an address no request carries (past 254 bytes, or not
one bare address) is refused at the start by name.

**The request is signed, not encrypted, so whoever holds the link reads the
inviter's address.** The start answers the request object to the browser that
presented the link's secret, and it names the address of the person holding
the inviting seat now. That is accepted: the link is a credential the inviter
sent to that person, the invitation's own page already names who sent it, and
the issuer needs the address to ask the inviter for a new invitation. A link
somebody forwards discloses it too, as it discloses the invitation.

**The signing key is derived from the keyring, one P-256 key per entry**
(`internal/runtoken`'s derivation under its own domain), never stored, so every
node given one keyring signs and publishes the same keys. The active entry's
key signs; every entry's is published at `api.external_url` +
`/auth/oidc/jwks`, the key set the company's client registers as its
`jwks_uri`, on the admin listener: the client's own host, where an issuer may
require it. Each key is named by its RFC 7638 thumbprint. The keyring's
rotation rotates it: an added key is published from the first restart, signs
from the flip, and is withdrawn when it leaves the ring, long after the five
minutes a request it signed lives. The engine publishes at most four keys, a
bound of its own that an issuer may also hold it to, so a node with an issuer
holds at most four keyring entries (`internal/config` refuses a fifth, and the
sign-in surface a Vault keyring's at start).

**What the issuer answers lands where the person can act**: an invitation's
flight on the invitation's screen by its id (`/dashboard#/invite/<id>`, never
its secret), a sign-in on the sign-in. `access_denied` is `issuer_cancelled`
(cancelled, or a full company); `invalid_request_object` is
`issuer_invitation_refused` (this node's clock or claims, logged at `ERROR`)
only for a flight that sent a request object, recorded in the sealed flight,
so a forged return writes no `ERROR` line; `temporarily_unavailable` and
`server_error` are `issuer_unavailable`; any other code is `issuer_refused`.

## Why the obvious alternatives are wrong

**A key the engine generates and stores**, sealed in the coordination store with
a rotation of its own. It needs a writer every node agrees on, a schedule, a
lease and a runbook beside the keyring's, for a key whose only reader is the
issuer. Derived from the keyring, it has no state and rotates by the runbook
operators already follow for everything else the keyring signs.

**Publishing the active key alone.** During the keyring's flip some nodes sign
with the old key and some with the new, and a request signed before a node
flipped would fail against that node's set: the issuer reads the set from any
node.

**Naming an inviter for an invitation no person issued** (the company, or the
node's own address). An issuer that reads invitations may mail the inviter's
address when a person asks for a new one; an invented one mails nobody who can
issue one.

**Encrypting the request object** (a JWE to the issuer's key) to keep the
inviter's address from the link's holder. It adds an encryption key the engine
must fetch and track per issuer for an address the link's holder already has
reason to know, and the issuer's own pages show who invited.

**Putting the link's secret in the landing address**, so the invitation's
screen could reopen it at once. The secret rides only in a fragment the person
opened and in bodies, never in an answer this node writes; a screen that
reopens the invitation keeps the link in its tab for the flight's ten minutes.

## What this does not decide

The issuer's pages, its throttles and what it records, which are its own. The
dashboard's words for each outcome. Whether a machine-issued invitation could
name an inviter: that needs an issuer to take an invitation with no inviter
address first.

## Amendment: the newest four are published, and a file may hold any number

The keys that a request's signing key is derived from are the fleet's own (ADR-4456), and their number only grows. So the engine
publishes the newest four, the one that signs always among them, and no node is refused for how many keys its file holds. A key
drops out of the four only once four others have come after it, and a request lives five minutes.
