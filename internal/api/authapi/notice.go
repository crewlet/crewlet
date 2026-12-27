package authapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/authevents"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/statelog"
)

// IssuerChecks keeps a sign-in's refresh token under id, for who the issuer named when
// asked at `asked` ([issuercheck.File]).
type IssuerChecks interface {
	File(ctx context.Context, id uuid.UUID, who oidc.Identity, asked fleettime.Proved) error
}

// NoticeClaims is the fleet's create-if-absent memory a notice's `jti` is
// claimed in ([coord.Claims]), so a replay to any node is refused while the
// notice could still verify ([oidc.ReplayWindow]).
type NoticeClaims interface {
	Claim(ctx context.Context, key string, ttl time.Duration) (bool, error)
	Release(ctx context.Context, key string) error
}

// noticeSubject is the throttle's subject for an issuer's notice: it names
// nobody, so the curve is the source's alone, climbed only by a notice that
// is refused, never by one verified or still in flight ([Service.admitNotice]).
const noticeSubject = "issuer-notice"

// The error codes a push answers a refused Security Event Token with (RFC
// 8935 section 2.3).
const (
	setInvalidRequest  = "invalid_request"
	setInvalidKey      = "invalid_key"
	setInvalidIssuer   = "invalid_issuer"
	setInvalidAudience = "invalid_audience"
)

// IssuerEvent receives the issuer's pushed Security Event Token (RFC 8935):
// an OpenID RISC `account-disabled` event moves the revocation epoch of the
// person who holds the subject, which ends every session and machine token
// they hold here together and closes their live sockets (ADR-0185).
// Re-enabling the account at the issuer revives none of them.
//
// PUBLIC, with the token as its credential ([auth.Public]): the issuer calls
// it, not a browser. A notice that fails to verify climbs its source's curve
// and nothing else, so a stranger's forgeries are slowed without slowing the
// issuer's. A subject nobody here holds is accepted like any other, so the
// answer says nothing about who is a member.
func (s *Service) IssuerEvent(w http.ResponseWriter, r *http.Request) {
	if s.issuer == nil {
		noIssuer(w)
		return
	}
	raw, ticket, ok := s.admitNotice(w, r)
	if !ok {
		return
	}
	defer ticket.Release()
	disable, err := s.issuer.VerifyDisable(r.Context(), raw)
	if !s.noticeVerified(w, r, ticket, err, refuseEvent) {
		return
	}
	key, ok := s.claimNotice(w, r, ticket, disable.ID, refuseEvent)
	if !ok {
		return
	}
	if !s.revokeForIssuer(w, r, disable, key) {
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// IssuerLogout receives the issuer's back-channel logout token (OpenID Connect
// Back-Channel Logout 1.0), a form's `logout_token`: it ends the sessions
// opened under the issuer's session its `sid` names (the subject's alone,
// where it also names one), or else every session of its subject here, and
// closes their live sockets. Machine tokens are not sessions and keep working.
//
// PUBLIC and throttled as [Service.IssuerEvent] is, and answered as the
// specification asks: 200 once ended, a subject nobody holds included; 400
// for a token refused or replayed.
func (s *Service) IssuerLogout(w http.ResponseWriter, r *http.Request) {
	if s.issuer == nil {
		noIssuer(w)
		return
	}
	body, ticket, ok := s.admitNotice(w, r)
	if !ok {
		return
	}
	defer ticket.Release()
	form, err := url.ParseQuery(body)
	if err != nil || len(form["logout_token"]) != 1 {
		ticket.Fail()
		s.audit.Failed(r.Context(), s.noticeFailure(r))
		refuseLogout(w, "", "the body is not a form carrying one logout_token")
		return
	}
	logout, err := s.issuer.VerifyLogout(r.Context(), form.Get("logout_token"))
	if !s.noticeVerified(w, r, ticket, err, refuseLogout) {
		return
	}
	key, ok := s.claimNotice(w, r, ticket, logout.ID, refuseLogout)
	if !ok {
		return
	}
	if !s.signOutForIssuer(w, r, logout, key) {
		return
	}
	w.WriteHeader(http.StatusOK)
}

// signOutForIssuer ends every session a verified, claimed logout names, and
// reports whether it was taken. A logout this request cannot finish (a node
// behind the identity log, a store or write that failed) is finished by
// [Service.followLogout] after the 200: an issuer never delivers a logout
// again, so a 503 lost it. Only a surface that cannot follow it up answers 503,
// releasing the claim.
func (s *Service) signOutForIssuer(w http.ResponseWriter, r *http.Request, logout oidc.Logout,
	key string) bool {

	p := &pendingLogout{key: key, subject: logout.Subject, sid: logout.SessionID,
		closed: map[string]bool{}}
	err := s.advanceLogout(r.Context(), p)
	if err == nil {
		return true
	}
	if !s.followLogout(r, p, err) {
		s.releaseNotice(r.Context(), key)
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(oidc.RetryFloor),
			httpjson.Detail{"detail": "This node can't take the logout now. Send it again."})
		return false
	}
	return true
}

// pendingLogout is a taken logout's progress, which [Service.advanceLogout]
// moves on until every session it names is closed.
type pendingLogout struct {
	key, subject, sid string

	// person and under are who and which issuer session it names, once
	// resolved; nobody holds the subject where resolved and both are empty.
	resolved      bool
	person, under string

	// marked is whether the sign-ins still under way have their mark, which
	// stands for longer than a follow-up runs ([coord.NoticeMarkRetention]), so
	// one write covers every retry.
	marked bool

	// end is the identity log's end when the logout arrived, or the first
	// read after it where that one failed.
	atEnd bool
	end   uint64

	// closed are the sessions closed so far, and pending those listed and
	// not yet closed.
	closed  map[string]bool
	pending []string
}

// errBehind is a node whose rows do not hold the log's end at receipt yet.
var errBehind = errors.New("authapi: this node has not applied every sign-in the logout may name")

// advanceLogout takes a logout as far as it can and reports nil once every
// session it names is closed. Safe to call again where it failed.
func (s *Service) advanceLogout(ctx context.Context, p *pendingLogout) error {
	// THE MARK BEFORE THE END: a session recorded past the end this reads was
	// recorded after the mark, and reads it ([Service.recordedBeforeNotices]).
	if !p.marked {
		if err := s.markLogout(ctx, p); err != nil {
			return err
		}
		p.marked = true
	}
	// THE END AT RECEIPT bounds whose sessions it ends: read again later, a
	// person's sign-in since would be ended too.
	if !p.atEnd {
		end, err := s.directory.IdentityLogEnd(ctx)
		if err != nil {
			return err
		}
		p.end, p.atEnd = end, true
	}
	if !p.resolved {
		if err := s.resolveLogout(ctx, p); err != nil {
			return err
		}
	}
	if p.person == "" && p.under == "" {
		log.InfoContext(ctx, "api_issuer_logout_nobody")
		return nil
	}
	ending, vouched, err := s.directory.SessionsToSignOut(ctx, p.person, p.under, s.signer.Clock(), p.end)
	switch {
	case err != nil:
		return err
	case !vouched:
		return errBehind
	}
	p.pending = p.pending[:0]
	var failed error
	for _, ended := range ending {
		if p.closed[ended.Lineage] {
			continue
		}
		opID, result, err := s.closeForIssuer(ctx, ended)
		switch {
		case errors.Is(err, iamdomain.ErrSessionEnded):
			// ENDED SINCE IT WAS LISTED, by another logout naming it or a
			// sign-out, which announced it.
			p.closed[ended.Lineage] = true
			continue
		case err != nil:
			failed = fmt.Errorf("close %s under %s: %w", ended.Lineage, opID, err)
		case !landed(result):
			failed = fmt.Errorf("close %s under %s: outcome %s", ended.Lineage, opID, result.Outcome)
		default:
			p.closed[ended.Lineage] = true
			continue
		}
		p.pending = append(p.pending, ended.Lineage)
	}
	if failed != nil {
		return failed
	}
	log.InfoContext(ctx, "api_issuer_logout", "person", p.person, "sessions", len(p.closed))
	return nil
}

// markLogout leaves a logout's mark: of its session alone where it names one, or a
// `sid` that names one browser would end what the person began in another.
func (s *Service) markLogout(ctx context.Context, p *pendingLogout) error {
	if p.sid != "" {
		under, err := s.issuerSessionBlind(ctx, p.sid)
		if err != nil {
			return err
		}
		return s.markNotice(ctx, issuerSessionMark(under), time.Time{})
	}
	blind, err := s.issuerBlind(ctx, oidc.Identity{Issuer: s.issuer.Issuer(), Subject: p.subject})
	if err != nil {
		return err
	}
	return s.markNotice(ctx, issuerSubjectMark(blind), time.Time{})
}

// resolveLogout finds the person and the issuer session a logout names.
func (s *Service) resolveLogout(ctx context.Context, p *pendingLogout) error {
	var person string
	if p.subject != "" {
		blind, err := s.issuerBlind(ctx, oidc.Identity{Issuer: s.issuer.Issuer(), Subject: p.subject})
		if err != nil {
			return err
		}
		holder, vouched, err := s.directory.IssuerHolder(ctx, blind, p.end)
		switch {
		case err != nil:
			return err
		case !vouched:
			// WHOEVER THEY NAME: the link may have moved in what this node has
			// not applied.
			return errBehind
		case holder == "":
			p.resolved = true
			return nil
		}
		person = holder
	}
	under, err := s.issuerSessionBlind(ctx, p.sid)
	if err != nil {
		return err
	}
	p.person, p.under, p.resolved = person, under, true
	return nil
}

// closeForIssuer closes one session a logout ends and announces it once the
// close landed.
func (s *Service) closeForIssuer(ctx context.Context, ended iamdomain.SessionRecord) (
	string, statelog.Result, error) {

	opID := statelog.NewOpID(s.now(), "issuer-logout")
	result, err := s.writer.CloseSession(ctx, ended.Lineage, ended.PersonID,
		"signed out at the issuer", opID)
	if err == nil && landed(result) {
		s.audit.Emit(ctx, types.IAMSessionEnded{Person: ended.PersonID,
			Lineage: ended.Lineage, Reason: types.EndIssuerLogout})
	}
	return opID, result, err
}

// Bounds on finishing a logout after its 200. The hour ([coord.NoticeFollowUp])
// is the issuer re-check's period (ADR-0185), the net under a dropped logout;
// retries start fast, since a node is usually behind by a moment; and a burst
// past the cap is answered 503, each follow-up being a goroutine held for up to
// the hour.
const (
	logoutFollowUp     = coord.NoticeFollowUp
	logoutRetryFloor   = 250 * time.Millisecond
	logoutRetryCeiling = 5 * time.Second
	maxLogoutFollowUps = 256
)

// followLogout finishes a taken logout in the background, owned by the
// surface ([Service.Stop]), reporting false where it cannot: the surface is
// stopping or already holds [maxLogoutFollowUps].
func (s *Service) followLogout(r *http.Request, p *pendingLogout, cause error) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), logoutFollowUp)
	if !s.logouts.start(p.key, cancel) {
		cancel()
		// LOST: the issuer never delivers it again, so it is an error.
		log.ErrorContext(r.Context(), "api_issuer_logout_not_followed", "person", p.person,
			"sessions_open", p.pending, "error", cause)
		return false
	}
	log.InfoContext(ctx, "api_issuer_logout_following", "person", p.person, "error", cause)
	go func() {
		defer s.logouts.finish(p.key)
		s.finishLogout(ctx, p)
	}()
	return true
}

// finishLogout retries a logout until it is finished or ctx ends. A logout
// dropped (the hour, or the surface stopping) is logged as an error naming
// what it left open; the issuer re-check ends those sessions (ADR-0185).
func (s *Service) finishLogout(ctx context.Context, p *pendingLogout) {
	for wait := logoutRetryFloor; ; wait = min(2*wait, logoutRetryCeiling) {
		select {
		case <-ctx.Done():
			log.ErrorContext(ctx, "api_issuer_logout_dropped", "person", p.person,
				"sessions_open", p.pending, "resolved", p.resolved, "error", ctx.Err())
			return
		case <-time.After(wait):
		}
		err := s.advanceLogout(ctx, p)
		if err == nil {
			return
		}
		log.WarnContext(ctx, "api_issuer_logout_retrying", "person", p.person, "error", err)
	}
}

// admitNotice takes the source's curve and reads the notice, answering a
// refusal itself.
//
// ON REFUSALS ALONE ([credential.Throttle.AdmitRefusals]): the issuer sends
// notices in bursts from one address, and one in flight counted as a failure
// held or refused the rest of a burst it had sent in good faith. Checking a
// notice costs a signature, so a forger is slowed by its own refusals.
func (s *Service) admitNotice(w http.ResponseWriter, r *http.Request) (string, *credential.Ticket, bool) {
	ticket, err := s.throttle.AdmitRefusals(r.Context(),
		credential.Attempt{Source: s.sourceOf(r), Subject: noticeSubject})
	switch {
	case errors.Is(err, credential.ErrThrottled):
		httpjson.Throttled(w, credential.RetryAfter(err))
		return "", nil, false
	case err != nil:
		abandoned(w, r, err)
		return "", nil, false
	}
	// THE FORM'S NAME AND ESCAPES beside a token at its bound.
	body, err := httpjson.ReadBody(w, r, oidc.MaxNoticeBytes+maxNoticeEnvelope)
	if err != nil {
		ticket.Release()
		httpjson.Refuse(w, err)
		return "", nil, false
	}
	return string(body), ticket, true
}

// noticeVerified answers a notice the relying party refused or could not
// check, and reports whether it verified.
func (s *Service) noticeVerified(w http.ResponseWriter, r *http.Request, ticket *credential.Ticket,
	err error, refuse noticeRefusal) bool {

	var refused *oidc.Refusal
	switch {
	case err == nil:
		// SUCCEEDED ONLY ONCE CLAIMED ([Service.claimNotice]): a replayed
		// notice still verifies, and must not clear its source's curve.
		return true
	case errors.As(err, &refused):
		ticket.Fail()
		s.audit.Failed(r.Context(), s.noticeFailure(r))
		log.WarnContext(r.Context(), "api_issuer_notice_refused", "reason", string(refused.Reason))
		refuse(w, refused.Reason, refused.Error())
	default:
		issuerUnavailable(w, r, err)
	}
	return false
}

// claimNotice claims a verified notice's `jti` fleet-wide, answering a replay
// or a store it cannot reach itself: FAILS CLOSED, unlike a webhook's claim,
// since a notice taken twice is a replay the issuer's signature cannot tell
// from the first. The issuer delivers again on a 503.
func (s *Service) claimNotice(w http.ResponseWriter, r *http.Request, ticket *credential.Ticket,
	id string, refuse noticeRefusal) (string, bool) {

	sum := sha256.Sum256([]byte(s.issuer.Issuer() + "\x00" + id))
	key := "oidc-notice|" + hex.EncodeToString(sum[:])
	won, err := s.claims.Claim(r.Context(), key, oidc.ReplayWindow)
	switch {
	case err != nil:
		log.WarnContext(r.Context(), "api_issuer_notice_unclaimed", "error", err)
		noticeAgain(w)
		return "", false
	case !won:
		ticket.Fail()
		s.audit.Failed(r.Context(), s.noticeFailure(r))
		log.WarnContext(r.Context(), "api_issuer_notice_refused", "reason", "replayed")
		refuse(w, "", "oidc: the notice's jti was already received")
		return "", false
	}
	ticket.Succeed()
	return key, true
}

// revokeForIssuer moves the epoch of the person who holds the disabled
// subject, if anybody does, answering a failure itself and releasing the claim
// so the issuer's next delivery is taken. The node writes it: the engine
// decides to end what the person holds, on the issuer's word that it disabled
// them.
//
// ONCE PER NOTICE AND PERSON, under an operation derived from both ([noticeOp]): a
// delivery of it after its claim lapsed collapses onto the first's record in
// the identity log's ledger, so it never ends what the person opened since.
//
// GIVEN BACK WHERE THE ROWS DON'T VOUCH for who holds the subject: whoever they name
// is ended at once, and the next delivery finds the person a link moved to.
func (s *Service) revokeForIssuer(w http.ResponseWriter, r *http.Request, disable oidc.Disable,
	key string) bool {

	blind, err := s.issuerBlind(r.Context(), oidc.Identity{Issuer: s.issuer.Issuer(),
		Subject: disable.Subject})
	if err != nil {
		s.releaseNotice(r.Context(), key)
		abandoned(w, r, err)
		return false
	}
	// THE MARK BEFORE THE EPOCH, and whether or not anybody holds the subject yet:
	// a sign-in still under way reads it.
	if err = s.markNotice(r.Context(), issuerSubjectMark(blind), disabledBy(disable)); err != nil {
		log.WarnContext(r.Context(), "api_issuer_notice_unmarked", "error", err)
		s.releaseNotice(r.Context(), key)
		noticeAgain(w)
		return false
	}
	// THE LOG'S END AFTER THE MARK: a person linked past it signs in through the
	// link after the mark, and reads it.
	end, err := s.directory.IdentityLogEnd(r.Context())
	if err != nil {
		s.releaseNotice(r.Context(), key)
		abandoned(w, r, err)
		return false
	}
	person, vouched, err := s.directory.IssuerHolder(r.Context(), blind, end)
	switch {
	case err != nil:
		s.releaseNotice(r.Context(), key)
		abandoned(w, r, err)
		return false
	case person == "":
		if vouched {
			log.InfoContext(r.Context(), "api_issuer_disable_nobody")
		}
		return s.vouchedDisable(w, r, key, vouched)
	}
	opID := s.noticeOp(disable.IssuedAt, "issuer-disable", disable.ID, person)
	result, err := s.writer.Revoke(r.Context(), person, opID, "the issuer disabled their account")
	switch {
	case removed(err):
		log.InfoContext(r.Context(), "api_issuer_disable_person_removed", "person", person)
		return s.vouchedDisable(w, r, key, vouched)
	case err != nil:
		s.releaseNotice(r.Context(), key)
		writeFailed(w, r, "api_issuer_disable_failed", opID, err)
		return false
	case !landed(result):
		s.releaseNotice(r.Context(), key)
		unresolved(w, r, "api_issuer_disable_unresolved", result)
		return false
	}
	if !built(result) {
		// A LATE DELIVERY, collapsed onto the first's record: announced once.
		log.InfoContext(r.Context(), "api_issuer_disable_taken_before", "person", person)
		return s.vouchedDisable(w, r, key, vouched)
	}
	s.audit.Emit(r.Context(), types.IAMSessionEnded{Person: person, Reason: types.EndIssuerDisabled})
	log.InfoContext(r.Context(), "api_issuer_disabled", "person", person)
	return s.vouchedDisable(w, r, key, vouched)
}

// vouchedDisable reports a disable as taken once this node's rows vouched for whose
// it is, or gives it back, answering that itself.
func (s *Service) vouchedDisable(w http.ResponseWriter, r *http.Request, key string, vouched bool) bool {
	if vouched {
		return true
	}
	log.InfoContext(r.Context(), "api_issuer_disable_behind")
	s.releaseNotice(r.Context(), key)
	noticeAgain(w)
	return false
}

// noticeAgain answers a notice this node can't take now, so the issuer sends it
// again.
func noticeAgain(w http.ResponseWriter) {
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(oidc.RetryFloor),
		httpjson.Detail{"detail": "This node can't record the notice now. Send it again."})
}

// noticeOp is the operation a notice's effect is written under, the same on
// every delivery of it: named by verb, at the notice's `iat` less [oidc.Ahead]
// (an `iat` may run that far ahead of the fleet), over the issuer, the `jti` and
// about, whom or what the effect is on: one notice may have an effect on each.
func (s *Service) noticeOp(issuedAt time.Time, verb, id, about string) string {
	return statelog.DeriveOpID(issuedAt.Add(-oidc.Ahead), verb, s.issuer.Issuer(), id, about)
}

// releaseNotice drops a notice's claim once taking it failed, so the issuer's
// next delivery is taken: on a context the failure's cancellation leaves.
func (s *Service) releaseNotice(ctx context.Context, key string) {
	if err := s.claims.Release(context.WithoutCancel(ctx), key); err != nil {
		log.WarnContext(ctx, "api_issuer_notice_unreleased", "error", err)
	}
}

// noticeFailure is a refused notice, counted against its source as a failed
// attempt with the issuer's credential.
func (s *Service) noticeFailure(r *http.Request) authevents.Failure {
	return authevents.Failure{Source: s.sourceOf(r), Method: types.FailIssuer}
}

// maxNoticeEnvelope bounds what a body carries beside the token: a form's
// field name, and the few escapes a base64url token never needs.
const maxNoticeEnvelope = 1 << 10

// noticeRefusal answers a refused notice in its route's own shape, naming the
// relying party's reason where there is one.
type noticeRefusal func(w http.ResponseWriter, reason oidc.Reason, description string)

// refuseEvent answers a refused push in RFC 8935's shape: the code its reason
// maps to and a description naming the reason, never a value the token held.
func refuseEvent(w http.ResponseWriter, reason oidc.Reason, description string) {
	httpjson.Write(w, http.StatusBadRequest, map[string]string{
		"err": setCodeOf(reason), "description": description})
}

// refuseLogout answers a refused logout as Back-Channel Logout 1.0 section
// 2.8 does, with OAuth's error shape.
func refuseLogout(w http.ResponseWriter, _ oidc.Reason, description string) {
	httpjson.Write(w, http.StatusBadRequest, map[string]string{
		"error": "invalid_request", "error_description": description})
}

// setCodeOf is the push error code a refusal's reason answers: the empty
// reason, a replay or a body that is no token, is a request refused.
func setCodeOf(reason oidc.Reason) string {
	switch reason {
	case oidc.ReasonAlgorithm, oidc.ReasonUnknownKey, oidc.ReasonKeyType, oidc.ReasonSignature:
		return setInvalidKey
	case oidc.ReasonIssuer:
		return setInvalidIssuer
	case oidc.ReasonAudience:
		return setInvalidAudience
	}
	return setInvalidRequest
}
