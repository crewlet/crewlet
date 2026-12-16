package browserapi

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// The control's routes (the package doc's "Taking a seat's browser").
const (
	controlRoute = "PUT /executors/{turn_id}/browser/control"
	releaseRoute = "DELETE /executors/{turn_id}/browser/control"
)

// MaxControlBodyBytes bounds a take's or a renewal's body: two ids and an
// epoch, under 150 bytes, so 1 KiB refuses nothing a caller sends.
const MaxControlBodyBytes = 1 << 10

// controlRetry is the wait a take, a hand-back or a batch names when it is
// answered 503 before the seat's holder can carry it out or say whether the
// box can hold (a box not yet checked in, a holder that did not answer or
// reads no batch): coord.HolderRetryCeiling, the pace a caller waiting on a
// seat's holder reads again at. A store that could not be read names the
// refusal's own wait (stream.UnavailableOf), and a seal that does not open
// names none ([Service.seatOf]).
const controlRetry = coord.HolderRetryCeiling

// retakeRetry is the wait a take's 503 names where the tenure it took or kept
// ended before any ask of the take marked it, let go by another ask of the same
// take or ended otherwise: asked again, the take is answered afresh at once, as
// any take of a browser it does not hold is, so the shortest wait a Retry-After
// names.
const retakeRetry = time.Second

// seatCacheTurns bounds the turns whose seats a node keeps for renewals: far
// past the browsers its people control at once, a few each. A turn past it is
// read again from its record at its next renewal, so it bounds memory (about
// 200 KB of anchors), never what is decided.
const seatCacheTurns = 1024

// Controls is a node's hand on who controls each seat's browser: the
// coordination store's control class (coord.BrowserControls), which a take, its
// answer, a renewal and an end are written to, and the seat a run's record
// names, opened under the record's seal (builtin.RunSeat), which a take and
// every renewal are decided on, with the report of why it names none, which
// only a gesture refused on it makes: whether a person may take the browser is
// also asked at every read.
type Controls interface {
	TakeBrowserControl(ctx context.Context, t coord.BrowserControlTake, ttl time.Duration) (coord.BrowserControl,
		coord.BrowserControlTaken, error)
	AnswerBrowserControl(ctx context.Context, launch uuid.UUID, owner coord.BrowserControlOwner, epoch int64,
		ttl time.Duration) (coord.BrowserControl, bool, error)
	WithdrawBrowserControl(ctx context.Context, launch uuid.UUID, owner coord.BrowserControlOwner,
		epoch int64) (coord.BrowserControl, bool, error)
	RenewBrowserControl(ctx context.Context, launch uuid.UUID, owner coord.BrowserControlOwner, epoch int64,
		ttl time.Duration) (coord.BrowserControl, bool, error)
	EndBrowserControl(ctx context.Context, launch uuid.UUID, owner coord.BrowserControlOwner, epoch int64,
		by coord.BrowserControlEnd) (coord.BrowserControl, bool, error)
	BrowserControl(ctx context.Context, launch uuid.UUID) (coord.BrowserControl, bool, error)
	RunSeat(run sandbox.PendingRun) (seat builtin.RunSeat, report func())
}

// Runs reads a run's record, whose sealed anchor names its seat.
type Runs interface {
	Get(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error)
}

// Views reads a seat's browser's state as its holder tells it
// (screen.Reader.View), which says whether it can be held, and is told of each
// change to a browser's control a gesture here stored, just before the gesture
// is answered (screen.Reader.Forget), so the node's next read of it asks the
// holder afresh.
type Views interface {
	View(ctx context.Context, q screen.ViewQuery) (screen.Status, error)
	Forget(launch uuid.UUID)
}

// controlBody is a take's body, or with the tenure's epoch a renewal's: zero
// names no tenure, since an epoch starts at 1.
type controlBody struct {
	LaunchID uuid.UUID `json:"launch_id"`
	Take     uuid.UUID `json:"take"`
	Epoch    int64     `json:"epoch"`
}

// taken is a take's answer: the tenure's epoch, its phase until the box holds
// the agent off, and the figures its caller counts on its own clock.
type taken struct {
	Epoch        int64         `json:"epoch"`
	Phase        control.Phase `json:"phase"`
	TTLMS        int64         `json:"ttl_ms"`
	RenewEveryMS int64         `json:"renew_every_ms"`
	ArmLimitMS   int64         `json:"arm_limit_ms"`
	IdleLimitMS  int64         `json:"idle_limit_ms"`
	IdleWarnMS   int64         `json:"idle_warn_ms"`
}

// serveControl is a take, or naming the tenure's epoch a renewal, by a person
// signed in through their own session: the router admitted them on their own
// record, and the gesture decides the verb on the run's seat.
func (s *Service) serveControl(w http.ResponseWriter, r *http.Request) {
	p, ok := signedInPerson(w, r)
	if !ok {
		return
	}
	turn, ok := turnOf(w, r)
	if !ok {
		return
	}
	var body controlBody
	if !readControlBody(w, r, &body) {
		return
	}
	owner := coord.BrowserControlOwner{Person: p.ID, Credential: p.Via, Take: body.Take}
	if body.Epoch == 0 {
		s.take(w, r, p, turn, body.LaunchID, owner)
		return
	}
	s.renew(w, r, p, turn, body.LaunchID, owner, body.Epoch)
}

// take is the package doc's take, in its order: on a node draining for a
// shutdown, the store's record of the caller's own take, which alone is served
// there ("The drain"); its admission ([Service.admit]), the holder's view, then
// the store.
func (s *Service) take(w http.ResponseWriter, r *http.Request, p iam.Principal, turn, launch uuid.UUID,
	owner coord.BrowserControlOwner) {

	own, ok := s.drainingTake(w, r, turn, launch, owner)
	if !ok {
		return
	}
	ctx := r.Context()
	a, refuse := s.admit(ctx, p, turn.String(), launch, authz.DecidedAt(ctx, s.o.Clock),
		func(ctx context.Context) (sandbox.PendingRun, bool, error) { return s.o.Runs.Get(ctx, turn.String()) })
	if refuse != nil {
		refuse(w, r)
		return
	}
	s.seats.put(turn.String(), a.seat)
	view, err := s.o.Views.View(ctx, screen.ViewQuery{Run: a.run, Found: true, TurnID: turn.String(),
		LaunchID: launch, Viewer: p.ID})
	if err != nil {
		unavailable(ctx, w, "executor_browser_control_unviewed", err, turn.String(), launch)
		return
	}
	if refuseUntakable(w, view) {
		return
	}
	agent, _ := uuid.Parse(a.seat.Agent)
	t := coord.BrowserControlTake{Launch: launch, Turn: turn, Seat: agent, Owner: owner,
		Holder: coord.BrowserControlHolder{Seat: p.Seat}}
	if err = t.Validate(); err != nil {
		log.ErrorContext(ctx, "executor_browser_control_failed", "error", err.Error())
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return
	}
	c, outcome, err := s.takeOrKeep(ctx, t, own)
	g := gesture{turn: turn, launch: launch, agent: agent, handle: a.handle}
	_, over := c.AnsweredEnd(owner)
	switch {
	case err != nil:
		s.untaken(ctx, w, g, owner, err)
	case own != nil && outcome == "":
		// ITS HOLD ENDED UNANSWERED SINCE THE DRAIN READ IT, and no later
		// hold of the take's lives: the take is answered afresh, as a new
		// one, which a draining node refuses.
		s.o.Drain.Refuse(w, r)
	case outcome == coord.ControlHeld && c.Current != nil:
		httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeBrowserHeld, httpjson.Detail{
			"holder": c.Current.Holder.Seat, "since": c.Current.TakenAt.UTC(),
			"you": c.Current.Owner.Person == p.ID})
	case outcome == coord.ControlEnded && over:
		s.over(ctx, w, g, owner, c)
	case (outcome == coord.ControlTaken || outcome == coord.ControlKept) && c.Current != nil:
		g.epoch = c.Current.Epoch
		s.answerTake(ctx, w, g, owner, *c.Current, outcome == coord.ControlTaken)
	default:
		log.ErrorContext(ctx, "executor_browser_control_failed", "outcome", string(outcome))
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
	}
}

// answerTake answers a take the store answered with held, its tenure, fresh
// where the take began it: RECORDED, a kept take again under the one identity
// its tenure fixes, then MARKED ANSWERED in the store, and only then 202 (the
// package doc's "Taking a seat's browser"). One whose record or mark fails is
// let go unless the store holds it marked ([Service.settleTake]); one whose
// tenure ended before its mark records how it ended and is 409 control_not_held
// naming it where another ask of the take marked it, the gesture over, and
// otherwise 503, the take asked again answered afresh.
func (s *Service) answerTake(ctx context.Context, w http.ResponseWriter, g gesture,
	owner coord.BrowserControlOwner, held coord.BrowserControlTenure, fresh bool) {

	if err := s.record(ctx, g, types.ControlPhaseTaken, held.TakenAt); err != nil {
		ctx = context.WithoutCancel(ctx)
		left, ended := s.withdraw(ctx, g, owner)
		s.recordLetGo(ctx, g, left, owner, held.TakenAt, false)
		s.settleTake(ctx, w, g, owner, left, fresh || ended, "executor_browser_control_unrecorded", err)
		return
	}
	if !held.Answered {
		c, marked, err := s.o.Controls.AnswerBrowserControl(ctx, g.launch, owner, g.epoch, coord.BrowserControlTTL)
		switch {
		case err != nil:
			ctx = context.WithoutCancel(ctx)
			left, ended := s.withdraw(ctx, g, owner)
			s.recordEnd(ctx, g, left, owner)
			s.settleTake(ctx, w, g, owner, left, fresh || ended, "executor_browser_control_unanswered", err)
			return
		case !marked:
			s.recordEnd(ctx, g, c, owner)
			s.tell(g.launch, fresh)
			if end, over := c.AnsweredEnd(owner); over {
				notHeld(w, end.EndedBy)
				return
			}
			log.InfoContext(ctx, "executor_browser_control_let_go_meanwhile", "turn_id", g.turn.String(),
				"launch_id", g.launch.String(), "epoch", g.epoch, "ended_by", string(tenureEnd(c, owner, g.epoch)),
				"detail", "the tenure this ask took or kept ended before it could be answered, let go by "+
					"another ask of the take or otherwise; asked again, the take is answered afresh")
			httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(retakeRetry))
			return
		}
	}
	s.tell(g.launch, fresh)
	answerTaken(w, g.epoch)
}

// settleTake answers an ask of a take that failed for err once the store may
// hold its tenure, from left, the record as the ask left it: 202 where left
// holds the take's tenure marked answered ([heldAnswered]), by another ask's
// mark or by this one's whose answer was lost, since whichever ask marked it
// recorded it first and no withdrawal ends it; 409 control_not_held where it
// carries that tenure ended since, the gesture over, as the take asked again
// would find it; and 503 for err otherwise. changed tells the views
// ([Service.tell]).
func (s *Service) settleTake(ctx context.Context, w http.ResponseWriter, g gesture,
	owner coord.BrowserControlOwner, left coord.BrowserControl, changed bool, event string, err error) {

	s.tell(g.launch, changed)
	end, over := left.AnsweredEnd(owner)
	switch {
	case heldAnswered(left, owner, g.epoch):
		stream.LogUnavailable(ctx, log, event, err, "turn_id", g.turn.String(), "launch_id", g.launch.String())
		answerTaken(w, g.epoch)
	case over:
		stream.LogUnavailable(ctx, log, event, err, "turn_id", g.turn.String(), "launch_id", g.launch.String())
		notHeld(w, end.EndedBy)
	default:
		unavailable(ctx, w, event, err, g.turn.String(), g.launch)
	}
}

// over answers an ask of a take whose gesture is over, c carrying an answered
// end of owner's (coord.BrowserControl.AnsweredEnd): 409 control_not_held
// naming how that hold ended, as a renewal of it is answered, the end
// recorded where a gesture of theirs made it, as a renewal's read records it.
// The ask stored nothing, so it tells the views nothing.
func (s *Service) over(ctx context.Context, w http.ResponseWriter, g gesture, owner coord.BrowserControlOwner,
	c coord.BrowserControl) {

	end, _ := c.AnsweredEnd(owner)
	g.epoch = end.Epoch
	s.recordEndOf(ctx, g, end)
	notHeld(w, end.EndedBy)
}

// heldAnswered reports whether c holds owner's tenure at epoch live and marked
// answered: the hold a take of theirs is answered 202 for.
func heldAnswered(c coord.BrowserControl, owner coord.BrowserControlOwner, epoch int64) bool {
	t, live := c.Held()
	return live && t.Owner == owner && t.Epoch == epoch && t.Answered
}

// answerTaken is a take's 202 at epoch.
func answerTaken(w http.ResponseWriter, epoch int64) {
	httpjson.Write(w, http.StatusAccepted, taken{Epoch: epoch, Phase: control.PhaseTaking,
		TTLMS: coord.BrowserControlTTL.Milliseconds(), RenewEveryMS: coord.BrowserControlRenewEvery.Milliseconds(),
		ArmLimitMS: browser.ArmLimit.Milliseconds(), IdleLimitMS: browser.IdleLimit.Milliseconds(),
		IdleWarnMS: browser.IdleWarn.Milliseconds()})
}

// drainingTake is a take's question to the node's drain ("The drain"): nil on a
// node that is not draining, where the store's take answers it; on one that
// is, the store's record carrying the caller's own take of the path's run, its
// hold live, or marked answered and since ended, which the take is served on
// as anywhere. It answers the request itself otherwise, nothing else read and
// nothing written: the drain's refusal, since the take would begin a hold, or
// 503 where the store could not be read.
func (s *Service) drainingTake(w http.ResponseWriter, r *http.Request, turn, launch uuid.UUID,
	owner coord.BrowserControlOwner) (*coord.BrowserControl, bool) {

	if !s.o.Drain.Draining() {
		return nil, true
	}
	ctx := r.Context()
	c, found, err := s.o.Controls.BrowserControl(ctx, launch)
	if err != nil {
		unavailable(ctx, w, "executor_browser_control_unread", err, turn.String(), launch)
		return nil, false
	}
	held, live := c.Held()
	_, over := c.AnsweredEnd(owner)
	if found && c.Turn == turn && (live && held.Owner == owner || over) {
		return &c, true
	}
	s.o.Drain.Refuse(w, r)
	return nil, false
}

// takeOrKeep is a take's write to the store: its take, or, where own carries
// the caller's take on a draining node, never one, since the store's take of a
// hold that ends unanswered meanwhile begins another. The caller's live hold
// is renewed at its epoch and kept where the renewal holds it; a refused
// renewal's record holding a live hold of theirs at a later epoch, which
// another ask of the take began meanwhile, has that one renewed in turn, as
// the store's take would keep it. Each round renews a later epoch than the
// last, so the rounds end. A record holding no live hold of theirs is
// answered as that take would answer it: ended where it carries the take's
// answered end, else with no outcome, the take answered afresh, as a new one.
func (s *Service) takeOrKeep(ctx context.Context, t coord.BrowserControlTake, own *coord.BrowserControl) (
	coord.BrowserControl, coord.BrowserControlTaken, error) {

	if own == nil {
		return s.o.Controls.TakeBrowserControl(ctx, t, coord.BrowserControlTTL)
	}
	c, refused := *own, int64(0)
	for held, live := c.Held(); live && held.Owner == t.Owner && held.Epoch > refused; held, live = c.Held() {
		renewal, renewed, err := s.o.Controls.RenewBrowserControl(ctx, t.Launch, t.Owner, held.Epoch,
			coord.BrowserControlTTL)
		switch {
		case err != nil:
			return renewal, "", err
		case renewed:
			return renewal, coord.ControlKept, nil
		}
		c, refused = renewal, held.Epoch
	}
	if _, over := c.AnsweredEnd(t.Owner); over {
		return c, coord.ControlEnded, nil
	}
	return c, "", nil
}

// renew is the package doc's renewal: the caller's own live tenure of the
// path's run, the verb decided again on the run's seat ([Service.ownTenure]),
// then the store.
func (s *Service) renew(w http.ResponseWriter, r *http.Request, p iam.Principal, turn, launch uuid.UUID,
	owner coord.BrowserControlOwner, epoch int64) {

	if _, ok := s.ownTenure(w, r, p, gesture{turn: turn, launch: launch, epoch: epoch}, owner); !ok {
		return
	}
	ctx := r.Context()
	c, renewed, err := s.o.Controls.RenewBrowserControl(ctx, launch, owner, epoch, coord.BrowserControlTTL)
	switch {
	case err != nil:
		unavailable(ctx, w, "executor_browser_control_unrenewed", err, turn.String(), launch)
	case !renewed:
		notHeld(w, tenureEnd(c, owner, epoch))
	default:
		httpjson.Write(w, http.StatusOK, map[string]int64{"epoch": epoch})
	}
}

// ownTenure holds a renewal and a hand-back by p to the caller's own live
// tenure of the path's run, g's, the verb decided again on the run's seat
// ([Service.seatDecided]), answering the request itself otherwise: 409
// control_not_held naming how the tenure ended, recorded where a gesture of
// theirs ended it; 503 where the store could not be read; and seatDecided's
// answers. g as decided otherwise.
func (s *Service) ownTenure(w http.ResponseWriter, r *http.Request, p iam.Principal, g gesture,
	owner coord.BrowserControlOwner) (gesture, bool) {

	ctx := r.Context()
	c, found, err := s.o.Controls.BrowserControl(ctx, g.launch)
	switch {
	case err != nil:
		unavailable(ctx, w, "executor_browser_control_unread", err, g.turn.String(), g.launch)
		return g, false
	case !found || c.Turn != g.turn:
		notHeld(w, "")
		return g, false
	}
	g.agent = c.Seat
	if held, live := c.Held(); !live || held.Epoch != g.epoch || held.Owner != owner {
		g.handle = s.handleOf(c)
		s.recordEnd(ctx, g, c, owner)
		notHeld(w, tenureEnd(c, owner, g.epoch))
		return g, false
	}
	return s.seatDecided(w, r, p, g, owner)
}

// seatDecided decides the verb again for p on the seat of g's run, a gesture
// under the caller's tenure, on the one reading of the fleet's time the route
// pinned, as a take's admission is: the seat as this node keeps it for the
// run's turn, else read from the run's record. It answers the request itself
// otherwise: 503 where the record or the verb could not be read or decided,
// or the record's seal names no seat ([Service.seatOf], which alone reports
// why); 409 not_running where the record is gone; and the verb's refusal,
// ending the tenure `revoked`, the one change it stores, told to the views.
// The seat is kept, never the decision. g as decided otherwise, its seat and
// handle the anchor's.
func (s *Service) seatDecided(w http.ResponseWriter, r *http.Request, p iam.Principal, g gesture,
	owner coord.BrowserControlOwner) (gesture, bool) {

	ctx := r.Context()
	seat, cached := s.seats.get(g.turn.String())
	if !cached {
		run, found, err := s.o.Runs.Get(ctx, g.turn.String())
		switch {
		case err != nil:
			unavailable(ctx, w, "executor_browser_control_unread", err, g.turn.String(), g.launch)
			return g, false
		case !found:
			refusalOf(&screen.Unwatchable{Outcome: screen.OutcomeNotRunning}).write(w)
			return g, false
		}
		var unanchored unadmitted
		if seat, _, unanchored = s.seatOf(g.turn.String(), run); unanchored != nil {
			unanchored(w, r)
			return g, false
		}
		s.seats.put(g.turn.String(), seat)
	}
	g.agent, _ = uuid.Parse(seat.Agent)
	g.handle, _ = seat.Owner(s.o.Company())
	d := s.decide(ctx, p, authz.Object{Kind: authz.KindPerson, ID: g.turn.String(), Owner: g.handle},
		authz.DecidedAt(ctx, s.o.Clock))
	if !d.Unknown() && !d.Allowed {
		left, ended := s.endTenure(ctx, g, owner, coord.ControlRevoked)
		s.recordEnd(ctx, g, left, owner)
		s.tell(g.launch, ended)
	}
	if d.Unknown() || !d.Allowed {
		authz.EnvelopeRefusal(w, r, controlPolicy, d)
		return g, false
	}
	return g, true
}

// serveRelease ends the caller's own tenure, named by its launch, epoch and
// take, `released`: the router's precondition and the tenure's owner only,
// since letting go reduces authority. 204 whatever it found, audited where
// the store holds that tenure released by them, so a release asked again
// after its answer was lost is recorded all the same; 503 where the store did
// not answer.
func (s *Service) serveRelease(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	turn, ok := turnOf(w, r)
	if !ok {
		return
	}
	launch, epoch, take, ok := releaseOf(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	owner := coord.BrowserControlOwner{Person: p.ID, Credential: p.Via, Take: take}
	// A CALLER ACTING THROUGH NO SESSION holds no control to end.
	if owner.Validate() == nil {
		c, ended, err := s.o.Controls.EndBrowserControl(ctx, launch, owner, epoch, coord.ControlReleased)
		if err != nil {
			unavailable(ctx, w, "executor_browser_control_unreleased", err, turn.String(), launch)
			return
		}
		s.recordEnd(ctx, gesture{turn: c.Turn, launch: launch, agent: c.Seat, handle: s.handleOf(c), epoch: epoch},
			c, owner)
		s.tell(launch, ended)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleOf is the handle of the seat whose browser c is: by the anchor this
// node keeps for its turn where that names its seat, else by its id in the
// running company.
func (s *Service) handleOf(c coord.BrowserControl) string {
	seat, cached := s.seats.get(c.Turn.String())
	if !cached || seat.Agent != c.Seat.String() {
		seat = builtin.RunSeat{Agent: c.Seat.String()}
	}
	handle, _ := seat.Owner(s.o.Company())
	return handle
}

// controlPolicy is the routes' verb, which every decision a gesture makes
// again on the run asks.
var controlPolicy = authz.Policy{Action: authz.ActionBrowserControl, Object: authz.CallersOwnRecord}

// decide is the control verb on o for p on at, the fleet's time, on the
// company's chart, asked apart from any route's request, so whatever asks it,
// a gesture's handler or a decision no request makes, asks the same one.
func (s *Service) decide(ctx context.Context, p iam.Principal, o authz.Object, at fleettime.Clock) authz.Decision {
	return authz.Decide(ctx, p, authz.ActionBrowserControl, o, s.o.Chart, at)
}

// unadmitted answers a gesture its admission refused, logging what it says.
type unadmitted func(w http.ResponseWriter, r *http.Request)

// admission is a take's admission: the run's record it read, the seat that
// record's sealed anchor names, and the seat's handle in the running company.
type admission struct {
	run    sandbox.PendingRun
	seat   builtin.RunSeat
	handle string
}

// admit is the take's admission of p, a person signed in through their own
// session, to the run of turn, in the package doc's order: the verb on the run
// as named, refusing a caller who leads nobody before read reads its record;
// the seat the record's sealed anchor names; the verb on that seat; each on
// at, the fleet's time. THE ONE ADMISSION: it answers no request itself and
// logs nothing, so a take answers what it refuses, and whatever else asks
// whether p may take the browser asks it rather than a copy that could drift.
func (s *Service) admit(ctx context.Context, p iam.Principal, turn string, launch uuid.UUID, at fleettime.Clock,
	read func(context.Context) (sandbox.PendingRun, bool, error)) (admission, unadmitted) {

	if d, named := s.asNamed(ctx, p, turn, at); !named {
		return admission{}, refusedBy(d)
	}
	run, found, err := read(ctx)
	switch {
	case err != nil:
		return admission{}, func(w http.ResponseWriter, r *http.Request) {
			unavailable(r.Context(), w, "executor_browser_control_unread", err, turn, launch)
		}
	case !found:
		return admission{}, func(w http.ResponseWriter, _ *http.Request) {
			refusalOf(&screen.Unwatchable{Outcome: screen.OutcomeNotRunning}).write(w)
		}
	}
	seat, handle, unanchored := s.seatOf(turn, run)
	if unanchored != nil {
		return admission{}, unanchored
	}
	if d := s.decide(ctx, p, authz.Object{Kind: authz.KindPerson, ID: turn, Owner: handle}, at); d.Unknown() ||
		!d.Allowed {
		return admission{}, refusedBy(d)
	}
	return admission{run: run, seat: seat, handle: handle}, nil
}

// asNamed is a take's and a batch's first decision, the verb on the run of
// turn as named (authz.UnresolvedOwner) on at, which refuses a caller who
// leads nobody before any record is read: the decision, and whether the
// gesture goes on to be decided on the run's seat.
func (s *Service) asNamed(ctx context.Context, p iam.Principal, turn string, at fleettime.Clock) (authz.Decision,
	bool) {

	d := s.decide(ctx, p, authz.Object{Kind: authz.KindPerson, ID: turn, Owner: authz.UnresolvedOwner,
		Unresolved: true}, at)
	return d, d.Allowed || errors.Is(d.Err, authz.ErrUnresolved)
}

// refusedBy answers a gesture the verb refused, or could not decide, as its
// route answers one.
func refusedBy(d authz.Decision) unadmitted {
	return func(w http.ResponseWriter, r *http.Request) { authz.EnvelopeRefusal(w, r, controlPolicy, d) }
}

// seatOf opens run's sealed anchor: the seat and its handle in the running
// company, or, where it names no seat anybody can vouch for, which decides
// nothing, the 503 a gesture answers, which alone reports why. THAT 503 NAMES
// NO WAIT, as a steer's refusal of the same record does: the launch sealed the
// anchor once, so no wait opens it, and one sealed under a key this node does
// not hold opens once an operator gives the fleet's nodes the same keys, which
// its detail says.
func (s *Service) seatOf(turn string, run sandbox.PendingRun) (builtin.RunSeat, string, unadmitted) {
	seat, report := s.o.Controls.RunSeat(run)
	handle, named := seat.Owner(s.o.Company())
	if seat.Unverified == nil && named {
		return seat, handle, nil
	}
	return builtin.RunSeat{}, "", func(w http.ResponseWriter, r *http.Request) {
		report()
		log.WarnContext(r.Context(), "executor_browser_control_unanchored", "turn_id", turn,
			"error", fmt.Sprint(seat.Unverified))
		why := "the record of this run names no seat its seal vouches for, so whether you may take its " +
			"browser cannot be decided"
		if errors.Is(seat.Unverified, steer.ErrSeatKeyUnknown) {
			why = "the record of this run names its seat under a key this node does not hold, so whether " +
				"you may take its browser cannot be decided: an administrator needs to give the fleet's " +
				"nodes the same keys"
		}
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, 0, httpjson.Detail{"detail": why})
	}
}

// tell has the node's next read of launch ask its holder afresh where the
// gesture changed its control in the store: last before the gesture is
// answered, after every record it publishes, since a read made before the
// holder's hub heard of the write is answered the control from before and its
// answer shared (the package doc's "A read after a gesture").
func (s *Service) tell(launch uuid.UUID, changed bool) {
	if changed {
		s.o.Views.Forget(launch)
	}
}

// endTenure ends the gesture's tenure as by, apart from the request, whose end
// it may be undoing, answering the record as the store left it and whether
// the store answered it ended ([Service.settledEnd]).
func (s *Service) endTenure(ctx context.Context, g gesture, owner coord.BrowserControlOwner,
	by coord.BrowserControlEnd) (coord.BrowserControl, bool) {

	ctx = context.WithoutCancel(ctx)
	c, ended, err := s.o.Controls.EndBrowserControl(ctx, g.launch, owner, g.epoch, by)
	return s.settledEnd(ctx, g, by, c, ended, err)
}

// withdraw lets go of the take's tenure at g's epoch, apart from the request,
// unless an ask of the take marked it answered: [Service.endTenure] through
// the store's withdrawal, which a marked tenure refuses.
func (s *Service) withdraw(ctx context.Context, g gesture, owner coord.BrowserControlOwner) (coord.BrowserControl,
	bool) {

	ctx = context.WithoutCancel(ctx)
	c, ended, err := s.o.Controls.WithdrawBrowserControl(ctx, g.launch, owner, g.epoch)
	return s.settledEnd(ctx, g, coord.ControlReleased, c, ended, err)
}

// settledEnd is an end's answer, c and ended, or where err lost it, the record
// read back, since an end that landed is recorded, and none where the store
// cannot be read either, which is logged; a tenure nobody renews lapses within
// a TTL on the store's clock.
func (s *Service) settledEnd(ctx context.Context, g gesture, by coord.BrowserControlEnd, c coord.BrowserControl,
	ended bool, err error) (coord.BrowserControl, bool) {

	if err == nil {
		return c, ended
	}
	log.WarnContext(ctx, "executor_browser_control_unended", "launch_id", g.launch.String(),
		"ended_by", string(by), "error", err.Error())
	c, _, err = s.o.Controls.BrowserControl(ctx, g.launch)
	if err != nil {
		return coord.BrowserControl{}, false
	}
	return c, false
}

// untaken settles a take whose store answer, err, was lost, apart from the
// request: owner carries the gesture's own take, so a live tenure of theirs is
// that take's, which this ask may have written. One another ask of the take
// marked answered is answered the same ([Service.settleTake]); any other is
// recorded taken, since the seat's holder may have held the agent off
// meanwhile, then withdrawn, its end recorded after its take
// ([Service.recordLetGo]). Only an end the store answered ended is a change
// this ask knows it stored, so only that tells the views, a 202 being answered
// no change of its own. One the store cannot be read for lapses within a TTL,
// unless the take asked again keeps it, recording it. With no live tenure of
// theirs, a record carrying their answered end is the store's refusal of an
// ask whose gesture is over, answered as the take is ([Service.over]).
func (s *Service) untaken(ctx context.Context, w http.ResponseWriter, g gesture, owner coord.BrowserControlOwner,
	err error) {

	ctx = context.WithoutCancel(ctx)
	c, found, readErr := s.o.Controls.BrowserControl(ctx, g.launch)
	held, live := c.Held()
	if readErr != nil || !found || !live || held.Owner != owner {
		if _, over := c.AnsweredEnd(owner); over {
			stream.LogUnavailable(ctx, log, "executor_browser_control_untaken", err, "turn_id", g.turn.String(),
				"launch_id", g.launch.String())
			s.over(ctx, w, g, owner, c)
			return
		}
		unavailable(ctx, w, "executor_browser_control_untaken", err, g.turn.String(), g.launch)
		return
	}
	g.epoch = held.Epoch
	ended := false
	if !held.Answered {
		recorded := s.audit(ctx, g, types.ControlPhaseTaken, held.TakenAt)
		c, ended = s.withdraw(ctx, g, owner)
		s.recordLetGo(ctx, g, c, owner, held.TakenAt, recorded)
	}
	s.settleTake(ctx, w, g, owner, c, ended, "executor_browser_control_untaken", err)
}

// recordLetGo records how a take let go ended, where left holds its tenure
// ended, once its `taken` is published: already, where recorded, else now,
// under its one identity, since a publish that failed may have landed with its
// answer lost. So wherever the audit takes both records, it keeps no `taken`
// without the end that came at their hand, and no end without its `taken`.
func (s *Service) recordLetGo(ctx context.Context, g gesture, left coord.BrowserControl,
	owner coord.BrowserControlOwner, takenAt time.Time, recorded bool) {

	if t, ok := left.Of(g.epoch); ok && t.Owner == owner && t.Ended() &&
		(recorded || s.audit(ctx, g, types.ControlPhaseTaken, takenAt)) {
		s.recordEnd(ctx, g, left, owner)
	}
}

// recordEnd records the end of the gesture's tenure of owner's where c holds
// it ended ([Service.recordEndOf]).
func (s *Service) recordEnd(ctx context.Context, g gesture, c coord.BrowserControl, owner coord.BrowserControlOwner) {
	if t, ok := c.Of(g.epoch); ok && t.Owner == owner {
		s.recordEndOf(ctx, g, t)
	}
}

// recordEndOf records how t, the gesture's tenure, ended where a gesture of
// its owner's ended it, `released`, `revoked` or, read by a hand-back, which
// alone knows what they said, `handed_back`: whichever answer found it, a
// release's, a renewal's, a take's let go or over or a hand-back's, the record
// is the one row ([Service.record]).
func (s *Service) recordEndOf(ctx context.Context, g gesture, t coord.BrowserControlTenure) {
	switch {
	case t.EndedBy == coord.ControlReleased:
		s.audit(ctx, g, types.ControlPhaseReleased, t.EndedAt)
	case t.EndedBy == coord.ControlRevoked:
		s.audit(ctx, g, types.ControlPhaseRevoked, t.EndedAt)
	case t.EndedBy == coord.ControlHandedBack && g.result.Valid():
		s.audit(ctx, g, types.ControlPhaseHandedBack, t.EndedAt)
	}
}

// controlNamespace derives a gesture's record's id from its job, its tenure
// and its phase, the fact it records.
var controlNamespace = uuid.MustParse("9c4e2b7a-3f1d-5a8e-b6c2-7d0f1e3a5b94")

// record publishes the gesture's record of phase under the one identity the
// fact fixes (operator.Once): its id from the job, the epoch and the phase,
// its instant the store's, at, so a gesture asked again, here or on another
// node, publishes the row it published before.
func (s *Service) record(ctx context.Context, g gesture, phase types.ControlPhase, at time.Time) error {
	id := uuid.NewSHA1(controlNamespace, []byte(g.launch.String()+"/"+strconv.FormatInt(g.epoch, 10)+"/"+
		string(phase)))
	return operator.PublishOnce(ctx, s.o.Audit, g.record(ctx, phase), operator.Once{ID: id, At: at})
}

// audit is [Service.record] for a gesture that has already happened, its
// failure logged: whether it was published.
func (s *Service) audit(ctx context.Context, g gesture, phase types.ControlPhase, at time.Time) bool {
	err := s.record(ctx, g, phase, at)
	if err != nil {
		log.ErrorContext(context.WithoutCancel(ctx), "executor_browser_control_unaudited", "phase", string(phase),
			"launch_id", g.launch.String(), "epoch", g.epoch, "error", err.Error(),
			"detail", "the gesture was made; only its runtime audit record is missing")
	}
	return err == nil
}

// refuseUntakable answers a take the holder's view refuses, and reports
// whether it did: `ready` with a control takes (screen.Status.Takable, which
// may_control is told beside); a ready browser that cannot hold its agent off
// is 409 control_unavailable naming the holder or the box, or 503 before the
// box's helper first checked in, its relay's own check-in (its supervisor
// absent) naming nothing it plays; owner_silent is 503; not_running and every
// other outcome are refused as a watch is.
func refuseUntakable(w http.ResponseWriter, st screen.Status) bool {
	unavailableWhy := func(why string) {
		httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeControlUnavailable, httpjson.Detail{"why": why})
	}
	switch {
	case st.Takable():
		return false
	case st.Outcome == screen.OutcomeReady && !st.ControlServed:
		unavailableWhy("holder")
	case st.Outcome == screen.OutcomeReady && (st.Checkin == nil || st.Checkin.Supervisor == browser.SupervisorAbsent),
		st.Outcome == screen.OutcomeOwnerSilent:
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(controlRetry))
	case st.Outcome == screen.OutcomeReady:
		unavailableWhy("box")
	default:
		refusalOf(&screen.Unwatchable{Outcome: st.Outcome, Status: st.RecordStatus, Browser: st.Browser,
			Floor: st.Floor}).write(w)
	}
	return true
}

// notHeld answers a gesture under a tenure the caller no longer holds, a
// renewal, a hand-back, a batch or a take asked again once its hold ended,
// naming how it ended: empty where the record carries no tenure of theirs at
// that epoch.
func notHeld(w http.ResponseWriter, by coord.BrowserControlEnd) {
	httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeControlNotHeld, httpjson.Detail{"ended_by": by})
}

// tenureEnd is how c records the caller's tenure at epoch ended, "" where it
// carries none of theirs.
func tenureEnd(c coord.BrowserControl, owner coord.BrowserControlOwner, epoch int64) coord.BrowserControlEnd {
	if t, ok := c.Of(epoch); ok && t.Owner == owner {
		return t.EndedBy
	}
	return ""
}

// gesture is what every record of a gesture on a run's job names: whose
// browser, which run's job and which tenure; and a hand-back's, what the
// person said they did and whether they left a note.
type gesture struct {
	turn, launch, agent uuid.UUID
	handle              string
	epoch               int64
	result              browser.HandBackResult
	noted               bool
}

// record is the gesture's record of phase, by the request's caller: a
// `handed_back` record says what they said they did and whether they left a
// note, never the note.
func (g gesture) record(ctx context.Context, phase types.ControlPhase) types.ExecutorBrowserControlled {
	by := auth.AttributionOf(ctx)
	e := types.ExecutorBrowserControlled{ActorName: by.Name, ActorKind: string(by.Kind),
		OperatorID: by.OperatorID, Phase: phase, Agent: g.agent.String(), AgentHandle: g.handle,
		RunTurnID: g.turn.String(), LaunchID: g.launch.String(), Epoch: g.epoch}
	if phase == types.ControlPhaseHandedBack {
		e.Result, e.Noted = g.result, g.noted
	}
	return e
}

// signedInPerson is the caller where they are a person signed in through
// their own browser session (iam.SignedInPerson), answering 403 forbidden
// saying why otherwise: authapi's precedent, since no permission lifts it.
func signedInPerson(w http.ResponseWriter, r *http.Request) (iam.Principal, bool) {
	p, ok := auth.Caller(w, r)
	if !ok {
		return iam.Principal{}, false
	}
	if why := iam.SignedInPerson(p); why != "" {
		httpjson.FailWith(w, http.StatusForbidden, httpjson.CodeForbidden, map[string]string{
			"detail": "Only a person signed in through their own dashboard session can control an agent's " +
				"browser: " + why + "."})
		return iam.Principal{}, false
	}
	return p, true
}

// turnOf is the path's run, a UUID in its canonical spelling, as every run's
// id is.
func turnOf(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	raw := r.PathValue("turn_id")
	if turn, err := uuid.Parse(raw); err == nil && turn != uuid.Nil && turn.String() == raw {
		return turn, true
	}
	badParams(w, fmt.Sprintf("the turn_id in the path is the run's id, a UUID, and %q isn't one", raw))
	return uuid.Nil, false
}

// readControlBody reads a take's or a renewal's body: declared JSON, within
// [MaxControlBodyBytes], one object of its own fields, naming a job and a
// take, and an epoch of zero or more.
func readControlBody(w http.ResponseWriter, r *http.Request, body *controlBody) bool {
	if !httpjson.DeclaresJSON(r.Header.Get("Content-Type")) {
		httpjson.FailWithFields(w, http.StatusUnsupportedMediaType, httpjson.CodeUnsupportedMediaType,
			httpjson.Detail{"detail": "the body must be declared Content-Type: application/json"})
		return false
	}
	raw, err := httpjson.ReadBody(w, r, MaxControlBodyBytes)
	if err != nil {
		httpjson.Refuse(w, err)
		return false
	}
	why := ""
	switch err := httpjson.DecodeStrict(raw, body); {
	case err != nil:
		why = plainjson.Unreadable("the body", err) + ". Send one JSON object of launch_id, take and, " +
			"to renew, epoch"
	case body.LaunchID == uuid.Nil || body.Take == uuid.Nil:
		why = "launch_id is the job's id, a UUID, and take names the gesture, a UUID the caller mints for each"
	case body.Epoch < 0:
		why = "epoch names the tenure renewed, from 1, and a take names none"
	}
	if why != "" {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidBody, httpjson.Detail{"detail": why})
		return false
	}
	return true
}

// releaseOf reads a release's three parameters, each exactly once, refusing
// anything else bad_params, as the stream's are read ([launchOf]).
func releaseOf(w http.ResponseWriter, r *http.Request) (uuid.UUID, int64, uuid.UUID, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	names := []string{"epoch", "launch_id", "take"}
	if err != nil || !slices.Equal(slices.Sorted(maps.Keys(query)), names) ||
		slices.ContainsFunc(names, func(n string) bool { return len(query[n]) != 1 }) {
		badParams(w, "a release names its tenure by launch_id, epoch and take, each exactly once, and nothing else")
		return uuid.Nil, 0, uuid.Nil, false
	}
	launch, errLaunch := uuid.Parse(query.Get("launch_id"))
	epoch, errEpoch := strconv.ParseInt(query.Get("epoch"), 10, 64)
	take, errTake := uuid.Parse(query.Get("take"))
	if errLaunch != nil || errEpoch != nil || errTake != nil || launch == uuid.Nil || take == uuid.Nil || epoch < 1 {
		badParams(w, "launch_id and take are UUIDs, and epoch the tenure's, from 1")
		return uuid.Nil, 0, uuid.Nil, false
	}
	return launch, epoch, take, true
}

// seatCache is each turn's seat as its run's sealed anchor named it, the
// [seatCacheTurns] most recently used: the anchor, never a decision, which a
// take and every renewal make again. A turn's anchor never changes, and a
// record can run to megabytes, so a renewal every ten seconds reads none.
type seatCache struct {
	mu    sync.Mutex
	order *list.List
	by    map[string]*list.Element
}

// seatEntry is one turn's seat in the cache's order.
type seatEntry struct {
	turn string
	seat builtin.RunSeat
}

func newSeatCache() *seatCache {
	return &seatCache{order: list.New(), by: map[string]*list.Element{}}
}

func (c *seatCache) get(turn string) (builtin.RunSeat, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.by[turn]
	if !ok {
		return builtin.RunSeat{}, false
	}
	c.order.MoveToFront(e)
	return e.Value.(*seatEntry).seat, true
}

func (c *seatCache) put(turn string, seat builtin.RunSeat) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.by[turn]; ok {
		e.Value.(*seatEntry).seat = seat
		c.order.MoveToFront(e)
		return
	}
	c.by[turn] = c.order.PushFront(&seatEntry{turn: turn, seat: seat})
	if c.order.Len() > seatCacheTurns {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.by, oldest.Value.(*seatEntry).turn)
	}
}
