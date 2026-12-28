// Package emailapi is what an administrator does about agents' email over HTTP: `PUT
// /email/stop` stops it for the whole company and `DELETE` of that address lifts the stop
// (coord.EmailStops), and `POST /email/erase` erases emails for good. Beside them `GET
// /email/messages/{id}/original` hands out one email as it came, to whoever may read it. How
// email stands and what it says are questions like any other (internal/api/queries).
//
// # The original is a download
//
// It is a stranger's file, and mostly HTML. So it is sent as bytes of no kind, as an attachment
// under a name of ours, and never as anything a browser would draw. Who may have it is decided
// on the agent whose email it is, by the very decision the question about that email makes.
// What it hands out is only whole at its end, so where the store breaks off the answer has no
// end either.
//
// # An erase says what it takes before it takes it
//
// Its body names one of six things: an address, one conversation, one email, everything older
// than a date, and while email is off what waits to go out, or everything. `dry_run=true` answers
// how many emails that is and whose, and `?confirm=` has to repeat the number, so a wrong date is
// seen and not learned of. The count is of every email there is by now, also one that this node
// hasn't heard of, and what comes after it stays. What an erase doesn't reach it says afterwards
// ([Stays]).
//
// EVERYTHING GOES ONLY WHILE EMAIL IS OFF, and off for sure: by the stop, the hold and the
// settings that the company has at this moment, not by a node's copy of them. While it is on, one
// whose writer was promised an answer would be gone without a word to them.
//
// FOR THAT REASON A DATE TAKES ONLY WHAT RESTS. How old an email is says nothing of who waits:
// after a stop of a week its writer still does, and so does the answer that was on its way. An
// address, a conversation and one email are named by somebody who means just these, so they go
// with whoever waits in them: whoever asks to be forgotten has a right to it, and what must not
// be kept may have come an hour ago. The check says first how many wait for an answer
// ([EraseCheck].Unanswered).
//
// NO ADDRESS LEAVES THE BODY it came in: none is in a path, a log line, a refusal or an audit
// record, which say what kind of erase it was and how many emails went.
//
// # A brake beside the switch
//
// The switch is `email.enabled` in the company's settings, and a change of them has to be
// written, activated and applied by every node. A stop is one record every node watches, so
// it is in force a moment later, also where somebody else writes the settings, and on a
// node that can't apply them. It wins over the switch until somebody lifts it, and lifting
// it turns nothing on. So a company whose email is off can be stopped too, and stays
// stopped when somebody turns the switch on.
//
// # Who decides
//
// A stop and its lift are `email.stop`, decided as a change of the settings is: an
// administrator's, at the step-up. No agent takes it, nor does Ask Crewlet with anybody's
// approval, since it holds back what Crewlet's own AI does. An erase is `email.erase`, decided
// as one of the chat's messages is, and an original `email.read`, as the question is.
//
// # The first stop stands
//
// A stop needs a reason, for whoever comes to lift it. Where one stands already, `PUT`
// changes nothing and answers the one that stands with `already`: what the caller wants is
// so, and asking again after a lost answer does no harm. One that was lifted before it could
// be read is `409 conflict`: nothing stands, and the caller asks again.
//
// # A lift names the stop it lifts
//
// `If-Match` carries the version of the stop that was read, from the status or from the
// answer to the `PUT`, and is required: `428 bad_if_match` without it, and `412
// version_moved` with the stop that stands where it is another one, so nobody lifts one
// they never saw. Where none stands it is `404 not_found`. THE STORE COMPARES, in the write
// itself: a stop read before it says nothing of the one that stands then.
//
// # A draining node takes a stop
//
// It writes one record and starts nothing, and in a company of one node there is no other
// to ask while the drain waits for the longest turn. A lift waits, as any other write does.
//
// # Every call is audited
//
// Each call that changes something, a refused one included, is one `operator_acted`:
// `email.stop`, `email.resume`, or `email.erase` with what it was to erase behind it. Its
// outcome is read off the answer. One the store didn't answer is `unknown`, since it may have
// landed. The reason of a stop is on the record while it stands, and in no event.
package emailapi

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
)

var log = logging.Get("api.email")

// The routes, by pattern.
const (
	StopRoute     = "PUT /email/stop"
	ResumeRoute   = "DELETE /email/stop"
	OriginalRoute = "GET /email/messages/{id}/original"
	EraseRoute    = "POST /email/erase"
)

// What the audit calls either gesture.
const (
	AuditStop   = "email.stop"
	AuditResume = "email.resume"
)

// What the audit calls an erase: [AuditErase] where nobody can say what it was to erase, and
// else with that behind it.
const (
	AuditErase        = "email.erase"
	AuditEraseAddress = AuditErase + ".address"
	AuditEraseThread  = AuditErase + ".thread"
	AuditEraseOne     = AuditErase + ".id"
	AuditEraseOlder   = AuditErase + ".older_than"
	AuditEraseWaiting = AuditErase + ".waiting"
	AuditEraseAll     = AuditErase + ".all"
)

// Store is where the stop is kept ([coord.EmailStops]).
type Store interface {
	EmailStop(ctx context.Context) (coord.EmailStop, bool, error)
	CreateEmailStop(ctx context.Context, s coord.EmailStop) (coord.EmailStop, bool, error)
	DeleteEmailStop(ctx context.Context, version uint64) (bool, error)
}

// Options wire the surface.
type Options struct {
	// Store is the fleet's record of the stop. Nil, on a node that holds no fleet store,
	// answers both routes unavailable.
	Store Store

	// Book is the book of the company's emails. Required.
	Book Book

	// Off says whether no node of the company has email at this moment, which an erase of
	// everything asks, and an error that nobody can tell ([engine.Engine.EmailIsOff]). Required.
	Off func(ctx context.Context) (bool, error)

	// Readable decides whether the caller may read an email, and answers it: the question's
	// own decision ([queries.Sources.ReadableEmail]). Failed answers an error of it as the
	// question does. Both are required.
	Readable func(ctx context.Context, id uuid.UUID) (email.Message, error)
	Failed   func(w http.ResponseWriter, r *http.Request, what string, err error)

	// Audit is where each call's `operator_acted` is published. Required, since a stop
	// that was lifted, and an email that was erased, leave no record anywhere else.
	Audit operator.AuditPublisher

	// Guard decides each route's policy; nil is the request context's principal with no org
	// chart, which decides the verb here.
	Guard authz.Guard

	// Clock is the fleet's time a route is decided on. Required.
	Clock fleettime.Clock

	// Now is the instant a stop is stamped with; nil is the wall clock.
	Now func() time.Time
}

// Service is the surface.
type Service struct {
	store    Store
	book     Book
	off      func(ctx context.Context) (bool, error)
	readable func(ctx context.Context, id uuid.UUID) (email.Message, error)
	failed   func(w http.ResponseWriter, r *http.Request, what string, err error)
	audit    operator.AuditPublisher
	guard    authz.Guard
	clock    fleettime.Clock
	now      func() time.Time
	// eraseFor is [eraseTime], but in a test.
	eraseFor time.Duration
}

// New builds the surface, refusing a missing dependency by name.
func New(opts Options) (*Service, error) {
	switch {
	case opts.Audit == nil:
		return nil, errors.New("emailapi: Options.Audit is required: every stop and every lift is audited")
	case opts.Clock.IsZero():
		return nil, errors.New("emailapi: Options.Clock is required: a route is decided on the fleet's time; " +
			"pass the engine's FleetTime()")
	case opts.Book == nil || opts.Off == nil || opts.Readable == nil || opts.Failed == nil:
		return nil, errors.New("emailapi: Options.Book, Off, Readable and Failed are required: they have the emails, and say " +
			"whether email is off and who may read one")
	}
	s := &Service{store: opts.Store, book: opts.Book, off: opts.Off, readable: opts.Readable, failed: opts.Failed,
		audit: opts.Audit, guard: opts.Guard, clock: opts.Clock, now: opts.Now, eraseFor: eraseTime}
	if s.guard == nil {
		s.guard = authz.ContextGuard(authz.NoChart{}, opts.Clock)
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// Routes registers the surface, every route through [authz.Router].
func (s *Service) Routes(mux authz.Mux) error {
	stop := authz.Policy{Action: authz.ActionEmailStop}
	return errors.Join(
		authz.NewRouter(mux, s.guard, s.clock).Refusing(s.refusedAudited(AuditStop)).
			Handle(StopRoute, stop, s.audited(AuditStop, s.serveStop)),
		authz.NewRouter(mux, s.guard, s.clock).Refusing(s.refusedAudited(AuditResume)).
			Handle(ResumeRoute, stop, s.audited(AuditResume, s.serveResume)),
		authz.NewRouter(mux, s.guard, s.clock).Refusing(s.refusedAudited(AuditErase)).
			Handle(EraseRoute, authz.Policy{Action: authz.ActionEmailErase}.Destroying().Checked(), s.audited(AuditErase, s.serveErase)),
		// ADMITTED ON THE CALLER'S OWN RECORD, which refuses any agent and Ask Crewlet before
		// anything is read, and decided on the agent whose email it is once that is.
		authz.NewRouter(mux, s.guard, s.clock).
			Handle(OriginalRoute, authz.Policy{Action: authz.ActionEmailRead, Object: authz.CallersOwnRecord}, http.HandlerFunc(s.serveOriginal)))
}

// StopAnswer is what a stop answers: the stop that stands, and whether it did before.
type StopAnswer struct {
	Stop    queries.EmailStop `json:"stop"`
	Already bool              `json:"already"`
}

// ResumeAnswer is what a lift answers: the stop as it was.
type ResumeAnswer struct {
	Lifted queries.EmailStop `json:"lifted"`
}

// maxStopBody bounds a stop's body: its reason at its longest, every character of it
// escaped, and the braces around it.
const maxStopBody = 8 << 10

// unavailableRetrySeconds is the wait a store that did not answer asks for: the
// coordination store's leader election, the likeliest reason.
var unavailableRetrySeconds = httpjson.RetrySeconds(statelog.ElectionRetryHint)

// call is what the audit has to know beside the answer.
type call struct {
	// unanswered is a write whose answer was lost, which may have landed.
	unanswered bool
	// verb is what the call turned out to be, where its route can be several things, and count
	// how many emails it erased.
	verb  string
	count int
	// asks is one that changes nothing, and is no act.
	asks bool
}

// serveStop stops the company's email, or answers the stop that stands.
func (s *Service) serveStop(w http.ResponseWriter, r *http.Request, c *call) {
	reason, ok := readReason(w, r)
	if !ok || !s.held(w) {
		return
	}
	ctx, by := r.Context(), auth.AttributionOf(r.Context())
	stop, created, err := s.store.CreateEmailStop(ctx, coord.EmailStop{By: by.Name, ByKind: by.Kind,
		OperatorID: by.OperatorID, Reason: reason, At: s.now()})
	if err != nil {
		c.unanswered = true
		s.unanswered(w, r, err, "so email may or may not be stopped now: ask again, which does no harm")
		return
	}
	if !created {
		var stands bool
		if stop, stands, err = s.store.EmailStop(ctx); err != nil {
			s.unanswered(w, r, err, "but somebody else's stop of email stood a moment ago")
			return
		}
		if !stands {
			httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeConflict, httpjson.Detail{
				"detail": "somebody else's stop of email was lifted at this very moment, so email isn't stopped: " +
					"ask again if it is to be"})
			return
		}
	}
	w.Header().Set("ETag", strconv.Quote(strconv.FormatUint(stop.Version, 10)))
	httpjson.Write(w, http.StatusOK, StopAnswer{Stop: queries.NewEmailStop(stop), Already: !created})
}

// serveResume lifts the stop If-Match names.
func (s *Service) serveResume(w http.ResponseWriter, r *http.Request, c *call) {
	version, ok := ifMatch(w, r)
	if !ok || !s.held(w) {
		return
	}
	ctx := r.Context()
	standing, found, err := s.store.EmailStop(ctx)
	switch {
	case err != nil:
		s.unanswered(w, r, err, "so nothing was changed: ask again")
		return
	case !found:
		httpjson.FailWithFields(w, http.StatusNotFound, httpjson.CodeNotFound, httpjson.Detail{
			"detail": "email isn't stopped, so there is nothing to lift; whether there is email is what the " +
				"company's settings say"})
		return
	}
	lifted, err := s.store.DeleteEmailStop(ctx, version)
	switch {
	case err != nil:
		c.unanswered = true
		s.unanswered(w, r, err, "so the stop may or may not be lifted now: look at the status before you ask again")
	case lifted:
		httpjson.Write(w, http.StatusOK, ResumeAnswer{Lifted: queries.NewEmailStop(standing)})
	case standing.Version != version:
		httpjson.FailWithFields(w, http.StatusPreconditionFailed, httpjson.CodeVersionMoved, httpjson.Detail{
			"detail": "somebody stopped email again since the stop you read, so nothing was lifted: read who and " +
				"why, and decide on that",
			"stop": queries.NewEmailStop(standing)})
	default:
		httpjson.FailWithFields(w, http.StatusNotFound, httpjson.CodeNotFound, httpjson.Detail{
			"detail": "somebody else lifted this stop a moment ago"})
	}
}

// readReason is the reason a stop's body gives, answering the refusal where it gives none.
func readReason(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw, err := httpjson.ReadBody(w, r, maxStopBody)
	if err != nil {
		httpjson.Refuse(w, err)
		return "", false
	}
	var body struct {
		Reason string `json:"reason"`
	}
	refuse := func(detail string) (string, bool) {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidBody, httpjson.Detail{"detail": detail})
		return "", false
	}
	if err := httpjson.DecodeStrict(raw, &body); err != nil {
		return refuse(`the body is {"reason": "why email is stopped"}, and nothing else`)
	}
	reason := strings.TrimSpace(body.Reason)
	switch {
	case reason == "":
		return refuse("say in `reason` why email is stopped: whoever finds it stopped has to know whether " +
			"it may go on")
	case utf8.RuneCountInString(reason) > coord.MaxEmailStopReasonRunes:
		return refuse("the reason is too long: at most " + strconv.Itoa(coord.MaxEmailStopReasonRunes) + " characters")
	}
	return reason, true
}

// ifMatch is the version If-Match carries, answering the refusal where it carries none.
func ifMatch(w http.ResponseWriter, r *http.Request) (uint64, bool) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	version, err := strconv.ParseUint(strings.Trim(raw, `"`), 10, 64)
	if raw == "" || err != nil || version == 0 {
		httpjson.FailWithFields(w, http.StatusPreconditionRequired, httpjson.CodeBadIfMatch, httpjson.Detail{
			"detail": "If-Match must carry the version of the stop to lift, which `GET /email/status` answers as " +
				"`stop.version` (\"7\"): the stop you read is lifted, not whichever stands by now"})
		return 0, false
	}
	return version, true
}

// held reports whether the node holds the store, answering the refusal where it does not.
func (s *Service) held(w http.ResponseWriter) bool {
	if s.store != nil {
		return true
	}
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, unavailableRetrySeconds, httpjson.Detail{
		"detail": "this node holds no coordination store, where the stop of email is kept: ask through another node"})
	return false
}

// unanswered answers a store that did not answer, with what that means.
func (s *Service) unanswered(w http.ResponseWriter, r *http.Request, err error, means string) {
	log.WarnContext(r.Context(), "email_stop_unanswered", "method", r.Method, "error", err.Error())
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, unavailableRetrySeconds, httpjson.Detail{
		"detail": "the coordination store did not answer, " + means})
}

// audited wraps a gesture's handler so its call is recorded, whatever became of it.
func (s *Service) audited(verb string, h func(http.ResponseWriter, *http.Request, *call)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var c call
		watched := operator.RecordAnswer(w)
		h(watched, r, &c)
		outcome, refusal := watched.Outcome()
		if c.unanswered && outcome == types.AuditFailed {
			outcome = types.AuditUnknown
		}
		if !c.asks {
			s.record(r, cmp.Or(c.verb, verb), outcome, refusal, c.count)
		}
	}
}

// refusedAudited renders a refusal the guard made before the handler ran, in the router's
// own envelope, and records it.
func (s *Service) refusedAudited(verb string) authz.Refusal {
	return func(w http.ResponseWriter, r *http.Request, p authz.Policy, d authz.Decision) {
		watched := operator.RecordAnswer(w)
		authz.EnvelopeRefusal(watched, r, p, d)
		if authz.IsCheck(r, p) {
			return // which asks and is no act, whoever may not ask
		}
		outcome, refusal := watched.Outcome()
		s.record(r, verb, outcome, refusal, 0)
	}
}

// record publishes one call's `operator_acted`, of which count emails were erased.
func (s *Service) record(r *http.Request, verb string, outcome types.AuditOutcome, refusal string, count int) {
	acted := operator.Acted(r.Context(), types.TransportWork, verb, "", outcome, "", refusal)
	acted.Count = count
	operator.Audit(r.Context(), s.audit, acted)
}
