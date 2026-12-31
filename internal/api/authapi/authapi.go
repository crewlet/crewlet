// Package authapi is how a person becomes a principal.
//
// # What is here, and what is deliberately not
//
// Every route here is a step in the same sequence: somebody proves who they
// are and leaves holding a session cookie. What decides whether that session
// may DO anything is internal/authz, reached through the verb each route it
// guards is mounted on — this package establishes identity and never
// authority.
//
// The machinery it drives belongs to other packages and none of it is
// reimplemented here: internal/iam/credential hashes, verifies and throttles;
// internal/iam/session mints and validates the bearer;
// internal/iamdomain writes the records and reads the estate. What this package owns is the HTTP
// shape of the sequence and the refusals.
//
// # Sign-in through an issuer
//
// ADR-0185 admits a sign-in through one OpenID Connect issuer a node
// configures (`api.auth.oidc`), trusted for which subject is at the keyboard
// and for nothing else; internal/oidc speaks the protocol. A browser begins at
// POST /auth/oidc/start (a sign-in, or an invitation's redemption) or POST
// /auth/oidc/link (linking the signed-in person's own account, after a
// step-up, asking the issuer for a fresh sign-in), which seal a flight in a
// `__Host-` cookie ([flight]) and answer the issuer's address; the issuer
// returns it to GET /auth/oidc/callback, which compares the state (a return
// that is not the flight's leaves it in place and counts for nothing; the
// relying party bounds the exchanges node-wide), spends the flight, verifies the answer and completes what it began through
// the same code a password's gesture runs, landing the browser on a dashboard
// screen. A subject is found by its link alone, a blind of (`iss`, `sub`), and
// a subject nobody holds signs nobody in and creates nobody. The session is a
// password's with NO DATABLE PROOF, since the issuer's word is no step-up, its
// bearer marked ([session.Bearer.Issuer]): its step-up asks the engine's own
// factor alone, and it never enrols or replaces one. A redemption through the
// issuer, proved by the invitation, opens a session that may only enrol. ADR-0208
// hands an issuer that reads request objects an invitation a person here issued,
// an ended one too, signed under a key each keyring entry derives ([requestKeys]),
// published at GET /auth/oidc/jwks; any other keeps the plain request, and each
// answer the issuer refuses with lands where the person can act. Where
// the company's `sign_in.issuer_second_factor` asks a person's own factor, the
// return seals a factor flight instead of a session, and POST
// /auth/oidc/factor opens it on the code ([Service.IssuerFactor]). The
// issuer's own notices arrive on public routes whose token is the credential:
// an account-disabled event moves the revocation epoch of the person holding
// its subject ([Service.IssuerEvent]), and a back-channel logout closes the
// sessions opened under the issuer's session it names, or every session of
// its subject ([Service.IssuerLogout]), read at the identity log's end; each `jti` is claimed fleet-wide once,
// failing closed, and a notice that fails to verify climbs its source's curve.
//
// # What a notice names
//
// A sign-in still under way has no session a notice could end, so a notice also
// leaves a mark in the coordination store ([NoticeMarks]):
//
//	notice                    marks                   ends, of what is under way
//	logout with a `sid`       that issuer session     everything under it
//	logout of a `sub` alone   the subject's blind     what did not surely begin since
//	account disabled          the subject's blind,    what did not surely begin since
//	                          at the latest its `iat`
//	                          may mean, or now
//
// THE MARK COMES FIRST, before the log's end is read and before the epoch moves, and
// a sign-in reads it last, once its session is recorded ([Service.openSignIn]): one
// of the two sees the other. A person is reached by the link their row holds, so one
// key covers whoever holds the subject, or nobody yet.
//
// # The rule that shapes every refusal on this surface
//
// A SIGN-IN SURFACE MUST NOT BE A ROSTER. Every failed sign-in answers one
// code, whatever actually went wrong — no such login, wrong password, wrong
// second factor, a person suspended, a person removed — and every arm spends
// the same argon2id derivation before it answers. On a node that lacks a key
// some password is sealed under, that one code is another, for every login alike. A caller that could tell
// those apart has a list of who works here and a way to test it.
//
// Both halves are needed and neither works alone: a distinguishing code makes
// equal work pointless, and a missing derivation makes the single code
// pointless. internal/iam/credential owns the cost half — a delay curve decided
// BEFORE the subject resolves, on the subject as it was TYPED from the source
// it came from, and a verification against a dummy verifier on every arm that
// has no real one — and this package owns the shape half. What the two leave
// unequal is stated there rather than padded: the directory read before the
// derivation.
//
// The exceptions are named rather than assumed, and each discloses nothing a
// stranger did not already have: a throttle refusal names only the caller's
// own recent failures from where they are, on what they typed — a name nobody
// holds climbs the curve exactly as a real one does — so it tells somebody
// they are rate-limited, which they knew, and its 429 carries the wait as a
// Retry-After; a second-factor
// prompt is reached only by somebody who already passed the first; an
// invitation's refusal is read by somebody holding the link.
//
// # A second factor is spent by the sign-in it completes
//
// Either factor the person holds is accepted — an app code, or one of their
// recovery codes when the phone is not to hand — and the one used is SPENT in
// a write to their own credentials, decided in the snapshot that checked it:
// an app code records the step it was accepted at, a recovery code is
// removed. Without the first, the drift tolerance is a ninety-second window in
// which one shoulder-surfed code works repeatedly; without the second, a
// one-time code is a second password. Two sign-ins racing one code are
// arbitrated like any other write to one person, and the loser is refused as a
// wrong code would be. The person's own curve decides a second factor before
// its code is checked, besides the pair's: every address's wrong codes climb
// one curve, a wait past five seconds is a 429, and the wrong code that takes
// it to its ceiling is announced once, as iam_second_factor_throttled. A spend this node cannot RECORD is a 503 rather than a
// session: signing somebody in on a code that stays usable is the replay the
// spend exists to close.
//
// # A required second factor is enrolled before anything else
//
// A required second factor says nobody acts on a password alone, and a
// person who holds no second factor has nothing else to present. So a sign-in
// this surface verified that proved a password and no second factor opens a
// session marked ENROLMENT-ONLY in two places, both read: its signed bearer
// ([session.Bearer.EnrolmentOnly]) and its start record. A node that has not
// applied the record serves reads on the bearer alone, so a mark on the row
// only let a password reach every read for that latency. It answers
// `status: second_factor_enrolment_required`; internal/api/auth refuses that
// session every route but the four that let its person in, and enrolling an
// authenticator through it REPLACES it with a whole session, as a step-up
// does, keeping the restricted session's proof instant: the enrolment's code
// proves a seed that session was just handed, not who holds it. Such a session
// enrols only while its person holds no second factor, decided in the
// enrolment's own snapshot, or a password-only proof outliving the person's
// enrolment elsewhere would enrol a stranger's authenticator over it. The mark
// is the session's because what restricts it is what its sign-in proved — see
// [Service.enrolmentOnly]. A seed is sealed under the fleet keyring, bound to
// its person and credential, and opened only to check a code; one that does not
// open is never a match and is logged, since no retry could change it.
//
// # Three outcomes stay three, on every write
//
// A spend whose outcome nobody can establish is the same 503 as one that could
// not be recorded, and so is every other write this surface makes: a session
// start, a close, a revocation, a factor stored, an enrolment. [landed] is the
// one test — applied or pending — and [unresolved] the one answer, carrying
// the operation id. Nothing is built on an unknown write and nothing is
// announced about it, because a row saying a session started, ended or a
// factor was enrolled is the one row in the trail that must not be false. A
// write that landed as a copy this call cannot prove is its own
// ([statelog.Result.Collapsed]) is not built on either, where what it would
// build is formed inside its decide ([built]).
//
// # Every operation id is one the ledger can vouch for
//
// The publisher vouches for a retry by the instant an operation id carries,
// and a session subject's ledger rows go after an hour
// ([iamdomain.SessionOpsRetention]). So every write here is published under an
// id in the engine's grammar: a fresh one per request ([statelog.NewOpID]),
// or a step of the lineage this request minted, for everything answered inside
// the request and never re-asked — and one DERIVED from the invitation, at its
// instant, for the redemption a retry must reproduce. None is derived from a
// session's lineage, whose instant is when that session began.
//
// # What it says about itself
//
// Every refusal reaches [Audit.Failed] and never [Audit.Emit]: a failed
// attempt's rate is the caller's to choose, so it is a counter and a share of
// one row per minute from the engine's own loop (internal/iam/authevents). A
// success is announced as the event it is — the session it opened, the step-up
// it completed, the recovery code it spent — at the site that produced it, and
// so is the one failure the engine itself decides is worth a row: a person's
// second-factor curve reaching its ceiling, which the curve reports once per
// climb.
//
// # A login cannot require a login
//
// Five entries are unguarded, because requiring a credential to obtain one
// is a deployment nobody can enter: the posture read, the login itself, the
// invitation pair, the password reset pair (one prefix each, since the link
// is the credential) and the sign-out of this session. The list is exact, not
// an /auth/ prefix, because the same surface ends sessions by name and enrols
// second factors. Sign-out is unguarded because it must clear the cookie
// whatever the node can read, and it verifies every bearer it ends itself:
// guarded, a node that could not read its identity
// estate answered it 503 first and a shared machine stayed signed in. The
// exemption and the registration are one set of constants, and a gate walks the
// mux in both directions. Each that
// touches the store is admitted by the throttle first, and each that
// changes state is origin-checked like every other write (internal/api/auth's
// CSRF gate) — the guard is what they are exempt from, not the cross-site
// rule, and that gate exempting them too is what left login CSRF open.
//
// # Links are read by whoever holds them
//
// An invitation or reset link is a credential the reader may not be. A GET
// renders and never spends, since a mail client, scanner or preview card
// prefetches. The invitation link is the dashboard's screen,
// /dashboard#/invite/<id>.<secret>; the secret travels beside it, in the view's
// X-Crewlet-Invite-Secret header and the redemption's body, never in a URL
// (the reset pair's is X-Crewlet-Reset-Secret). A secret that is not the
// link's is the same 410, in the same bytes and counted the same, as an id
// nobody issued, because told apart it says which ids exist; a link that proved
// itself and is spent is that 410 too but no failed attempt, since its reader is
// its holder or a scanner and counting it named the scanner's address as a
// guesser. A link meets no curve ([Service.uncounted]): it names nobody, so its
// only key was the address, which a stranger could hold shut for everybody, and
// its secret is 256 bits ([iamdomain.Blinder.InvitationSecret]).
//
// A redemption is retried until it lands: one record ([iamdomain.Writer.Redeem])
// holds the person, address, login, the human seat and the spent link, so an
// attempt refused for a login somebody holds writes nothing. What keeps the link
// single-use is the link. The view always carries the seat, part of what the
// person agrees to; one the chart has since retired or given an agent is the
// link's own 410, never a 400 asking for a field the form lacks, and one a
// person was bound to since is 409.
//
// A reset link is the same pair and its spend the same one record, judged in
// its own snapshot, and it signs nobody in, because a session from the link
// would skip a second factor the person holds. A first-password link (an
// administrator's create of a person on a human seat) is the same credential,
// told apart by the view's first ([iamdomain.ResetRow.First]). Every way a reset
// link fails to open is one 410 reset_spent. Each spend is its
// own operation, so a retry finds the link spent and is that 410, never a
// ledger-replayed success on a node behind the first.
//
// # Sessions
//
// Every way in sets its cookie through [session.Issue], a replacement (step-up,
// enrolment, password change) included, and leaves the browser's cache alone.
// Only a person's own sign-out of this browser goes through [session.SignOut],
// which also sends Clear-Site-Data: "cache"; every other ending deletes the
// cookie alone ([session.End]). The request guard sets no-store on the whole
// /auth/ prefix before anything beneath writes, so its own refusals, the origin
// check's and the mux's 404 and 405 are covered.
//
// A step-up replaces the session it was made from and ends the old one first,
// so a close that does not land fails the gesture rather than leaving two. The
// new one records its own proof instant but keeps the old absolute deadline,
// because restarting the clock would let confirming keep a session for ever.
// The proof instant is stamped on the fleet's time at its earliest
// ([fleettime.Clock.Proved]), and `reauth_at` and `step_up_due` judge the
// ceiling composed from it as the authority table does, so a screen warns at
// the threshold that refuses (ADR-0203).
//
// Only a session the rows still hold is ended: a sign-out of one already over
// clears the cookie and writes and announces nothing, or every cookie ever
// signed wrote a close per post. The logout's lineage comes from a bearer whose
// signature verified. Ending a named session reads its owner from this node's
// rows and asks the authority table about that owner, as iam.session.end, the
// verb DELETE /iam/people/{id}/sessions is mounted on; a check of its own
// admitted a machine token's deployment grant for anybody's session.
//
// A stale password verifier is re-hashed by the sign-in or step-up that
// presents it, in the background once the handler has answered, owned by the
// surface ([Service.Stop] waits within the listener's grace), taking a slot only
// if one is free and writing within the log's own resolve budget. Given what a
// refusal deadline left, a 64 MiB verification had spent it, and no verifier was
// ever rewritten.
//
// # Passwords
//
// A person changes their own password (POST /auth/password) by presenting what
// a step-up presents, verified on its terms and the throttle's curve, plus the
// code from anybody who holds a second factor ([Service.proveSecondFactor]).
// That is the recent proof, so no step-up comes first: the password alone let a
// stolen cookie and a known password end every other session and lock the
// person out. It is iam.credential.proof, so a machine token is refused and a
// session exchanged from a Tier A token has no password to change. The new
// password and a moved revocation epoch are one record
// ([iamdomain.Writer.SetPassword]), because a change means somebody else may
// hold the old one, so every session and token ends with it; this browser gets a
// session proved now. A change this node has not applied is 202 and opens no
// session, since the epoch is read from rows that lack the move. The policy's
// password floor binds every password and is reported by /auth/config beside the
// second-factor posture; password sign-in is always served, so there is no
// backend to report.
//
// # Machine tokens
//
// A token acts as its owner, a person, stepped up by construction, so the kind
// check and the step-up clock both passed it into TOTP enrolment and
// recovery-code regeneration. The authority table refuses what the request
// presented, the principal's Via the guard stamps, because that alone says
// nobody is present; the step-up, no verb in the table, refuses it through
// auth.PresentedToken as token_refused. A principal that is no person is 403
// forbidden there, never step_up_required, whose replay no proof could lift.
//
// POST /auth/token exchanges a presented Tier A bearer for a one-hour session
// whose subject is the token's login. The guard re-composes it from this node's
// entry on every request through the bearer's own function, so removing the
// entry or changing its id ends it wherever the node stands on the log, while a
// new value under the same id works for the rest of its hour. Every cookie this
// surface validates itself is read through [auth.SessionSubjects], built from
// the same Tier A, because against the bare estate a token's login is no person
// and its sign-out read the session as already over.
//
// # The browsers a person is told on
//
// GET, POST and DELETE under /auth/push are a person's own devices
// (internal/pushdevice), on this surface because a device ends with the session
// it was stated from and outlives its deadline. Turning one on is
// iam.device.write, a fresh proof and a person present; the page restating it at
// every load is the same route saying nobody pressed anything, whose proof may
// have lapsed, and then it confirms a device and adds none. Removing one is
// iam.session.end about oneself, which asks no proof.
//
// # How a 503 and a 409 are chosen
//
// Every 503 says whether to come back, and httpjson.Unavailable with
// auth.RetryIdentity is the only writer (auth.UnavailableIdentity for an
// identity read); a gate walks the source for http.StatusServiceUnavailable and
// the bare auth.RetryIdentitySeconds. The hint is the identity estate's two
// seconds where waiting clears the cause and none for a state-log refusal it
// does not, which a constant told clients to retry for ever. A fault waiting
// cannot clear is a 500. A lost race is 409 stale, as on /iam and /worklet: an
// account edit in the state log's words for a person ([statelog.LostRace]), a
// gesture that edits nothing to look at again in the surface's own, asking only
// that it be made again ([gestureFailed]). A verification, decoy or new
// password's hash waits for a slot of the verify cap, and one whose request
// went away while waiting is 503 and counts as no attempt.
package authapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/authevents"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

var log = logging.Get("api.auth")

// Directory is what this surface reads about people, defined HERE and kept to
// what signing somebody in needs.
//
// NO LISTING. A consumer-defined seam is the tree's
// convention, and on this surface it is also a boundary: the routes below run
// before anybody is authenticated, so the widest thing they can reach is the
// widest thing an unauthenticated caller can reach. A method that enumerated
// people would make this package one bug away from serving a roster.
type Directory interface {
	// PersonByLogin resolves a login, answering the ZERO value and a nil
	// error for one nobody holds — never a sentinel. See
	// [iamdomain.Reader.PersonByLogin] for why the absence is not an
	// error.
	PersonByLogin(ctx context.Context, login string) (iamdomain.Sighting, error)

	// SignIn resolves what a password sign-in typed, a login or an address's
	// blind, on the same three answers, with the keys the company's passwords
	// are sealed under whoever it names ([iamdomain.Reader.SignIn]).
	SignIn(ctx context.Context, login, emailBlind string) (iamdomain.SignIn, error)

	// SignInByIssuer resolves an issuer link's blind, on the same three answers,
	// with where the person's counters stood ([iamdomain.Reader.SignInByIssuer]),
	// on rows that hold everything from does, zero for whatever they hold.
	SignInByIssuer(ctx context.Context, blind string, from iamdomain.Through) (iamdomain.IssuerSignIn, error)

	// IssuerHolder is who holds an issuer link's blind for a notice about it,
	// empty for nobody, and whether this node vouches for that at end, the
	// identity log's end read before ([iamdomain.Reader.IssuerHolder]).
	IssuerHolder(ctx context.Context, blind string, end uint64) (person string, vouched bool, err error)

	// SessionsToSignOut is the live sessions the issuer's back-channel
	// logout ends, and whether this node vouches for the list at end, the
	// identity log's end when it arrived ([iamdomain.Reader.SessionsToSignOut]).
	SessionsToSignOut(ctx context.Context, person, under string, fleet fleettime.Clock,
		end uint64) ([]iamdomain.SessionRecord, bool, error)

	// IdentityLogEnd is the identity log's last sequence, as the broker holds
	// it now.
	IdentityLogEnd(ctx context.Context) (uint64, error)

	// InvitationByID resolves one invitation, on the same three answers:
	// the zero value for one nobody issued, and an error for a node that
	// could not tell — with whether this node's rows VOUCH for it
	// ([iamdomain.InvitationRow.Vouched]): only where they do is a link
	// they do not hold, or cannot admit, a dead one.
	//
	// BY ITS OWN ID and never by address, because the id is what the link
	// carries and an address lookup here would be a way to ask whether
	// somebody has been invited.
	InvitationByID(ctx context.Context, id string) (iamdomain.InvitationRow, error)

	// SessionStanding is who holds one session, or empty for a lineage
	// nobody holds, and whether this node's rows still hold it LIVE. It is
	// what makes ending a NAMED session a check against this node's own
	// rows rather than a claim the caller made — and what keeps a session a
	// record already ended from being ended, and announced, again.
	//
	// EMPTY IS PROVED, never read bare: a lineage these rows hold no record
	// of is nobody's only where they hold every record the identity log
	// does, and otherwise the answer is an error — a node behind the log is
	// missing the row of a session that is still running, and "ended" would
	// be a lie about it. See [iamdomain.Reader.SessionStanding].
	SessionStanding(ctx context.Context, lineage string, fleet fleettime.Clock) (
		owner string, live bool, err error)

	// ResetByID resolves one password reset link by its credential id, on
	// the same three answers — the zero value for an id that is no link —
	// with whether this node's rows vouch for it, as
	// [Directory.InvitationByID] does. BY ITS OWN ID, for
	// [Directory.InvitationByID]'s reason.
	ResetByID(ctx context.Context, id string) (iamdomain.ResetRow, error)

	// Person answers one directory row by id, or [iamdomain.ErrNotFound]:
	// the signed-in caller's own, whose name `GET /auth/session` carries,
	// or an invitation's inviter's, whose address the issuer is handed.
	Person(ctx context.Context, id string) (iamdomain.PersonRow, error)

	// Requester is who holds one seat, and whether anybody does
	// ([iamdomain.Reader.Requester]): the person an invitation issued as
	// that seat names as its inviter.
	Requester(ctx context.Context, seat string) (iamdomain.Requester, bool, error)
}

// Writer is what this surface writes, defined here for Directory's reason.
//
// # Every write answers all three outcomes
//
// Each method answers the framework's own [statelog.Result], and never a bare
// position, because the position alone cannot tell `applied` and `pending`
// (both durable) from `unknown` (nothing established): a zero position beside
// a nil error read as success, so a second factor whose spend may not have
// landed opened a session, and every event this surface announces was said of
// writes that may not exist. What this surface does on each is [unresolved]'s
// to say.
type Writer interface {
	// OpenSession records a session beginning and returns the write's
	// answer and the two counters it was opened at. The position and both
	// counters travel into the bearer: the position is what lets a node
	// below it serve on the signature alone, and the epoch and generation
	// are what a later revocation or invalidation is compared against.
	OpenSession(ctx context.Context, in iamdomain.SessionStart) (iamdomain.SessionOpened, error)

	// CloseSession ends one, keeping its row until the sweep collects it.
	// The person is the session's own, and the record is filed under
	// their bucket.
	CloseSession(ctx context.Context, lineage, person, reason,
		opID string) (statelog.Result, error)

	// Revoke bumps a person's revocation epoch, which ends every session
	// they hold.
	Revoke(ctx context.Context, personID, opID, reason string) (statelog.Result, error)

	// Redeem creates the person an invitation was issued for, binds them
	// to the human seat it holds and spends the link, in ONE record —
	// the only enrolment this surface performs. An administrator's create
	// is `/iam`'s ([iamdomain.Writer.Create]), and the company's first
	// person arrives either way onto a human seat, like everybody after
	// them: invited or created by an administrator or a Tier A token.
	Redeem(ctx context.Context, in iamdomain.Redemption) (iamdomain.Redeemed, error)

	// SetCredentials replaces a person's credential set, forming the new
	// whole from their own row INSIDE the snapshot — which is what keeps
	// a two-request enrolment from pairing an old decision with a new
	// expectation.
	SetCredentials(ctx context.Context, in iamdomain.CredentialSet) (statelog.Result, error)

	// SpendSecondFactor records a second factor as used, judged in the
	// record's own snapshot.
	SpendSecondFactor(ctx context.Context, in iamdomain.FactorSpend) (iamdomain.FactorSpent, error)

	// SetPassword replaces a person's password and moves their revocation
	// epoch in ONE record, judged by the caller's own proof in its snapshot
	// — a reset link's spend.
	SetPassword(ctx context.Context, in iamdomain.PasswordSet) (statelog.Result, error)

	AccountWriter
}

// AccountWriter makes what a person changes of how they prove who they are: this
// node's own writer, or another data node's while this one's identity copy is out
// of service. Either judges the person again on the rows the change is made on
// (internal/engine's OwnAccount and OwnAccountElsewhere).
type AccountWriter interface {
	// EnrolAuthenticator gives a person an authenticator app, and
	// ReplaceRecoveryCodes a new set of recovery codes, each in place of what
	// they held and refused by its own rule over it in the snapshot.
	EnrolAuthenticator(ctx context.Context, in iamdomain.AuthenticatorEnrolment) (statelog.Result, error)
	ReplaceRecoveryCodes(ctx context.Context, in iamdomain.RecoveryCodes) (statelog.Result, error)

	// ChangeOwnPassword is SetPassword for somebody who proved the password
	// they hold, refused where that is no longer the one held.
	ChangeOwnPassword(ctx context.Context, in iamdomain.OwnPassword) (iamdomain.Ended, error)

	// SetIssuerLink links a person's own account at the issuer, the one
	// link this surface makes: for the person who asked, through the
	// session they asked from ([iamdomain.Writer.SetIssuerLink]).
	SetIssuerLink(ctx context.Context, in iamdomain.IssuerLinkEdit) (statelog.Result, error)
}

// Opener is what a sign-in writes through where its rows came from another node
// ([iamdomain.SignIn.Elsewhere], internal/engine's SignInElsewhere):
// the same writes [Writer] makes here, judged on that node's rows. CloseSession is
// the end of the session a step-up replaces, and leaves the time to open the new.
type Opener interface {
	OpenSession(ctx context.Context, in iamdomain.SessionStart) (iamdomain.SessionOpened, error)
	SpendSecondFactor(ctx context.Context, in iamdomain.FactorSpend) (iamdomain.FactorSpent, error)
	CloseSession(ctx context.Context, lineage, person, reason, opID string) (statelog.Result, error)
}

// ErrNoRows is a sign-in's look-up no rows answered, this node's own being out of
// service: it says nothing about the login, and is answered alike for every one.
var ErrNoRows = errors.New("authapi: no node's rows can say who may sign in")

// Ender is what ending a session writes through, apart from [Writer] because it
// reaches further: on a node whose own identity copy is out of service it ends
// one through another data node (internal/engine's SessionEnds).
type Ender interface {
	CloseSession(ctx context.Context, lineage, person, reason,
		opID string) (statelog.Result, error)
	Revoke(ctx context.Context, personID, opID, reason string) (statelog.Result, error)
}

// landed reports whether a write's record is durable: applied here, or
// pending here and applied everywhere in time. The one outcome it refuses is
// `unknown`, of which nothing can be said — so nothing is built on it and
// nothing is announced about it.
func landed(result statelog.Result) bool {
	return result.Outcome == statelog.OutcomeApplied ||
		result.Outcome == statelog.OutcomePending
}

// madeBy is who made a gesture this surface writes down before they are
// anybody's principal — signing in, a second factor, a reset link, a
// redemption: the person their credential resolved to, and the session the
// gesture opened or closed, where it has one, as the credential it came
// through. What [Service.behalf] authors its records as.
func madeBy(person iamdomain.Sighting, lineage string) iam.Principal {
	id, _ := uuid.Parse(person.ID)
	p := iam.Principal{ID: id, Kind: person.Kind, Login: person.Login,
		Seat: person.Seat}
	if lineage != "" {
		p.Via = iam.SessionName(lineage)
	}
	return p
}

// errText is an error's message, or empty — so a log line carries the field
// only when there is one.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// unresolved answers a write whose outcome this node could not establish.
//
// Nothing is built on the record (no session, bearer or event): 503 with the
// identity Retry-After, `outcome: "unknown"` ([httpjson.UnknownOutcome]) and
// the OPERATION ID, which finds the write in `iam_history`.
//
// An UNVOUCHED unknown ([statelog.Result.Unvouched]) was not published, so a
// retry here meets the same silence: NO Retry-After, `unvouched`, try elsewhere.
//
// A COLLAPSED write ([statelog.Result.Collapsed]) landed, but what this call's
// decide computed may describe nothing published: routes asking [built], not
// [landed], answer it as unknown without `outcome: "unknown"`.
func unresolved(w http.ResponseWriter, r *http.Request, event string,
	result statelog.Result) {

	detail := "Couldn't confirm that change was saved. Try again."
	if result.Unvouched {
		detail = "This node can't confirm that change. Try again on another " +
			"node."
	}
	unresolvedSaying(w, r, event, result, detail)
}

// unresolvedSaying is [unresolved] in detail's words, for a change whose person has
// something better to do than ask again.
func unresolvedSaying(w http.ResponseWriter, r *http.Request, event string,
	result statelog.Result, detail string) {

	log.WarnContext(r.Context(), event, "op_id", result.OpID,
		"outcome", string(result.Outcome), "collapsed", result.Collapsed,
		"unvouched", result.Unvouched)
	if landed(result) {
		// COLLAPSED, AND LANDED: not an unknown outcome, so it is not
		// answered as one — what is missing is this call's own answer.
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, auth.RetryIdentity(nil),
			httpjson.Detail{"detail": collapsedDetail, "op_id": result.OpID})
		return
	}
	httpjson.UnknownOutcome(w, auth.RetryIdentity(nil), result.OpID, result.Unvouched,
		httpjson.Detail{"detail": detail})
}

// built reports whether a write landed AS THIS CALL'S OWN, so that what its
// decide computed describes the record that landed: [landed], and not
// [statelog.Result.Collapsed] — see [unresolved].
//
// NOT ASKED OF A CHANGE TO ONE'S OWN PROOF (a password, an authenticator, recovery
// codes): its operation is minted for the request and all it stores comes with it, so
// a copy of it that landed is that change.
func built(result statelog.Result) bool {
	return landed(result) && !result.Collapsed
}

// writeFailed answers an ACCOUNT EDIT the identity estate REFUSED or could
// not make — a password change, an authenticator's enrolment, a set of
// recovery codes, a sign-out — through [failWrite], a lost race told in the
// state log's words for a person ([statelog.LostRace]), as it is on /iam and
// /worklet: somebody's account changed under the edit, so looking at it again
// before making it again is the remedy.
func writeFailed(w http.ResponseWriter, r *http.Request, event, opID string,
	err error) {

	failWrite(w, r, statelog.LostRace, event, opID, err)
}

// gestureFailed answers a GESTURE the identity estate refused or could not
// make — a sign-in, a step-up, a token exchange, an invitation's redemption, a
// reset link's spend — through [failWrite], a lost race told in this
// surface's own words ([gestureRaced]).
//
// NOT [statelog.LostRace], whose "look at it again, then make the change
// again if it still needs making" is advice about an object somebody edits:
// a person at the sign-in form, or redeeming a link, has nothing to look at
// and nothing they changed. What clears it is the same gesture made again.
func gestureFailed(w http.ResponseWriter, r *http.Request, event, opID string,
	err error, attrs ...any) {

	failWrite(w, r, gestureRaced, event, opID, err, attrs...)
}

// gestureRaced is what a gesture whose record lost its race is answered with.
const gestureRaced = "Something changed at the same moment, so this didn't " +
	"go through. Try again."

// failWrite answers a write the identity estate REFUSED or could not make:
// 503 carrying the operation it was published under and the Retry-After the
// refusal's own rule gives ([auth.RetryIdentity]), none for one waiting cannot
// clear. attrs are what else the log line names, by an id the answer never
// carries.
//
// A LOST RACE IS NOT ONE OF THEM: a write whose snapshot kept moving
// ([statelog.ErrConflict]) is `409 stale` in raced. Nothing was wrong with the
// node; the same gesture again decides on a fresh snapshot, so a 503 would send
// the person to wait for nothing. A state-log refusal is told in
// [statelog.ConditionSentence]'s words, agreeing with the Retry-After.
func failWrite(w http.ResponseWriter, r *http.Request, raced, event, opID string,
	err error, attrs ...any) {

	var refused *statelog.Unavailable
	if errors.As(err, &refused) && refused.OpID != "" {
		opID = refused.OpID
	}
	log.WarnContext(r.Context(), event,
		append([]any{"op_id", opID, "error", err}, attrs...)...)
	if errors.Is(err, statelog.ErrConflict) {
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeStale,
			map[string]string{"detail": raced, "op_id": opID})
		return
	}
	detail := "This node couldn't make that change. Try again in a moment."
	if said, ok := statelog.ConditionSentence(err); ok {
		detail = said
	}
	if errors.Is(err, iamdomain.ErrCollapsed) {
		// THE ONE REFUSAL HERE THAT IS NOT "COULD NOT": the operation
		// landed, as a copy whose answer this call cannot give — a session
		// start's counters, a mint's grants — which [unresolved] words the
		// same way for a copy found by a write that returns no error.
		detail = collapsedDetail
	}
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, auth.RetryIdentity(err),
		httpjson.Detail{"detail": detail, "op_id": opID})
}

// collapsedDetail is what a write that landed as a copy this call cannot prove
// is its own ([statelog.Result.Collapsed]) is answered with: it did land, so
// "cannot establish whether it landed" would send a client to find out what it
// could have been told, and what is true is that nothing this call formed
// describes it.
const collapsedDetail = "That change was saved, but this request can't use " +
	"it. Try again to start fresh."

// removed reports a write refused because the person it names was removed
// from the directory ([statelog.ReasonDeleted]) — between the read this
// surface decided on and the record. Nothing will ever write them again, so no
// route here answers it as a 503 somebody retries.
func removed(err error) bool {
	var refused *statelog.Unavailable
	return errors.As(err, &refused) && refused.Reason == statelog.ReasonDeleted
}

// Sealer is the sealing this surface does, and nothing else of the estate's.
//
// CONSUMER-DEFINED, like every other seam here: it opens an invitation's
// address, and seals and opens a password's digest and a second factor's seed.
// Nothing
// here opens a person's name or address, so a sign-in route can reach only
// the values it was handed.
//
// NO CONTEXT, because nothing is fetched: [iamdomain.Sealer], which a running
// node hands in, seals under the fleet keyring this process already holds.
type Sealer interface {
	// OpenInvitation opens the address an invitation was issued to, bound
	// to that invitation ([iamdomain.Sealer.OpenInvitation]).
	OpenInvitation(invitationID, sealed string) (string, error)

	// SealCredential and OpenCredential seal and open a credential secret
	// under the keyring, bound to its person AND to the credential it
	// belongs to — see [iamdomain.Sealer.SealCredential] for why both
	// halves.
	SealCredential(person, credential string, field iamdomain.Field,
		plaintext string) (string, error)
	OpenCredential(person, credential string, field iamdomain.Field,
		sealed string) (string, error)

	// Holds reports whether this node's keyring has the key a sealed value
	// names ([iamdomain.Sealer.Holds]).
	Holds(keyID string) bool

	// Open opens one of a person's own sealed values ([iamdomain.Sealer.Open]).
	Open(person string, field iamdomain.Field, sealed string) (string, error)
}

// Blinds is where the keyed blind an address is matched on comes from.
//
// THE BLIND AND NEVER THE ADDRESS, because a sign-in runs before anybody is
// authenticated and the lookup must not carry personal data. It must agree
// with what the chart derives its own index from, or one address would reach a
// seat and a different person.
//
// RESOLVED PER REQUEST rather than held from construction, for
// [iamdomain.Blinds]' reason: the company's key is minted by the first node
// that needs it, after this surface was built.
type Blinds interface {
	Blinder(ctx context.Context) (*iamdomain.Blinder, error)
}

// Audit is where this surface's authentication facts go.
//
// TWO METHODS AND TWO DOORS, and the split is the admission rule: a fact a
// verified credential or the engine authored — somebody signed in, signed out,
// enrolled a factor; a person's second-factor curve reached its ceiling — is
// published as it happens, and a FAILED attempt is only ever COUNTED, because
// whoever failed decides how many of those there are. See
// internal/iam/authevents, whose Trail is what a running node hands in.
type Audit interface {
	Emit(ctx context.Context, payload events.Payload)
	Failed(ctx context.Context, f authevents.Failure)
}

// Options is what the surface is built from.
type Options struct {
	// Bootstrap is Tier A. REQUIRED: the cookie's name and Secure flag and
	// the admin posture come from it, and a surface that guessed either
	// would mint cookies the next node rejects.
	Bootstrap *config.Bootstrap

	// Keys is what a sign-in with the issuer is sealed under while the person
	// is there, and its request keys are derived from: the fleet's, since the
	// person comes back to any node. REQUIRED beside Issuer.
	Keys runtoken.Source

	// SignIn is the company's sign-in policy as this node holds it, read on
	// every sign-in: the second factor, the password floor, the lifetime and
	// the step-up window (ADR-0152). REQUIRED.
	SignIn func() config.SignInPolicy

	// Directory and Writer are the identity estate's two halves.
	// REQUIRED.
	Directory Directory
	Writer    Writer

	// Behalf is Writer's authority writing on a person's behalf: what it
	// publishes names them as its author. REQUIRED. Every gesture a person
	// makes through this surface — signing in and out, a second factor's
	// spend, an invitation's redemption, a reset link, enrolling their own
	// authenticator — is written through it, so the identity trail names
	// who made it rather than the node that wrote it down; see
	// [iamdomain.Writer.For].
	Behalf func(person iam.Principal) Writer

	// Ends is what a sign-out writes through as the node, and EndsFor the same
	// on a person's behalf ([Ender]). REQUIRED.
	Ends    Ender
	EndsFor func(person iam.Principal) Ender

	// Elsewhere is what a person's sign-in writes through where another node
	// answered its look-up ([Opener]). REQUIRED.
	Elsewhere func(person iam.Principal) Opener

	// Account is what a person's own account is changed through. OutOfService
	// reports that this node's own identity copy is, and AccountElsewhere takes
	// Account's place then. REQUIRED.
	Account          func(person iam.Principal) AccountWriter
	OutOfService     func(ctx context.Context) bool
	AccountElsewhere func(person iam.Principal) AccountWriter

	// Seats is the organisation this node runs, which an invitation's view
	// names its seat from. Optional: with none, the view names the seat by
	// the handle the invitation holds and nothing more.
	Seats session.Chart

	// Signer mints and validates bearers. REQUIRED — a deployment whose
	// keyring cannot sign for the fleet is refused at construction by
	// internal/iam/session rather than here.
	Signer *session.Signer

	// Hasher verifies passwords. REQUIRED: password sign-in is always
	// served, and a nil here would be a panic on the first sign-in
	// rather than a refusal at boot.
	Hasher *credential.Hasher

	// Throttle is the sign-in delay curve. REQUIRED — without it a password
	// is guessed at line rate.
	Throttle *credential.Throttle

	// Blinder is where the address blinds come from. REQUIRED.
	Blinder Blinds

	// Sealer seals and opens the values this surface handles. REQUIRED.
	//
	// AN INVITATION'S ADDRESS is one: a form shows which address a link was
	// sent to. It is sealed under the INVITATION's key, not a person's, because
	// there is no person yet and a key per address ever typed would leak.
	//
	// A PASSWORD'S DIGEST AND A SECOND FACTOR'S SEED are the others, sealed as
	// they are set and opened only to check what somebody presents, so the
	// estate never holds either in the clear.
	Sealer Sealer

	// Sessions is what one bearer is validated against. REQUIRED.
	//
	// A SECOND SEAM OVER THE SAME READER, and narrower than [Directory]
	// on purpose: it carries one method and no lookup by login, so a
	// validation path cannot reach the half a sign-in uses, and a
	// sign-in path cannot resolve an arbitrary bearer.
	//
	// THE ESTATE'S ROWS AND NOTHING ELSE: [New] reads it through
	// [auth.SessionSubjects] over this surface's own Tier A, so a session
	// exchanged from a Tier A token is judged here exactly as the guard
	// judges it — see [Service.directoryFor].
	Sessions session.Directory

	// Clients resolves a caller's own address through this deployment's
	// trusted proxies. REQUIRED.
	//
	// ONE PARSER, which is what matters rather than one instance: keyed on
	// a proxy's address the throttle buckets the whole internet together
	// and locks the company out the moment one attacker arrives, and keyed
	// on a header anybody can send it buckets nothing at all. Both this
	// and the guard hold one, built from the same Tier A by the same pure
	// function, so they cannot disagree — what would drift is two readings
	// of `api.trusted_proxies`, and there is one.
	Clients *auth.Clients

	// Audit records what this surface saw. REQUIRED: a sign-in surface
	// that recorded nothing would leave no row saying who signed in, and
	// no count of who failed to.
	Audit Audit

	// Issuer is the OpenID Connect issuer this node signs people in through
	// (ADR-0185), or nil where `api.auth.oidc` is unset, which leaves every
	// route of the issuer's answering 404 and every other route as it was.
	Issuer RelyingParty

	// Checks keeps what the issuer is asked again with whether a sign-in stands
	// ([IssuerChecks]). REQUIRED with an Issuer.
	Checks IssuerChecks

	// Claims is the fleet's memory a notice from the issuer is claimed in
	// once ([NoticeClaims]). REQUIRED with an Issuer.
	Claims NoticeClaims

	// Marks is where a notice from the issuer is left for the sign-ins still
	// under way ([NoticeMarks]). REQUIRED, with an Issuer or not: the
	// notice may come to a node that has one.
	Marks NoticeMarks

	// Devices is the browsers people are told on. REQUIRED.
	Devices Devices

	// Now is the clock.
	Now func() time.Time
}

// Service serves the sign-in surface.
type Service struct {
	boot      *config.Bootstrap
	policy    func() config.SignInPolicy
	directory Directory
	writer    Writer
	behalf    func(person iam.Principal) Writer
	ends      Ender
	endsFor   func(person iam.Principal) Ender
	elsewhere func(person iam.Principal) Opener

	outOfService     func(ctx context.Context) bool
	ownAccount       func(person iam.Principal) AccountWriter
	accountElsewhere func(person iam.Principal) AccountWriter

	seats    session.Chart
	signer   *session.Signer
	hasher   *credential.Hasher
	throttle *credential.Throttle
	blinder  Blinds
	sessions session.Directory
	sealer   Sealer
	clients  *auth.Clients
	audit    Audit
	now      func() time.Time

	// issuer is the configured issuer, or nil, flights seals the cookie a
	// sign-in through it rides in ([flight]), and requests sign an
	// invitation's request to it ([requestKeys]).
	issuer   RelyingParty
	flights  *flights
	requests *keyring.Derived[runtoken.Material, *requestKeys]
	checks   IssuerChecks
	claims   NoticeClaims
	marks    NoticeMarks
	devices  Devices

	// rehashes are the password rewrites this surface runs after a
	// sign-in has answered — see [Service.rehashPassword] — and what
	// [Service.Stop] ends.
	rehashes rehashes

	// logouts are the issuer's logouts this surface finishes once its rows
	// catch up ([Service.followLogout]), by claim key: owned as rehashes are.
	logouts rehashes
}

// Stop ends the work this surface runs after its answers: no password rewrite
// or logout follow-up starts from now on, and those in flight are waited for until ctx ends and
// then cancelled — returning only once every one has.
//
// CALLED ONCE THE LISTENER HAS STOPPED, so no request can start another, and
// before the engine the writes go to is torn down. Safe to call more than
// once.
func (s *Service) Stop(ctx context.Context) {
	s.rehashes.stop(ctx)
	s.logouts.stop(ctx)
}

// New builds the surface, or refuses a missing dependency by name.
//
// IT REFUSES RATHER THAN SERVING A NARROWER SURFACE, for the reason
// internal/api's own constructor gives: every one of these is something the
// engine beside this holds, so a nil is a wiring mistake — and a sign-in route
// that quietly answered 503 because a hasher was missing reads as an outage
// rather than as the misconfiguration it is.
func New(opts Options) (*Service, error) {
	var missing []string
	for _, field := range []struct {
		name   string
		absent bool
	}{
		{"Bootstrap", opts.Bootstrap == nil},
		{"SignIn", opts.SignIn == nil},
		{"Directory", opts.Directory == nil},
		{"Writer", opts.Writer == nil},
		{"Behalf", opts.Behalf == nil},
		{"Ends", opts.Ends == nil},
		{"EndsFor", opts.EndsFor == nil},
		{"Elsewhere", opts.Elsewhere == nil},
		{"Account", opts.Account == nil},
		{"OutOfService", opts.OutOfService == nil},
		{"AccountElsewhere", opts.AccountElsewhere == nil},
		{"Signer", opts.Signer == nil},
		{"Hasher", opts.Hasher == nil},
		{"Throttle", opts.Throttle == nil},
		{"Blinder", opts.Blinder == nil},
		{"Sessions", opts.Sessions == nil},
		{"Sealer", opts.Sealer == nil},
		{"Clients", opts.Clients == nil},
		{"Audit", opts.Audit == nil},
		{"Devices", opts.Devices == nil},
		{"Keys", opts.Issuer != nil && opts.Keys == nil},
		{"Checks", opts.Issuer != nil && opts.Checks == nil},
		{"Claims", opts.Issuer != nil && opts.Claims == nil},
		{"Marks", opts.Marks == nil},
	} {
		if field.absent {
			missing = append(missing, "Options."+field.name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("authapi: %s required: this surface is built "+
			"beside an engine that holds every one of them, so a nil is a "+
			"wiring mistake rather than a posture", joinNames(missing))
	}
	s := &Service{
		boot: opts.Bootstrap, policy: opts.SignIn, directory: opts.Directory, writer: opts.Writer,
		behalf: opts.Behalf, ends: opts.Ends, endsFor: opts.EndsFor, elsewhere: opts.Elsewhere,
		ownAccount: opts.Account, outOfService: opts.OutOfService, accountElsewhere: opts.AccountElsewhere,
		signer: opts.Signer, hasher: opts.Hasher, throttle: opts.Throttle,
		blinder: opts.Blinder,
		// THE GUARD'S READING OF A BEARER'S SUBJECT, built from the same
		// Tier A — see [Service.directoryFor] for what the bare estate
		// cost a token's own sign-out.
		sessions: auth.SessionSubjects(opts.Bootstrap, opts.Sessions),
		sealer:   opts.Sealer,
		clients:  opts.Clients, audit: opts.Audit, now: opts.Now,
		seats: opts.Seats, issuer: opts.Issuer, checks: opts.Checks, claims: opts.Claims, marks: opts.Marks,
		devices: opts.Devices,
	}
	s.logouts.limit = maxLogoutFollowUps
	if s.now == nil {
		s.now = func() time.Time { return time.Now().UTC() }
	}
	if s.issuer != nil {
		sealer, err := newFlights(opts.Keys)
		if err != nil {
			return nil, err
		}
		requests, err := keyring.Derive(opts.Keys, deriveRequestKeys)
		if err != nil {
			return nil, err
		}
		s.flights, s.requests = sealer, requests
	}
	return s, nil
}

// joinNames renders a missing-dependency list.
func joinNames(names []string) string {
	out := names[0]
	for _, name := range names[1:] {
		out += ", " + name
	}
	return out
}

// refuseSignIn is EVERY failed sign-in, whatever went wrong.
//
// ONE FUNCTION so no route can answer differently. The reason is LOGGED and
// never sent: an operator needs the arm, the caller must not.
//
// THE ATTEMPT IS COUNTED, NEVER PUBLISHED. Anyone who can reach this listener
// authors a failure, so it goes to the throttle's curve and the audit trail's
// per-source, per-minute count; the row carries counts, not what was typed.
//
// EVERY ARM HAS ALREADY SPENT ITS DERIVATION (a verification, or the dummy
// [Service.decoy]), so nothing is added to the answer's timing here.
func (s *Service) refuseSignIn(w http.ResponseWriter, r *http.Request,
	in admission, attempt authevents.Failure, why string) {

	s.refuseSignInWith(w, r, in, attempt, why, nil)
}

// refuseSignInWith is [Service.refuseSignIn] with a detail beside the one
// code, for the one route whose caller is already signed in as the person the
// password is checked for — a password change — so saying WHICH field was not
// accepted tells them nothing they did not know, and "those sign-in details"
// on a form that is not a sign-in sent them looking at the wrong field.
func (s *Service) refuseSignInWith(w http.ResponseWriter, r *http.Request,
	in admission, attempt authevents.Failure, why string, detail map[string]string) {

	s.countRefused(r, in, attempt, why)
	httpjson.FailWith(w, http.StatusUnauthorized, httpjson.CodeSignInRefused, detail)
}

// countRefused is a refused sign-in on its curve, the audit trail and the log.
func (s *Service) countRefused(r *http.Request, in admission, attempt authevents.Failure, why string) {
	in.ticket.Fail()
	s.audit.Failed(r.Context(), attempt)
	log.WarnContext(r.Context(), "api_sign_in_refused",
		// THE ARM, for the log only. Never the login, never the
		// presented value, and never anything that would let a log
		// reader reconstruct who was being guessed at from a feed an
		// operator's screen renders.
		"reason", why, "method", string(attempt.Method), "route", r.URL.Path,
		logging.Remote(auth.ClientOf(r)))
}

// refuseUnchecked is a failed attempt on a node that cannot check every password
// it was asked about: `503`, the attempt counted exactly as [Service.refuseSignIn]
// counts it. keys are the ones this node's keyring lacks, and detail is what the
// person reads.
//
// NO RETRY-AFTER: the key comes back with a restart on a file that opens it.
func (s *Service) refuseUnchecked(w http.ResponseWriter, r *http.Request,
	in admission, attempt authevents.Failure, why string, keys []string, detail string) {

	in.ticket.Fail()
	s.audit.Failed(r.Context(), attempt)
	log.ErrorContext(r.Context(), "api_sign_in_key_missing",
		"reason", why, "method", string(attempt.Method), "route", r.URL.Path,
		"keys", keys, logging.Remote(auth.ClientOf(r)),
		"hint", "Passwords are sealed under a key this node doesn't hold: "+keyring.Shut+
			". If the key is gone, run crewlet iam check to see who it keeps out and "+
			"what to do for each.")
	httpjson.UnavailableWith(w, httpjson.CodeIdentityUnavailable, 0,
		httpjson.Detail{"detail": detail})
}

// missing is which of a set of keys this node's keyring lacks.
func (s *Service) missing(keys []string) []string {
	return slices.DeleteFunc(slices.Clone(keys), s.sealer.Holds)
}

// openPassword is a stored password's digest, or empty for one that does not
// open, which [credential.Hasher.Verify] refuses at a derivation's full cost.
func (s *Service) openPassword(ctx context.Context, person string,
	held iamdomain.Credential) string {

	digest, err := s.sealer.OpenCredential(person, held.ID, iamdomain.FieldPassword,
		held.Verifier)
	// A MISSING KEY IS NOT LOGGED HERE: that would say who is being guessed at,
	// and [Service.refuseUnchecked] names the key. One this ring has that still
	// doesn't open is a broken row, which nothing else would name.
	if key, _ := secrets.EnvelopeKeyID(held.Verifier); err != nil && s.sealer.Holds(key) {
		log.ErrorContext(ctx, "api_password_unopenable", "person", person,
			"credential", held.ID, "key", key, "error", err)
	}
	return digest
}

// ownPassword is [Service.openPassword] for somebody signed in proving their own
// password again, with what is missing to open it. THEIR OWN ROW decides, not
// the company's as at a sign-in ([Service.Login]): they are told of nobody else.
func (s *Service) ownPassword(ctx context.Context, person string,
	held iamdomain.Credential) (digest string, missing []string) {

	if key, ok := secrets.EnvelopeKeyID(held.Verifier); ok {
		missing = s.missing([]string{key})
	}
	return s.openPassword(ctx, person, held), missing
}

// ownUnchecked is what they read where it can't be opened here.
const ownUnchecked = "Your password can't be checked on this server. Ask an " +
	"administrator for a password reset link."

// sealPassword is a new password as person's credential, its digest sealed
// before it reaches a record, or false once it has answered.
func (s *Service) sealPassword(w http.ResponseWriter, r *http.Request, person, digest,
	route string) (iamdomain.Credential, bool) {

	id := uuid.New().String()
	sealed, err := s.sealer.SealCredential(person, id, iamdomain.FieldPassword, digest)
	if err != nil {
		log.ErrorContext(r.Context(), "api_"+route+"_seal_failed", "error", err)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return iamdomain.Credential{}, false
	}
	return iamdomain.Credential{V: iamdomain.DocumentVersion, ID: id,
		Method: iamdomain.MethodPassword, Verifier: sealed}, true
}

// admission is one attempt the throttle let through: its ticket, and where it
// came from. An attempt on no curve — [Service.uncounted] — holds a nil
// ticket, whose methods do nothing.
type admission struct {
	ticket *credential.Ticket
	source string
}

// admit runs the throttle's curve for one attempt, answering its [admission]
// or false once it has written the refusal.
//
// BEFORE ANYTHING IS LOOKED UP, on the subject as TYPED and its source: keyed
// on what it resolved to, only real people could climb the curve (a roster
// oracle). A route whose credential names nobody takes [Service.uncounted]. A
// wait up to [credential.InlineDelay] is served inside this call, a longer one
// is `429 throttled`. THE CALLER RESOLVES THE TICKET ([credential.Ticket.Fail],
// via [Service.refuseSignIn], or [credential.Ticket.Succeed]) and DEFERS
// [credential.Ticket.Release], so no verdict counts as nothing. A THROTTLED
// REQUEST IS A FAILED ATTEMPT TOO, counted apart: a client that keeps going
// once stopped is what an operator most wants to see.
func (s *Service) admit(w http.ResponseWriter, r *http.Request,
	attempt credential.Attempt, method types.FailureMethod) (admission, bool) {

	ticket, err := s.throttle.Admit(r.Context(), attempt)
	if err == nil {
		return admission{ticket: ticket, source: attempt.Source}, true
	}
	if errors.Is(err, credential.ErrThrottled) {
		s.audit.Failed(r.Context(), authevents.Failure{
			Source: attempt.Source, Method: method, Throttled: true,
		})
		httpjson.Throttled(w, credential.RetryAfter(err))
		return admission{}, false
	}
	abandoned(w, r, err)
	return admission{}, false
}

// abandoned answers an attempt whose wait ended with its request — for its
// place on the curve, or for a slot of the verify cap: the caller went away,
// or this node is stopping. Nothing was attempted and nothing was
// decided, so the answer is for a node that will take the attempt later, and a
// caller that defers [credential.Ticket.Release] counts it as nothing.
func abandoned(w http.ResponseWriter, r *http.Request, err error) {
	log.DebugContext(r.Context(), "api_sign_in_wait_abandoned",
		"error", err, logging.Remote(auth.ClientOf(r)))
	httpjson.Unavailable(w, httpjson.CodeUnavailable, auth.RetryIdentity(err))
}

// decoy spends the derivation a verification would have, for a subject with no
// verifier to check, answering false once it has answered a request that went
// away before a slot of the cap freed — see [credential.Hasher.Decoy].
func (s *Service) decoy(w http.ResponseWriter, r *http.Request, presented string) bool {

	if err := s.hasher.Decoy(r.Context(), presented); err != nil {
		abandoned(w, r, err)
		return false
	}
	return true
}

// hash is a new password's digest, derived under the verify cap, or false
// once it has answered.
func (s *Service) hash(w http.ResponseWriter, r *http.Request, password, route string) (string,
	bool) {

	verifier, err := s.hasher.Hash(r.Context(), password)
	switch {
	case err == nil:
		return verifier, true
	case r.Context().Err() != nil:
		abandoned(w, r, err)
	default:
		log.ErrorContext(r.Context(), "api_"+route+"_hash_failed", "error", err)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
	}
	return "", false
}

// uncounted is the admission of an attempt whose credential names nobody — an
// invitation link: where it came from, and no ticket.
//
// There is no curve: the only key such an attempt has is its SOURCE, and a
// curve on it alone lets one stranger sharing the address (an office, a VPN
// egress, an untrusted proxy) keep every invitation there answering 429. The
// credential bounds a walk (a link's secret is 256 bits of crypto/rand) and
// the audit trail's failure count, which every refusal reaches, shows one.
func (s *Service) uncounted(r *http.Request) admission {
	return admission{source: s.sourceOf(r)}
}

// stageAdmits reports whether a person's enrolment stage lets them act.
//
// AN ALLOWLIST OF ONE. A stage this build does not know answers false, where a
// denylist would have admitted it — and the value comes off a row a newer peer
// may have written.
func stageAdmits(stage iam.Stage) bool { return stage == iam.StageActive }
