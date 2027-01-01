# ADR-0185: A configured issuer says who a person is, and the engine decides the rest

- **Status:** accepted
- **Authority:** `internal/api/authapi`
- **Enforced-by:**
  - `internal/oidc.TestAnIDTokenIsRefusedForEachReason`
  - `internal/oidc.TestTheAuthorizationRequestCarriesTheS256ChallengeOfTheFlightsVerifier`
  - `internal/oidc.TestAPlainChallengeIsRefusedAtTheTokenEndpoint`
  - `internal/oidc.TestDiscoveryRefusesAnIssuerThisEngineCannotSignInWith`
  - `internal/oidc.TestADisableIsRefusedForEachReason`
  - `internal/oidc.TestALogoutIsRefusedForEachReason`
  - `internal/api/authapi.TestEveryReturnThatIsNotTheFlightsSignsNobodyIn`
  - `internal/api/authapi.TestASignInThroughTheIssuerOpensThePasswordsSession`
  - `internal/api/authapi.TestASubjectNoPersonHoldsSignsNobodyIn`
  - `internal/api/authapi.TestAnInvitationRedeemedThroughTheIssuerLinksItsSubjectForItsOwnAddress`
  - `internal/api/authapi.TestTwoCompaniesUnderOneIssuerNeverResolveEachOthersSubject`
  - `internal/api/authapi.TestAStepUpAfterAnIssuersSignInAsksTheEnginesOwnFactor`
  - `internal/api/authapi.TestAnIssuersSessionCannotEnrolOrReplaceASecondFactor`
  - `internal/api/authapi.TestAPersonLinksTheirOwnAccountThroughTheSessionThatAsked`
  - `internal/api/authapi.TestTheReturnOfALinkAsksWhatItsStartAsked`
  - `internal/api/authapi.TestAnIssuersDisableEndsWhatItsPersonHolds`
  - `internal/api/authapi.TestAReplayedDisableIsRefused`
  - `internal/api/authapi.TestAForgedOrMisaddressedDisableMovesNothing`
  - `internal/api/authapi.TestALateDeliveryOfADisableIsTakenOnce`
  - `internal/api/authapi.TestABurstOfTheIssuersNoticesIsTakenWhole`
  - `internal/api/authapi.TestAReplayedNoticeClearsNoRefusals`
  - `internal/api/authapi.TestABackChannelLogoutEndsTheSessionsItsSidNames`
  - `internal/api/authapi.TestABackChannelLogoutOfASubjectEndsEverySessionAndNoToken`
  - `internal/api/authapi.TestABackChannelLogoutIsRefusedWhenReplayedForgedOrMisaddressed`
  - `internal/api/authapi.TestABackChannelLogoutOnANodeBehindIsFinishedOnceItCatchesUp`
  - `internal/api/authapi.TestABackChannelLogoutThatFailsInTheRequestIsFinishedAfter`
  - `internal/api/authapi.TestABackChannelLogoutOfASubjectSparesASignInSince`
  - `internal/api/authapi.TestLogoutFollowUpsAreCapped`
  - `internal/iamdomain.TestADisableEndsSessionsAndTokensTogetherAndNothingRevivesThem`
  - `internal/iamdomain.TestADisableDeliveredAgainCollapsesOntoTheFirst`
  - `internal/iamdomain.TestTheSessionsALogoutEndsAreReadAtTheLogsEnd`
  - `internal/iamdomain.TestALogoutEndsSessionsFromBeforeAReanchor`
  - `internal/iamdomain.TestARedemptionThroughTheIssuerHoldsItsLink`
  - `internal/iamdomain.TestALinkIsADirectoryValueWithOneHolder`
  - `internal/config.TestAnIssuerBlockThatCannotBeTrustedIsRefused`
  - `internal/config.TestAnIssuerHoldsEverySessionToAWeek`
  - `internal/config.TestTheIssuerSecondFactorAsksWhomItsValueNames`
  - `internal/config.TestTheIssuerSecondFactorIsHeldToTheNodesFloor`
  - `internal/api/authapi.TestAnIssuersSignInAsksTheEnginesOwnFactorWhereTheCompanySays`
  - `internal/api/authapi.TestAnIssuersSignInWithNoFactorToAskIsRefusedAndSaysWhy`
  - `internal/api/authapi.TestAnIssuersFactorOpensNothingWithoutTheRightCodeAndItsFlight`
- **Cost-when-tried:** the provider sign-in this engine carried until September 2026 trusted the provider for more than identity (a group claim mapped to grants, the provider's `acr` and `auth_time` taken as a step-up, a deactivation probe and refresh-token custody per person), and its removal deleted about 14,700 lines across `internal/oidc`, `internal/api/authapi`, `internal/iamdomain` and `internal/config`
- **Tag-status:** unreleased

## The decision

**A node may sign people in through one OpenID Connect issuer its operator
configures**, and trusts it for exactly one fact: which subject is at the
keyboard. Everything else stays the engine's: who is a member, which seat they
hold, what they may do (ADR-0032, ADR-0033), whether a gesture needs a fresh
proof, and how long a session lives (ADR-0152). No claim the issuer sends (a
group, a role, an `acr`, an `amr`, an `auth_time`) confers a grant or counts as
a proof, and a token the issuer minted is never accepted as a bearer on any
route. The issuer is Tier A, `api.auth.oidc` (its `issuer` URL and this
company's `client_id`), because it is part of the node's root of trust
(ADR-0011), and nothing in the engine names a particular issuer.

**The flow is the authorization code flow with PKCE, for a public client.**
Each company is its own client with no client secret, so there is no per-company
secret to seal, rotate or leak. The engine sends `code_challenge_method=S256`
and nothing weaker, a `state` and a `nonce` bound to a short-lived `__Host-`
flight cookie, and one exact redirect URI, `api.external_url` plus
`/auth/oidc/callback`, which the issuer must hold as an exact match. It reads
the issuer's discovery document and keys, and refuses an ID token unless its
signature verifies under an asymmetric algorithm the issuer publishes (never
`none` or an HMAC), its `iss` is the configured issuer exactly, its `aud`
names this client (and `azp` does, when there are several), its `nonce` is the
flight's, it is unexpired and recently issued, and its `email_verified` is
true. A deployment whose `api.external_url` is not https cannot configure an
issuer: the session and flight cookies need the `__Host-` prefix, which needs
`Secure`.

**A subject is local to the company.** The engine keys an issuer sign-in on
the pair (`iss`, `sub`) and never on an address, and expects the issuer to give
each company a different subject for the same person (pairwise subjects), so
two companies cannot join their directories on it. The engine does not depend
on that for its own correctness: a link is per company either way.

**Membership stays in the engine.** A subject signs nobody in until it is
linked to a person, and a link is made only by a credential the engine minted:

- **redeeming an invitation** (ADR-0032): the person opens the invitation's
  link, signs in at the issuer, and the subject is linked to the person the
  redemption creates on the invitation's seat. The issuer's verified address
  must equal the invitation's, so a forwarded link is not a way in;
- **the founder's claim**, which is the same gesture: the first seat is claimed
  by redeeming an invitation minted under a Tier A token while `/health` says
  `identity: unclaimed`, and like every invitation it is spent once;
- **linking your own account**, from the Account page after a step-up, for a
  person who already signs in with a password.

A subject no person holds is told it is not a member of this company and is
offered nothing else: there is no sign-up by issuer, and an issuer account is
never joined to a person by its address. An administrator can remove a link (a
directory write, so a step-up); nobody can make one for somebody else.

**An issuer sign-in opens the session a password opens.** It is the same
`__Host-crewlet_session` cookie, host-only on the company's own host, under
the same deadlines, revocation epoch and generation, and it ends everywhere the
same way. Its lifetime is the company's `sign_in.session_lifetime_seconds`, and
on a node with an issuer configured `api.auth.limits.max_session_lifetime` may
not exceed 7 days, so no issuer sign-in outlives a week without the person
returning to the issuer.

**The issuer can end a session at once, and is asked at least hourly.**

- **Back-channel logout** (OpenID Connect Back-Channel Logout 1.0): the issuer
  posts a signed logout token to `/auth/oidc/logout`. The engine verifies it as
  it verifies an ID token (signature, issuer, audience, a recent `iat`, the
  logout event, no `nonce`), refuses a `jti` it has already seen, and ends every
  session of that subject in this company, or the one its `sid` names, closing
  their live sockets. The token is the credential, so the route joins the
  guard's exemption list, and a deployment with a private path to its issuer
  may route it there; the engine decides nothing by where a request came from.
  An issuer never delivers a logout again, so once its `jti` is claimed the
  engine answers `200` and finishes what it could not in the request (a node
  behind the identity log, a store or a close that failed) in the background
  for up to an hour, ending a subject's sessions started by the log's end at
  receipt and never a sign-in since. One dropped by a restart, a stop or the
  hour is logged as an error naming its person and the sessions it left open,
  and the hourly re-check below ends those sessions.
- **A disable** is a Security Event Token (RFC 8417) of the OpenID RISC
  `account-disabled` type, pushed (RFC 8935) to `/auth/oidc/events` and
  verified the same way. It moves the person's revocation epoch, which ends
  every session and every machine token they hold here together. Re-enabling
  them at the issuer revives nothing: they sign in again and mint new tokens.
  The engine accepts a SET whose `iat` is up to a day old, since a transmitter
  retries the SET it first signed, and writes the revocation under an operation
  derived from its `jti`, so a late delivery is taken once. Telling the
  company's administrators is a follow-up: the engine has no notice to
  administrators for identity events yet, and this one should arrive with the
  one a password sign-in sends under `admins` rather than build its own. Until
  then the disable is in the audit trail as a session ending with the issuer's
  reason.
- **Either ends a sign-in still under way**, which has no session to close yet.
  Before it reads the log's end or moves the epoch, a notice records in the
  coordination store when it came, under the issuer's session it names, or else
  under the subject. A sign-in reads that when the issuer's answer returns,
  before a code is used up and once its session is recorded, before the browser
  has its cookie: under a session the issuer ended it is over, and under the
  subject it is over unless it surely began since. A session that replaces
  another is as old as the one it replaces. What can't be read opens nothing.
- **The hourly re-check** is the net under both: each issuer sign-in's refresh
  token, sealed and renewed by one holder as an MCP server's grant is
  (ADR-0075), is exchanged at least once an hour. It is kept in a bucket of its
  own in the coordination store, not among the company's secrets, because a row
  a sign-in, rewritten hourly, would slow every read of those. The issuer's word
  that the sign-in is over ends its sessions. An issuer that cannot be reached,
  or refuses for another reason, leaves them the company's grace,
  `sign_in.issuer_grace_seconds` (4 hours by default, at most
  `api.auth.limits.max_issuer_grace`, itself at most 24 hours), after which
  issuer sessions fail closed. The grace counts from the issuer's last yes, a
  stop of the company's own nodes included. They fail closed where no node asks,
  too: each node reads when the last pass over the sign-ins finished and, once
  that is as long ago, answers `503` to an issuer's session whose sign-in the
  issuer hasn't confirmed since then either.
  Machine tokens are not issuer sessions and keep
  working, so a pipeline survives an issuer outage.

**Signing out of a company ends that company's session, and signing out at
the issuer ends every company's.** The engine's sign-out ends this session
only, as it does today, and "sign out everywhere" moves the person's epoch
here; neither signs the person out of their other companies. A page that finds
no session after a sign-out or a failed attempt waits for the person to choose
to continue, so a signed-out tab never signs itself back in through a live
issuer session.

**The engine's own second factor is asked at step-up, and at sign-in only where
the company says.** The company's `sign_in.issuer_second_factor` is `none` (the
default), `admins` or `everyone`, within a node limit as every sign-in value is
(ADR-0152). A step-up after an issuer sign-in is the engine's own factor (an
authenticator code today, a passkey when the engine has one); it never reads
the issuer's `amr`, `acr` or `auth_time`. Every person enrols that factor while
redeeming their invitation, in the enrol-only session the engine opens today,
and a lost factor is replaced only through the one-time link an administrator
issues: an issuer session alone can never enrol one. With an issuer configured,
releasing an agent's held action (a tool call parked for approval, ADR-0077,
or a spend, public or admin act, ADR-0171) asks `step_up` too.

**Password sign-in stays.** A node with no `api.auth.oidc` behaves exactly as
it does today. A company on an issuer chooses who may still sign in with a
password, `sign_in.password_sign_in`: `admins` (the default, the outage path
for administrators who set one), `everyone`, or `off`. While it is `admins`,
every password sign-in notifies every administrator. There is no password reset
by mail on either path; the administrator's one-time link stays the way back.

### Migration

- **A company that keeps passwords** changes nothing: the block is
  absent and every surface reads as it does now.
- **A company that adopts an issuer** sets `api.auth.oidc` on every node once
  every node runs a build that serves it, registers the redirect URI, and each
  person links their account from the Account page at their next visit. Until
  they do they sign in as before, so nobody is locked out by the switch.
  `password_sign_in` then moves to `admins` or `off` as the company decides.
- **A company that starts on an issuer** never has a password: its founder
  claims the first seat through the founder's invitation, and everyone after
  joins through theirs.
- **Leaving an issuer** is removing the block: links stay in the estate,
  unused, and people sign in with a password set through an administrator's
  one-time link.
- `api.auth.oidc` leaves the retired-key table in `internal/config`. The block
  that table names never shipped in a tag, so the new one takes the name with a
  shape of its own and no compatibility path; `crewlet-operator` renders it in
  the same change.

### Tests the implementation ships with

The implementation is accepted only with these, each a test that fails without
the code it covers, run against an issuer the test process serves itself (no
network, no third-party account):

- an ID token is refused for each of: another issuer, another audience, an
  `azp` that is not this client, a reused or missing `nonce`, a `state` that is
  not the flight's, a missing or `plain` PKCE verifier, `alg: none` or an HMAC,
  an expired token, and `email_verified` false;
- a subject no person holds signs nobody in and creates nobody;
- an invitation links its subject once, only for its own address, and the
  founder's invitation is refused once any person exists;
- two companies under one issuer see two subjects for one person, and neither
  resolves the other's;
- an issuer sign-in asks no factor under `none`, asks it of an administrator
  under `admins`, and a step-up never reads `amr`, `acr` or `auth_time`;
- an issuer session cannot enrol or replace a second factor;
- a back-channel logout ends every session of its subject and closes their
  sockets, and is refused when replayed, mis-addressed or unsigned;
- a notice ends a sign-in still under way, wherever it has got to, and not one
  begun since;
- a disable ends sessions and machine tokens together, and a delivery of it
  hours late is taken once (notifying the administrators is a follow-up);
- an unreachable issuer ends issuer sessions only after the grace, and machine
  tokens keep working throughout;
- the session cookie is `__Host-` and host-only, and a lifetime limit above 7
  days is refused on a node with an issuer;
- with no issuer configured, every existing sign-in test passes unchanged.

Before the first tag that ships it, the relying party also passes the OpenID
Foundation's relying-party conformance profiles for the code flow.

## Why the obvious alternatives are wrong

**Passwords alone, for every company.** A person in five companies keeps five
passwords and five second factors, an organization's own identity provider
cannot end their access everywhere when they leave, and an operator who already
holds one identity per person has to keep another in every company.

**Trusting the issuer for what a person may do**, as the retired provider
sign-in did with its group-to-grant mapping and its `acr` step-up. Then
whoever controls the issuer controls every company's administration, and the
engine's directory is a cache of somebody else's. Kept to identity, a
compromised issuer can open a session as a person, read what they read and
direct their agents, and still cannot pass a step-up: it cannot change the
configuration, a credential, the sign-in policy or the people, and it cannot
release a held action. A company that wants even the session closed to it asks
for the factor at sign-in.

**A gateway in front of the engine asserting the person on every request.**
Its key asserts anybody into every company it fronts, every route needs an
allowlist that moves with each engine release, and its outage is every
company's. The engine would also lose the session revocation it already has.

**A confidential client with a secret per company.** It adds a secret to seal,
rotate and distribute for each company, and buys nothing PKCE and an exact
redirect URI do not already give a server that receives the code on its own
host.

**Enrolling the factor from an issuer session.** That is the one move that
would let a compromised issuer mint the proof meant to stop it.

## What this does not decide

The issuer itself: how it signs people up, holds passwords or passkeys,
federates enterprise sign-in, or replicates its sessions. The screens around
the hand-off, which the dashboard's own pages decide. The
passkey factor, which is its own decision and changes nothing here but what a
step-up asks. Machine tokens, the Tier A tokens and the development principal,
which are untouched. And whether the engine accepts tokens from more than one
issuer: it does not, and a second would be a decision of its own.
