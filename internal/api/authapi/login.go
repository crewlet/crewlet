package authapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/authevents"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/statelog"
)

// MaxLoginBodyBytes bounds what a sign-in will read.
//
// FOUR KILOBYTES, which is a login, a password and a six-digit code with room
// to spare — and it is deliberately small because this route is UNGUARDED:
// whoever can reach the port can post to it, so the body limit is one of the
// few things bounding what an anonymous caller can make this node allocate.
//
// EXPORTED because it also bounds the longest password anybody can sign in to
// this engine with, so the CLI reads a password piped to it no further.
const MaxLoginBodyBytes = 4 << 10

// loginRequest is what a sign-in presents.
type loginRequest struct {
	// Login is the person's own login, or their address. Both are
	// accepted because a person knows one or the other and neither is a
	// disclosure: a wrong one of either answers exactly as a wrong
	// password does.
	Login    string `json:"login"`
	Password string `json:"password"`

	// Code is the second factor, when one is being presented. Absent on
	// the first leg, which is what produces the second-factor prompt.
	Code string `json:"code"`
}

// loginResponse is what a completed sign-in answers.
//
// IT CARRIES NO BEARER. The cookie is the credential, set on the response, and
// a body that also carried it would put the one value most worth stealing
// somewhere a script can read and a log can keep.
type loginResponse struct {
	// Person is the caller's own id, which a client needs to address its
	// own record. Not a name and not an address: the client reads those
	// from the session route once it is signed in.
	Person string `json:"person"`

	// Login is what they are known as, echoed so a client renders the
	// same spelling the estate holds rather than the one that was typed.
	Login string `json:"login"`

	// Seat is the chart seat this person holds, or empty. It is what makes
	// somebody act as THEMSELVES rather than as the credential.
	Seat string `json:"seat,omitempty"`

	// ExpiresAt is the absolute deadline no re-issue moves, so a client
	// can say when the session ends rather than discovering it.
	ExpiresAt time.Time `json:"expires_at"`

	// Position is where the session's start record landed.
	//
	// IT IS IN THE ANSWER BECAUSE THE WRITE DID NOT WAIT. The record is
	// durable and this node has not necessarily applied it, so a client
	// that immediately asks a question this node answers from its own
	// rows has a position to require — and, far more often, simply never
	// needs it, because the bearer carries the same number and every node
	// validates against its own applier.
	Position string `json:"position"`

	// Status is what the session just opened may do: everything its
	// grants allow, or — on a deployment that requires a second factor
	// the person does not hold — nothing but enrol one.
	//
	// IN THE ANSWER, and not only in the refusal every other route would
	// give, because a client has to render the enrolment rather than
	// discover it: a sign-in that succeeded and then answered 403 on the
	// first screen reads as a broken deployment.
	Status sessionStatus `json:"status"`
}

// sessionStatus is what a session may do, as a sign-in and `GET /auth/session`
// report it.
type sessionStatus string

const (
	// statusSignedIn is an ordinary session.
	statusSignedIn sessionStatus = "signed_in"

	// statusEnrolmentRequired is a session that may only enrol a second
	// factor — the code the guard refuses every other route with, so a
	// client matches one string wherever it meets it.
	statusEnrolmentRequired = sessionStatus(httpjson.CodeSecondFactorEnrolmentRequired)
)

// Login signs somebody in with what they know.
//
// UNGUARDED: a login cannot require a login. The throttle's curve (on the
// login as typed, from its source, before any lookup) and the argon2id
// derivation every arm spends bound it. It is still origin-checked, since
// credential-guard exemption is no cross-site exemption.
//
// Every failure (unknown login, wrong password, suspended or removed person,
// bad second factor) answers [httpjson.CodeSignInRefused] with a 401 after one
// derivation, distinguishable only in this node's log; the package doc says why
// both halves are needed. Where a password can't be checked here, every one short
// of a right password is [Service.refuseUnchecked]'s 503 instead.
func (s *Service) Login(w http.ResponseWriter, r *http.Request) {
	source, began := s.sourceOf(r), s.begins(r.Context())

	body, err := httpjson.ReadBody(w, r, MaxLoginBodyBytes)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var in loginRequest
	if err = json.Unmarshal(body, &in); err != nil {
		httpjson.Fail(w, http.StatusBadRequest, httpjson.CodeInvalidBody)
		return
	}
	// THE CURVE, ON WHAT WAS TYPED — before it is looked up, so a login
	// nobody holds climbs it exactly as a real one does.
	adm, ok := s.admit(w, r, credential.Attempt{
		Source: source, Subject: in.Login}, types.FailPassword)
	if !ok {
		return
	}
	defer adm.ticket.Release()

	bounded, cancel := context.WithTimeout(r.Context(), signInBudget)
	defer cancel()
	found, method, err := s.resolve(r.Context(), in.Login)
	if err != nil {
		if s.decoy(w, r, in.Password) {
			noRows(w)
		}
		return
	}
	if found.Elsewhere {
		r = r.WithContext(bounded)
	}
	held := found.Person
	adm.ticket.About(held.ID)
	// THE ATTEMPT AS THE AUDIT TRAIL COUNTS IT: where it came from and
	// which door it pushed on, and nothing about who — neither what was
	// typed nor whom it resolved to.
	attempt := authevents.Failure{Source: source, Method: types.FailPassword}
	// WHERE A PASSWORD IS SEALED UNDER A KEY THIS NODE LACKS, EVERY LOGIN'S
	// REFUSAL SAYS SO, the unknown ones' too: said of its holder alone it
	// would name them. A password that opens and matches still signs in, or
	// nobody could come back through a reset link before everybody had.
	missing := s.missing(found.PasswordKeys)
	refuse := func(why string) {
		if len(missing) > 0 {
			s.refuseUnchecked(w, r, adm, attempt, why, missing,
				"That password may be wrong, or this server can't check it. If "+
					"you're sure it's right, ask an administrator for a password "+
					"reset link.")
			return
		}
		s.refuseSignIn(w, r, adm, attempt, why)
	}
	// THE DECOY RUNS ON THE MISS, and it is not optional. Without it the
	// no-such-login arm returns in microseconds and the wrong-password arm
	// pays an argon2 verify — a difference a stopwatch reads as a roster.
	// internal/iam/credential owns the cost; this is the branch that spends
	// it.
	if held.ID == "" {
		if s.decoy(w, r, in.Password) {
			refuse("no such " + method)
		}
		return
	}
	if !stageAdmits(held.Stage) {
		// A SUSPENDED PERSON PAYS THE VERIFY TOO. Skipping it would make
		// suspension measurable: an attacker with a known-good password
		// would learn from the timing alone which accounts had been
		// turned off, which is the roster again in a different shape.
		if s.decoy(w, r, in.Password) {
			refuse("stage " + string(held.Stage))
		}
		return
	}

	password, holds := firstCredential(held.Credentials, iamdomain.MethodPassword)
	if !holds {
		// A PERSON WITH NO PASSWORD — one who never set one, or whose
		// password was revoked. The decoy again, for the same reason the
		// stage arm pays it.
		if s.decoy(w, r, in.Password) {
			refuse("no password credential")
		}
		return
	}
	proved, stale, err := s.hasher.Verify(r.Context(),
		s.openPassword(r.Context(), held.ID, password), in.Password)
	if err != nil {
		abandoned(w, r, err)
		return
	}
	if !proved {
		refuse("password mismatch")
		return
	}

	// THE FIRST FACTOR CHECKED OUT, so what follows may be specific: the
	// caller has proved who they are, and telling them a second factor is
	// needed discloses nothing to anybody else.
	var factor factorUse
	if holdsSecondFactor(held) {
		if in.Code == "" {
			// NEITHER A SUCCESS NOR A FAILURE, and the ticket is released
			// as one: the password proved itself and the sign-in is not
			// complete. Counted as a success it would clear the pair, and
			// somebody holding the password would clear their curve
			// between every guess at the code.
			httpjson.Fail(w, http.StatusUnauthorized,
				httpjson.CodeSecondFactorRequired)
			return
		}
		attempt.Method = types.FailSecondFactor
		var factored bool
		if factor, factored = s.proveSecondFactor(w, r, adm, attempt, found,
			in.Code); !factored {
			return
		}
	}
	// THE SIGN-IN HAS SUCCEEDED, so this is the one instant a verifier
	// written under an older cost can be rewritten: the plaintext is in hand.
	// DEFERRED, so it starts once this has answered — see
	// [Service.rehashPassword]. LEFT AS IT IS on a sign-in looked up elsewhere:
	// the rewrite is this node's own write, and the next sign-in makes it.
	if stale && !found.Elsewhere {
		defer s.rehashPassword(r, held.ID, password, in.Password)
	}

	s.completeSignIn(w, r, held, signIn{
		adm: adm, method: types.SignInPassword, factor: factor.factor,
		proof:     iamdomain.SessionProof{Password: password.ID, Factor: factor.credential},
		elsewhere: found.Elsewhere, after: provedOn(found), began: began,
	})
}

// signInBudget bounds a sign-in looked up on another node, its look-up included:
// FIFTEEN SECONDS, one node gone silent under the look-up (three) and under each
// of a step-up's three writes (four each): the code, the end of the session it
// replaces and the new one's start. Past it a person is better told to try again.
// A sign-in on this node's own rows has none.
const signInBudget = 15 * time.Second

// noRows is a sign-in no node's rows could answer ([ErrNoRows]), once it has spent
// the derivation every other spends: about this server and the same for every
// login, so it is no roster. Nothing was checked, so nothing is counted.
func noRows(w http.ResponseWriter) {
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, auth.RetryIdentity(nil),
		httpjson.Detail{"detail": "This server can't sign anyone in right now. Try again in a moment."})
}

// provedOn is what the rows a sign-in was checked on were current through, for the
// node that writes it to wait for: nothing where that is this one.
func provedOn(found iamdomain.SignIn) statelog.Position {
	if !found.Elsewhere {
		return statelog.Position{}
	}
	return found.At
}

// opener is what a sign-in of person's writes through: another node where one's
// rows answered its look-up, and this node's own writer otherwise.
func (s *Service) opener(elsewhere bool, person iam.Principal) Opener {
	if elsewhere {
		return s.elsewhere(person)
	}
	return s.behalf(person)
}

// account is what person's own account is changed through: another node, or this
// one.
func (s *Service) account(elsewhere bool, person iam.Principal) AccountWriter {
	if elsewhere {
		return s.accountElsewhere(person)
	}
	return s.ownAccount(person)
}

// refusedThere answers a change to one's own account that was refused on the rows it
// was to be made on ([authz.Refused]), another node's or this one's, as this one's
// routes would have on them, and reports whether err was one. Newer rows are no
// answer yet: asked again, the change is judged here on rows that hold as much.
func (s *Service) refusedThere(w http.ResponseWriter, r *http.Request, event, opID string, err error) bool {
	var there *authz.Refused
	if !errors.As(err, &there) {
		return false
	}
	log.InfoContext(r.Context(), event, "op_id", opID, "error", there)
	switch {
	case there.Newer:
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, auth.RetryIdentity(nil), httpjson.Detail{
			"detail": "Your account changed while this was asked, so nothing was changed. " +
				statelog.TryAgainSoon, "op_id": opID})
	case there.Over:
		s.clearSession(w)
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeSessionRevoked)
	default:
		status, code, fields := authz.RefusalFields(there.Decision())
		httpjson.FailWithFields(w, status, code, fields)
	}
	return true
}

// openAside is [Service.openSignIn] after a change that has landed, whose failure
// must not be answered as the change's: aside holds what it answered.
func (s *Service) openAside(r *http.Request, held iamdomain.Sighting, how signIn) (
	answer loginResponse, aside *navigation, opened bool) {

	aside = newNavigation()
	answer, opened = s.openSignIn(aside, r, held, how)
	return answer, aside, opened
}

// rehashPassword rewrites a password verifier written under a weaker cost at
// this hasher's current one, in the BACKGROUND once a sign-in has proved the
// password and answered (callers DEFER it; inline it ran on the little time
// left before a refusal deadline and its write hit an expired context).
// STALE IS WEAKER, never merely different: Verify leaves a verifier a newer
// node wrote at a raised cost unreported, or a rolling upgrade would fight over
// it. Budgets of its own: a derivation takes a cap slot only if one is free at
// once ([credential.Hasher.Rehash]), the write has [rehashBudget], one rewrite
// per person runs at a time, and a short write is LOGGED and changes nothing.
// The swap is decided in the write's snapshot (a changed password keeps its
// change), under an op minted when it writes ([errVerifierMoved]).
func (s *Service) rehashPassword(r *http.Request, person string,
	stale iamdomain.Credential, password string) {

	// WITHOUT CANCEL, because the request is answered and its context about
	// to end — a rewrite that inherited it would do nothing at all — and
	// cancellable by the surface's stop. The WRITE is bounded, by
	// [rehashBudget], once the derivation before it has run: see
	// [Service.rewriteVerifier].
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	if !s.rehashes.start(person, cancel) {
		cancel()
		log.DebugContext(ctx, "api_password_rehash_skipped", "person", person,
			"reason", "a rewrite for this person is in flight, or this "+
				"surface is stopping")
		return
	}
	go func() {
		defer s.rehashes.finish(person)
		s.rewriteVerifier(ctx, person, stale, password)
	}()
}

// errVerifierMoved refuses a rewrite whose credential no longer holds the
// verifier this sign-in verified, in the write's own snapshot, so nothing is
// published.
//
// A rewrite's operation is minted NOW ([statelog.NewOpID]), in the grammar the
// ledger vouches for a retry by: one derived from the person and verifier
// carries no instant, reads as minted at the epoch and is answered `unknown`
// unpublished once the ledger has swept anything. So two sign-ins presenting a
// stale verifier are two operations, and the second's decide meets the
// verifier the first wrote and refuses rather than publish a no-op.
var errVerifierMoved = errors.New("authapi: the verifier to rewrite is no " +
	"longer the credential's")

// rehashBudget bounds a background rewrite's write.
//
// THE PUBLISHER'S OWN RESOLVE BUDGET ([statelog.DefaultResolveBudget]): the
// write waits that long for this node's applier and then answers `pending`,
// which is durable, so bounding the whole write at it caps only what the
// publisher does not bound itself — an append the broker never acknowledges —
// without cutting short a write that would have landed. A second number here
// would be a second opinion about how long an identity write takes.
const rehashBudget = statelog.DefaultResolveBudget

// rewriteVerifier is one background rewrite: derive at the current cost, and
// swap the verifier in the write's own snapshot.
func (s *Service) rewriteVerifier(ctx context.Context, person string,
	stale iamdomain.Credential, password string) {

	fresh, err := s.hasher.Rehash(password)
	if err != nil {
		log.InfoContext(ctx, "api_password_rehash_skipped",
			"person", person, "error", err)
		return
	}
	sealed, err := s.sealer.SealCredential(person, stale.ID, iamdomain.FieldPassword, fresh)
	if err != nil {
		log.ErrorContext(ctx, "api_password_rehash_seal_failed", "person", person, "error", err)
		return
	}
	// THE BUDGET STARTS AT THE WRITE, never before the derivation: it is the
	// publisher's own resolve budget, sized for what the write waits on, and
	// an argon2id derivation at the shipped cost ahead of it is a quarter of
	// a second on an idle host and seconds on a loaded one — spent out of the
	// write's budget, the write began on a context already expired and no
	// verifier was rewritten on exactly the host that most needed the time.
	ctx, done := context.WithTimeout(ctx, rehashBudget)
	defer done()
	result, err := s.writer.SetCredentials(ctx, iamdomain.CredentialSet{
		PersonID: person,
		Apply: func(held []iamdomain.Credential) ([]iamdomain.Credential, error) {
			out := slices.Clone(held)
			swapped := false
			for i, c := range out {
				if c.ID == stale.ID && c.Method == iamdomain.MethodPassword &&
					c.Verifier == stale.Verifier {
					out[i].Verifier = sealed
					swapped = true
				}
			}
			if !swapped {
				return nil, errVerifierMoved
			}
			return out, nil
		},
		OpID:   statelog.NewOpID(s.now(), "rehash"),
		Reason: "updated the stored password hash",
	})
	if errors.Is(err, errVerifierMoved) {
		log.DebugContext(ctx, "api_password_rehash_skipped", "person", person,
			"reason", "the verifier this sign-in presented is no longer the "+
				"one held: another rewrite, or a password change, landed first")
		return
	}
	if err != nil || !landed(result) {
		log.WarnContext(ctx, "api_password_rehash_unrecorded",
			"person", person, "error", errText(err), "op_id", result.OpID,
			"outcome", string(result.Outcome))
		return
	}
	log.InfoContext(ctx, "api_password_rehashed", "person", person,
		"position", result.Position.String())
}

// rehashes is the background rewrites a surface owns: which person each is
// for, how to cancel it, and a way to wait for them all.
//
// ITS LIFETIME IS THE SURFACE'S, and [Service.Stop] ends it — none starts
// after, those in flight are waited for as long as the stop allows and then
// cancelled — because a goroutine nobody can stop would go on writing to a
// broker the engine is tearing down.
type rehashes struct {
	// limit caps how many run at once, where it is set.
	limit int

	mu       sync.Mutex
	stopped  bool
	inFlight map[string]context.CancelFunc
	running  sync.WaitGroup
}

// start claims the one rewrite a person may have in flight, reporting false
// when theirs is already running or the surface is stopping.
func (h *rehashes) start(person string, cancel context.CancelFunc) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return false
	}
	if _, running := h.inFlight[person]; running {
		return false
	}
	if h.limit > 0 && len(h.inFlight) >= h.limit {
		return false
	}
	if h.inFlight == nil {
		h.inFlight = map[string]context.CancelFunc{}
	}
	h.inFlight[person] = cancel
	h.running.Add(1)
	return true
}

// finish releases a person's rewrite once it has returned.
func (h *rehashes) finish(person string) {
	h.mu.Lock()
	cancel := h.inFlight[person]
	delete(h.inFlight, person)
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	h.running.Done()
}

// stop refuses every rewrite from now on, waits for those in flight until ctx
// ends, then cancels whatever is left and waits for it to return.
//
// GRACEFUL AND THEN CUT, which is [http.Server.Shutdown]'s shape and for its
// reason: a rewrite a moment from landing is worth the moment, and one waiting
// on a broker that has stopped answering is not worth the shutdown.
func (h *rehashes) stop(ctx context.Context) {
	h.mu.Lock()
	h.stopped = true
	h.mu.Unlock()
	done := make(chan struct{})
	go func() {
		h.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return
	case <-ctx.Done():
	}
	h.mu.Lock()
	for _, cancel := range h.inFlight {
		cancel()
	}
	h.mu.Unlock()
	<-done
}

// resolve finds the person a sign-in names, by login or by address.
//
// IT REPORTS WHICH SPELLING IT TRIED, for the log line alone: an operator
// diagnosing a failed sign-in needs to know whether the value was read as a
// login or as an address, and the caller is told neither.
//
// THE ONE ERROR IS [ErrNoRows], which every login typed here would meet.
func (s *Service) resolve(ctx context.Context, typed string) (iamdomain.SignIn, string, error) {
	login, blind, method := typed, "", "login"
	if looksLikeAddress(typed) {
		login, method = "", "address"
		blind = s.addressBlind(ctx, typed)
	}
	found, err := s.directory.SignIn(ctx, login, blind)
	if err != nil {
		// AN ERROR IS NOT "NO SUCH PERSON" and is not reported as one to
		// the caller either — they get the same refusal as everybody
		// else, which is correct here for once: telling somebody the
		// store is down is telling them this login might be real.
		log.WarnContext(ctx, "api_sign_in_lookup_failed", "error", err)
		if errors.Is(err, ErrNoRows) {
			return iamdomain.SignIn{}, method, err
		}
	}
	return found, method, nil
}

// addressBlind is an address as the directory holds it, or empty, logged, where
// it cannot be derived.
//
// BY ITS BLIND: a sign-in runs before anybody is authenticated, so the lookup
// must not carry the address itself, and the blind is derived the way the chart
// derives its own index, or one address would reach a seat and a different
// person.
func (s *Service) addressBlind(ctx context.Context, address string) string {
	blinder, err := s.blinder.Blinder(ctx)
	if err == nil {
		var blind string
		if blind, err = blinder.Email(address); err == nil {
			return blind
		}
	}
	log.WarnContext(ctx, "api_sign_in_blind_failed", "error", err)
	return ""
}

// looksLikeAddress reports whether a typed credential is an address.
//
// ONE '@' AND SOMETHING EITHER SIDE, which is deliberately the whole rule. A
// login cannot contain '@' — internal/iam's grammar joins a person's login
// with dots and a machine's with a colon — so the presence of one is
// unambiguous, and anything stricter would refuse an address the estate holds
// rather than merely failing to find it.
func looksLikeAddress(typed string) bool {
	at := -1
	for i := range len(typed) {
		if typed[i] == '@' {
			if at >= 0 {
				return false
			}
			at = i
		}
	}
	return at > 0 && at < len(typed)-1
}

// firstCredential finds a live credential of one method.
//
// LIVE: a revoked or expired one is not a credential, and a caller that looked
// only at the method would verify against a password somebody already retired.
func firstCredential(held []iamdomain.Credential, method iamdomain.CredentialMethod) (
	iamdomain.Credential, bool) {

	for _, c := range held {
		if c.Method != method || !c.RevokedAt.IsZero() {
			continue
		}
		return c, true
	}
	return iamdomain.Credential{}, false
}

// holdsSecondFactor reports whether this person holds any second factor.
//
// HELD RATHER THAN CONFIGURED: what a sign-in asks for is what the PERSON
// holds, so somebody holding a factor is always asked for it, whatever the
// deployment says. A deployment that REQUIRES one does not refuse a person who
// holds none here — they could never sign in to enrol it — but opens them a
// session that may do nothing else ([Service.enrolmentOnly]).
//
// ONE READING WITH THE ENROLMENT'S, which asks the same of the set a decide
// read rather than of a sighting ([holdsFactor]).
func holdsSecondFactor(held iamdomain.Sighting) bool {
	return holdsFactor(held.Credentials)
}

// factorUse is a second factor that checked out, and what spending it takes.
type factorUse struct {
	factor types.SecondFactor

	// credential is the id of the credential that matched.
	credential string

	// step is the TOTP step the code was for; verifier is the recovery
	// code's own digest.
	step     int64
	verifier string

	// remaining is how many recovery codes are left once this one is
	// spent, as the spend itself established ([iamdomain.FactorSpent]).
	remaining int
}

// checkSecondFactor verifies a presented code against EVERY second factor the
// person holds, and reports which one it proved.
//
// EVERY ONE, never only the first (the app): a recovery code exists for the day
// the app is lost. Both are evaluated whatever the first answered, so timing
// does not say which a person holds; the app wins where both match.
//
// The app's seed is opened here only: stored SEALED under the fleet keyring,
// bound to its person and credential ([iamdomain.Sealer.SealCredential]). A
// seed that does not open (moved, forged, clear, or under a key this ring
// lacks) is never a match and is logged as a row to repair; no retry changes
// it. Opening fetches nothing, so there is no outage to tell from a wrong code.
func (s *Service) checkSecondFactor(ctx context.Context, held iamdomain.Sighting,
	code string) (factorUse, bool) {

	var app, recovery factorUse
	appOK, recoveryOK := false, false
	if c, ok := firstCredential(held.Credentials, iamdomain.MethodTOTP); ok {
		seed, err := s.sealer.OpenCredential(held.ID, c.ID,
			iamdomain.FieldTOTP, c.Verifier)
		switch {
		case err != nil:
			log.ErrorContext(ctx, "api_totp_seed_unopenable",
				"person", held.ID, "credential", c.ID, "error", err,
				"hint", "This authenticator app's secret uses a key this "+
					"node doesn't hold: "+keyring.Shut+". If the key is gone, "+
					"reset their two-step verification.")
		default:
			// THE LAST ACCEPTED STEP is what makes a code single-use,
			// and it is read from the credential rather than kept in
			// memory: the node that accepts the next code is rarely
			// the node that accepted the last.
			step, matched := credential.VerifyTOTP(seed, code, s.now(), c.LastStep())
			app = factorUse{factor: types.FactorTOTP, credential: c.ID, step: step}
			appOK = matched
		}
	}
	if c, ok := firstCredential(held.Credentials, iamdomain.MethodRecovery); ok {
		verifiers := c.RecoveryVerifiers()
		if i := credential.SpendRecoveryCode(verifiers, code); i >= 0 {
			recovery = factorUse{factor: types.FactorRecovery, credential: c.ID,
				verifier: verifiers[i]}
			recoveryOK = true
		}
	}
	switch {
	case appOK:
		return app, true
	case recoveryOK:
		return recovery, true
	}
	return factorUse{}, false
}

// spendSecondFactor records a second factor as used, so it can never prove
// anybody again ([iamdomain.Writer.SpendSecondFactor]). Only a spend that LANDED
// AS THIS CALL'S OWN counts ([built]), which its caller reads.
func (s *Service) spendSecondFactor(ctx context.Context, found iamdomain.SignIn,
	use factorUse) (factorUse, statelog.Result, error) {

	opID := statelog.NewOpID(s.now(), "second-factor")
	// AUTHORED AS THE PERSON WHOSE CODE IT IS, through no session yet.
	spent, err := s.opener(found.Elsewhere, madeBy(found.Person, "")).SpendSecondFactor(ctx, iamdomain.FactorSpend{
		PersonID: found.Person.ID, Credential: use.credential,
		Step: use.step, Verifier: use.verifier,
		OpID:   opID,
		Reason: "spent a " + string(use.factor) + " second factor",
		After:  provedOn(found),
	})
	if spent.Result.OpID == "" {
		// A REFUSAL CARRIES NO RESULT, and the answer still names the
		// operation, which is how the trail finds it.
		spent.Result.OpID = opID
	}
	use.remaining = spent.Remaining
	return use, spent.Result, err
}

// proveSecondFactor checks a presented code and spends it, answering false
// once it has written the refusal.
//
// ONE PATH FOR THE SIGN-IN AND THE STEP-UP; a recovery code spent here is ALSO
// its own event (a person on their last is one lost phone from an
// administrator). A code is decided on a curve keyed on the PERSON before it is
// checked ([credential.Throttle.AdmitSecondFactor]): the login-and-address pair is
// divided by every address (a /48 of IPv6, six digits in an hour). All
// addresses' guesses climb it together, a wait past five seconds is `429`, the
// completing code lifts it. Keyed on the person only here, past the password,
// so it leaks no roster. The wrong code reaching the ceiling is announced
// ([types.IAMSecondFactorThrottled]), once per climb.
func (s *Service) proveSecondFactor(w http.ResponseWriter, r *http.Request,
	adm admission, attempt authevents.Failure, found iamdomain.SignIn,
	code string) (factorUse, bool) {

	held := found.Person
	curve, err := s.throttle.AdmitSecondFactor(r.Context(), held.ID)
	switch {
	case errors.Is(err, credential.ErrThrottled):
		throttled := attempt
		throttled.Throttled = true
		s.audit.Failed(r.Context(), throttled)
		httpjson.Throttled(w, credential.RetryAfter(err))
		return factorUse{}, false
	case err != nil:
		abandoned(w, r, err)
		return factorUse{}, false
	}
	defer curve.Release()

	use, ok := s.checkSecondFactor(r.Context(), held, code)
	if !ok {
		// STILL THE GENERIC REFUSAL, because a wrong CODE and a wrong
		// password must not be distinguishable to somebody who has
		// stolen one of the two.
		s.refuseSecondFactor(w, r, adm, attempt, held, curve, "second factor mismatch")
		return factorUse{}, false
	}
	use, spend, err := s.spendSecondFactor(r.Context(), found, use)
	switch {
	case errors.Is(err, iamdomain.ErrFactorSpent):
		s.refuseSecondFactor(w, r, adm, attempt, held, curve,
			"second factor already spent")
		return factorUse{}, false
	case proofOver(err):
		// THE PERSON WAS REMOVED OR SUSPENDED since the read this was
		// decided on: a failed sign-in like every other, counted on the
		// attempt's curve, and not the person's own, since no code was wrong.
		s.refuseSignIn(w, r, adm, attempt, "person removed or suspended")
		return factorUse{}, false
	case err != nil:
		// NOT A REFUSAL: the code was right, and this node could not
		// record that it was used. Signing somebody in on a code that
		// stays usable is the replay the spend exists to close, so the
		// honest answer is that this node cannot finish the sign-in now.
		gestureFailed(w, r, "api_second_factor_unspent", spend.OpID, err)
		return factorUse{}, false
	case !built(spend):
		// AND NOT A SPEND EITHER: nothing can establish whether it is on
		// the log — or it landed as a copy whose verdict this call cannot
		// prove is its own — which for a code is the same as not having
		// recorded it. A retry presents the code again and is decided
		// afresh — a spend that did land refuses it as spent.
		unresolved(w, r, "api_second_factor_unresolved", spend)
		return factorUse{}, false
	}
	curve.Succeed()
	if use.factor == types.FactorRecovery {
		s.audit.Emit(r.Context(), types.IAMRecoveryCodeUsed{
			Person: held.ID, Login: held.Login, Remaining: use.remaining,
			Remote: attempt.Source,
		})
	}
	return use, true
}

// refuseSecondFactor is a second factor that did not prove itself: a failure
// on the person's curve — announced when it is the one that takes that curve
// to its ceiling ([credential.Ticket.Fail]) — and then the same generic
// refusal every failed sign-in answers.
func (s *Service) refuseSecondFactor(w http.ResponseWriter, r *http.Request,
	adm admission, attempt authevents.Failure, held iamdomain.Sighting,
	curve *credential.Ticket, why string) {

	if curve.Fail() {
		s.audit.Emit(r.Context(), types.IAMSecondFactorThrottled{
			Person: held.ID, Login: held.Login, Remote: attempt.Source,
		})
	}
	s.refuseSignIn(w, r, adm, attempt, why)
}

// signIn is how a completed sign-in was proved, for the event it announces.
type signIn struct {
	// adm is the attempt, SETTLED BY WHAT ITS SESSION CAME TO
	// ([Service.openSignIn]): opened, a success; its proof over, a counted
	// failure; an outage, neither, released by whoever admitted it. Zero for a
	// way in that is on no curve.
	adm admission

	method types.SignInMethod
	factor types.SecondFactor

	// proof is what was proved, which the session's record is judged on, and after
	// what the rows it was checked on were current through, where another node
	// answered ([iamdomain.SessionStart.After]): elsewhere, so another writes the
	// session too ([Opener]).
	proof     iamdomain.SessionProof
	after     statelog.Position
	elsewhere bool

	// stepUp marks a signed-in person confirming who they are again, which
	// announces itself as a step-up rather than as a fresh sign-in; replaces
	// is the session the confirmation was made from, which is ENDED before
	// its replacement opens, and signedIn, undated and absolute are that session's
	// sign-in, whether no measure dated it, and its deadline, which the replacement
	// keeps ([signIn.replacing]) — see [Service.StepUp].
	stepUp   bool
	replaces string
	signedIn fleettime.Started
	undated  bool
	absolute fleettime.Deadline

	// ended is replaces already over by the record of the change that leads here,
	// a password's, so nothing is left to close and no end to be refused by.
	ended bool

	// provedAt is when this sign-in's person proved who they are where that
	// was NOT here and now; nil for every way in that was (password, second
	// factor, invitation, password change).
	//
	// ONLY AN ENROLMENT's replacement session sets it, inheriting the proof of
	// the enrolment-only session it replaces: the code proves possession of a
	// seed that session was handed, not who holds it, and dating it now would
	// give the restricted cookie's holder a step-up window its password never
	// earned. A POINTER, so "proved nothing datable" (the zero Proved) and
	// "proved here" (nil) stay two answers.
	provedAt *fleettime.Proved

	// because is what the replaced session's close records as its reason,
	// and empty for a step-up's own ("replaced after confirming it's them").
	because string

	// issuer marks a session an issuer's sign-in proved, or the replacement
	// of one, in its bearer ([session.Bearer.Issuer]).
	issuer bool

	// issuerSession is the blind of the issuer's session an issuer's sign-in
	// opens this under, or the replaced session was opened under, which its
	// back-channel logout ends it by ([iamdomain.Session.IssuerSession]).
	issuerSession string

	// issuerCheck is what the issuer is asked again about an issuer's sign-in by, or
	// the replaced session's ([iamdomain.Session.IssuerCheck]).
	issuerCheck session.IssuerCheck

	// began is when the sign-in began, for the issuer's notices to be ordered
	// against ([signIn.nameable]): at the issuer for one through it, and as the
	// request came for a password's. Zero can't be told from one before a notice
	// ([errUndated]). A replacement states none, being as old as the session it
	// replaces.
	began fleettime.Happened

	// enrol opens a session that may only enrol a second factor whatever the
	// policy: an invitation redeemed through the issuer, whose person enrols
	// the engine's own factor before anything else (ADR-0185).
	enrol bool
}

// replacing is how, opening its session in the place of replaced: under the issuer's
// session that one was opened under, which still ends it, asked about as that one is,
// and as old as it is.
func (how signIn) replacing(replaced session.Validation) signIn {
	how.replaces = replaced.Bearer.Lineage.String()
	how.signedIn, how.undated = replaced.Bearer.SignedInAt, replaced.Bearer.Undated
	how.absolute = replaced.Bearer.AbsoluteExpiresAt
	how.issuerSession, how.issuerCheck = replaced.Session.IssuerSession, replaced.Session.IssuerCheck
	return how
}

// enrolmentOnly reports whether a sign-in opens a session that may do nothing
// but enrol a second factor.
//
// A required second factor says nobody signs in on a password alone: a sign-in
// THIS SURFACE verified (password route, step-up, password change, invitation
// redemption) that proved no second factor opens a restricted session. Proving
// none means holding none, since each demands a code of anybody holding a
// factor. A Tier A exchange never reaches this: the token was its whole proof.
// A REPLACEMENT KEEPING ITS SESSION'S PROOF ([signIn.provedAt]) is never
// restricted: it is the enrolment lifting the restriction.
func (s *Service) enrolmentOnly(how signIn) bool {
	if how.provedAt != nil {
		return false
	}
	if how.enrol {
		return true
	}
	switch how.method {
	case types.SignInPassword, types.SignInInvite:
		return how.factor == "" && s.secondFactorRequired()
	}
	return false
}

// secondFactorRequired reports whether the company's sign-in policy, as this
// node holds it, requires a second factor of a password sign-in: the reading
// `/auth/config` reports, so a sign-in page and the sign-in cannot disagree.
func (s *Service) secondFactorRequired() bool {
	return s.policy().SecondFactor == iam.SecondFactorRequired
}

// proofOf is the instant a sign-in proved who somebody is: the replaced
// session's for an enrolment's replacement, and this one for everything this
// surface verified itself — see [signIn.provedAt]. Stamped at the fleet's
// earliest ([fleettime.Clock.Proved]), so no node counts it fresh late.
func (s *Service) proofOf(how signIn) fleettime.Proved {
	if how.provedAt != nil {
		return *how.provedAt
	}
	return s.signer.Clock().Proved()
}

// sessionOpID is the operation a session's START is published under: a step
// of the lineage it opens.
//
// THE LINEAGE IS A UUID7 THIS REQUEST MINTED, so the id carries the instant
// the session began, in the grammar the ledger vouches for a retry by
// ([statelog.OpMintedAt]). It was `session:<lineage>`, which carries none and
// reads as minted at the epoch — and a session subject's ledger rows go after
// an hour ([iamdomain.SessionOpsRetention]), so within an hour of the first
// sweep every sign-in was answered `unknown` without being published.
func sessionOpID(lineage uuid.UUID) string {
	return statelog.StepOpID(lineage.String(), "session")
}

// proofOver reports a session refused because what was proved for it no longer
// holds where it would be recorded: a credential replaced, a second factor set
// up or a person suspended ([iamdomain.ErrProofOver]) or removed ([removed])
// since. No retry of the same request changes it, so it is never a 503.
func proofOver(err error) bool { return errors.Is(err, iamdomain.ErrProofOver) || removed(err) }

// refuseProofOver answers one ([proofOver]) with THE REFUSAL THE WAY IN ALREADY
// HAS: a session being replaced is one that has ended, and a fresh sign-in is
// the generic refusal every failed one answers.
//
// COUNTED EITHER WAY, as every failed sign-in is ([Service.countRefused]): by
// how the person proved who they are, since no code was wrong.
func (s *Service) refuseProofOver(w http.ResponseWriter, r *http.Request, how signIn, why error) {
	attempt := authevents.Failure{Source: s.sourceOf(r), Method: types.FailPassword}
	if how.issuer {
		attempt.Method = types.FailIssuer
	}
	if how.replaces == "" {
		s.refuseSignIn(w, r, how.adm, attempt, why.Error())
		return
	}
	s.countRefused(r, how.adm, attempt, why.Error())
	s.clearSession(w)
	httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeSessionRevoked)
}

// completeSignIn opens the session, sets the cookie and answers.
func (s *Service) completeSignIn(w http.ResponseWriter, r *http.Request,
	held iamdomain.Sighting, how signIn) {

	answer, ok := s.openSignIn(w, r, held, how)
	if !ok {
		return
	}
	httpjson.Write(w, http.StatusOK, answer)
}

// replacedAndOver is what somebody is told whose old session ended and whose new one
// nothing opened: asked again, the request would come from a session that is over.
const replacedAndOver = "Couldn't finish that, and you've been signed out. Sign in again."

// openSignIn opens the session, sets its cookie and announces it, answering
// what a JSON caller is told — or false once it has written a refusal.
//
// SEPARATE FROM THE ANSWER because one caller answers in a shape of its own: a
// second factor's enrolment that replaces an enrolment-only session reports
// the enrolment, with the session it opened beside it.
func (s *Service) openSignIn(w http.ResponseWriter, r *http.Request,
	held iamdomain.Sighting, how signIn) (loginResponse, bool) {

	lineage, err := uuid.NewV7()
	if err != nil {
		log.ErrorContext(r.Context(), "api_sign_in_lineage_failed", "error", err)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return loginResponse{}, false
	}
	// A REPLACEMENT CONTINUES ITS SESSION'S SIGN-IN AND DEADLINE, so a step-up
	// never stretches a session past the lifetime it signed in under.
	signedIn, undated := s.startsNow(r.Context())
	expires := signedIn.Deadline(s.policy().SessionLifetime)
	if !how.absolute.IsZero() {
		signedIn, undated, expires = how.signedIn, how.undated, how.absolute
	}
	if !s.sparedByNotices(w, r, held, how) {
		return loginResponse{}, false
	}
	if how.replaces != "" && !how.ended {
		// THE SESSION BEING REPLACED ENDS FIRST, and a failure to end it
		// fails the gesture. In the other order a close that did not land
		// would leave the new session open beside the old one — the
		// second live session this exists to prevent — or need a
		// compensating close of a session whose open record this node
		// may not have applied. This way round a failure changes nothing
		// and the retry is clean; the one residue, an open that fails
		// after the close landed, is a person asked to sign in again.
		because := how.because
		if because == "" {
			because = "replaced after confirming it's them"
		}
		//
		// A STEP OF THE GESTURE THE NEW LINEAGE NAMES, so it carries the
		// instant this request minted that lineage at. It was derived from
		// the REPLACED lineage, whose instant is when that session began —
		// days ago for a week-long session, while a session subject's
		// ledger rows go after an hour ([iamdomain.SessionOpsRetention]):
		// such an id is one the ledger cannot vouch for, and its close was
		// answered `unknown` without being published, so no step-up of a
		// session older than an hour could land. Nothing needs the retry of
		// a step-up to be the same close: a step-up asked again is a new
		// gesture.
		closeOp := statelog.StepOpID(lineage.String(), "close-replaced")
		//
		// THROUGH WHAT WILL OPEN THE NEW ONE, never what can only end: with no
		// other node to open one, the old session stays. A node that closes and
		// then can't open leaves the person to sign in again.
		//
		// A SIGN-OUT THAT LANDS AFTER THIS CLOSE finds that session over and leaves
		// the new one standing, as one made a moment after the gesture would.
		closed, closeErr := s.opener(how.elsewhere, madeBy(held, how.replaces)).CloseSession(
			r.Context(), how.replaces, held.ID, because, closeOp)
		if errors.Is(closeErr, iamdomain.ErrSessionEnded) {
			// ENDED SINCE IT WAS PRESENTED (signed out, revoked): a
			// replacement would outlive the ending, so it is answered as
			// that session is from now on.
			log.InfoContext(r.Context(), "api_step_up_session_ended", "replaces", how.replaces)
			s.clearSession(w)
			httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeSessionRevoked)
			return loginResponse{}, false
		}
		if closeErr != nil {
			if proofOver(closeErr) {
				s.refuseProofOver(w, r, how, closeErr)
				return loginResponse{}, false
			}
			gestureFailed(w, r, "api_step_up_close_failed", closeOp, closeErr)
			return loginResponse{}, false
		}
		if !landed(closed) {
			// THE SAME GESTURE FAILING, for the same reason: opening the
			// replacement beside a close nothing can confirm is the
			// second live session this order exists to prevent.
			unresolved(w, r, "api_step_up_close_unresolved", closed)
			return loginResponse{}, false
		}
	}
	restricted := s.enrolmentOnly(how)
	// THE PERSON SIGNING IN IS THE AUTHOR, through the session it opens;
	// the replaced one's close above came through that session.
	opened, err := s.opener(how.elsewhere, madeBy(held, lineage.String())).OpenSession(r.Context(), iamdomain.SessionStart{
		Lineage: lineage.String(), Person: held.ID,
		AbsoluteExpiresAt: expires,
		Proof:             how.proof,
		After:             how.after,
		// EVERY PATH HERE IS A PROOF — a password and its second factor,
		// an invitation, a step-up — so the session
		// is fresh from the instant it was proved, and a step-up surface
		// asks again once this node's window has passed. It is the one
		// field that says so: without it every session was stale from
		// its first request. An enrolment's replacement keeps the proof
		// of the session it replaces — see [Service.proofOf].
		ProvedAt: s.proofOf(how),
		// A PASSWORD ALONE WHERE A SECOND FACTOR IS REQUIRED opens a
		// session that may only enrol one — see [Service.enrolmentOnly].
		EnrolmentOnly: restricted,
		// THE BROWSER AND WHERE IT SIGNED IN FROM, so the person's list of
		// sessions can tell this one from the rest ([iamdomain.Session.UserAgent]).
		UserAgent: r.UserAgent(), Remote: s.sourceOf(r),
		IssuerSession: how.issuerSession, IssuerCheck: how.issuerCheck,
		OpID: sessionOpID(lineage),
		// A SIGN-IN IS THE ONE WRITE IN THIS ESTATE THAT DOES NOT WAIT,
		// because nothing in this answer reads the row: the bearer carries
		// the position and every node validates against its own applier.
		// A REPLACEMENT WAITS, as every other write here does: a step-up,
		// a password change or an enrolment is made from a page listing
		// this person's sessions, which reads them again at once — and
		// read before the start applied, the list held the session the
		// gesture ended and not the one it opened, so it said this
		// browser was signed in nowhere.
		NoWait: how.replaces == "",
	})
	if err != nil {
		if proofOver(err) {
			s.refuseProofOver(w, r, how, err)
			return loginResponse{}, false
		}
		if errors.Is(err, iamdomain.ErrProofUnstated) {
			// THIS SURFACE'S OWN MISTAKE: no retry changes what it states.
			log.ErrorContext(r.Context(), "api_sign_in_proof_unstated", "error", err)
			httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
			return loginResponse{}, false
		}
		if how.replaces != "" {
			opID := sessionOpID(lineage)
			log.WarnContext(r.Context(), "api_step_up_open_failed",
				"replaces", how.replaces, "op_id", opID, "error", err)
			s.clearSession(w)
			httpjson.UnavailableWith(w, httpjson.CodeUnavailable, 0,
				httpjson.Detail{"detail": replacedAndOver, "op_id": opID})
			return loginResponse{}, false
		}
		// A COLLAPSED START ([iamdomain.ErrCollapsed]) arrives here too:
		// the epoch and the generation a bearer carries are the decide's,
		// and nothing can prove they are the landed record's — so no
		// bearer, and signing in again opens a session of its own.
		gestureFailed(w, r, "api_sign_in_session_failed", sessionOpID(lineage), err)
		return loginResponse{}, false
	}
	if !landed(opened.Result) {
		// NO BEARER FROM AN UNRESOLVED START. It would carry position
		// zero, which every node that has applied anything reads as a
		// session that ended — a cookie that signs its holder out on
		// their first request, beside an event saying they signed in.
		if how.replaces != "" {
			s.clearSession(w)
			unresolvedSaying(w, r, "api_step_up_session_unresolved", opened.Result, replacedAndOver)
			return loginResponse{}, false
		}
		unresolved(w, r, "api_sign_in_session_unresolved", opened.Result)
		return loginResponse{}, false
	}
	// THE ACCOUNT LINKED WHEN THE SESSION WAS RECORDED, not when its person was
	// looked up: a link and its notice may both have landed in between.
	held.IssuerLink = opened.IssuerLink
	if !s.recordedBeforeNotices(w, r, held, how, lineage) {
		return loginResponse{}, false
	}
	at := opened.Result.Position

	// THE EPOCH AND THE GENERATION THE SESSION WAS OPENED AT, as the
	// domain read them in the snapshot it formed the record in. A bearer
	// carrying zero for either is one the first revocation or the first
	// fleet-wide invalidation ends — and every sign-in after it too.
	bearer, err := s.signer.Mint(session.Mint{
		Lineage: lineage, Person: held.ID,
		Epoch: opened.Epoch, Generation: opened.Generation,
		StartPosition:     uint64(at.Packed()),
		SignedInAt:        signedIn,
		AbsoluteExpiresAt: expires,
		// AND THE BEARER CARRIES THE RESTRICTION TOO, signed: the record
		// above did not wait, so no node has the row yet — this one
		// included — and a node serves reads on the bearer alone until it
		// does. See [session.Bearer.EnrolmentOnly].
		EnrolmentOnly: restricted,
		Undated:       undated,
		Issuer:        how.issuer,
	})
	if err != nil {
		log.ErrorContext(r.Context(), "api_sign_in_mint_failed", "error", err)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return loginResponse{}, false
	}
	how.adm.ticket.Succeed()
	if how.replaces == "" {
		// A FRESH SIGN-IN ENDS WHATEVER SESSION THIS BROWSER HELD, as a
		// sign-out does, or it stays live and listed until its deadline with no
		// browser holding it. ONLY NOW THE NEW ONE IS OPEN: a sign-in that is
		// refused leaves the browser what it had. Best effort, as a sign-out is.
		s.endEveryHeld(r)
	}
	session.Issue(w, s.boot.API.ExternalBase(), bearer, expires)
	log.InfoContext(r.Context(), "api_sign_in",
		"person", held.ID, "login", held.Login, "seat", held.Seat,
		"position", at.String(), "enrolment_only", restricted,
		"method", string(how.method))
	if how.stepUp {
		s.audit.Emit(r.Context(), types.IAMStepUpCompleted{
			Person: held.ID, Login: held.Login, Lineage: lineage.String(),
			Replaces: how.replaces, SecondFactor: how.factor,
			Remote: s.sourceOf(r),
		})
	} else {
		s.audit.Emit(r.Context(), types.IAMSessionStarted{
			Person: held.ID, Login: held.Login, Method: how.method,
			Lineage: lineage.String(), Remote: s.sourceOf(r),
			SecondFactor: how.factor, ExpiresAt: expires.Shown(),
		})
	}
	status := statusSignedIn
	if restricted {
		status = statusEnrolmentRequired
	}
	return loginResponse{
		Person: held.ID, Login: held.Login, Seat: held.Seat,
		ExpiresAt: expires.Shown(), Position: at.String(), Status: status,
	}, true
}

// passwordFloor is the shortest password this deployment accepts: the
// company's `sign_in.min_password_length` held within this node's limit.
//
// ONE READING FOR EVERY SITE THAT SETS OR DESCRIBES A PASSWORD — the two
// enrolments that choose one and the two answers that tell a form what to
// refuse before it posts — so a form can never be told one number while the
// route enforces another. That was the shape before this: every site said
// twelve, and none read the setting.
func (s *Service) passwordFloor() int { return s.policy().MinPasswordLength }

// sourceOf is the source the throttle keys on, beside what was typed.
//
// THE CLIENT, RESOLVED THROUGH THE TRUSTED PROXIES — the half of the key that
// says where an attempt came from, so a run at one account from one address is
// slowed without the person it is aimed at, signing in from somewhere else,
// sharing its curve.
//
// THROUGH THE GUARD, because resolving it is the one place `api.trusted_proxies`
// is read: keyed on a proxy's own address, every caller's attempts at one login
// would share one curve, so a stranger guessing at somebody's login would slow
// that person's own sign-in; keyed on a header anybody may send, the stranger
// would pick their own curve. See internal/api/auth/client.go.
func (s *Service) sourceOf(r *http.Request) string { return s.clients.Of(r) }
