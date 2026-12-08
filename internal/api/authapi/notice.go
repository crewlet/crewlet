package authapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam/authevents"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/statelog"
)

// NoticeClaims is the fleet's create-if-absent memory a notice's `jti` is
// claimed in ([coord.Claims]), so a replay to any node is refused while the
// notice could still verify ([oidc.ReplayWindow]).
type NoticeClaims interface {
	Claim(ctx context.Context, key string, ttl time.Duration, now time.Time) (bool, error)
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

// signOutForIssuer closes every session a verified logout names, answering a
// failure itself and releasing the claim so the issuer's next delivery is
// taken. The node writes each close, on the issuer's word.
func (s *Service) signOutForIssuer(w http.ResponseWriter, r *http.Request, logout oidc.Logout,
	key string) bool {

	var person, under string
	if logout.Subject != "" {
		blind, err := s.issuerBlind(r.Context(), oidc.Identity{Issuer: s.issuer.Issuer(),
			Subject: logout.Subject})
		var held iamdomain.Sighting
		if err == nil {
			held, err = s.directory.PersonByIssuer(r.Context(), blind)
		}
		switch {
		case err != nil:
			s.releaseNotice(r.Context(), key)
			abandoned(w, r, err)
			return false
		case held.ID == "":
			log.InfoContext(r.Context(), "api_issuer_logout_nobody")
			return true
		}
		person = held.ID
	}
	under, err := s.issuerSessionBlind(r.Context(), logout.SessionID)
	if err != nil {
		s.releaseNotice(r.Context(), key)
		abandoned(w, r, err)
		return false
	}
	ending, vouched, err := s.directory.SessionsToSignOut(r.Context(), person, under, s.now())
	switch {
	case err != nil:
		s.releaseNotice(r.Context(), key)
		abandoned(w, r, err)
		return false
	case !vouched:
		return s.followLogout(w, r, key, person, under)
	}
	for _, ended := range ending {
		opID, result, err := s.closeForIssuer(r.Context(), ended)
		switch {
		case err != nil:
			s.releaseNotice(r.Context(), key)
			writeFailed(w, r, "api_issuer_logout_failed", opID, err)
			return false
		case !landed(result):
			s.releaseNotice(r.Context(), key)
			unresolved(w, r, "api_issuer_logout_unresolved", result)
			return false
		}
	}
	log.InfoContext(r.Context(), "api_issuer_logout", "sessions", len(ending))
	return true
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

// Bounds on finishing a logout this node took while behind the identity log.
// The hour is the issuer re-check's period (ADR-0185), the net under a logout;
// the retries start fast, since a node is usually behind by a moment.
const (
	logoutFollowUp     = time.Hour
	logoutRetryFloor   = 250 * time.Millisecond
	logoutRetryCeiling = 5 * time.Second
)

// followLogout takes a verified logout this node cannot finish yet, since a
// session whose start it has not applied would outlive it, and finishes it in
// the background once the rows vouch for the log's end: a Back-Channel Logout
// issuer does not deliver again, so a 503 lost it. Owned by the surface
// ([Service.Stop]); a surface stopping answers 503 and keeps no claim.
func (s *Service) followLogout(w http.ResponseWriter, r *http.Request, key, person, under string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), logoutFollowUp)
	if !s.logouts.start(key, cancel) {
		cancel()
		s.releaseNotice(r.Context(), key)
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(oidc.RetryFloor),
			httpjson.Detail{"detail": "This node is stopping. Send the logout again."})
		return false
	}
	log.InfoContext(ctx, "api_issuer_logout_following", "reason", "this node is behind the identity log")
	go func() {
		defer s.logouts.finish(key)
		s.finishLogout(ctx, person, under)
	}()
	return true
}

// finishLogout closes what a logout names once this node's rows vouch for the
// identity log's end, retrying until they do or ctx ends.
func (s *Service) finishLogout(ctx context.Context, person, under string) {
	for wait := logoutRetryFloor; ; wait = min(2*wait, logoutRetryCeiling) {
		select {
		case <-ctx.Done():
			log.WarnContext(ctx, "api_issuer_logout_unfinished", "error", ctx.Err())
			return
		case <-time.After(wait):
		}
		ending, vouched, err := s.directory.SessionsToSignOut(ctx, person, under, s.now())
		if err != nil || !vouched {
			continue
		}
		done := true
		for _, ended := range ending {
			opID, result, err := s.closeForIssuer(ctx, ended)
			if err != nil || !landed(result) {
				log.WarnContext(ctx, "api_issuer_logout_retrying", "op", opID, "error", err)
				done = false
			}
		}
		if done {
			log.InfoContext(ctx, "api_issuer_logout", "sessions", len(ending))
			return
		}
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
	won, err := s.claims.Claim(r.Context(), key, oidc.ReplayWindow, s.now())
	switch {
	case err != nil:
		log.WarnContext(r.Context(), "api_issuer_notice_unclaimed", "error", err)
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(oidc.RetryFloor),
			httpjson.Detail{"detail": "This node can't record the notice now. Send it again."})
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
// ONCE PER NOTICE, under an operation derived from it ([noticeOp]): a
// delivery of it after its claim lapsed collapses onto the first's record in
// the identity log's ledger, so it never ends what the person opened since.
func (s *Service) revokeForIssuer(w http.ResponseWriter, r *http.Request, disable oidc.Disable,
	key string) bool {

	blind, err := s.issuerBlind(r.Context(), oidc.Identity{Issuer: s.issuer.Issuer(),
		Subject: disable.Subject})
	if err != nil {
		s.releaseNotice(r.Context(), key)
		abandoned(w, r, err)
		return false
	}
	held, err := s.directory.PersonByIssuer(r.Context(), blind)
	switch {
	case err != nil:
		s.releaseNotice(r.Context(), key)
		abandoned(w, r, err)
		return false
	case held.ID == "":
		log.InfoContext(r.Context(), "api_issuer_disable_nobody")
		return true
	}
	opID := s.noticeOp(disable.IssuedAt, "issuer-disable", disable.ID)
	result, err := s.writer.Revoke(r.Context(), held.ID, opID, "the issuer disabled their account")
	switch {
	case removed(err):
		log.InfoContext(r.Context(), "api_issuer_disable_person_removed", "person", held.ID)
		return true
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
		log.InfoContext(r.Context(), "api_issuer_disable_taken_before", "person", held.ID)
		return true
	}
	s.audit.Emit(r.Context(), types.IAMSessionEnded{Person: held.ID, Reason: types.EndIssuerDisabled})
	log.InfoContext(r.Context(), "api_issuer_disabled", "person", held.ID)
	return true
}

// noticeOp is the operation a notice's effect is written under, the same on
// every delivery of it: named by verb, at the notice's `iat` less [oidc.Skew]
// (an `iat` may run that far ahead of this node), over the issuer and `jti`.
func (s *Service) noticeOp(issuedAt time.Time, verb, id string) string {
	return statelog.DeriveOpID(issuedAt.Add(-oidc.Skew), verb, s.issuer.Issuer(), id)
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
