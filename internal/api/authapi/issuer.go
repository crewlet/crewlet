package authapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/authevents"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/statelog"
)

// RelyingParty is what this surface asks of the issuer a node configures,
// defined here and kept to the flow: internal/oidc's [oidc.RelyingParty].
type RelyingParty interface {
	// Issuer is the issuer exactly as configured.
	Issuer() string

	// AuthorizationURL is where a browser is sent to sign in for f, asked
	// prompt of the issuer.
	AuthorizationURL(ctx context.Context, f oidc.Flight, prompt oidc.Prompt) (string, error)

	// InvitationURL is where a browser is sent to open inv for f: a request
	// object signed with key carries the flight and the invitation (ADR-0208).
	InvitationURL(ctx context.Context, f oidc.Flight, inv oidc.Invitation,
		key oidc.RequestKey) (string, error)

	// ReadsRequestObjects reports whether the issuer advertises the request
	// objects InvitationURL sends.
	ReadsRequestObjects(ctx context.Context) (bool, error)

	// Redeem exchanges the code the issuer returned for f and verifies the
	// ID token, answering who the issuer says is at the keyboard.
	Redeem(ctx context.Context, f oidc.Flight, code string) (oidc.Identity, error)

	// VerifyDisable verifies the issuer's pushed account-disabled event.
	VerifyDisable(ctx context.Context, raw string) (oidc.Disable, error)

	// VerifyLogout verifies the issuer's back-channel logout token.
	VerifyLogout(ctx context.Context, raw string) (oidc.Logout, error)
}

// PathAuthOIDCLink begins linking the signed-in person's own account at the
// issuer: guarded, unlike the start and the callback, which
// internal/api/auth exempts.
const PathAuthOIDCLink = "/auth/oidc/link"

// issuerStart is what beginning a sign-in through the issuer presents: nothing
// for a sign-in, or the invitation a redemption through the issuer spends.
type issuerStart struct {
	Invitation *issuerInvitation `json:"invitation,omitempty"`
}

// issuerInvitation is an invitation's link and what its form chose: the
// secret travels in the body, never a URL, as [inviteRedeem]'s does.
type issuerInvitation struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
	Login  string `json:"login"`
	Name   string `json:"name"`
}

// issuerStarted is where the browser goes next. It carries the state, the
// nonce and the verifier's challenge, which the protocol puts in that URL;
// never the verifier, which stays sealed in the flight cookie.
type issuerStarted struct {
	AuthorizationURL string `json:"authorization_url"`
}

// StartIssuer begins a sign-in through the issuer, or an invitation's
// redemption through it: it seals a flight in this browser's cookie and
// answers where to send the browser.
//
// UNGUARDED, as a sign-in is, and origin-checked like every other write. An
// invitation's link is checked now, so a dead one is refused before the person
// signs in anywhere; the login and name are held to their rules for the same
// reason. An invitation is handed to an issuer that reads request objects
// ([Service.handedInvitation], ADR-0208), an ended one too, for its expired page.
func (s *Service) StartIssuer(w http.ResponseWriter, r *http.Request) {
	if s.issuer == nil {
		noIssuer(w)
		return
	}
	body, err := httpjson.ReadBody(w, r, MaxLoginBodyBytes)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var in issuerStart
	if len(body) > 0 {
		if err = json.Unmarshal(body, &in); err != nil {
			httpjson.Fail(w, http.StatusBadRequest, httpjson.CodeInvalidBody)
			return
		}
	}
	f := flight{Purpose: purposeSignIn}
	var handed *oidc.Invitation
	if invited := in.Invitation; invited != nil {
		adm := s.uncounted(r)
		held, ok := s.presentedToIssuer(w, r, adm, invited.ID, invited.Secret)
		if !ok {
			return
		}
		ended := held.Spent(s.signer.Clock())
		// AN ENDED INVITATION REDEEMS NOTHING, so it asks for no login.
		if !ended && !s.loginFree(w, r, invited) {
			return
		}
		inv, err := s.handedInvitation(r, held)
		switch {
		case ended && (errors.Is(err, errNotHanded) || errors.Is(err, errUnsignedAddress)):
			// NOTHING TO SHOW AN ENDED ONE ON: the link's own 410.
			s.refuseInvitation(w, r, adm, true)
			return
		case errors.Is(err, errNotHanded):
			// THE PLAIN REQUEST, whose returning address the engine compares.
		case errors.Is(err, errUnsignedAddress):
			httpjson.FailWith(w, http.StatusConflict, httpjson.CodeBadParams,
				map[string]string{"detail": "This invitation's address can't be used with single " +
					"sign-on. Ask whoever sent it for one to a plain email address."})
			return
		case errors.Is(err, oidc.ErrUnreachable):
			issuerUnavailable(w, r, err)
			return
		case err != nil:
			auth.UnavailableIdentity(w, err)
			return
		default:
			handed = &inv
		}
		f = flight{Purpose: purposeInvite, Invitation: held.ID, Secret: invited.Secret,
			Login: invited.Login, Name: invited.Name}
	}
	s.beginFlight(w, r, f, oidc.PromptDefault, handed)
}

// loginFree holds a redemption's login and name to their rules, refusing a
// login somebody holds before the person leaves; false once it has refused.
func (s *Service) loginFree(w http.ResponseWriter, r *http.Request, invited *issuerInvitation) bool {
	if !iam.ValidLoginFor(iam.KindPerson, invited.Login) || len(invited.Name) > iamdomain.MaxName {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody,
			map[string]string{"detail": "Choose a login of lowercase words joined " +
				"by dots, like jane.doe, and a name of at most 256 bytes."})
		return false
	}
	holder, err := s.directory.PersonByLogin(r.Context(), invited.Login)
	switch {
	case err != nil:
		auth.UnavailableIdentity(w, err)
		return false
	case holder.ID != "":
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeBadParams,
			map[string]string{"detail": "That login is already taken. Choose another."})
		return false
	}
	return true
}

// errNotHanded is an invitation that keeps the plain request: the issuer reads
// no request objects, or no active person here issued it (ADR-0208).
var errNotHanded = errors.New("authapi: this invitation is not handed to the issuer")

// errUnsignedAddress is an invitation to an address no request object can
// carry ([oidc.ValidAddress]), which the person cannot mend.
var errUnsignedAddress = errors.New("authapi: the invitation's address cannot be handed to the issuer")

// handedInvitation is what the issuer is told of held (ADR-0208): its
// inviter's chart name and address, its role, its address and its end.
func (s *Service) handedInvitation(r *http.Request, held iamdomain.InvitationRow) (
	oidc.Invitation, error) {

	ctx := r.Context()
	reads, err := s.issuer.ReadsRequestObjects(ctx)
	switch {
	case err != nil:
		return oidc.Invitation{}, err
	case !reads || !iam.ValidSeatHandle(held.InvitedBy):
		return oidc.Invitation{}, errNotHanded
	}
	author := held.InvitedBy
	holder, bound, err := s.directory.Requester(ctx, author)
	switch {
	case err != nil:
		return oidc.Invitation{}, err
	case !bound || holder.Removed || !stageAdmits(holder.Stage):
		return oidc.Invitation{}, errNotHanded
	}
	row, err := s.directory.Person(ctx, holder.Person)
	switch {
	case errors.Is(err, iamdomain.ErrNotFound):
		return oidc.Invitation{}, errNotHanded
	case err != nil:
		return oidc.Invitation{}, err
	}
	// AN ADDRESS NO KEY OPENS, or none a request may carry, names nobody.
	inviter, err := s.sealer.Open(row.ID, iamdomain.FieldEmail, string(row.EmailSealed))
	if err != nil || !oidc.ValidAddress(inviter) {
		log.WarnContext(ctx, "api_issuer_inviter_unhanded", "invitation", held.ID, "error", errText(err))
		return oidc.Invitation{}, errNotHanded
	}
	address, err := s.openSealed(r, held)
	switch {
	case err != nil:
		return oidc.Invitation{}, err
	case !oidc.ValidAddress(address):
		return oidc.Invitation{}, errUnsignedAddress
	}
	name := s.inviterOf(ctx, author)
	if !oidc.ValidInviterName(name) {
		name = author
	}
	role := oidc.RoleMember
	if slices.Contains(held.Grants, iam.GrantAdmin) {
		role = oidc.RoleAdmin
	}
	return oidc.Invitation{InviterName: name, InviterEmail: inviter, Role: role,
		Email: address, ExpiresAt: held.ExpiresAt.Shown()}, nil
}

// LinkIssuer begins linking the signed-in person's own account at the issuer
// (ADR-0185): only from a browser session, after a step-up, and never from a
// session an issuer proved ([Service.mayChangeProof]). The return links the
// subject to this person, through this same session.
func (s *Service) LinkIssuer(w http.ResponseWriter, r *http.Request) {
	if s.issuer == nil {
		noIssuer(w)
		return
	}
	principal, ok := s.mayChangeProof(w, r)
	if !ok {
		return
	}
	v := s.presentedSession(r)
	if r.Header.Get("Authorization") != "" || v.Row != session.RowValid ||
		v.Bearer.Person != principal.ID.String() {
		// A HEADER CREDENTIAL CARRIES NO BROWSER SESSION, and the return
		// finds the account through the session that asked.
		httpjson.FailWith(w, http.StatusForbidden, httpjson.CodeForbidden,
			map[string]string{"detail": "Link your account from the dashboard, " +
				"signed in as yourself."})
		return
	}
	// PROMPT=LOGIN: the account linked is the one the person proves now, never
	// whichever the browser already holds a session at the issuer for.
	s.beginFlight(w, r, flight{Purpose: purposeLink, Person: principal.ID.String(),
		Lineage: v.Bearer.Lineage.String()}, oidc.PromptLogin, nil)
}

// beginFlight mints f's protocol values, seals it in the browser and answers
// the issuer's address: a request object carrying handed where there is one.
func (s *Service) beginFlight(w http.ResponseWriter, r *http.Request, f flight,
	prompt oidc.Prompt, handed *oidc.Invitation) {
	began := s.flightClock().Started()
	minted, err := oidc.NewFlight(began.Shown())
	if err != nil {
		log.ErrorContext(r.Context(), "api_issuer_flight_failed", "error", err)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return
	}
	f.State, f.Nonce, f.Verifier, f.Began = minted.State, minted.Nonce, minted.Verifier, began
	f.Stamped = s.begins(r.Context())
	var where string
	if handed != nil {
		where, err = s.issuer.InvitationURL(r.Context(), minted, *handed, s.requests.Get().active)
		f.Request = true
	} else {
		where, err = s.issuer.AuthorizationURL(r.Context(), minted, prompt)
	}
	switch {
	case errors.Is(err, oidc.ErrUnreachable), errors.Is(err, oidc.ErrNoRequestObjects):
		// THE LATTER IS A DOCUMENT RE-READ SINCE THE START ASKED: the retry
		// starts again on the document it now holds.
		issuerUnavailable(w, r, err)
		return
	case err != nil:
		log.ErrorContext(r.Context(), "api_issuer_request_failed", "error", err)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return
	}
	sealed, err := s.flights.seal(f)
	if err != nil {
		log.ErrorContext(r.Context(), "api_issuer_flight_seal_failed", "error", err)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return
	}
	http.SetCookie(w, flightCookie(sealed))
	log.InfoContext(r.Context(), "api_issuer_flight_started", "purpose", string(f.Purpose),
		"request_object", handed != nil)
	httpjson.Write(w, http.StatusOK, issuerStarted{AuthorizationURL: where})
}

// noIssuer answers a route of the issuer's on a node that configures none.
func noIssuer(w http.ResponseWriter) {
	httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeNotFound,
		map[string]string{"detail": "This deployment doesn't offer single sign-on."})
}

// issuerUnavailable answers an [oidc.ErrUnreachable]: a 503 a person may retry
// once what it says is wrong is over.
func issuerUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	logUnavailable(r.Context(), err)
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(oidc.RetryFloor),
		httpjson.Detail{"detail": "Single sign-on isn't answering. Try again in a moment."})
}

// logUnavailable logs an [oidc.ErrUnreachable] under the event of what is wrong.
func logUnavailable(ctx context.Context, err error) {
	level, event := unavailableEvent(err)
	log.Log(ctx, level, event, "error", err)
}

// unavailableEvent is what an [oidc.ErrUnreachable] is logged as. "UNREACHABLE" IS
// SAID OF THE ISSUER ALONE: a node with no measure of the fleet's time, or with no
// room for another exchange, is where to look for those, and a discovery document
// this engine won't sign in with is the operator's to fix, so an ERROR.
func unavailableEvent(err error) (slog.Level, string) {
	switch {
	case errors.Is(err, oidc.ErrUnusable):
		return slog.LevelError, "api_issuer_unusable"
	case errors.Is(err, oidc.ErrUndated):
		return slog.LevelWarn, "api_issuer_token_undated"
	case errors.Is(err, oidc.ErrBusy):
		return slog.LevelWarn, "api_issuer_exchanges_full"
	}
	return slog.LevelWarn, "api_issuer_unreachable"
}

// The outcomes a callback names where it lands a browser that did not finish,
// beside the code a gesture's own refusal answers (`sign_in_refused`,
// `invite_spent`, ...), in the landing address's `issuer_error` ([land]).
const (
	// outcomeFlightLost: no flight this node can open, one past its
	// lifetime, or a state that is not the flight's. Start again.
	outcomeFlightLost = "issuer_flight_lost"
	// outcomeCancelled: the issuer answered `access_denied`: the person
	// cancelled at its page, or, joining, the company has no room there.
	outcomeCancelled = "issuer_cancelled"
	// outcomeRefused: the issuer refused the request with one of its
	// endpoint's codes, or its answer was refused ([oidc.Refusal]).
	outcomeRefused = "issuer_refused"
	// outcomeInvitationRefused: the issuer refused the invitation's signed
	// request (`invalid_request_object`): this node's clock or its claims.
	outcomeInvitationRefused = "issuer_invitation_refused"
	// outcomeUnavailable: the issuer or this node's identity estate could
	// not be read.
	outcomeUnavailable = "issuer_unavailable"
	// outcomeNotMember: no person here holds the subject. Nothing is created
	// and nothing else is offered (ADR-0185).
	outcomeNotMember = "issuer_not_member"
	// outcomeAddressMismatch: the issuer's verified address is not the one
	// the invitation was issued to.
	outcomeAddressMismatch = "issuer_address_mismatch"
	// outcomeTaken: the subject is already linked to somebody else here.
	outcomeTaken = "issuer_taken"
	// outcomeLoginTaken: somebody took the login chosen for a redemption while
	// the person was at the issuer. The link stands, for another login.
	outcomeLoginTaken = "issuer_login_taken"
	// outcomeSeatTaken: somebody was bound to the invitation's seat since, which
	// only a new invitation mends.
	outcomeSeatTaken = "issuer_seat_taken"
	// outcomeFactor: the company asks this person's own second factor after
	// the issuer's sign-in; the screen asks for the code
	// ([Service.IssuerFactor]).
	outcomeFactor = "issuer_second_factor"
	// outcomeFactorMissing: the company asks a second factor of this person,
	// who holds none here; an administrator's sign-in link sets one up.
	outcomeFactorMissing = "issuer_second_factor_missing"
	// outcomeJoined: the invitation is redeemed and no session was opened, this
	// node not having applied it yet or its sign-in refused. Sign in with single
	// sign-on.
	outcomeJoined = "issuer_joined"
	// outcomeUnfinished: this node could not finish it, or can't say whether it
	// did, so the screen claims neither ([landsAs]).
	outcomeUnfinished = "issuer_unfinished"
)

// The dashboard screens a callback lands a browser on: the screens around the
// hand-off are the dashboard's (ADR-0185), named here once.
const (
	landSignedIn = auth.PathDashboard + "#/"
	landSignIn   = auth.PathDashboard + "#/login"
	landAccount  = auth.PathDashboard + "#/account"
	// landInvitation is an invitation's screen by the link's id alone: the
	// secret never rides in an address this node answers.
	landInvitation = auth.PathDashboard + "#/invite/"
)

// IssuerCallback is where the issuer returns the browser: it takes the flight,
// verifies the issuer's answer and completes what the flight began, landing
// the browser on a dashboard screen whatever happened.
//
// UNGUARDED: the flight cookie and the ID token are its credential, and the
// state binds the two. NOTHING BEFORE THE STATE MATCHES A FLIGHT THIS NODE
// SEALED is counted or slows anybody: such a return is any page's to send.
// What a caller can make the node send the issuer is bounded in the relying
// party, node-wide ([oidc.ExchangeConcurrency]). Its query is logged nowhere
// and the answer sends no Referer. A return that is not the flight's leaves
// the flight in place; once the state matches the flight is spent.
func (s *Service) IssuerCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.issuer == nil {
		land(w, r, s.at(landSignIn), outcomeFlightLost)
		return
	}
	f, held := s.readFlight(r)
	landing := s.at(landSignIn)
	switch {
	case held && f.Purpose == purposeLink:
		landing = s.at(landAccount)
	case held && f.Purpose == purposeInvite:
		landing = s.at(landInvitation + url.PathEscape(f.Invitation))
	}
	query := r.URL.Query()
	if !held || !f.protocol().StateMatches(query.Get("state")) {
		log.InfoContext(r.Context(), "api_issuer_return_ignored", "held", held)
		land(w, r, landing, outcomeFlightLost)
		return
	}
	http.SetCookie(w, flightCookie(""))
	switch code := query.Get("error"); {
	case code != "":
		issuerAnswered(w, r, f, code, landing)
		return
	case query.Get("iss") != "" && query.Get("iss") != s.issuer.Issuer():
		// RFC 9207: an answer naming another issuer is not this flight's.
		s.refuseReturn(w, r, landing, outcomeRefused, "iss parameter")
		return
	}
	asked := s.signer.Clock().Proved()
	identity, err := s.issuer.Redeem(r.Context(), f.protocol(), query.Get("code"))
	var refused *oidc.Refusal
	switch {
	case errors.As(err, &refused):
		s.refuseReturn(w, r, landing, outcomeRefused, string(refused.Reason)+" "+refused.IssuerError)
		return
	case err != nil:
		logUnavailable(r.Context(), err)
		land(w, r, landing, outcomeUnavailable)
		return
	}
	blind, err := s.issuerBlind(r.Context(), identity)
	var under string
	if err == nil {
		under, err = s.issuerSessionBlind(r.Context(), identity.SessionID)
	}
	if err != nil {
		log.WarnContext(r.Context(), "api_issuer_blind_failed", "error", err)
		land(w, r, landing, outcomeUnavailable)
		return
	}
	// A NOTICE THAT CAME WHILE THE BROWSER WAS AWAY ends every purpose alike: an
	// account the issuer ended signs nobody in, joins nobody and is linked to nobody.
	switch over, err := s.noticedOver(r.Context(), f.nameable(blind, under)); {
	case err != nil:
		log.WarnContext(r.Context(), "api_issuer_marks_unread", "error", err)
		land(w, r, landing, outcomeUnavailable)
		return
	case over:
		s.refuseReturn(w, r, landing, string(httpjson.CodeSignInRefused), errNoticed.Error())
		return
	}
	nav := newNavigation()
	switch f.Purpose {
	case purposeSignIn:
		s.signInThroughIssuer(nav, r, f, issuerSaid{identity, asked}, blind, under)
		nav.arrive(w, r, s.at(landSignedIn), landing)
	case purposeInvite:
		s.redeemThroughIssuer(nav, r, f, issuerSaid{identity, asked}, blind, under)
		nav.arrive(w, r, s.at(landSignedIn), landing)
	case purposeLink:
		s.linkThroughIssuer(nav, r, f, blind)
		nav.arrive(w, r, s.at(landAccount)+"?issuer=linked", landing)
	default:
		s.refuseReturn(w, r, landing, outcomeFlightLost, "a flight of no purpose this build knows")
	}
}

// issuerAnswered lands a return carrying the issuer's error on what the person
// can do. A refused request object is this node's to fix, logged at ERROR only
// for a flight that sent one, so a forged return writes no ERROR line.
func issuerAnswered(w http.ResponseWriter, r *http.Request, f flight, code, landing string) {
	outcome := outcomeRefused
	switch {
	case code == "access_denied":
		outcome = outcomeCancelled
	case code == "temporarily_unavailable", code == "server_error":
		outcome = outcomeUnavailable
	case code == "invalid_request_object" && f.Request:
		outcome = outcomeInvitationRefused
		log.ErrorContext(r.Context(), "api_issuer_request_refused", "purpose", string(f.Purpose))
	}
	log.InfoContext(r.Context(), "api_issuer_returned_error", "purpose", string(f.Purpose),
		"outcome", outcome)
	land(w, r, landing, outcome)
}

// at is a dashboard screen's address under `api.external_url`, so a landing
// holds behind a proxy that serves the engine under a path.
func (s *Service) at(screen string) string { return s.boot.API.ExternalBase() + screen }

// refuseReturn lands a return refused after its state matched on its screen,
// counted as a failed sign-in.
func (s *Service) refuseReturn(w http.ResponseWriter, r *http.Request, landing, outcome,
	reason string) {

	s.issuerRefused(r)
	log.WarnContext(r.Context(), "api_issuer_answer_refused", "reason", reason)
	land(w, r, landing, outcome)
}

// issuerRefused counts a sign-in through the issuer that opened no session,
// against its source, as every failed sign-in is counted: only once the state
// matched a flight this node sealed.
func (s *Service) issuerRefused(r *http.Request) {
	s.audit.Failed(r.Context(), authevents.Failure{Source: s.sourceOf(r), Method: types.FailIssuer})
}

// flightClock is the fleet's time a flight is stamped and aged on, its
// measure held to [flightClockErr].
func (s *Service) flightClock() fleettime.Clock {
	return s.signer.Clock().WithinAtMost(flightClockErr)
}

// readFlight opens the flight this browser holds, or false for none this node
// can open.
func (s *Service) readFlight(r *http.Request) (flight, bool) {
	c, err := r.Cookie(flightCookieName)
	if err != nil || c.Value == "" {
		return flight{}, false
	}
	f, err := s.flights.open(c.Value, s.flightClock())
	if err != nil {
		return flight{}, false
	}
	return f, true
}

// issuerBlind is the blind the issuer's subject is linked and found by.
func (s *Service) issuerBlind(ctx context.Context, identity oidc.Identity) (string, error) {
	blinder, err := s.blinder.Blinder(ctx)
	if err != nil {
		return "", err
	}
	return blinder.IssuerSubject(identity.Issuer, identity.Subject)
}

// issuerSessionBlind is the blind of the issuer's session sid names, which the
// session a sign-in opens holds; empty for an issuer that sent no `sid`.
func (s *Service) issuerSessionBlind(ctx context.Context, sid string) (string, error) {
	if sid == "" {
		return "", nil
	}
	blinder, err := s.blinder.Blinder(ctx)
	if err != nil {
		return "", err
	}
	return blinder.IssuerSession(s.issuer.Issuer(), sid)
}

// issuerSaid is the issuer's answer to a return: who signed in there, and when it was
// asked.
type issuerSaid struct {
	identity oidc.Identity
	asked    fleettime.Proved
}

// issuerCheckBudget bounds keeping the refresh token, which a browser waits for: one
// write to the coordination store, tried once.
const issuerCheckBudget = 3 * time.Second

// fileIssuerCheck keeps what the issuer is asked again with, and answers what the
// session is to name it by.
//
// A WRITE THAT FAILS SIGNS THEM IN ALL THE SAME: the session then names a check that
// holds nothing, and ends an hour and the company's grace after the issuer's word.
func (s *Service) fileIssuerCheck(r *http.Request, said issuerSaid) session.IssuerCheck {
	id := uuid.New()
	ctx, cancel := context.WithTimeout(r.Context(), issuerCheckBudget)
	defer cancel()
	if err := s.checks.File(ctx, id, said.identity, said.asked); err != nil {
		log.WarnContext(r.Context(), "api_issuer_check_not_filed", "sign_in", id, "error", err)
	}
	return session.IssuerCheck{ID: id.String(), Since: said.asked}
}

// signInThroughIssuer opens the session of the person the subject is linked
// to: the session a password opens, under the same deadlines and epoch. A
// subject nobody holds signs nobody in and creates nobody (ADR-0185).
//
// THE SESSION CARRIES NO DATABLE PROOF: the issuer said who is at the
// keyboard, which is no step-up, so every gesture asking one goes through the
// engine's own factor ([Service.stepUpWithFactor]).
func (s *Service) signInThroughIssuer(nav *navigation, r *http.Request, f flight,
	said issuerSaid, blind, under string) {

	bounded, cancel := context.WithTimeout(r.Context(), signInBudget)
	defer cancel()
	found, err := s.directory.SignInByIssuer(r.Context(), blind, iamdomain.Through{})
	if found.Elsewhere {
		r = r.WithContext(bounded)
	}
	held := found.Person
	switch {
	case err != nil:
		log.WarnContext(r.Context(), "api_issuer_lookup_failed", "error", err)
		nav.refuse(outcomeUnavailable)
		return
	case held.ID == "":
		s.issuerRefused(r)
		log.InfoContext(r.Context(), "api_issuer_sign_in_refused", "reason", "no person holds the subject")
		nav.refuse(outcomeNotMember)
		return
	case !stageAdmits(held.Stage):
		s.issuerRefused(r)
		log.InfoContext(r.Context(), "api_issuer_sign_in_refused", "reason", "stage "+string(held.Stage))
		nav.refuse(string(httpjson.CodeSignInRefused))
		return
	case s.policy().IssuerSecondFactor.Asks(found.Admin):
		s.askIssuerFactor(nav, r, f, found, said, blind, under)
		return
	}
	if _, ok := s.openSignIn(nav, r, held, signIn{method: types.SignInIssuer, issuer: true,
		proof:     iamdomain.SessionProof{Issuer: blind, VouchedAt: &found.Counters},
		elsewhere: found.Elsewhere, after: provedOn(found.SignIn()),
		issuerSession: under, issuerCheck: s.fileIssuerCheck(r, said),
		provedAt: &fleettime.Proved{}, began: f.Stamped}); ok {
		nav.WriteHeader(http.StatusOK)
	}
}

// askIssuerFactor holds an issuer's sign-in the company's policy asks the
// engine's own second factor of (ADR-0185) in a factor flight, and lands the
// browser where it asks for the code. A person holding no factor is refused
// and told why: nothing here can enrol one from the issuer's word.
func (s *Service) askIssuerFactor(nav *navigation, r *http.Request, f flight, found iamdomain.IssuerSignIn,
	said issuerSaid, blind, under string) {

	held := found.Person
	if !holdsSecondFactor(held) {
		s.issuerRefused(r)
		log.InfoContext(r.Context(), "api_issuer_sign_in_refused", "reason", "no second factor to ask")
		nav.refuse(outcomeFactorMissing)
		return
	}
	sealed, err := s.flights.seal(flight{Purpose: purposeFactor, Person: held.ID, Link: blind, Under: under,
		Check: s.fileIssuerCheck(r, said), Vouched: &found.Counters, Rows: found.Through, Began: s.flightClock().Started(), Stamped: f.Stamped})
	if err != nil {
		log.ErrorContext(r.Context(), "api_issuer_flight_seal_failed", "error", err)
		nav.refuse(outcomeUnavailable)
		return
	}
	http.SetCookie(nav, flightCookie(sealed))
	log.InfoContext(r.Context(), "api_issuer_factor_asked", "person", held.ID)
	nav.refuse(outcomeFactor)
}

// issuerFactorIn is what the factor's form presents: an authenticator code or
// a recovery code.
type issuerFactorIn struct {
	Code string `json:"code"`
}

// IssuerFactor completes an issuer's sign-in the company's policy asks the
// engine's own second factor of: the code, checked and spent as a password
// sign-in's is, on the person's own curve, opens the session the issuer's
// sign-in would have, its proof now. The factor flight is the credential,
// sealed and short-lived; a wrong code leaves it for another try.
//
// UNGUARDED, as the callback is, and origin-checked like every write.
func (s *Service) IssuerFactor(w http.ResponseWriter, r *http.Request) {
	if s.issuer == nil {
		noIssuer(w)
		return
	}
	body, err := httpjson.ReadBody(w, r, MaxLoginBodyBytes)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var in issuerFactorIn
	if json.Unmarshal(body, &in) != nil {
		httpjson.Fail(w, http.StatusBadRequest, httpjson.CodeInvalidBody)
		return
	}
	f, held := s.readFlight(r)
	if !held || !f.provesFactor() {
		httpjson.FailWith(w, http.StatusUnauthorized, httpjson.CodeSignInRefused,
			map[string]string{"detail": "That sign-in has expired. Sign in with single sign-on again."})
		return
	}
	bounded, cancel := context.WithTimeout(r.Context(), signInBudget)
	defer cancel()
	found, ok := s.factorPerson(w, r, f)
	if !ok {
		return
	}
	if found.Elsewhere {
		r = r.WithContext(bounded)
	}
	if in.Code == "" {
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeSecondFactorRequired)
		return
	}
	adm := s.uncounted(r)
	attempt := authevents.Failure{Source: adm.source, Method: types.FailSecondFactor}
	factor, factored := s.proveSecondFactor(w, r, adm, attempt, found, in.Code)
	if !factored {
		return
	}
	http.SetCookie(w, flightCookie(""))
	s.completeSignIn(w, r, found.Person, signIn{method: types.SignInIssuer, factor: factor.factor,
		proof:     iamdomain.SessionProof{Issuer: f.Link, VouchedAt: f.Vouched, Factor: factor.credential},
		elsewhere: found.Elsewhere, after: provedOn(found),
		issuer: true, issuerSession: f.Under, issuerCheck: f.Check, began: f.Stamped})
}

// factorPerson is the person a factor flight names, read again BEFORE A CODE IS
// SPENT: one the issuer's word no longer signs in (unlinked, signed out everywhere,
// suspended, holding no factor since, or ended by its notice) is refused as a
// sign-in is. The session's own record still judges the word. ON ROWS NO OLDER than
// the ones that found them, which another node may have answered.
func (s *Service) factorPerson(w http.ResponseWriter, r *http.Request, f flight) (
	iamdomain.SignIn, bool) {

	found, err := s.directory.SignInByIssuer(r.Context(), f.Link, f.Rows)
	held := found.Person
	switch {
	case err != nil:
		auth.UnavailableIdentity(w, err)
		return iamdomain.SignIn{}, false
	case held.ID != f.Person || found.Counters.MovedPast(*f.Vouched) || !stageAdmits(held.Stage) || !holdsSecondFactor(held):
		s.issuerRefused(r)
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeSignInRefused)
		return iamdomain.SignIn{}, false
	}
	over, err := s.noticedOver(r.Context(), f.nameable(f.Link, f.Under))
	return found.SignIn(), s.answerNoticed(w, r, signIn{issuer: true}, over, err)
}

// redeemThroughIssuer redeems the flight's invitation for the subject the
// issuer named, whose verified address must be the invitation's, so a
// forwarded link is no way in. The person enrols the engine's own second
// factor next, in the session that may only do that (ADR-0185).
func (s *Service) redeemThroughIssuer(nav *navigation, r *http.Request, f flight,
	said issuerSaid, blind, under string) {

	held, ok := s.presentedInvitation(nav, r, s.uncounted(r), f.Invitation, f.Secret)
	if !ok {
		return
	}
	email, err := s.openSealed(r, held)
	if err != nil {
		nav.refuse(outcomeUnavailable)
		return
	}
	// THE SAME ADDRESS (ADR-0185), folded as the issuer folds the address it
	// signs an invitation's person in as (ADR-0208); no fold a mailbox
	// provider might make.
	if email == "" || oidc.FoldEmail(email) != oidc.FoldEmail(said.identity.Email) {
		log.InfoContext(r.Context(), "api_issuer_redemption_refused",
			"reason", "the issuer's address is not the invitation's", "invitation", held.ID)
		nav.refuse(outcomeAddressMismatch)
		return
	}
	// A SUBJECT SOMEBODY HOLDS signs them in, never a second person; asked
	// first for its own outcome, and decided again by the record.
	switch holder, err := s.directory.SignInByIssuer(r.Context(), blind, iamdomain.Through{}); {
	case err != nil:
		log.WarnContext(r.Context(), "api_issuer_redemption_unavailable", "invitation", held.ID, "error", err)
		nav.refuse(outcomeUnavailable)
		return
	case holder.Elsewhere:
		// A REDEMPTION IS MADE ON THIS NODE'S OWN COPY OR NOT AT ALL, and that is out.
		log.WarnContext(r.Context(), "api_issuer_redemption_unavailable", "invitation", held.ID)
		nav.refuse(outcomeUnavailable)
		return
	case holder.Person.ID != "":
		log.InfoContext(r.Context(), "api_issuer_redemption_refused",
			"reason", "the subject is linked to somebody", "invitation", held.ID)
		nav.refuse(outcomeTaken)
		return
	}
	person, redeemed, ok := s.enrolInvited(nav, r, held, invitedAs{secret: f.Secret, login: f.Login,
		name: f.Name, email: email, issuer: blind})
	if !ok {
		return
	}
	opened := redeemed.Outcome == statelog.OutcomeApplied
	if opened {
		_, opened = s.openSignIn(nav, r, person, signIn{method: types.SignInIssuer,
			proof:  iamdomain.SessionProof{Issuer: blind, VouchedAt: &redeemed.At},
			issuer: true, issuerSession: under, issuerCheck: s.fileIssuerCheck(r, said),
			enrol: true, began: f.Stamped})
	}
	if !opened {
		// JOINED, WHATEVER KEPT THE SESSION FROM OPENING, as [Service.RedeemInvite]
		// answers it: on the sign-in, since the link is spent.
		s.leaveHeld(nav, r)
		nav.refuseOn(s.at(landSignIn), outcomeJoined)
		return
	}
	nav.WriteHeader(http.StatusOK)
}

// linkThroughIssuer links the subject to the person who began the flight,
// through the session they began it from: a session that changed hands or
// ended since is no authority to link anybody.
//
// WHAT THE START ASKED OF THEM IS ASKED AGAIN ([Service.mayChangeProof]): a flight says who
// set out, and whoever has the key that it is sealed under can write one that nobody began.
// Their step-up counts as it stood then, since the time they took at the issuer is theirs.
func (s *Service) linkThroughIssuer(nav *navigation, r *http.Request, f flight,
	blind string) {

	v := s.presentedSession(r)
	switch {
	case v.Row == session.RowBehind || v.Row == session.RowStalled:
		nav.refuse(outcomeUnavailable)
		return
	case v.Row != session.RowValid || v.Bearer.Person != f.Person ||
		v.Bearer.Lineage.String() != f.Lineage:
		log.InfoContext(r.Context(), "api_issuer_link_refused", "reason", "the session that asked is not this one")
		nav.refuse(outcomeFlightLost)
		return
	}
	// AS THE SESSION'S OWN ROWS NAME THEM, which another node may have answered. A
	// link is only ever begun by a person ([Service.mayChangeProof]).
	who := madeBy(iamdomain.Sighting{ID: f.Person, Kind: iam.KindPerson, Login: v.Person.Login,
		Seat: v.Person.Seat}, f.Lineage)
	who.Stage, who.AsOf = v.Person.Stage, v.AsOf
	who.ReauthAt = v.Session.ProvedAt.Lapse(s.policy().StepUp + f.Began.Age(s.flightClock()))
	if v.Bearer.Issuer || v.EnrolmentOnly() || !s.mayProve(r.Context(), who).Allowed {
		log.InfoContext(r.Context(), "api_issuer_link_refused", "reason", "the session that asked could not have set out")
		nav.refuse(outcomeFlightLost)
		return
	}
	opID := statelog.NewOpID(s.now(), "issuer-link")
	result, err := s.account(s.outOfService(r.Context()), who).SetIssuerLink(r.Context(), iamdomain.IssuerLinkEdit{
		PersonID: f.Person, Issuer: blind, Began: f.Began, OpID: opID,
		Reason: "linked their single sign-on account",
	})
	var taken *iamdomain.ErrTaken
	switch {
	case s.refusedThere(nav, r, "api_issuer_link_refused", opID, err):
		if nav.status == http.StatusUnauthorized {
			// AS THIS NODE ANSWERS A SESSION THAT ENDED BEFORE THE RETURN.
			nav.refuse(outcomeFlightLost)
		}
		return
	case errors.As(err, &taken):
		log.InfoContext(r.Context(), "api_issuer_link_refused", "reason", "the subject is linked to somebody else")
		nav.refuse(outcomeTaken)
		return
	case err != nil:
		writeFailed(nav, r, "api_issuer_link_failed", opID, err)
		return
	case !landed(result):
		unresolved(nav, r, "api_issuer_link_unresolved", result)
		return
	}
	log.InfoContext(r.Context(), "api_issuer_linked", "person", f.Person)
	nav.WriteHeader(http.StatusOK)
}

// land sends the browser to a dashboard screen naming what stopped it.
func land(w http.ResponseWriter, r *http.Request, screen, outcome string) {
	http.Redirect(w, r, screen+"?issuer_error="+url.QueryEscape(outcome), http.StatusSeeOther)
}

// navigation is a callback's answer while a gesture written for a JSON caller
// runs inside it: it keeps the cookies the gesture set and turns its answer
// into the screen the browser lands on, so each gesture has one
// implementation whichever way it was reached.
type navigation struct {
	header  http.Header
	status  int
	body    bytes.Buffer
	outcome string
	// screen is where a refusal lands instead of the flight's own, or empty.
	screen string
}

// refuse records one of the callback's own outcomes, which no JSON route
// answers.
func (n *navigation) refuse(outcome string) {
	n.WriteHeader(http.StatusUnauthorized)
	n.outcome = outcome
}

// refuseOn is [navigation.refuse] landing on a screen of its own.
func (n *navigation) refuseOn(screen, outcome string) {
	n.refuse(outcome)
	n.screen = screen
}

// failAs answers a refusal in code and detail, or, for a callback's browser, which is
// handed no sentence, lands it on outcome.
func failAs(w http.ResponseWriter, outcome string, status int, code httpjson.Code, detail string) {
	if nav, ok := w.(*navigation); ok {
		nav.refuse(outcome)
		return
	}
	httpjson.FailWith(w, status, code, map[string]string{"detail": detail})
}

func newNavigation() *navigation { return &navigation{header: http.Header{}} }

func (n *navigation) Header() http.Header { return n.header }

func (n *navigation) WriteHeader(status int) {
	if n.status == 0 {
		n.status = status
	}
}

func (n *navigation) Write(b []byte) (int, error) {
	n.WriteHeader(http.StatusOK)
	return n.body.Write(b)
}

// replay answers w as this was answered.
func (n *navigation) replay(w http.ResponseWriter) {
	maps.Copy(w.Header(), n.header)
	w.WriteHeader(n.status)
	_, _ = w.Write(n.body.Bytes())
}

// arrive lands the browser: on done when the gesture answered 200, else on
// failed naming the code the gesture refused with.
func (n *navigation) arrive(w http.ResponseWriter, r *http.Request, done, failed string) {
	for _, c := range n.header.Values("Set-Cookie") {
		w.Header().Add("Set-Cookie", c)
	}
	if n.status == http.StatusOK {
		http.Redirect(w, r, done, http.StatusSeeOther)
		return
	}
	if n.screen != "" {
		failed = n.screen
	}
	if n.outcome != "" {
		land(w, r, failed, n.outcome)
		return
	}
	// THE ENVELOPE'S OWN CODE ([httpjson.Fail]): every refusal names it.
	var refusal struct {
		Code httpjson.Code `json:"error"`
	}
	_ = json.Unmarshal(n.body.Bytes(), &refusal)
	land(w, r, failed, landsAs(refusal.Code))
}

// landsAs is the outcome a gesture's own refusal lands a browser on. A CLOSED SET,
// since a landing carries no sentence and the screen says each in its own words: the
// two a person can act on by their own code, a read this node could not make, and for
// every other code that it did not finish, which claims nothing about what was saved.
func landsAs(code httpjson.Code) string {
	switch code {
	case httpjson.CodeSignInRefused, httpjson.CodeInviteSpent:
		return string(code)
	case httpjson.CodeIdentityUnavailable:
		return outcomeUnavailable
	}
	return outcomeUnfinished
}
