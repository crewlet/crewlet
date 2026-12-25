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
	// sibling ended first, the node's budget had no room, or its record went
	// without saying why.
	BoxUnkept BoxLoss = "not_kept"
	// BoxTaken is when another run took it first: another turn continuing the same
	// session, one whose launch was cut, or a launch of the same turn under a newer
	// lease of its seat.
	BoxTaken BoxLoss = "taken"
	// BoxElsewhere is when it is kept on another node than the one launching.
	BoxElsewhere BoxLoss = "elsewhere"
	// BoxGone is when it was kept here and its home is gone from the node's
	// disk (a removal by hand, or a volume replaced or wiped, every record with
	// it), or when a kubernetes home's claim was deleted outside the engine.
	BoxGone BoxLoss = "gone"
	// BoxUnknownHost is when the launch cannot know where it is kept: while a
	// node applying the executor log reads no end naming the keeping node, no
	// end names it, so a launch here finding no record of it says so.
	BoxUnknownHost BoxLoss = "unknown_host"
	// BoxMismatch is when the launch's harness, cell, image or setup no longer
	// match the box's, so the box was deleted.
	BoxMismatch BoxLoss = "mismatch"
	// BoxEvicted is when the node's kept-box budget or free disk evicted it,
	// or a new box's claim the namespace's quota refused did.
	BoxEvicted BoxLoss = "evicted"
	// BoxAged is when it passed the age a box is continued in.
	BoxAged BoxLoss = "aged"
	// BoxFailed is when its record could not be read or taken, the taken box
	// could not be started and set up again, or the node keeping it could not
	// be asked to seal it.
	BoxFailed BoxLoss = "failed"
	// BoxArchiveMissing is when its sealed archive's object could not be
	// read whole: gone from the store, or not what its record names.
	BoxArchiveMissing BoxLoss = "archive_missing"
	// BoxTooLarge is when it sealed past [BoxArchiveMaxBytes], so it was
	// deleted rather than moved.
	BoxTooLarge BoxLoss = "too_large"
	// BoxArchiveOff is when it is kept on another node and the company's
	// object store keeps no archive (only s3 does), so it could not move.
	BoxArchiveOff BoxLoss = "archive_off"
	// BoxRestoreBusy is when it was sealed to move and every restore the
	// launching node runs at once stayed busy past the launch's wait
	// (internal/sandbox's RestoreWait).
	BoxRestoreBusy BoxLoss = "restore_busy"
	// BoxArchiveSlow is when it is kept on another node, which the launch
	// asked to seal it to move, and no answer came within the launch's wait
	// (internal/engine's boxArchiveWait).
	BoxArchiveSlow BoxLoss = "archive_slow"
	// BoxKeeperBusy is when the node keeping it sealed nothing for the ask:
	// another asked seal waited there already, or the seals ahead of this one
	// outlasted the wait.
	BoxKeeperBusy BoxLoss = "keeper_busy"
	// BoxKeeperRefused is when the node keeping it refused the ask, or
	// answered with nothing the asking node believes.
	BoxKeeperRefused BoxLoss = "keeper_refused"
	// BoxKeeperWithdrawn is when the node keeping it stopped answering asks,
	// draining or restarting, before it sealed it.
	BoxKeeperWithdrawn BoxLoss = "keeper_withdrawn"
	// BoxKeeperGone is when no process of the node keeping it took the ask:
	// no engine runs on the node, or its build seals no box on ask.
	BoxKeeperGone BoxLoss = "keeper_gone"
	// BoxSetupUnknown is when what its setup left at its harness's memory
	// directories, files or links, can't be told from what a run did, so its
	// take could not bring them back to the setup's.
	BoxSetupUnknown BoxLoss = "setup_unknown"
	// BoxClaimUnreachable is when its home is kept on a kubernetes claim and
	// no pod mounting the claim started within the take's wait: its volume's
	// node is gone or full, or its zone has no room. The claim is deleted.
	BoxClaimUnreachable BoxLoss = "claim_unreachable"
	// BoxUnstartable is when the launches that took it failed in it as often as a kept box
	// is tried (internal/sandbox's maxKeptCuts), and a job started in a new one beside it.
	BoxUnstartable BoxLoss = "unstartable"
)

// BoxArchiveMaxBytes is the most one sealed box archive may hold: 1,280 MiB,
// a Go build's measured home (1,253 MB sealed) with a little room. A box
// sealing past it is deleted ([BoxTooLarge]), since a larger one costs its next
// turn more to fetch than to rebuild; config.BoxArchiveBytesPerSeatFloor equals
// it, and a test in internal/executordomain holds the two together.
const BoxArchiveMaxBytes int64 = 1280 << 20

// BoxLosses are every reason this build names.
var BoxLosses = []BoxLoss{BoxUnkept, BoxTaken, BoxElsewhere, BoxGone, BoxUnknownHost, BoxMismatch, BoxEvicted, BoxAged,
	BoxFailed, BoxArchiveMissing, BoxTooLarge, BoxArchiveOff, BoxRestoreBusy, BoxArchiveSlow, BoxKeeperBusy,
	BoxKeeperRefused, BoxKeeperWithdrawn, BoxKeeperGone, BoxSetupUnknown, BoxClaimUnreachable,
	BoxUnstartable}

// Valid reports whether l is one this build names.
func (l BoxLoss) Valid() bool { return slices.Contains(BoxLosses, l) }
