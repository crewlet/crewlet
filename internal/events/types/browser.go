package types

import (
	"slices"
	"time"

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
