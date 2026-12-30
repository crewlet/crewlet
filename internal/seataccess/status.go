package seataccess

import "slices"

// LaneStatus is one seat's lane as one word: what the Agents tab draws on the
// row and what Ask Crewlet reads, computed here once so the two cannot word
// the same lane two ways. A draft's "Not saved" is the dashboard's alone.
type LaneStatus string

const (
	// StatusSyncing is a lane with steps to take while a sync of its
	// integration is running.
	StatusSyncing LaneStatus = "syncing"
	// StatusRefused is a lane whose last sync the vendor refused.
	StatusRefused LaneStatus = "refused"
	// StatusTryingAgain is a lane whose last sync failed on a fault that
	// nobody was asked to put right: the next one tries again.
	StatusTryingAgain LaneStatus = "trying_again"
	// StatusChangedAtVendor is a lane changed at the vendor by somebody
	// else: one the next sync restores, or an account turned off there,
	// which stays off until a person decides ([offByHand]).
	StatusChangedAtVendor LaneStatus = "changed_at_vendor"
	// StatusNeedsYou is a lane waiting on a person: a step only a person
	// takes, or a sync that ended waiting on one.
	StatusNeedsYou LaneStatus = "needs_you"
	// StatusNextSync is a lane with steps the next sync takes.
	StatusNextSync LaneStatus = "next_sync"
	// StatusInSync is a lane that is on and has nothing left to take.
	StatusInSync LaneStatus = "in_sync"
	// StatusOffAccountKept is a lane that is off whose account is kept.
	StatusOffAccountKept LaneStatus = "off_account_kept"
	// StatusOff is a lane that is off with no account.
	StatusOff LaneStatus = "off"
	// StatusUnconnected is a lane that is on at an integration that is not
	// ([Unconnected]), so nobody has access there and no sync gives it.
	StatusUnconnected LaneStatus = "unconnected"
	// StatusTurningOff is a lane that is on, or has steps to take, at an
	// integration that is being disconnected ([Answer.Disconnecting]).
	StatusTurningOff LaneStatus = "turning_off"
	// StatusDeparted is a seat that left the company document whose account
	// the ledger still records.
	StatusDeparted LaneStatus = "departed"
)

// LaneStatuses is every status, in the order [StatusOf] looks for them.
func LaneStatuses() []LaneStatus {
	return []LaneStatus{
		StatusDeparted, StatusTurningOff, StatusUnconnected, StatusSyncing, StatusRefused, StatusTryingAgain,
		StatusChangedAtVendor, StatusNeedsYou, StatusNextSync, StatusInSync, StatusOffAccountKept, StatusOff,
	}
}

// Valid reports whether s is a status this build words.
func (s LaneStatus) Valid() bool { return slices.Contains(LaneStatuses(), s) }

// Label is the status in the Agents tab's words, vendor naming who changed a
// lane at the vendor ("Changed at SSH").
func (s LaneStatus) Label(vendor string) string {
	switch s {
	case StatusSyncing:
		return "Syncing"
	case StatusRefused:
		return "Refused"
	case StatusTryingAgain:
		return "Trying again"
	case StatusChangedAtVendor:
		return "Changed at " + vendor
	case StatusNeedsYou:
		return "Needs you"
	case StatusNextSync:
		return "Next sync"
	case StatusInSync:
		return "In sync"
	case StatusOffAccountKept:
		return "Off, account kept"
	case StatusOff:
		return "Off"
	case StatusTurningOff:
		return "Turning off"
	case StatusUnconnected:
		// THE WORDS OF A MODULE'S AGENT that waits for the same (its setup's
		// `seats[].detail`).
		return "Waiting for " + vendor + " to be connected"
	case StatusDeparted:
		return "Agent left"
	}
	return string(s)
}

// StatusOf is one saved lane's status in answer a, whose integration may be
// unconnected, being disconnected or have a sync running, and departed a seat
// that left the document.
func StatusOf(a Answer, la LaneAnswer, departed bool) LaneStatus {
	pending := len(la.Plan) > 0
	switch {
	case departed:
		return StatusDeparted
	case a.Disconnecting && (la.Desired.Enabled || pending):
		// BEFORE EVERYTHING A SYNC DOES OR LEFT: none runs there any more, and what a
		// person would be asked to do is undone with the integration.
		return StatusTurningOff
	case a.Unconnected && la.Desired.Enabled:
		// BEFORE WHAT ITS LAST SYNC LEFT, which says nothing of now.
		return StatusUnconnected
	case a.Syncing && pending:
		return StatusSyncing
	case la.Sync != nil && la.Sync.Outcome == OutcomeFailed:
		if la.Sync.Error != nil && la.Sync.Error.Actor == ByCrewlet {
			return StatusTryingAgain
		}
		if la.Sync.Error != nil && la.Sync.Error.Unasked {
			return StatusNeedsYou
		}
		return StatusRefused
	case !la.Observed.ChangedByHandAt.IsZero() && pending:
		return StatusChangedAtVendor
	case offByHand(la.Desired, la.Observed):
		// WITH NOTHING PLANNED, and before what a sync ended waiting on, which is this.
		return StatusChangedAtVendor
	case la.Sync != nil && la.Sync.Outcome == OutcomeWaiting,
		slices.ContainsFunc(la.Plan, func(s Step) bool { return s.By == ByYou }):
		return StatusNeedsYou
	case pending:
		return StatusNextSync
	case la.Desired.Enabled:
		return StatusInSync
	case la.Observed.Exists:
		return StatusOffAccountKept
	}
	return StatusOff
}

// SetStatuses sets every seat's lane's Status and StatusLabel from the answer
// as it stands.
func (a *Answer) SetStatuses() {
	for i, seat := range a.Seats {
		for lane, la := range seat.Lanes {
			la.Status = StatusOf(*a, la, seat.Departed)
			la.StatusLabel = la.Status.Label(a.LaneName(lane))
			a.Seats[i].Lanes[lane] = la
		}
	}
}
