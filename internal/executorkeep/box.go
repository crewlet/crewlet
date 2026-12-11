package executorkeep

import "slices"

// A CONVERSATION'S NEXT TURN SAYS WHICH BOX IT RAN IN, AND WHY NOT ITS LAST
// TURN'S (ADR-0204): [BoxOutcome] is which, [BoxLoss] why. Not a [Loss]: the
// session is continued either way, restored into whichever box the turn got,
// so a box not kept burns no session_carry objective.

// BoxOutcome is which box a conversation's next turn continued its last turn's
// session in.
type BoxOutcome string

const (
	// BoxInPlace is the box the last turn left, kept where it ran, started
	// again as it was stopped.
	BoxInPlace BoxOutcome = "in_place"
	// BoxRecreated is the box the last turn left, its container made again
	// from its image over the home it kept, the container's own having gone:
	// what the last turn wrote outside the home went with it.
	BoxRecreated BoxOutcome = "recreated"
	// BoxRestored is a box restored from the last turn's archived box.
	BoxRestored BoxOutcome = "restored"
	// BoxFresh is a new box on a fresh checkout.
	BoxFresh BoxOutcome = "fresh"
)

// BoxOutcomes are every outcome this build names.
var BoxOutcomes = []BoxOutcome{BoxInPlace, BoxRecreated, BoxRestored, BoxFresh}

// Valid reports whether o is one this build names.
func (o BoxOutcome) Valid() bool { return slices.Contains(BoxOutcomes, o) }

// BoxLoss is why a conversation's next turn did not run in the box its last
// turn left.
type BoxLoss string

const (
	// BoxUnkept is when the last turn's box was not kept: the turn served no
	// conversation, its cell keeps none, its session was not kept, a later
	// sibling ended first, or the node's budget had no room.
	BoxUnkept BoxLoss = "not_kept"
	// BoxTaken is when another turn continuing the same session took it first.
	BoxTaken BoxLoss = "taken"
	// BoxElsewhere is when it is kept on another node than the one launching.
	BoxElsewhere BoxLoss = "elsewhere"
	// BoxGone is when it was kept here and its home is gone from the node's
	// disk: a volume replaced or wiped, or a removal by hand.
	BoxGone BoxLoss = "gone"
	// BoxUnknownHost is when the launch cannot know where it is kept: while a
	// node applying the executor log reads no end naming the keeping node, no
	// end names it, so a launch here finding no record of it says so.
	BoxUnknownHost BoxLoss = "unknown_host"
	// BoxMismatch is when the launch's harness, cell, image or setup no longer
	// match the box's, so the box was deleted.
	BoxMismatch BoxLoss = "mismatch"
	// BoxEvicted is when the node's kept-box budget or free disk evicted it.
	BoxEvicted BoxLoss = "evicted"
	// BoxAged is when it passed the age a box is continued in.
	BoxAged BoxLoss = "aged"
	// BoxFailed is when its record could not be read or taken, or the taken
	// box could not be started and set up again.
	BoxFailed BoxLoss = "failed"
	// BoxNodeGone is when it is kept on another node that is no longer live,
	// so nothing could seal it for this one.
	BoxNodeGone BoxLoss = "node_gone"
	// BoxArchiveSlow is when the node keeping it did not seal it within the
	// launch's wait, so the turn went on without it.
	BoxArchiveSlow BoxLoss = "archive_slow"
	// BoxArchiveMissing is when its sealed archive's object could not be
	// read whole: gone from the store, or not what its record names.
	BoxArchiveMissing BoxLoss = "archive_missing"
	// BoxTooLarge is when it sealed past [BoxArchiveMaxBytes], so it was
	// deleted rather than moved.
	BoxTooLarge BoxLoss = "too_large"
	// BoxOverBudget is when its archive was released for a newer one past
	// the seat's box archive budget.
	BoxOverBudget BoxLoss = "seat_budget"
	// BoxArchiveOff is when it is kept on another node and the company's
	// object store keeps no archive (only s3 does), so it could not move.
	BoxArchiveOff BoxLoss = "archive_off"
)

// BoxArchiveMaxBytes is the most one sealed box archive may hold: 1,280 MiB,
// a Go build's measured home (1,253 MB sealed) with a little room. A box
// sealing past it is deleted ([BoxTooLarge]), since a larger one costs its next
// turn more to fetch than to rebuild; config.BoxArchiveBytesPerSeatFloor equals
// it, and a test in internal/executordomain holds the two together.
const BoxArchiveMaxBytes int64 = 1280 << 20

// BoxLosses are every reason this build names.
var BoxLosses = []BoxLoss{BoxUnkept, BoxTaken, BoxElsewhere, BoxGone, BoxUnknownHost, BoxMismatch, BoxEvicted, BoxAged,
	BoxFailed, BoxNodeGone, BoxArchiveSlow, BoxArchiveMissing, BoxTooLarge, BoxOverBudget, BoxArchiveOff}

// Valid reports whether l is one this build names.
func (l BoxLoss) Valid() bool { return slices.Contains(BoxLosses, l) }
