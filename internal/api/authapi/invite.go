package authapi

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/authevents"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE INVITATION, AND WHY ITS TWO METHODS ARE DIFFERENT OPERATIONS.
//
// A GET RENDERS AND NEVER SPENDS: prefetchers and scanners follow links, and an
// invitation spent by one is an account for somebody who never saw it.
//
// ONLY THE ID IS EVER IN A PATH. The secret rides in the URL FRAGMENT, which no
// browser sends, then in the [InviteSecretHeader] header (view) or JSON body
// (redemption); the estate keeps only its verifier
// ([iamdomain.InvitationRow.Admits]).
//
// A WRONG SECRET IS AN ABSENT INVITATION ([Service.refuseInvitation]), or a
// guessed secret would reveal the id exists.

// InviteSecretHeader carries an invitation link's secret to the view.
//
// A HEADER because the view is a GET and a GET has no body, and never the
// query string, which every access log between the browser and this node
// records: the secret rode in the URL's fragment precisely so that none of
// them would see it.
//
// SPELLED TWICE BY NECESSITY — here, and by the dashboard's invitation screen
// in `contract/identity.ts` `INVITE_SECRET_HEADER` — and held equal by
// [TestTheDashboardSendsALinksSecretInTheHeaderItsViewReads]: a screen sending
// it under another name presents no secret, and every invitation it opens is
// the one `410` an id nobody issued answers.
const InviteSecretHeader = "X-Crewlet-Invite-Secret"

// inviteView is what the form renders from.
type inviteView struct {
	// Email is the address this invitation is for, OPENED for this one
	// answer: the person is about to type it into a form and refusing to
	// show it would make them guess which of their addresses it was sent
	// to.
	Email string `json:"email"`

	// InvitedBy is who sent it, which is the first thing somebody
	// checks before they act on a link — as they would know them
	// ([Service.inviterOf]).
	InvitedBy string `json:"invited_by,omitempty"`

	// Login is the login this form PROPOSES, derived from the address by
	// [iam.LoginFromAddress]: every person enrols with one, and somebody
	// following a link has typed nothing yet. The person keeps it or
	// changes it — the redemption takes whatever they post and nothing
	// is derived silently, because a name recorded beside everything they
	// do is one they saw first. Absent when nothing in the address fits
	// the grammar, and the form then asks for one outright.
	Login string `json:"login,omitempty"`

	// MinPasswordLength is the floor, so a form refuses before it posts.
	MinPasswordLength int `json:"min_password_length"`

	// Seat is the human seat redeeming this invitation BINDS the person
	// to, as the company's chart calls it now. ALWAYS PRESENT, because
	// every invitation holds one: a person holds a human seat for as long
	// as they exist (ADR-0032), and it is part of what they are agreeing
	// to, so the form shows it before anything is spent. With no handle
	// where the chart no longer holds it as a human seat ([inviteSeat]).
	Seat *inviteSeat `json:"seat"`

	// SignedInAs is the login of the session this BROWSER is signed in
	// with, or absent for one signed in as nobody. Redeeming ends that
	// session once it has landed, so the form says so before anybody
	// presses Join: it switched a browser from one person to another with
	// no word. About the caller's own cookie, and nothing about anybody
	// the link names.
	SignedInAs string `json:"signed_in_as,omitempty"`
}

// inviteSeat is the seat an invitation binds, as its view shows it.
type inviteSeat struct {
	// Handle is the seat the invitation binds. Empty when the company this
	// node runs no longer holds it as a human seat, which the redemption
	// then refuses as a link that no longer works.
	Handle string `json:"handle,omitempty"`

	// Name is the seat's display name, or empty.
	Name string `json:"name,omitempty"`
}

// inviteRedeem is what redeeming presents.
type inviteRedeem struct {
	// Secret is the half of the link after the id — REQUIRED, and in the
	// body rather than the path for [InviteSecretHeader]'s reason.
	Secret string `json:"secret"`

	// Login is REQUIRED: every person enrols with one, in the person
	// grammar (jane.doe). The view proposes one; an absent one is refused
	// 400 by the enrolment, naming the rule.
	Login    string `json:"login"`
	Name     string `json:"name"`
	Password string `json:"password"`
}

// ViewInvite renders an invitation without spending it.
//
// UNGUARDED, because holding the link IS the credential — its secret, in
// [InviteSecretHeader], 256 bits nobody can walk — and on no curve, because a
// link names nobody until it opens: see [Service.uncounted].
func (s *Service) ViewInvite(w http.ResponseWriter, r *http.Request) {
	adm := s.uncounted(r)
	held, ok := s.presentedInvitation(w, r, adm, r.PathValue("id"),
		r.Header.Get(InviteSecretHeader))
	if !ok {
		return
	}
	email, err := s.openSealed(r, held)
	if err != nil {
		auth.UnavailableIdentity(w, err)
		return
	}
	view := inviteView{
		Email: email, InvitedBy: s.inviterOf(r.Context(), held.InvitedBy),
		Login:             iam.LoginFromAddress(email),
		MinPasswordLength: s.passwordFloor(),
		Seat:              s.inviteSeatOf(r.Context(), held.Seat),
	}
	// RESOLVED HERE ONLY THROUGH A SESSION COOKIE: an unguarded route
	// compares no bearer ([auth.Guard]), so whoever it resolved is the
	// session this browser holds.
	if p, how := iam.From(r.Context()); how == iam.Resolved {
		view.SignedInAs = p.Login
	}
	httpjson.Write(w, http.StatusOK, view)
}

// inviterOf is who sent an invitation, as somebody holding the link would know
// them. The record names its author as every record does, and a person bound
// to a seat writes AS the seat, by its handle — so the page read "jane-founder
// invited you" — while the chart names the seat "Jane Founder". A seat is
// named as the company this node runs names it; a person by their login, or a
// seat this node cannot place, by the name the record holds.
//
// AND A MACHINE BY NOBODY: an invitation a Tier A token or a service account
// issued read "token:founder invited jane.doe@example.com" to somebody who has
// never seen the deployment's configuration — the company's first person,
// above all, invited under the token every deployment starts with. Named by
// nobody, the page says whom the invitation is for and not who sent it.
func (s *Service) inviterOf(ctx context.Context, author string) string {
	if iam.ValidMachineHandle(author) {
		return ""
	}
	if s.seats == nil || !iam.ValidSeatHandle(author) {
		return author
	}
	seat, found, err := s.seats.Seat(ctx, author)
	if err != nil || !found || seat.Name == "" {
		return author
	}
	return seat.Name
}

// inviteSeatOf is the seat an invitation binds, as the company this node runs
// holds it now: named, when it is still a human seat there, and with no handle
// when it is not — the redemption refuses that link, and the page says so
// before anybody types a password. A lookup that fails shows the stored handle
// alone: the page is a courtesy, and the redemption asks again.
func (s *Service) inviteSeatOf(ctx context.Context, handle string) *inviteSeat {
	switch {
	case handle == "":
		return &inviteSeat{}
	case s.seats == nil:
		return &inviteSeat{Handle: handle}
	}
	seat, found, err := s.seats.Seat(ctx, handle)
	switch {
	case err != nil:
		return &inviteSeat{Handle: handle}
	case !found || seat.Kind != session.SeatKindHuman:
		return &inviteSeat{}
	}
	return &inviteSeat{Handle: seat.Handle, Name: seat.Name}
}

// RedeemInvite creates the person an invitation was issued for — binding the
// human seat it holds and spending the link — in ONE record
// ([iamdomain.Writer.Redeem]).
//
// THE BODY IS READ BEFORE THE INVITATION, because the secret is in it — and
// nothing in it is answered until the invitation has opened: a password too
// short is the invited person's to fix, told to nobody else.
func (s *Service) RedeemInvite(w http.ResponseWriter, r *http.Request) {
	adm := s.uncounted(r)
	body, err := httpjson.ReadBody(w, r, MaxLoginBodyBytes)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var in inviteRedeem
	if err = json.Unmarshal(body, &in); err != nil {
		httpjson.Fail(w, http.StatusBadRequest, httpjson.CodeInvalidBody)
		return
	}
	held, ok := s.presentedInvitation(w, r, adm, r.PathValue("id"), in.Secret)
	if !ok {
		return
	}
	if err = credential.CheckStrength(in.Password, s.passwordFloor()); err != nil {
		// SPECIFIC, because holding the link is already evidence this
		// invitation was issued to them and the remedy is theirs.
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody,
			map[string]string{"detail": err.Error()})
		return
	}
	email, err := s.openSealed(r, held)
	if err != nil {
		auth.UnavailableIdentity(w, err)
		return
	}
	digest, hashed := s.hash(w, r, in.Password, "invite")
	if !hashed {
		return
	}
	person, redeemed, ok := s.enrolInvited(w, r, held, invitedAs{secret: in.Secret,
		login: in.Login, name: in.Name, email: email, digest: digest})
	if !ok {
		return
	}
	// NO SESSION on a redemption not applied here yet: it would be judged on rows
	// that don't hold its person.
	var answer loginResponse
	aside := newNavigation()
	opened := redeemed.Outcome == statelog.OutcomeApplied
	if opened {
		// THE PASSWORD THIS REDEMPTION SET is what was proved.
		password, _ := firstCredential(person.Credentials, iamdomain.MethodPassword)
		answer, opened = s.openSignIn(aside, r, person, signIn{method: types.SignInInvite,
			proof: iamdomain.SessionProof{Password: password.ID}})
	}
	if !opened {
		// JOINED, WHATEVER KEPT THE SESSION FROM OPENING: the link is spent, so its
		// refusal's "try again" would find nothing to try.
		s.leaveHeld(w, r)
		httpjson.Write(w, http.StatusAccepted, inviteRedeemed{
			Status: "joined",
			Detail: "Sign in with the password you chose.",
		})
		return
	}
	maps.Copy(w.Header(), aside.Header())
	httpjson.Write(w, http.StatusOK, answer)
}

// inviteRedeemed answers a redemption that is saved and opened no session here.
type inviteRedeemed struct {
	// Status is `joined`.
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// invitedAs is who a redemption enrols: what the link's holder chose, the
// address the invitation was issued to, and exactly one credential, a
// password's digest or an issuer link ([iamdomain.Redemption.Issuer]).
type invitedAs struct {
	secret, login, name, email string
	digest                     string
	issuer                     string
}

// enrolInvited records held's redemption for the person in, answering who it
// created and what the write answered, which may not be applied here yet, or
// false once it has written the refusal: the one enrolment a password's and an
// issuer's redemption share.
func (s *Service) enrolInvited(w http.ResponseWriter, r *http.Request,
	held iamdomain.InvitationRow, in invitedAs) (
	iamdomain.Sighting, iamdomain.Redeemed, bool) {

	// A FRESH PERSON PER ATTEMPT: a redemption is one record, so an attempt
	// the directory refused (a login somebody else holds) published
	// nothing, and the next attempt is a new person with nothing in its way.
	// What keeps the link single-use is the link: the record that lands
	// the person spends it, and one already spent is refused in the
	// record's own snapshot.
	person := uuid.Must(uuid.NewV7()).String()
	opID := redemptionOpID(held.ID)
	var password iamdomain.Credential
	var holds []iamdomain.Credential
	if in.digest != "" {
		var sealed bool
		if password, sealed = s.sealPassword(w, r, person, in.digest, "invite"); !sealed {
			return iamdomain.Sighting{}, iamdomain.Redeemed{}, false
		}
		holds = append(holds, password)
	}

	// AUTHORED AS THE PERSON IT CREATES, who redeemed the link, under the
	// node's authority, which is what a redemption is enrolled with. What it
	// confers is announced as the invitation's issuer's decision, which it
	// was ([iamdomain.Writer.Redeem]).
	redeemer := s.behalf(madeBy(iamdomain.Sighting{ID: person,
		Kind: iam.KindPerson, Login: in.login, Seat: held.Seat}, ""))
	enrolled, err := redeemer.Redeem(r.Context(), iamdomain.Redemption{
		PersonID: person, Stage: iam.StageActive,
		Name: in.name, Email: in.email, Login: in.login,
		Password: password, Issuer: in.issuer,
		// WHAT THE INVITATION SAID, and not a word more: the grants were decided
		// once, by its issuer, so a redemption cannot ask for more.
		//
		// THE INVITATION IS NAMED AS THE AUTHORITY, so the domain holds the
		// enrolment to it in the snapshot the grants land from, not to the
		// node's own writer, which holds none of what an invitation confers.
		//
		// THE SECRET AND THE SEAT GO WITH IT, checked again where the grants
		// land: the link's own refusal (never a missing-seat error the invitee
		// cannot fix) if the chart no longer holds a human seat, 409 if
		// somebody was bound to it since.
		Grants:           held.Grants,
		Invitation:       held.ID,
		InvitationSecret: in.secret,
		Seat:             held.Seat,
		OpID:             opID, Reason: "accepted an invitation",
	})
	if err != nil {
		if errors.Is(err, iamdomain.ErrRefused) {
			// SPENT OR AGED OUT between the lookup above and the
			// record, or its seat retired from the chart since the
			// issue, which is the same answer the lookup gives: one
			// refusal for every way a link stops working.
			log.InfoContext(r.Context(), "api_invite_refused_at_the_record",
				"invitation", held.ID, "error", err)
			httpjson.Fail(w, http.StatusGone, httpjson.CodeInviteSpent)
			return iamdomain.Sighting{}, iamdomain.Redeemed{}, false
		}
		refuseEnrolment(w, r, "api_invite_enrol_failed", opID, held.ID, err)
		return iamdomain.Sighting{}, iamdomain.Redeemed{}, false
	}
	if !landed(enrolled.Result) {
		// NO SESSION ON AN ENROLMENT NOBODY CAN CONFIRM. The op id is the
		// invitation's own, so following the link again is answered from
		// the ledger if this one landed.
		unresolved(w, r, "api_invite_enrol_unresolved", enrolled.Result)
		return iamdomain.Sighting{}, iamdomain.Redeemed{}, false
	}
	log.InfoContext(r.Context(), "api_invite_redeemed",
		"invitation", held.ID, "person", person, "login", in.login,
		"through_issuer", in.issuer != "")
	return iamdomain.Sighting{
		ID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Login: in.login, Grants: held.Grants,
		Seat: held.Seat, Credentials: holds,
	}, enrolled, true
}

// redemptionOpID is the operation an invitation's redemption is published
// under: DERIVED from the invitation, so every attempt is the same operation
// and a retry after `unknown` whose first attempt landed is answered from the
// ledger, refused as the link already used, never enrolling a second person.
//
// AT THE INVITATION'S OWN INSTANT, which its id carries (a uuid7 minted at
// issue, [iamdomain.Blinder.InvitationID]), in the grammar the ledger vouches
// for a retry by: an id without an instant reads as minted at the epoch, so
// once the ledger swept anything every redemption answered `unknown` unpublished.
// The issue is at most the invitation window ago, well inside the month the
// ledger keeps an identity operation.
func redemptionOpID(invitation string) string {
	at, _ := statelog.OpMintedAt(invitation)
	return statelog.DeriveOpID(at, "invite-redeem", redemptionNamespace, invitation)
}

// redemptionNamespace keeps [redemptionOpID]'s ids apart from every other
// derivation. FIXED for the life of the format: a new one would make a
// redemption retried across the change a second operation.
const redemptionNamespace = "crewlet.authapi.invite-redeem"

// refuseEnrolment answers an enrolment the domain did not land: the one place
// deciding which failures are the caller's. Not one 503, which says "try
// again": a REFUSED login changes nothing on retry. What was TYPED is 400
// naming the rule, a name somebody holds is 409 (never saying whom, unlike the
// domain's refusal), only an unpublished or unapplied record is 503.
//
// AN ADDRESS SOMEBODY IS ENROLLED UNDER is the 410 every dead link gets, as is
// a seat the chart no longer holds as human, which [iamdomain.Writer.Redeem]
// answers [iamdomain.ErrRefused], never [iamdomain.ErrSeatRequired]: a 400
// would send the invitee looking for a field the form lacks. The invitation id
// goes to the log only; the op id derives from it one way.
func refuseEnrolment(w http.ResponseWriter, r *http.Request, event, opID,
	invitation string, err error) {
	var taken *iamdomain.ErrTaken
	switch {
	case errors.Is(err, iamdomain.ErrInvalidLogin),
		errors.Is(err, iamdomain.ErrNotFindable),
		errors.Is(err, iamdomain.ErrNotEnrollable),
		errors.Is(err, iamdomain.ErrInvalid):
		log.InfoContext(r.Context(), event, "refused", "invalid",
			"invitation", invitation, "error", err)
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody,
			map[string]string{"detail": iamdomain.Sentence(err)})
	case errors.As(err, &taken) && taken.Field == iamdomain.UniqueEmail:
		log.InfoContext(r.Context(), event, "refused", "address enrolled",
			"invitation", invitation)
		httpjson.Fail(w, http.StatusGone, httpjson.CodeInviteSpent)
	case errors.As(err, &taken):
		log.InfoContext(r.Context(), event, "refused", "taken",
			"invitation", invitation, "field", string(taken.Field))
		outcome, detail := outcomeLoginTaken, "That login is already taken. Choose another."
		switch taken.Field {
		case iamdomain.UniqueIssuer:
			outcome, detail = outcomeTaken, "That single sign-on account already belongs to someone "+
				"here. Sign in with it instead."
		case iamdomain.UniqueSeat:
			// NAMING NEITHER THE SEAT'S HOLDER NOR THE SEAT'S OTHER
			// NAMES, for the paragraph above's reason: what the caller
			// can act on is that the seat is gone, and the remedy is
			// whoever sent them.
			outcome, detail = outcomeSeatTaken, "Someone else already has this "+
				"invitation's seat. Ask whoever sent it for a new one."
		}
		failAs(w, outcome, http.StatusConflict, httpjson.CodeBadParams, detail)
	default:
		gestureFailed(w, r, event, opID, err, "invitation", invitation)
	}
}

// presentedInvitation resolves one invitation from the two halves of its link —
// the id a route's path names and the secret presented beside it — answering
// false once it has written the refusal.
//
// ONE REFUSAL FOR ABSENT, REDEEMED, EXPIRED AND A WRONG SECRET: the first three
// share a remedy (ask for a new link), and telling them apart would say "used"
// to somebody whose link aged out, while telling the fourth apart would say
// which ids exist. Counted only where the link did not prove itself
// ([Service.refuseInvitation]). NOT PADDED: the difference between an unissued
// id and a wrong secret is one indexed read and a SHA-256, and a real id's
// secret is 256 bits nobody walks.
func (s *Service) presentedInvitation(w http.ResponseWriter, r *http.Request,
	adm admission, id, secret string) (iamdomain.InvitationRow, bool) {

	return s.presented(w, r, adm, id, secret, iamdomain.InvitationRow.Spent)
}

// presentedToIssuer is [Service.presentedInvitation] for a link sent to the
// issuer, which an ENDED invitation passes too, for the issuer's expired page
// (ADR-0208); only a redeemed one is gone.
func (s *Service) presentedToIssuer(w http.ResponseWriter, r *http.Request,
	adm admission, id, secret string) (iamdomain.InvitationRow, bool) {

	return s.presented(w, r, adm, id, secret, func(held iamdomain.InvitationRow, _ fleettime.Clock) bool {
		return !held.RedeemedAt.IsZero()
	})
}

// presented resolves the link and refuses it where gone says it no longer
// works, answering false once it has written the refusal.
func (s *Service) presented(w http.ResponseWriter, r *http.Request, adm admission,
	id, secret string, gone func(iamdomain.InvitationRow, fleettime.Clock) bool) (
	iamdomain.InvitationRow, bool) {

	held, err := s.directory.InvitationByID(r.Context(), id)
	if err != nil {
		log.WarnContext(r.Context(), "api_invite_lookup_failed", "error", err)
		auth.UnavailableIdentity(w, err)
		return iamdomain.InvitationRow{}, false
	}
	switch {
	case (held.ID == "" || !held.Admits(secret) || gone(held, s.signer.Clock())) && !held.Vouched:
		s.unvouched(w, r, "invitation", id)
		return iamdomain.InvitationRow{}, false
	case held.ID == "" || !held.Admits(secret):
		s.refuseInvitation(w, r, adm, false)
		return iamdomain.InvitationRow{}, false
	case gone(held, s.signer.Clock()):
		s.refuseInvitation(w, r, adm, true)
		return iamdomain.InvitationRow{}, false
	}
	return held, true
}

// refuseInvitation is every 410 this surface answers before a redemption's
// record: an invitation nobody issued, one redeemed, one aged out — and one
// presented with a secret that is not its link's. ONE ANSWER for all of them,
// in the same bytes, for [Service.presentedInvitation]'s reason.
//
// A FAILED ATTEMPT ONLY WHERE THE LINK DID NOT PROVE ITSELF: an unissued id or
// a wrong secret is somebody walking for a credential, so it counts. A link
// that DID prove itself and no longer works is its holder, or a mail scanner
// re-fetching it; counted, the scanner's address would be a guesser in the
// failure count and on the curve, which behind one proxy address is the whole
// company. A caller without the link cannot see the difference.
func (s *Service) refuseInvitation(w http.ResponseWriter, r *http.Request,
	adm admission, proved bool) {

	if !proved {
		s.audit.Failed(r.Context(), authevents.Failure{
			Source: adm.source, Method: types.FailInvite,
		})
	}
	httpjson.Fail(w, http.StatusGone, httpjson.CodeInviteSpent)
}

// openSealed opens the invitation's address for this one answer.
//
// AS THE INVITATION'S and never a person's, because there is no person yet —
// see [iamdomain.Sealer.SealInvitation].
func (s *Service) openSealed(r *http.Request, held iamdomain.InvitationRow) (string, error) {
	if held.Sealed == "" {
		return "", nil
	}
	email, err := s.sealer.OpenInvitation(held.ID, held.Sealed)
	if err != nil {
		log.WarnContext(r.Context(), "api_invite_unseal_failed",
			"error", err, "invitation", held.ID)
		return "", err
	}
	return email, nil
}
