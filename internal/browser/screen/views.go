package screen

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
)

// The holder's half of a watch (the package doc's "A watch is asked of the
// seat's holder"): the view server on every node's own view subject.

// The weights a view reply holds of the node's answer budget
// ([queue.AnswerBudget]) from its read until it is written, each derived at
// its worst rather than measured, as the tail's is. A read's reply, or one
// carrying neither a view a watch asked for nor a frame, holds none: its view
// has no tabs or dialogs, so it seals under 32 KiB, 24 KiB of that the 64
// watchers' names of 64 bytes, each byte escaped at worst six-fold, and the
// [queue.ConcurrentAnswers] the server builds at once, four copies each, hold
// under 8 MiB.
const (
	// frameReplyWeight is a reply carrying a frame: [browser.MaxFrameBytes]
	// nine times, its JPEG as base64 (4/3) beside a view whose state
	// json.Marshal escapes at worst six-fold (0.75), the encoder's buffer and
	// its copy holding the reply three times over, and the seal's copy a
	// fourth: 4.5 MiB.
	frameReplyWeight = 9 * browser.MaxFrameBytes
	// viewReplyWeight is a watch's reply carrying a view alone:
	// [browser.MaxStateBytes] twenty-eight times, four copies of a state
	// escaped six-fold beside its watchers and fields, 64 KiB: 1.75 MiB.
	viewReplyWeight = 28 * browser.MaxStateBytes
)

// viewSubject is the subject node answers the views of its seats' browsers on:
// one node a subject, so only the holder verifies a renewal and remembers its
// id for its channel's allowance, never every node of the fleet. The node id
// is escaped as a token, as the live relay's is: an id may carry a dot.
func viewSubject(node string) string { return topics.BrowserViewPrefix + coord.DocumentKey(node) }

// Openings is where the view server finds a job's hub: the bridge's own verdict
// on the job's opening, the rule every box call is routed by, read with the
// seat's readiness under one lock, never a registry of hubs beside it, which
// would race the bridge replacing an opening. internal/engine adapts the
// bridge to it.
type Openings interface {
	// Opening is the hub of the job turn's launch names on seat, nil where
	// it has none, and what this node can do for the job: serve it, say it
	// is held elsewhere (not yet, or no longer), or refuse it as over.
	Opening(seat uuid.UUID, turn, launch string) (*Hub, httprelay.Verdict)
}

// Server is the broker's serve verb, the one a node answers its views on.
type Server interface {
	Serve(ctx context.Context, subject string, answers int, h queue.AnswerFunc) (queue.Unsubscribe, error)
}

// ViewServerOptions are what a node answers the views of its seats' browsers
// with. Every field but Now is required.
type ViewServerOptions struct {
	// Node is this node's id, whose view subject the server answers.
	Node string
	// Owner is this process's incarnation, the one a seat's lease names
	// (incarnation.New): a request naming another is answered moved.
	Owner    string
	Broker   Server
	Wires    *Wires
	Openings Openings
	// Answers is the node's answer budget, which a reply carrying a frame
	// or a watch's view holds its weight of.
	Answers *queue.AnswerBudget
	// Held counts the ids the view guard holds ([signedask.Meter]);
	// required.
	Held signedask.Meter
	// Now is the clock a request's deadline is judged on; nil is the wall
	// clock.
	Now func() time.Time
}

// errViewServerOptions is a view server asked for without what it answers
// with.
var errViewServerOptions = errors.New("screen: a view server answers on its node's subject for its " +
	"incarnation, from its seats' openings, signed with its node's wires and held to its answer budget: " +
	"ViewServerOptions.Node, Owner, Broker, Wires, Openings and Answers are all required")

// ServeViews makes this node the answerer of its view subject until the
// returned unsubscribe runs (the package doc's "A watch is asked of the seat's
// holder"). Each request is admitted by the view channel and this node's own
// guard, then answered only by the incarnation it names, from the hub the
// job's opening holds: a watch takes the node's lease, an unwatch drops it, a
// read takes nothing. It answers from memory and never waits on the box.
func ServeViews(ctx context.Context, o ViewServerOptions) (queue.Unsubscribe, error) {
	s, err := buildViewServer(o)
	if err != nil {
		return nil, err
	}
	return o.Broker.Serve(ctx, viewSubject(o.Node), queue.ConcurrentAnswers, s.answer)
}

// buildViewServer is o's view server, refusing options that lack what it
// answers with.
func buildViewServer(o ViewServerOptions) (*viewServer, error) {
	if o.Node == "" || o.Owner == "" || o.Broker == nil || o.Wires == nil || o.Openings == nil ||
		o.Answers == nil {
		return nil, errViewServerOptions
	}
	now := o.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &viewServer{owner: o.Owner, wires: o.Wires, openings: o.Openings, answers: o.Answers,
		taken: o.Wires.views.Guard(o.Held), now: now}, nil
}

// viewServer is one node's view server.
type viewServer struct {
	owner    string
	wires    *Wires
	openings Openings
	answers  *queue.AnswerBudget
	taken    *signedask.Guard
	now      func() time.Time
}

// errViewUnsigned is a view request the fleet did not sign: nothing answers it.
var errViewUnsigned = errors.New("screen: a view request the fleet did not sign")

// answer is the serve handler: one view request, admitted, then answered by
// the hub of the job it names, in the order the package doc gives.
func (s *viewServer) answer(ctx context.Context, raw []byte) ([]byte, error) {
	// THE REQUEST'S ARRIVAL, as the broker stamped it before any wait for a
	// slot (queue.Arrived), by this node's clock: the budget's wait is a
	// share of the asker's own, counted from there.
	arrived := queue.Arrived(ctx)
	admitted := s.wires.views.Admit(raw, s.taken, s.now())
	switch admitted.Disposition {
	case signedask.Admitted:
	case signedask.Tampered:
		log.ErrorContext(ctx, "executor_browser_view_refused", "disposition", string(admitted.Disposition),
			"detail", admitted.Why+"; nothing was answered")
		return nil, errViewUnsigned
	default:
		// A KEY THIS NODE DOES NOT HOLD, a build it cannot read, a request
		// past its deadline and its channel's allowance, or one taken
		// already: nothing is answered, and only the incarnation it names
		// says so, since every process of this node hears it.
		if admitted.Request.Holder == s.owner {
			log.WarnContext(ctx, "executor_browser_view_refused", "disposition", string(admitted.Disposition),
				"turn_id", admitted.Request.TurnID, "detail", admitted.Why+"; nothing was answered")
		}
		return nil, fmt.Errorf("screen: a view request not to be taken: %s", admitted.Why)
	}
	req := admitted.Request
	reply := viewReply{V: FleetWireVersion, Request: req.ID, Holder: s.owner}
	refuse := func(answer holderAnswer, why string) ([]byte, error) {
		reply.Answer, reply.Why = answer, why
		s.logRefused(ctx, req, answer, why)
		return s.wires.views.SealReply(reply)
	}
	switch {
	case req.Holder != s.owner:
		return refuse(answerMoved, "this process is not the incarnation the request names")
	case req.undeclared != "":
		return refuse(answerUndeclared, req.undeclared)
	case req.V != FleetWireVersion:
		return refuse(answerUndeclared, fmt.Sprintf("v is %d, and this build reads %d", req.V, FleetWireVersion))
	}
	if why := req.check(); why != "" {
		return refuse(answerInvalid, why)
	}
	// A WAIT SPENT BEFORE THE REQUEST COULD BE ANSWERED, counted from its
	// arrival: nobody waits for the answer, so nothing is done for it, and it
	// is answered busy, as the box read answers a read whose share ran out
	// waiting for a slot.
	if _, nobody := signedask.Due(arrived, req.BudgetMS, time.Now()); nobody != "" {
		reply.Answer = answerBusy
		log.InfoContext(ctx, "executor_browser_view_busy", "turn_id", req.TurnID,
			"launch_id", req.LaunchID.String(), "detail", nobody+"; the asker was answered busy")
		return s.wires.views.SealReply(reply)
	}
	hub, verdict := s.openings.Opening(req.Seat, req.TurnID, req.LaunchID.String())
	switch {
	case verdict == httprelay.Elsewhere:
		return refuse(answerMoved, "this node does not hold the seat: not yet, or no longer")
	case verdict == httprelay.Refuse:
		return refuse(answerNotRunning, "this node holds the seat and no opening of the job")
	case hub == nil || !hub.Serving():
		return refuse(answerNoScreen, "the job's opening serves no browser")
	}
	watch := req.Mode == modeWatch
	var taken error
	switch req.Mode {
	case modeWatch:
		//nolint:contextcheck // the sender a first lease starts runs on its node's publisher's lifetime, never this request's: it broadcasts for as long as a lease lives
		taken = hub.Watch(req.Node, req.Order, req.Watchers, req.More)
	case modeUnwatch:
		taken = hub.Unwatch(req.Node, req.Order)
	}
	if errors.Is(taken, errOvertaken) {
		return refuse(answerOvertaken, "the hub applied a newer watch or unwatch of the asking node")
	}
	shown, err := hub.answer(watch, req.After)
	if errors.Is(taken, browser.ErrScreenClosed) || errors.Is(err, browser.ErrScreenClosed) {
		return refuse(answerNoScreen, "the job's opening ended as it was asked")
	}
	if weight := shown.weight(watch); weight > 0 {
		wait, _ := sandbox.ShareLeft(req.BudgetMS, time.Since(arrived))
		waitCtx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		release, busy := s.answers.Acquire(waitCtx, queue.AnswerBrowserView, weight)
		if busy != nil {
			reply.Answer = answerBusy
			log.InfoContext(ctx, "executor_browser_view_busy", "turn_id", req.TurnID,
				"launch_id", req.LaunchID.String(), "detail", "the node's answer budget stayed held through "+
					"the request's share of its asker's wait; the asker was answered busy and asks again")
			return s.wires.views.SealReply(reply)
		}
		defer release()
	}
	reply.Answer = answerReady
	if shown.view.Outcome == OutcomeHelperSilent {
		reply.Answer = answerHelperSilent
	}
	reply.Hub, reply.N, reply.View, reply.Frame = shown.hub, shown.n, shown.carried, shown.frame
	return s.wires.views.SealReply(reply)
}

// logRefused says why the server answered a request with no screen, never the
// request's own words but the member it named: at debug for the answers an
// ordinary fleet gives, at warn for another build's request or a bound broken.
func (s *viewServer) logRefused(ctx context.Context, req viewRequest, answer holderAnswer, why string) {
	attrs := []any{"answer", string(answer), "turn_id", req.TurnID, "launch_id", req.LaunchID.String(),
		"node", req.Node, "detail", why}
	switch answer {
	case answerUndeclared, answerInvalid:
		log.WarnContext(ctx, "executor_browser_view_refused", attrs...)
	default:
		log.DebugContext(ctx, "executor_browser_view_refused", attrs...)
	}
}

// shown is what a hub answers a request with: its id and its count of
// publications, its view, and the view and the frame the reply carries as of
// that count, where the asker lacks them.
type shown struct {
	hub     string
	n       int64
	view    View
	carried *View
	frame   *frame
}

// weight is what a reply carrying what was shown holds of the node's answer
// budget: a frame's, a watch's view's, or none.
func (s shown) weight(watch bool) int64 {
	switch {
	case s.frame != nil:
		return frameReplyWeight
	case s.carried != nil && watch:
		return viewReplyWeight
	}
	return 0
}

// answer is what the hub shows an asker that last took last, watching or not:
// the view where last names another hub, is below the publication that last
// sent the view, or the view changed since; the frame on the same rule, to a
// watch alone; and to anything but a watch a view with no tabs, dialogs, file
// chooser, boot or rev, so the page's words cross the fleet only for a watch.
// [browser.ErrScreenClosed] once the hub has closed.
func (h *Hub) answer(watch bool, last after) (shown, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return shown{}, browser.ErrScreenClosed
	}
	v := h.viewLocked(time.Now())
	out := shown{hub: h.id, n: h.n, view: v}
	other := last.Hub != h.id
	if other || last.ViewN < h.viewN || h.sentView == nil || !sameView(v, *h.sentView) {
		carried := v
		if !watch {
			carried.Tabs, carried.Dialogs, carried.FileChooser, carried.Boot, carried.Rev = nil, nil, nil, "", 0
			carried.Select = nil
		}
		out.carried = &carried
	}
	if watch && h.frame != nil && (other || last.FrameN < h.frameN || h.frame != h.sentFrame) {
		out.frame = h.frame
	}
	return out, nil
}
