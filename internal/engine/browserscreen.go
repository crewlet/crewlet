package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// browserOpening is a job's browser as the bridge holds it, the session's
// Browser: its hub, which serves the relay's verbs, and the job's control the
// hub asks, nil where the node follows no control, which the input server and
// a run's wait_for_browser reach through the bridge's verdict as the view
// server reaches the hub.
type browserOpening struct {
	*screen.Hub
	control *control.Job
}

// browserHub is the browser of job, which s is opened for: the hub its box's
// relay posts to (internal/browser/screen), on the node's one set of limits
// ([Engine.screenLimits]) and broadcasting through its one publisher
// ([Engine.screenPublisher]), with the job's control. Nil for a job with no
// browser. A launch's waits for its ensure ([sandbox.JobBrowserAsked]), told
// through the opening once ensure answered ready at or above the floor; a job
// opened again from a record whose browser relays its screen serves at once
// ([sandbox.JobBrowserReady]). Where the node follows its seats' browsers'
// control ([Engine.browserControls]), the hub asks the job's control, fenced
// under the session's token, and closes it; closed here if no hub takes it.
// The one place a job's hub is built.
func (e *Engine) browserHub(s *mcpbridge.Session, job sandbox.OpenedJob) (*browserOpening, error) {
	if job.Browser == "" {
		return nil, nil
	}
	launch, err := uuid.Parse(job.LaunchID)
	if err != nil {
		return nil, fmt.Errorf("the job's launch id %q is no UUID, which its live subject is named by: %w",
			job.LaunchID, err)
	}
	opts := screen.HubOptions{Launch: launch, Turn: s.RunID, Seat: s.Handle,
		Serving: job.Browser == sandbox.JobBrowserReady, Limits: e.screenLimits, Publisher: e.screenPublisher}
	var held *control.Job
	if e.browserControls != nil {
		held, err = e.browserControls.Open(control.JobOptions{Launch: launch, Turn: s.RunID, Seat: s.Handle,
			Boundary: sessionFence(s.Surface)})
		if err != nil {
			return nil, fmt.Errorf("the control of the job's browser: %w", err)
		}
		// NEVER A TYPED NIL, which the hub would ask as a control.
		opts.Control = held
	}
	hub, err := screen.NewHub(opts)
	if err != nil {
		if held != nil {
			held.Close(false)
		}
		return nil, err
	}
	return &browserOpening{Hub: hub, control: held}, nil
}

// A seat's browser, watched from any node (internal/browser/screen): this node
// answers the watches and reads of the browsers of the seats it holds, on its
// own view subject, from the hubs of its bridge's openings.

// heldScreens is the bridge's openings as the view server finds a job's hub
// ([screen.Openings]): the bridge's own verdict on the job's opening, and the
// hub of the browser [Engine.browserHub] built, the one setter of a session's
// screen ([Engine.openBridge]).
type heldScreens struct{ bridge *mcpbridge.Bridge }

func (h heldScreens) Opening(seat uuid.UUID, turn, launch string) (*screen.Hub, httprelay.Verdict) {
	b, verdict := h.bridge.ScreenOf(seat, turn, launch)
	if o, _ := b.(*browserOpening); o != nil {
		return o.Hub, verdict
	}
	return nil, verdict
}

// heldControls is the bridge's openings as the input server finds a job's
// control ([control.Openings]): the same verdict, and the control of the
// browser [Engine.browserHub] built.
type heldControls struct{ bridge *mcpbridge.Bridge }

func (h heldControls) Opening(seat uuid.UUID, turn, launch string) (*control.Job, httprelay.Verdict) {
	b, verdict := h.bridge.ScreenOf(seat, turn, launch)
	if o, _ := b.(*browserOpening); o != nil {
		return o.control, verdict
	}
	return nil, verdict
}

// runBrowserWaits is where a run's `wait_for_browser` waits
// ([builtin.BrowserWaits]): on the control of the job whose bridge made the
// call, found through the bridge's verdict as the view and input servers find
// it, on the seat the bridge keys its sessions by. A job this node does not
// serve, its seat moving, is unknown, never an end. Nobody can take the
// browser of a job with none, whose hub never serves, or with no control or a
// box that cannot hold ([control.Job.Wait]). A HUB NOT SERVING AS ITS JOB CALLS
// NEVER WILL: its launch tells it before the job starts
// ([sandbox.Opening.BrowserReady]), so its browser, withheld or below the
// floor, relays nothing to take. A turn naming no agent seat, which the tool
// refuses before it asks, is a fault.
type runBrowserWaits struct{ engine *Engine }

var _ builtin.BrowserWaits = runBrowserWaits{}

func (w runBrowserWaits) Wait(ctx context.Context, turn *turnctx.Turn, launch string,
	bound time.Duration) (control.Ends, error) {

	seat, err := uuid.Parse(turn.AgentID())
	if err != nil {
		return control.Ends{}, fmt.Errorf("engine: wait on the browser of job %s: %w: %w", launch,
			mcpbridge.ErrSeatless, err)
	}
	b, verdict := w.engine.bridge.ScreenOf(seat, turn.RunID, launch)
	if verdict != httprelay.Serve {
		return control.Unavailable(), nil
	}
	o, _ := b.(*browserOpening)
	if o == nil || !o.Serving() {
		return control.Untakable(), nil
	}
	return o.control.Wait(ctx, bound)
}

// armBrowserScreens builds this node's reader of its seats' browsers' state,
// its followers of the browsers its people watch and its asker of their
// hand-backs and input, whichever node holds the seat, and makes the node the
// answerer of the browsers of the seats it holds, as the incarnation their
// leases name: their watches and reads and, where its store offers the
// control class, who controls them and a person's hand-back and input. Armed
// with the node's other answerers, after the boot's registrations and before
// its host claims a seat, so no seat's browser is asked about before this
// node answers for it. With no broker it asks and answers nobody; with no
// coordination store it reads no seat's holder, with no fleet record follows
// no run, with no bridge holds no hub, and with no control class serves its
// hubs no control; each hold that ends is traced in its turn (browserHolds).
func (e *Engine) armBrowserScreens(ctx context.Context) error {
	if e.backends == nil || e.backends.Queue == nil {
		return nil
	}
	if e.backends.Coord != nil {
		fleet := screen.FleetOptions{Node: e.id, Broker: e.backends.Queue, Leases: e.backends.Coord,
			Wires: e.screenWires}
		reader, err := screen.NewReader(fleet)
		if err != nil {
			return err
		}
		e.browserReader = reader
		inputs, err := control.NewInputs(control.InputsOptions{Node: e.id, Broker: e.backends.Queue,
			Leases: e.backends.Coord, Wires: e.inputWires})
		if err != nil {
			return err
		}
		e.browserInputs = inputs
		if e.backends.Fleet != nil {
			fleet.Records = sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)
			followers, err := screen.NewFollowers(ctx, fleet)
			if err != nil {
				return err
			}
			e.browserFollowers = followers
		}
	}
	if e.bridge == nil {
		return nil
	}
	if class, ok := e.backends.Coord.(control.Class); ok {
		holds := browserHolds{pub: e.backends.Queue}
		if e.backends.Fleet != nil {
			holds.records = sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)
		}
		controls, err := control.NewControls(ctx, class, holds)
		if err != nil {
			return err
		}
		e.browserControls = controls
	}
	stop, err := screen.ServeViews(ctx, screen.ViewServerOptions{Node: e.id, Owner: e.incarnation,
		Broker: e.backends.Queue, Wires: e.screenWires, Openings: heldScreens{bridge: e.bridge},
		Answers: e.answerBudget, Held: idsHeld(e.metrics)})
	if err != nil {
		return err
	}
	e.stopViewServe = stop
	// ONLY A NODE FOLLOWING CONTROL ANSWERS A HAND-BACK OR A BATCH: one that
	// follows none serves its hubs no control, and the node serving the
	// person, hearing no answer, ends the tenure itself, or answers the
	// batch's outcome unknown.
	if e.browserControls == nil {
		return nil
	}
	stop, err = control.ServeInputs(ctx, control.InputServerOptions{Node: e.id, Owner: e.incarnation,
		Broker: e.backends.Queue, Wires: e.inputWires, Openings: heldControls{bridge: e.bridge},
		Held: idsHeld(e.metrics)})
	if err != nil {
		return err
	}
	e.stopInputServe = stop
	return nil
}

// stopBrowserScreens drains this node's followers, every stream ending
// draining and each job unwatched while the holders still answer, this node's
// own among them, then withdraws the node as the answerer of its seats'
// browsers and of a person's hand-back of and input to one, before the seats
// are released and their hubs close.
func (e *Engine) stopBrowserScreens(ctx context.Context) {
	if e.browserFollowers != nil {
		e.browserFollowers.Close(context.WithoutCancel(ctx))
	}
	if e.stopViewServe != nil {
		if err := e.stopViewServe(context.WithoutCancel(ctx)); err != nil {
			log.WarnContext(ctx, "executor_browser_view_answerer_not_withdrawn", "error", err)
		}
		e.stopViewServe = nil
	}
	if e.stopInputServe != nil {
		if err := e.stopInputServe(context.WithoutCancel(ctx)); err != nil {
			log.WarnContext(ctx, "executor_browser_input_answerer_not_withdrawn", "error", err)
		}
		e.stopInputServe = nil
	}
}

// stopBrowserControls ends this node's following of its seats' browsers'
// control once the seats' release has closed their hubs, waiting for what a
// run's end handed it while the store is still there.
func (e *Engine) stopBrowserControls(ctx context.Context) {
	if e.browserControls != nil {
		e.browserControls.Close(context.WithoutCancel(ctx))
	}
}

// BrowserReader answers `executor_browser`: what state a seat's browser is in,
// from the run's record and the seat's holder. Nil on a node with no broker or
// no coordination store.
func (e *Engine) BrowserReader() *screen.Reader { return e.browserReader }

// BrowserFollowers feed a person's stream of a seat's browser from this node:
// one follower a watched job. Nil on a node with no broker, coordination store
// or fleet record.
func (e *Engine) BrowserFollowers() *screen.Followers { return e.browserFollowers }

// BrowserInputs asks the node holding a seat to carry out a person's hand-back
// of its browser or a batch of their input to it, whichever node that is. Nil
// on a node with no broker or no coordination store.
func (e *Engine) BrowserInputs() *control.Inputs { return e.browserInputs }

// BrowserControlClass is the coordination store's control of its seats'
// browsers, which a person's take, renewal and end are written to on this
// node: nil where the store offers none, which also serves its hubs no
// control ([Engine.armBrowserScreens]).
func (e *Engine) BrowserControlClass() coord.BrowserControls {
	if e.backends == nil {
		return nil
	}
	class, _ := e.backends.Coord.(coord.BrowserControls)
	return class
}
