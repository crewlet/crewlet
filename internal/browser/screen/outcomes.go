package screen

import (
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// ViewOutcome is what a person is told of a seat's browser, as each is
// decided where it is known: by the run's record, by whether the seat's holder
// answers, or by the hub there, of its relay ([judge]).
type ViewOutcome string

// The outcomes.
const (
	// OutcomeReady is a browser whose box's relay the hub hears.
	OutcomeReady ViewOutcome = "ready"
	// OutcomeLaunching is a launch its record says is still starting.
	OutcomeLaunching ViewOutcome = "launching"
	// OutcomeNotRunning is a launch its record does not run: no record, one
	// naming another launch, one whose ending is decided, or one in any other
	// status than running that keeps no box of it ([keepsBox]).
	OutcomeNotRunning ViewOutcome = "not_running"
	// OutcomeNoBrowser is a launch whose record names no browser.
	OutcomeNoBrowser ViewOutcome = "no_browser"
	// OutcomeWithheld is a browser its launch withheld, for the reason and
	// cause its record names.
	OutcomeWithheld ViewOutcome = "withheld"
	// OutcomeLiveViewUnavailable is a ready browser below the Chromium floor
	// a box's screen is shown at (browser.MinChromiumMajor).
	OutcomeLiveViewUnavailable ViewOutcome = "live_view_unavailable"
	// OutcomeBoxPaused is a box its record keeps, whatever the run's status
	// ([keepsBox]): paused, held by a park, or claimed by the run's
	// collection, which reads it and then pauses it.
	OutcomeBoxPaused ViewOutcome = "box_paused"
	// OutcomeOwnerSilent is a seat whose holder did not answer, or that
	// nothing holds.
	OutcomeOwnerSilent ViewOutcome = "owner_silent"
	// OutcomeHelperSilent is a browser whose box's relay the hub has not
	// heard for [RelaySilent].
	OutcomeHelperSilent ViewOutcome = "helper_silent"
)

// ViewOutcomes is every outcome this build decides.
var ViewOutcomes = []ViewOutcome{OutcomeReady, OutcomeLaunching, OutcomeNotRunning, OutcomeNoBrowser,
	OutcomeWithheld, OutcomeLiveViewUnavailable, OutcomeBoxPaused, OutcomeOwnerSilent, OutcomeHelperSilent}

// Valid reports whether this build decides the outcome.
func (o ViewOutcome) Valid() bool { return slices.Contains(ViewOutcomes, o) }

// StatusEnded is the status a not_running names for a run whose ending is
// decided (sandbox.PendingRun.Ending), whatever status its record still holds,
// as sandbox.StatusReplaced is for a launch a later one replaced: the record
// of a stopped or lost run says running until its job is over, and nobody is
// told not_running beside a status of running.
const StatusEnded = "ended"

// verdict is what a run's record says of its job's browser: the outcome where
// the record decides it, empty where the seat's holder does; for not_running,
// the record's status, sandbox.StatusReplaced or [StatusEnded]; the launch's
// browser as the record has it, nil where it names none of this launch's; and
// whether it runs the launch with a browser that relays its screen, the one
// launch a holder is asked to watch.
type verdict struct {
	outcome ViewOutcome
	status  string
	browser *Browser
	relays  bool
}

// judge is the one judge of a run's record, which the reader and the
// followers share (the package doc's "The query carries no page words"), over
// the record its caller already read (sandbox.LaunchStatus), in this order:
// not_running for no record or one naming another launch; then, each carrying
// the record's browser, not_running for one whose ending is decided;
// launching; a browser none, withheld or below the floor; box_paused wherever
// the record keeps the box ([keepsBox]), so a run its collection claimed, or
// one parked on a question, reads box_paused rather than gone; not_running for
// any other status than running; and otherwise the holder.
func judge(run sandbox.PendingRun, found bool, launch uuid.UUID) verdict {
	running, status := sandbox.LaunchStatus(run, found, launch.String())
	if !found || status == sandbox.StatusReplaced {
		return verdict{outcome: OutcomeNotRunning, status: status}
	}
	b := run.Launch.Browser
	v := verdict{browser: browserOf(b)}
	switch {
	case run.Ending != nil:
		// THE ENDING BEFORE THE STATUS: a stop or a loss closes the job's
		// opening, and its hub, before the job is over, while its record says
		// running until it is; and a decided ending never reverses
		// (sandbox.ErrRunEnding), so nothing of the launch is left to show.
		v.outcome, v.status = OutcomeNotRunning, StatusEnded
		return v
	case status == sandbox.StatusLaunching:
		// A LAUNCH STILL STARTING can name its browser already: its job's
		// attach records it before the run is marked running.
		v.outcome = OutcomeLaunching
		return v
	case sandbox.RelaysScreen(b):
	case b == nil:
		v.outcome = OutcomeNoBrowser
		return v
	case b.State != browser.EnsureReady:
		v.outcome = OutcomeWithheld
		return v
	default:
		v.outcome = OutcomeLiveViewUnavailable
		return v
	}
	// A BOX THE RECORD KEEPS IS NEVER ASKED OF THE HOLDER, a record running
	// again with its pause stamped (a claim handed back) among them: a paused
	// box relays nothing, and the record already decides what is shown.
	kept := keepsBox(run)
	v.relays = running && !kept
	if kept {
		v.outcome = OutcomeBoxPaused
	} else if !running {
		v.outcome, v.status = OutcomeNotRunning, status
	}
	return v
}

// keepsBox reports whether run's record keeps its box for what follows its
// launch: one it holds, paused or not, whatever its status
// (sandbox.PendingRun.HeldSince), or one its tail's claim still names, which
// the run's collection reads and then pauses, or an answer's resume relaunches
// into. HELD IS NOT ENOUGH: HeldSince reads a claim as holding its box only
// once the pause is stamped, as the reaper must, the claim being live work on
// the box; but a claimed record runs its launch no more, and the stamp lands
// only as the collection's read ends, which the session's size draws out, so a
// watch judged by it would end at the claim, short of the park that keeps it
// open. A job lost with a box nothing reads again
// (sandbox.LossCause.LeavesBox) keeps none (the package doc's "A viewer's node
// follows each job once").
func keepsBox(run sandbox.PendingRun) bool {
	if run.Lost != nil && !run.Lost.Cause.LeavesBox() {
		return false
	}
	if _, held := run.HeldSince(); held {
		return true
	}
	return run.Status == sandbox.StatusResumed && run.HasBox()
}

// word is the seat's holder's word on its job's browser, where the run's
// record leaves the outcome to it ([heard.word]): the outcome, the node of a
// silent holder, and whether it is the hub's own, ready or helper_silent, the
// one word its view is told beside.
type word struct {
	outcome ViewOutcome
	node    string
	own     bool
}

// told is what a person is told of a launch's browser before it is marked
// for them ([told.statusFor]): the outcome; for not_running, the record's
// status; the node of a silent holder; the record's browser; and the hub's
// view whose account of the box is told, nil wherever the hub's own word does
// not decide the outcome.
type told struct {
	outcome ViewOutcome
	status  string
	node    string
	browser *Browser
	hub     *View
}

// tell is the one teller, which the reader and the followers share: what the
// record's verdict v and the holder's word w tell a person, hub being the
// hub's newest view taken. The record's outcome stands where it decides one,
// with nothing of the holder's, since nothing asks the holder then and a park
// ends a person's hold; otherwise w's, its hub's account of the box (what the
// browser is doing, the check-in, the relay last heard, who watches and who
// controls it, and to a stream the file chooser and the select a hold lists)
// told beside the hub's own word alone, which a holder silent or serving no
// screen for the job does not give.
func tell(v verdict, w word, hub *View) told {
	t := told{outcome: v.outcome, status: v.status, browser: v.browser}
	if t.outcome == "" {
		t.outcome, t.node = w.outcome, w.node
		if w.own {
			t.hub = hub
		}
	}
	return t
}
