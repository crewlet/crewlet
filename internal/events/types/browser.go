package types

import (
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
)

// WatchEnd is how one person's watch of a seat's browser ended: the one
// vocabulary of a watch's ends, each decided where it is known (the follower
// of the watched job on the viewer's node, internal/browser/screen; the
// stream's hold on its credential; its reader), which the stream's end record
// and the watch's audit both say.
type WatchEnd string

// The ends of a watch.
const (
	// WatchClosed is the person's reader gone: their request ended.
	WatchClosed WatchEnd = "closed"
	// WatchNotRunning is the run's record no longer running the launch
	// watched: none left, another launch, or another status with no box held.
	WatchNotRunning WatchEnd = "not_running"
	// WatchNoBrowser is the run's record naming no browser to watch: none,
	// one its launch withheld, or one below the Chromium floor.
	WatchNoBrowser WatchEnd = "no_browser"
	// WatchRefused is the person no longer allowed to watch, refused as a
	// request presenting their credential would be now.
	WatchRefused WatchEnd = "refused"
	// WatchDraining is the node serving the stream draining.
	WatchDraining WatchEnd = "draining"
	// WatchTooSlow is a reader cut for reading slower than the stream's pace.
	WatchTooSlow WatchEnd = "too_slow"
	// WatchFailed is a stream that could not go on: its follower could not
	// listen, or whether the person may watch could not be decided again.
	WatchFailed WatchEnd = "failed"
	// WatchSuperseded is the person's newer stream of the job on the node,
	// past the streams one person keeps, ending their oldest.
	WatchSuperseded WatchEnd = "superseded"
)

// WatchEnds is every end this build records.
func WatchEnds() []WatchEnd {
	return []WatchEnd{WatchClosed, WatchNotRunning, WatchNoBrowser, WatchRefused, WatchDraining, WatchTooSlow,
		WatchFailed, WatchSuperseded}
}

// Valid reports whether this build records the end.
func (e WatchEnd) Valid() bool { return slices.Contains(WatchEnds(), e) }

func init() {
	events.Register[ExecutorBrowserWatched]()
	events.Register[ExecutorBrowserControlled]()
	events.Register[AgentTurnBrowserHeld]()
}

// WatchPhase is which end of one person's watch of a seat's browser a record
// is: its start, recorded before the seat's holder is asked, or its end.
type WatchPhase string

// The two records of a watch.
const (
	WatchStarted WatchPhase = "started"
	WatchEnded   WatchPhase = "ended"
)

// Valid reports whether p is a phase a watch records.
func (p WatchPhase) Valid() bool { return p == WatchStarted || p == WatchEnded }

// ExecutorBrowserWatched is one person's watch of a seat's browser, recorded
// twice, as it starts and as it ends: who watched, through which credential,
// whose browser and which run's job, how the watch ended and how long it
// lasted. Published by the node serving the stream, with [OperatorSource] on
// its envelope. NOTHING THE BOX SHOWED: a page's words and pixels stay with
// the person who watched them.
//
// THE RUN IS `run_turn_id`, NEVER `turn_id`, which the store promotes to the
// row's turn: a person's watch is no part of the turn it watched.
type ExecutorBrowserWatched struct {
	// ActorName, ActorKind and OperatorID are the watcher in the three halves
	// of [OperatorActed.ActorName].
	ActorName  string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	OperatorID string `json:"operator_id"`

	// Phase is which end of the watch this record is, and Session the watch
	// both records name.
	Phase   WatchPhase `json:"phase"`
	Session string     `json:"session"`

	// Agent and AgentHandle are the seat whose browser was watched, and
	// RunTurnID and LaunchID the run and its job.
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RunTurnID   string `json:"run_turn_id"`
	LaunchID    string `json:"launch_id"`

	// EndedBy is how the watch ended and DurationMS how long it lasted, ""
	// and 0 on its start.
	EndedBy    WatchEnd `json:"ended_by"`
	DurationMS int64    `json:"duration_ms"`
}

// EventType is the "executor_browser_watched" wire type.
func (ExecutorBrowserWatched) EventType() string { return "executor_browser_watched" }

// Actor is the person who watched.
func (e ExecutorBrowserWatched) Actor() string { return e.ActorName }

// AgentID is the seat whose browser was watched.
func (e ExecutorBrowserWatched) AgentID() string { return e.Agent }

// SummaryFor says whose browser was watched and, at the end, for how long and
// how the watch ended; never anything the box showed.
func (e ExecutorBrowserWatched) SummaryFor(actor string) string {
	if e.Phase == WatchStarted {
		return lead(actor, "started watching "+e.AgentHandle+"'s browser")
	}
	took := (time.Duration(e.DurationMS) * time.Millisecond).Round(time.Second)
	return lead(actor, "stopped watching "+e.AgentHandle+"'s browser after "+took.String()+": "+
		watchEndWords[e.EndedBy])
}

// watchEndWords is how a watch's end is said in its record's summary.
var watchEndWords = map[WatchEnd]string{
	WatchClosed:     "they closed it",
	WatchNotRunning: "the run no longer ran that job",
	WatchNoBrowser:  "the job had no browser to show",
	WatchRefused:    "they could no longer watch it",
	WatchDraining:   "the node serving it was draining",
	WatchTooSlow:    "it was read slower than the stream's pace",
	WatchFailed:     "the stream could not go on",
	WatchSuperseded: "a newer stream of theirs replaced it",
}

// ControlPhase is which gesture of a person's control of a seat's browser a
// record is.
type ControlPhase string

// The gestures of a person's control a record names.
const (
	// ControlPhaseTaken is a take that began a tenure, one record however often
	// the take is asked again: a retry keeps the tenure and its record.
	ControlPhaseTaken ControlPhase = "taken"
	// ControlPhaseReleased is a tenure let go by its owner's gesture: their
	// release, or their take that failed unanswered, let go for them.
	ControlPhaseReleased ControlPhase = "released"
	// ControlPhaseRevoked is a tenure a renewal, a hand-back or a batch of
	// input ended because the person may no longer control the browser.
	ControlPhaseRevoked ControlPhase = "revoked"
	// ControlPhaseHandedBack is a tenure its owner handed back to the agent,
	// saying whether they did what they took it for, whichever node wrote the
	// end.
	ControlPhaseHandedBack ControlPhase = "handed_back"
)

// ControlPhases is every phase this build records.
func ControlPhases() []ControlPhase {
	return []ControlPhase{ControlPhaseTaken, ControlPhaseReleased, ControlPhaseRevoked, ControlPhaseHandedBack}
}

// Valid reports whether this build records the phase.
func (p ControlPhase) Valid() bool { return slices.Contains(ControlPhases(), p) }

// ExecutorBrowserControlled is one gesture of a person's control of a seat's
// browser, recorded by the node serving it (internal/api/browserapi): who,
// through which credential, whose browser, which run's job and the tenure's
// epoch, and on a hand-back what they said they did and whether they left a
// note. Published with [OperatorSource] on its envelope. NOTHING THE BOX
// SHOWED, NO INPUT AND NO NOTE: what the person did in the browser is the
// hold's trace ([AgentTurnBrowserHeld]), which alone keeps their note. The run
// is `run_turn_id`, for [ExecutorBrowserWatched]'s reason.
type ExecutorBrowserControlled struct {
	// ActorName, ActorKind and OperatorID are the person in the three halves
	// of [OperatorActed.ActorName].
	ActorName  string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	OperatorID string `json:"operator_id"`

	Phase ControlPhase `json:"phase"`

	// Agent and AgentHandle are the seat whose browser it is, RunTurnID and
	// LaunchID the run and its job, and Epoch the tenure.
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RunTurnID   string `json:"run_turn_id"`
	LaunchID    string `json:"launch_id"`
	Epoch       int64  `json:"epoch"`

	// Result is what the person said they did, and Noted whether they left
	// the agent a note, on [ControlPhaseHandedBack] alone: never the note.
	Result browser.HandBackResult `json:"result,omitempty"`
	Noted  bool                   `json:"noted,omitempty"` //wiregate:absent-is-false only a hand-back that left a note is marked
}

// EventType is the "executor_browser_controlled" wire type.
func (ExecutorBrowserControlled) EventType() string { return "executor_browser_controlled" }

// Actor is the person who took or let go of the browser.
func (e ExecutorBrowserControlled) Actor() string { return e.ActorName }

// AgentID is the seat whose browser it is.
func (e ExecutorBrowserControlled) AgentID() string { return e.Agent }

// SummaryFor says whose browser the person took, let go of or handed back,
// and on a hand-back what they said they did and whether they left a note,
// never its words: a phase this build does not know, a newer peer's, as no
// more than that they controlled it.
func (e ExecutorBrowserControlled) SummaryFor(actor string) string {
	switch e.Phase {
	case ControlPhaseTaken:
		return lead(actor, "took control of "+e.AgentHandle+"'s browser")
	case ControlPhaseReleased:
		return lead(actor, "let go of "+e.AgentHandle+"'s browser")
	case ControlPhaseRevoked:
		return lead(actor, "lost control of "+e.AgentHandle+"'s browser: they may no longer control it")
	case ControlPhaseHandedBack:
		said := "handed " + e.AgentHandle + "'s browser back"
		if e.Noted {
			said += " with a note"
		}
		if did := e.Result.Said(); did != "" {
			said += ", saying they " + did
		}
		return lead(actor, said)
	}
	return lead(actor, "controlled "+e.AgentHandle+"'s browser")
}

// AgentTurnBrowserHeld is one person's hold of a seat's browser in a turn,
// traced once it ended by the node holding the seat (internal/browser/control):
// whose turn and which job, who held it, by their seat's handle, from when to
// when, both the store's instants, and how it ended; when the box first told
// that node it held the agent off, by its clock, and whether the job's model
// connection was there throughout; the box's report of the hold, where it
// came: the calls it refused, whether it cut one off, the origins the tabs
// went to and the tabs opened and closed, and how many hubs stated it; and how
// fast the person's input showed. Every word of the box's is its claim,
// bounded as its wire bounds it, and shown as plain text.
type AgentTurnBrowserHeld struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`
	TurnID      string `json:"turn_id"`
	// WorkKey is the unit of work the turn was dispatched for — see
	// [AgentPhaseCompleted.WorkKey] and ADR-0017.
	WorkKey  string `json:"work_key,omitempty"`
	LaunchID string `json:"launch_id"`
	Epoch    int64  `json:"epoch"`

	// Person is who held the browser, by their seat's handle.
	Person  string                  `json:"person" untrusted:"name"`
	From    time.Time               `json:"from"`
	To      time.Time               `json:"to"`
	EndedBy coord.BrowserControlEnd `json:"ended_by"`
	// Result and Note are what the person said as they handed the browser
	// back, where the node holding the seat ended the hold so itself: their
	// word on what they did with it, and their note, at most
	// browser.MaxNoteChars characters, empty where they left none. A hold
	// ended any other way carries neither. The note is on no other record.
	Result browser.HandBackResult `json:"result,omitempty"`
	Note   string                 `json:"note,omitempty" untrusted:"fence"`
	// ArmedAt is when the box first told the node tracing the hold that it
	// held the agent off, by that node's clock, zero where it never did;
	// AgentHeldOff whether the check-ins that node took said the agent's
	// model connection held the browser throughout, so the hold had an agent
	// to keep off, false where none came.
	ArmedAt      time.Time `json:"armed_at,omitzero"`
	AgentHeldOff bool      `json:"agent_held_off"`

	// BoxReport is whether the box's report came; the rest is it, zero
	// where it did not.
	BoxReport    bool                  `json:"box_report"`
	ModelRefused int64                 `json:"model_refused"`
	Cut          bool                  `json:"cut"`
	Origins      []string              `json:"origins" untrusted:"name"`
	TabsOpened   []browser.ReportedTab `json:"tabs_opened"`
	TabsClosed   []browser.ReportedTab `json:"tabs_closed"`
	TabsMore     int64                 `json:"tabs_more"`
	Hubs         int64                 `json:"hubs"`

	// Latency is how fast the person's input showed, from the samples the
	// node tracing the hold took of it: null where it took none.
	Latency *HoldLatency `json:"latency"`
}

// HoldLatency is how fast a person's input to a seat's browser showed during
// one hold, by two measures on two clocks, never compared: KeyToPaint, their
// panel's, from the first thing they did of a batch but move the pointer, or
// their word where it waited on one, to the first paint showing it; and Box,
// the box's, from its relay handing over the newest batch a tag lists to the
// frame it tags. Each is null without a sample.
type HoldLatency struct {
	KeyToPaint *LatencyMeasure `json:"key_to_paint"`
	Box        *LatencyMeasure `json:"box"`
}

// LatencyMeasure is one measure's figures in milliseconds over its newest
// samples, at most internal/browser/control's MaxHoldSamples: how many, and
// their p50 and p95 by nearest rank, each a sample.
type LatencyMeasure struct {
	Samples int   `json:"samples"`
	P50MS   int64 `json:"p50_ms"`
	P95MS   int64 `json:"p95_ms"`
}

// EventType is the "agent_turn_browser_held" wire type.
func (AgentTurnBrowserHeld) EventType() string { return "agent_turn_browser_held" }

// Role is the seat whose browser was held.
func (e AgentTurnBrowserHeld) Role() string { return e.RoleName }

// AgentID is the instance whose browser was held.
func (e AgentTurnBrowserHeld) AgentID() string { return e.Agent }

// SummaryFor names who held the browser, from when to when in hours and
// minutes UTC, and how it ended, a hand-back with what the person said they
// did, never their note: an end or a result this build does not know, a newer
// peer's, as no more than that it ended, or that they handed it back.
func (e AgentTurnBrowserHeld) SummaryFor(actor string) string {
	how, ok := heldEndWords[e.EndedBy]
	if !ok {
		how = "it ended"
	}
	if said := e.Result.Said(); e.EndedBy == coord.ControlHandedBack && said != "" {
		how += ", saying they " + said
	}
	return lead(actor, "had its browser held by "+e.Person+" from "+e.From.UTC().Format("15:04")+" to "+
		e.To.UTC().Format("15:04")+" UTC: "+how)
}

// heldEndWords is how a hold's end is said in its record's summary.
var heldEndWords = map[coord.BrowserControlEnd]string{
	coord.ControlReleased:   "they let it go",
	coord.ControlHandedBack: "they handed it back",
	coord.ControlLapsed:     "their control timed out",
	coord.ControlIdle:       "it sat idle past the limit",
	coord.ControlJobEnded:   "the job ended under it",
	coord.ControlRevoked:    "they lost the right to control it",
}
