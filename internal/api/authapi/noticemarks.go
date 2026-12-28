package authapi

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A SIGN-IN STILL UNDER WAY WHEN THE ISSUER'S NOTICE COMES has no session a notice
// could end, so the notice also leaves a mark every node reads (package doc, "What
// a notice names").

// NoticeMarks is the fleet's memory of the issuer's notices ([coord.NoticeMarks]).
type NoticeMarks interface {
	MarkNotice(ctx context.Context, key string, at fleettime.Happened) error
	NoticeMark(ctx context.Context, key string) (fleettime.Happened, bool, error)
}

// noticeStampWait bounds the wait for a measure of the fleet's time a notice is
// stamped on ([fleettime.Clock.Happened]): a node has none only in its first beats
// or while the clock register can't be read, and an issuer waits for the answer.
const noticeStampWait = 2 * time.Second

// Bounds on the read of the marks once a session is recorded: long enough for the
// bucket to elect another leader (two to four seconds), since giving up closes the
// session just opened, and short enough for a person at a browser.
const (
	markReadBudget = 5 * time.Second
	markReadRetry  = 100 * time.Millisecond
)

// closeUnheldBudget bounds the close of a session whose sign-in is refused after it
// was recorded.
const closeUnheldBudget = 5 * time.Second

// issuerSessionMark and issuerSubjectMark are the two keys a notice marks: the
// blind of the issuer's session, and of the subject, whoever holds it here.
func issuerSessionMark(under string) string   { return "oidc-session|" + under }
func issuerSubjectMark(subject string) string { return "oidc-subject|" + subject }

// markNotice stamps and records that the issuer said key is over, by the instant
// by, or now where by is zero or still to come.
func (s *Service) markNotice(ctx context.Context, key string, by time.Time) error {
	bounded, cancel := context.WithTimeout(ctx, noticeStampWait)
	defer cancel()
	at, err := s.signer.Clock().HappenedBy(bounded, by)
	if err != nil {
		return err
	}
	return s.marks.MarkNotice(ctx, key, at)
}

// disabledBy is what a disable is marked by: ITS OWN `iat`, at the latest it may mean
// here, since one delivered again is taken for [oidc.EventLifetime], and a mark at the
// delivery would end what the person began after the account was enabled again. The
// latest takes BOTH CLOCKS' error: the issuer's ([oidc.Skew]) and the fleet's own
// ([objstore.AssumedClockSkew]), which one data node's machine decides alone. So a
// disable delivered within the hour is marked as it comes, as a logout is, and ends
// what is under way then too: that person signs in again.
func disabledBy(disable oidc.Disable) time.Time {
	return disable.IssuedAt.Add(oidc.Skew + objstore.AssumedClockSkew)
}

// begins is now as the beginning of a sign-in a notice is ordered against. ZERO
// WHERE THIS NODE HAS NO MEASURE of the fleet's time, which waits for none: such a
// sign-in can't be told from one before a notice, and opens nothing where a mark of
// its account stands ([errUndated]).
func (s *Service) begins(ctx context.Context) fleettime.Happened {
	at, err := s.signer.Clock().Pinned().Happened(ctx)
	if err != nil {
		return fleettime.Happened{}
	}
	return at
}

// startsNow is now as a session's sign-in, and whether no measure dated it
// ([session.Bearer.Undated]), on one reading.
func (s *Service) startsNow(ctx context.Context) (at fleettime.Started, undated bool) {
	c := s.signer.Clock().Pinned()
	_, err := c.Happened(ctx)
	return c.Started(), err != nil
}

// nameable is what of one sign-in a notice can name, empty for a sign-in none can:
// a person no issuer's account is linked to, who reads no mark at all.
type nameable struct {
	// subject and session are the blinds of the issuer's account and session.
	subject, session string

	// since reports whether the sign-in surely began after a notice, and undated is
	// a sign-in whose beginning this node could not measure ([Service.begins]).
	since   func(fleettime.Happened) bool
	undated bool
}

// nameable is what a notice can name of held's sign-in: the account it was proved by
// or that is linked to its person, and the issuer's session it is under.
//
// A REPLACEMENT BEGAN WHEN THE SESSION IT REPLACES DID: a notice that came since
// ends that session, and would never find its replacement.
func (how signIn) nameable(held iamdomain.Sighting) nameable {
	n := nameable{subject: cmp.Or(how.proof.Issuer, held.IssuerLink), session: how.issuerSession,
		since: how.began.SurelyAfter, undated: how.began.IsZero()}
	if how.replaces != "" {
		n.since, n.undated = how.signedIn.SurelyAfter, how.undated
	}
	return n
}

// nameable is what a notice can name of a flight the issuer answered for subject,
// under its session.
func (f flight) nameable(subject, session string) nameable {
	return nameable{subject: subject, session: session, since: f.Stamped.SurelyAfter,
		undated: f.Stamped.IsZero()}
}

// noticedOver reports whether a notice ended the sign-in n names: ANY notice of its
// issuer's session, which never comes back, and one of its subject that the sign-in
// did not surely begin after. An error opens nothing: a mark nobody could read, or
// one a sign-in with no measured beginning can't be told from ([errUndated]).
func (s *Service) noticedOver(ctx context.Context, n nameable) (bool, error) {
	if n.session != "" {
		if _, marked, err := s.marks.NoticeMark(ctx, issuerSessionMark(n.session)); err != nil || marked {
			return marked, err
		}
	}
	if n.subject == "" {
		return false, nil
	}
	at, marked, err := s.marks.NoticeMark(ctx, issuerSubjectMark(n.subject))
	if err != nil || !marked {
		return false, err
	}
	if n.undated {
		return false, errUndated
	}
	return !n.since(at), nil
}

// noticedOverSince is [Service.noticedOver] for a session already recorded, asked
// again for [markReadBudget] while the marks can't be read.
func (s *Service) noticedOverSince(ctx context.Context, n nameable) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, markReadBudget)
	defer cancel()
	for {
		over, err := s.noticedOver(ctx, n)
		if err == nil || errors.Is(err, errUndated) {
			return over, err
		}
		select {
		case <-ctx.Done():
			return false, err
		case <-time.After(markReadRetry):
		}
	}
}

// errNoticed is a sign-in the issuer's notice ended before it was through.
var errNoticed = errors.New("authapi: the issuer said the sign-in's account or session is over")

// errUndated is a sign-in no measure dated, where a notice of its account stands:
// nobody can say which came first, so the person is told to try again, or for a session
// already open to sign in again ([Service.answerNoticed]).
var errUndated = errors.New("authapi: no measure of the fleet's time dated the sign-in, " +
	"and a notice of its account stands")

// sparedByNotices answers a sign-in or a replacement that a notice ended, or that
// can't be told from one, and reports whether it may go on. Asked BEFORE anything is
// closed or recorded, so a person who is told to try again keeps what they have.
func (s *Service) sparedByNotices(w http.ResponseWriter, r *http.Request, held iamdomain.Sighting,
	how signIn) bool {

	over, err := s.noticedOver(r.Context(), how.nameable(held))
	return s.answerNoticed(w, r, how, over, err)
}

// recordedBeforeNotices is [Service.sparedByNotices] once the session is recorded,
// BEFORE ITS BEARER EXISTS: a notice marks before it reads which sessions to end, so
// one that missed this session in its list has left a mark this read sees. ASKED OF
// EVERY PROOF, a password's included. A session refused here is closed, and nobody
// ever held it.
func (s *Service) recordedBeforeNotices(w http.ResponseWriter, r *http.Request,
	held iamdomain.Sighting, how signIn, lineage uuid.UUID) bool {

	over, err := s.noticedOverSince(r.Context(), how.nameable(held))
	if err == nil && !over {
		return true
	}
	s.closeUnheld(r, held, how, lineage)
	return s.answerNoticed(w, r, how, over, err)
}

// answerNoticed writes the refusal a read of the marks calls for, if any.
func (s *Service) answerNoticed(w http.ResponseWriter, r *http.Request, how signIn, over bool,
	err error) bool {

	switch {
	case errors.Is(err, errUndated) && how.replaces != "":
		// FOR GOOD, as the session's start is its bearer's: trying again never
		// tells, and a new sign-in does. Counted against nobody.
		log.InfoContext(r.Context(), "api_step_up_session_undated", "replaces", how.replaces)
		httpjson.FailWith(w, http.StatusForbidden, httpjson.CodeForbidden,
			map[string]string{"detail": "This session can't be confirmed. Sign in again, then try once more."})
		return false
	case err != nil:
		log.WarnContext(r.Context(), "api_issuer_marks_unread", "error", err)
		marksUnread(w)
		return false
	case over:
		s.refuseProofOver(w, r, how, errNoticed)
		return false
	}
	return true
}

// marksUnread answers a sign-in that can't learn whether a notice ended it.
func marksUnread(w http.ResponseWriter) {
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(oidc.RetryFloor),
		httpjson.Detail{"detail": "This node can't finish the sign-in now. Try again."})
}

// closeUnheld closes a session recorded for a sign-in that is then refused, on a
// context the caller's leaving doesn't end. A close that fails leaves a session no
// browser holds a bearer of, in its person's list until its deadline. So one opened
// on another node is ended wherever it can be, this node included.
func (s *Service) closeUnheld(r *http.Request, held iamdomain.Sighting, how signIn, lineage uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), closeUnheldBudget)
	defer cancel()
	by := madeBy(held, lineage.String())
	var through Ender = s.behalf(by)
	if how.elsewhere {
		through = s.endsFor(by)
	}
	result, err := through.CloseSession(ctx,
		lineage.String(), held.ID, "the issuer ended the sign-in",
		statelog.StepOpID(lineage.String(), "close-noticed"))
	if errors.Is(err, iamdomain.ErrSessionEnded) || err == nil && landed(result) {
		return
	}
	log.ErrorContext(ctx, "api_issuer_unheld_session_open", "person", held.ID,
		"lineage", lineage.String(), "outcome", string(result.Outcome), "error", err)
}

// The marks are the coordination store's.
var _ NoticeMarks = coord.NoticeMarks(nil)
