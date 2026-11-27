package types

import "slices"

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
