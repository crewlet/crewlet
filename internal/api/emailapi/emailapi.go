// Package emailapi is the stop of agents' email over HTTP: `PUT /email/stop` stops it for
// the whole company, and `DELETE` of that address lifts the stop (coord.EmailStops). How
// email stands is a question like any other, `GET /email/status` (internal/api/queries).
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
// Both routes are `email.stop`, decided as a change of the settings is: an administrator's,
// at the step-up. No agent takes it, nor does Ask Crewlet with anybody's approval, since it
// holds back what Crewlet's own AI does.
//
// # The first stop stands
//
// A stop needs a reason, for whoever comes to lift it. Where one stands already, `PUT`
// changes nothing and answers the one that stands with `already`: what the caller wants is
// so, and asking again after a lost answer does no harm.
//
// # A lift names the stop it lifts
//
// `If-Match` carries the version of the stop that was read, from the status or from the
// answer to the `PUT`, and is required: `428 bad_if_match` without it, and `412
// version_moved` with the stop that stands where it is another one, so nobody lifts one
// they never saw. Where none stands it is `404 not_found`.
//
// # Every call is audited
//
// Each call, a refused one included, is one `operator_acted`: `email.stop` or
// `email.resume`, its outcome read off the answer. One the store didn't answer is
// `unknown`, since it may have landed. The reason is on the record while the stop stands,
// and in no event.
package emailapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
)

var log = logging.Get("api.email")

// The routes, by pattern.
const (
	StopRoute   = "PUT /email/stop"
	ResumeRoute = "DELETE /email/stop"
)

// What the audit calls either gesture.
const (
	AuditStop   = "email.stop"
	AuditResume = "email.resume"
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

	// Audit is where each call's `operator_acted` is published. Required, since a stop
	// that was lifted leaves no record anywhere else.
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
	store Store
	audit operator.AuditPublisher
	guard authz.Guard
	clock fleettime.Clock
	now   func() time.Time
}

// New builds the surface, refusing a missing dependency by name.
func New(opts Options) (*Service, error) {
	switch {
	case opts.Audit == nil:
		return nil, errors.New("emailapi: Options.Audit is required: every stop and every lift is audited")
	case opts.Clock.IsZero():
		return nil, errors.New("emailapi: Options.Clock is required: a route is decided on the fleet's time; " +
			"pass the engine's FleetTime()")
	}
	s := &Service{store: opts.Store, audit: opts.Audit, guard: opts.Guard, clock: opts.Clock, now: opts.Now}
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
			Handle(StopRoute, stop.WhenAbsent(authz.CreatesWhenAbsent()), s.audited(AuditStop, s.serveStop)),
		authz.NewRouter(mux, s.guard, s.clock).Refusing(s.refusedAudited(AuditResume)).
			Handle(ResumeRoute, stop, s.audited(AuditResume, s.serveResume)))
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

// call is what the audit has to know beside the answer: unanswered is a write whose answer
// was lost, which may have landed.
type call struct{ unanswered bool }

// serveStop stops the company's email, or answers the stop that stands.
func (s *Service) serveStop(w http.ResponseWriter, r *http.Request, c *call) {
	reason, ok := readReason(w, r)
	if !ok || !s.held(w) {
		return
	}
	ctx, by := r.Context(), auth.AttributionOf(r.Context())
	stop := coord.EmailStop{By: by.Name, ByKind: by.Kind, OperatorID: by.OperatorID, Reason: reason, At: s.now()}
	// TWICE AT MOST: a stop that stood and was lifted between the two reads as neither.
	for range 2 {
		written, created, err := s.store.CreateEmailStop(ctx, stop)
		if err != nil {
			c.unanswered = true
			s.unanswered(w, r, err, "so email may or may not be stopped now: ask again, which does no harm")
			return
		}
		if created {
			answer(w, http.StatusOK, written, StopAnswer{Stop: queries.NewEmailStop(written)})
			return
		}
		standing, found, err := s.store.EmailStop(ctx)
		if err != nil {
			s.unanswered(w, r, err, "but somebody else's stop of email stood a moment ago")
			return
		}
		if found {
			answer(w, http.StatusOK, standing, StopAnswer{Stop: queries.NewEmailStop(standing), Already: true})
			return
		}
	}
	httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeConflict, httpjson.Detail{
		"detail": "email was stopped and the stop lifted by others in this very moment, twice, so nothing was " +
			"changed: ask again if it is to be stopped"})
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
	case standing.Version != version:
		moved(w, standing)
		return
	}
	lifted, err := s.store.DeleteEmailStop(ctx, version)
	switch {
	case err != nil:
		c.unanswered = true
		s.unanswered(w, r, err, "so the stop may or may not be lifted now: look at the status before you ask again")
	case !lifted:
		// THE STORE'S COMPARE-AND-SET decides, never the read above: somebody lifted it
		// in between, and another stop may stand by now.
		if now, found, err := s.store.EmailStop(ctx); err == nil && found {
			moved(w, now)
			return
		}
		httpjson.FailWithFields(w, http.StatusNotFound, httpjson.CodeNotFound, httpjson.Detail{
			"detail": "somebody else lifted this stop a moment ago"})
	default:
		httpjson.Write(w, http.StatusOK, ResumeAnswer{Lifted: queries.NewEmailStop(standing)})
	}
}

// answer writes body under the version of stop.
func answer(w http.ResponseWriter, status int, stop coord.EmailStop, body any) {
	w.Header().Set("ETag", strconv.Quote(strconv.FormatUint(stop.Version, 10)))
	httpjson.Write(w, status, body)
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
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	refuse := func(detail string) (string, bool) {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidBody, httpjson.Detail{"detail": detail})
		return "", false
	}
	if err := decoder.Decode(&body); err != nil || decoder.More() {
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

// moved answers a lift that named another stop than the one that stands.
func moved(w http.ResponseWriter, standing coord.EmailStop) {
	httpjson.FailWithFields(w, http.StatusPreconditionFailed, httpjson.CodeVersionMoved, httpjson.Detail{
		"detail": "somebody stopped email again since the stop you read, so nothing was lifted: read who and why, " +
			"and decide on that",
		"stop": queries.NewEmailStop(standing)})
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
		s.record(r, verb, outcome, refusal)
	}
}

// refusedAudited renders a refusal the guard made before the handler ran, in the router's
// own envelope, and records it.
func (s *Service) refusedAudited(verb string) authz.Refusal {
	return func(w http.ResponseWriter, r *http.Request, p authz.Policy, d authz.Decision) {
		watched := operator.RecordAnswer(w)
		authz.EnvelopeRefusal(watched, r, p, d)
		outcome, refusal := watched.Outcome()
		s.record(r, verb, outcome, refusal)
	}
}

// record publishes one call's `operator_acted`.
func (s *Service) record(r *http.Request, verb string, outcome types.AuditOutcome, refusal string) {
	operator.Audit(r.Context(), s.audit,
		operator.Acted(r.Context(), types.TransportWork, verb, "", outcome, "", refusal))
}
