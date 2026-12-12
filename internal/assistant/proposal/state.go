package proposal

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// TTL is how long a proposal waits on its person: fifteen minutes, long
// enough to read a change and check it against the screen it is about, short
// enough that the object it previewed has rarely moved (ADR-0051). Its expiry
// is a [fleettime.Lapse] on [windowClock]: never honoured late by any node,
// and at most 4·iam.WindowClockErr and the second it is held to early.
const TTL = 15 * time.Minute

// windowClock is c held to iam.WindowClockErr, the cap every window ADR-0203
// lists keeps: the ONE place this package caps a clock, so the mint and every
// judge of an expiry read the fleet's time alike, and no caller hands a judge
// an uncapped clock.
func windowClock(c fleettime.Clock) fleettime.Clock { return c.WithinAtMost(iam.WindowClockErr) }

// BrowserClaimWindow is how long a browser call waits for the tab holding its
// scope to claim it: thirty seconds, room for a drawer whose stream dropped
// to reconnect (its backoff reaches a few seconds) while a call nobody can
// run is still told to the model soon enough for it to guide the person
// instead (ADR-0186). Past it a claim is refused and the call lapses.
const BrowserClaimWindow = 30 * time.Second

// ClaimBy is when a browser call's claim window closes.
func ClaimBy(p assistantdomain.Proposal) time.Time { return p.CreatedAt.Add(BrowserClaimWindow) }

// The report windows of a claimed browser call: how long the tab holding its
// scope may take to report. A read or a step may wait on the desktop app's own
// question to the person, which gives up at two minutes, so three; a hand-off
// waits on the person signing in, a second factor included, so fifteen.
const (
	BrowserStepWindow    = 3 * time.Minute
	BrowserHandoffWindow = 15 * time.Minute
)

// ReportBy is when a claimed browser call's report window closes, counted from
// its claim.
func ReportBy(p assistantdomain.Proposal) time.Time {
	claimed := p.DecidedAt
	if claimed.IsZero() {
		claimed = p.CreatedAt
	}
	if p.Path == wire.BrowserActionPath+string(wire.BrowserHandoff) {
		return claimed.Add(BrowserHandoffWindow)
	}
	return claimed.Add(BrowserStepWindow)
}

// BrowserLapseGrace is how long past its claim or report window a browser
// call still holds its turn against the expiry backstop: fifteen seconds, room
// for a tab's own report at the window (an unanswered one two seconds after
// it) and that report sent again at most twice, each after the wait the
// engine names (two seconds for a decision nobody could confirm), so the turn
// is resumed with what happened rather than closed expired.
const BrowserLapseGrace = 15 * time.Second

// BrowserCutoffs are the instants at now past which a browser call no longer
// holds its turn: [Lapsed]'s claim and report windows, each with its grace,
// as the expiry backstop's nomination reads them.
func BrowserCutoffs(now time.Time) assistantdomain.BrowserCutoffs {
	grace := now.Add(-BrowserLapseGrace)
	return assistantdomain.BrowserCutoffs{
		Unclaimed:   grace.Add(-BrowserClaimWindow),
		Step:        grace.Add(-BrowserStepWindow),
		Handoff:     grace.Add(-BrowserHandoffWindow),
		HandoffPath: wire.BrowserActionPath + string(wire.BrowserHandoff),
	}
}

// UnknownAfter is how long an approved or executing proposal may go without a
// settlement before it reads as unknown: two minutes, twice the exec grant's
// sixty-second lifetime, so a write still in flight on its grant is never
// called unknown while it can still land, and a node that died mid-write is
// offered a Retry within a minute of the grant that carried it ending.
const UnknownAfter = 2 * time.Minute

// Event is what moves a proposal.
type Event string

const (
	// EventApprove is the person's approval, arbitrated.
	EventApprove Event = "approve"
	// EventDecline is the person's decline.
	EventDecline Event = "decline"
	// EventStop is the person stopping the turn the proposal parked.
	EventStop Event = "stop"
	// EventExpire is the expiry passing with nobody deciding.
	EventExpire Event = "expire"
	// EventStale is an approval finding the object moved since its preview.
	EventStale Event = "stale"
	// EventExecute is the server sending an approved write.
	EventExecute Event = "execute"
	// EventClaim is the page claiming an approved page action.
	EventClaim Event = "claim"
	// EventApplied is the write landing (the act route answered applied or
	// pending), or the page reporting it applied the action.
	EventApplied Event = "applied"
	// EventRefused is the write refused, or the page reporting it could not
	// apply the action.
	EventRefused Event = "refused"
	// EventUnknown is a write whose outcome nobody can confirm.
	EventUnknown Event = "unknown"
	// EventRetry is the person sending an unknown write again, under the
	// same operation key.
	EventRetry Event = "retry"
	// EventPageStale is the page reporting its revision moved.
	EventPageStale Event = "page_stale"
	// EventWithdrawn is an approval finding that the person no longer holds
	// an app the proposing turn read through: nothing is sent, and the turn
	// does not carry on.
	EventWithdrawn Event = "withdrawn"
	// EventUnanswered is a browser call no tab claimed within
	// [BrowserClaimWindow]: nothing ran, and the turn is told so.
	EventUnanswered Event = "unanswered"
)

// Events are every event, in declaration order.
var Events = []Event{
	EventApprove, EventDecline, EventStop, EventExpire, EventStale, EventExecute,
	EventClaim, EventApplied, EventRefused, EventUnknown, EventRetry, EventPageStale,
	EventWithdrawn, EventUnanswered,
}

// Valid reports whether e is an event this build knows.
func (e Event) Valid() bool { return slices.Contains(Events, e) }

// move is one legal transition.
type move struct {
	from  wire.ProposalState
	event Event
}

// moves is THE STATE MACHINE (ADR-0051): every legal transition, and nothing
// else. A settled state has no row, so nothing leaves it; unknown is not
// settled, and its one way out is a Retry.
var moves = map[move]wire.ProposalState{
	{wire.ProposalProposed, EventApprove}: wire.ProposalApproved,
	{wire.ProposalProposed, EventDecline}: wire.ProposalDeclined,
	{wire.ProposalProposed, EventStop}:    wire.ProposalDeclined,
	{wire.ProposalProposed, EventExpire}:  wire.ProposalExpired,
	{wire.ProposalProposed, EventStale}:   wire.ProposalStale,
	// An approval that found the person's access to what the turn read
	// withdrawn: refused before anything is sent.
	{wire.ProposalProposed, EventWithdrawn}: wire.ProposalFailed,

	{wire.ProposalApproved, EventExecute}: wire.ProposalExecuting,
	{wire.ProposalApproved, EventClaim}:   wire.ProposalApplying,
	// A page claiming an action from a screen whose revision moved since
	// the action was prepared: it is never applied.
	{wire.ProposalApproved, EventPageStale}: wire.ProposalStale,
	// An approval whose node died before it sent the write: nothing can say
	// whether it was sent, so it is unknown and offered a Retry.
	{wire.ProposalApproved, EventUnknown}: wire.ProposalUnknown,
	// A browser call no tab claimed in time: it never ran.
	{wire.ProposalApproved, EventUnanswered}: wire.ProposalFailed,
	// The person stopping a turn whose browser call no tab has claimed yet:
	// it never runs.
	{wire.ProposalApproved, EventStop}: wire.ProposalDeclined,

	{wire.ProposalExecuting, EventApplied}: wire.ProposalApplied,
	{wire.ProposalExecuting, EventRefused}: wire.ProposalFailed,
	{wire.ProposalExecuting, EventUnknown}: wire.ProposalUnknown,

	{wire.ProposalUnknown, EventRetry}: wire.ProposalExecuting,

	{wire.ProposalApplying, EventApplied}:   wire.ProposalApplied,
	{wire.ProposalApplying, EventPageStale}: wire.ProposalStale,
	{wire.ProposalApplying, EventRefused}:   wire.ProposalFailed,
}

// ErrIllegalMove reports a transition the state machine does not allow.
var ErrIllegalMove = errors.New("proposal: the state machine allows no such move")

// Next is the state event moves a proposal in from to, or [ErrIllegalMove].
func Next(from wire.ProposalState, e Event) (wire.ProposalState, error) {
	to, ok := moves[move{from, e}]
	if !ok {
		return "", fmt.Errorf("%w: %s from %s", ErrIllegalMove, e, from)
	}
	return to, nil
}

// Allowed reports whether some event moves a proposal from from to to: the
// question a recorded move answers, which [Next] answers by event.
func Allowed(from, to wire.ProposalState) bool {
	for m, target := range moves {
		if m.from == from && target == to {
			return true
		}
	}
	return false
}

// Expired reports whether a proposal expiring at expires has expired on c,
// the fleet's time held to [windowClock]: never later than expires.
func Expired(expires fleettime.Lapse, c fleettime.Clock) bool {
	return expires.Passed(windowClock(c))
}

// ExpiredBy is the instant every expiry at or before which has [Expired] on
// c: the bound a store's query selects expired proposals by, `expires_at <= ?`
// selecting exactly those Expired would.
func ExpiredBy(c fleettime.Clock) time.Time { return windowClock(c).LapsesPassedBy() }

// ExpiresIn is the most time left before expires has [Expired] on c, zero once
// it has: a DOOR (fleettime's package doc) for a local timer that must fire no
// later than the proposal expires.
func ExpiresIn(expires fleettime.Lapse, c fleettime.Clock) time.Duration {
	return expires.Until(windowClock(c))
}

// Within reports whether p is still within its lifetime ([TTL]) on c,
// whatever its state: an applied proposal's lifetime is how long its change
// counts as just made.
func Within(p assistantdomain.Proposal, c fleettime.Clock) bool { return !Expired(p.ExpiresAt, c) }

// StateNow is the state a stored proposal is in now, with the two states
// nobody records the instant they become true decided here: a proposed
// proposal past its expiry on c ([Expired]) is expired, and an approved or
// executing SERVER write with no settlement [UnknownAfter] after its last move
// at now is unknown. A page action is never unknown: nothing durable was
// sent, so an approved one nobody claimed is still the page's to apply, and
// its turn ends with its own expiry.
//
// THE ONE READING every surface renders a proposal card by, so a reload, a
// stream attach and an approval all agree on what a card offers. One decision
// passes one [fleettime.Clock.Pinned] reading.
func StateNow(p assistantdomain.Proposal, c fleettime.Clock, now time.Time) wire.ProposalState {
	switch p.State {
	case wire.ProposalProposed:
		if Expired(p.ExpiresAt, c) {
			return wire.ProposalExpired
		}
	case wire.ProposalApproved, wire.ProposalExecuting:
		if p.Scope != wire.ScopeServer {
			break
		}
		since := p.DecidedAt
		if since.IsZero() {
			since = p.CreatedAt
		}
		if !now.Before(since.Add(UnknownAfter)) {
			return wire.ProposalUnknown
		}
	}
	return p.State
}

// Lapsed reports whether a parked turn waits on nothing any more: none of its
// proposals (ps, the turn's own) can still move it. Each one is settled
// ([StateNow] on c and now), is a page action approved or applying past its
// expiry on c, which the page never reported, or is a browser call no tab
// claimed within [BrowserClaimWindow] or reported within its report window
// ([ReportBy]), each with its grace, at now. A server write in doubt
// (unknown) is NOT lapsed: the person's Retry still settles it, and the turn
// waits for that.
//
// THE ONE RULE every place that ends a parked turn as expired reads: a Start
// in its conversation, a reload, an expired decision and the reaper's
// backstop.
func Lapsed(ps []assistantdomain.Proposal, c fleettime.Clock, now time.Time) bool {
	for _, p := range ps {
		switch state := StateNow(p, c, now); {
		case state.Settled():
		case p.Scope == wire.ScopePage && Expired(p.ExpiresAt, c) &&
			(state == wire.ProposalApproved || state == wire.ProposalApplying):
		case p.Scope == wire.ScopeBrowser && state == wire.ProposalApproved &&
			!now.Before(ClaimBy(p).Add(BrowserLapseGrace)):
		case p.Scope == wire.ScopeBrowser && state == wire.ProposalApplying &&
			!now.Before(ReportBy(p).Add(BrowserLapseGrace)):
		default:
			return false
		}
	}
	return true
}
