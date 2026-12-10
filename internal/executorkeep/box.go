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
	// BoxInPlace is the box the last turn left, kept where it ran.
	BoxInPlace BoxOutcome = "in_place"
	// BoxRestored is a box restored from the last turn's archived box.
	BoxRestored BoxOutcome = "restored"
	// BoxFresh is a new box on a fresh checkout.
	BoxFresh BoxOutcome = "fresh"
)

// BoxOutcomes are every outcome this build names.
var BoxOutcomes = []BoxOutcome{BoxInPlace, BoxRestored, BoxFresh}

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
)

// BoxLosses are every reason this build names.
var BoxLosses = []BoxLoss{BoxUnkept, BoxTaken, BoxElsewhere, BoxMismatch, BoxEvicted, BoxAged, BoxFailed}

// Valid reports whether l is one this build names.
func (l BoxLoss) Valid() bool { return slices.Contains(BoxLosses, l) }
