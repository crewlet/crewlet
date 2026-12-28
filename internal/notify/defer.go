package notify

import (
	"errors"
	"fmt"
	"time"
)

// DeferReason is why a parser handed a delivery back rather than parse it:
// what tells a roll's ordinary traffic apart from a delivery no node can read.
type DeferReason string

// DeferNewerRecord is a relayed record needing a field this build does not read,
// which its domain refuses to decode (`statelog.UnreadError`). A peer on the
// newer build reads it, so the delivery is handed back to the fleet for
// that peer, never acked here as a payload no parser can read (crewlet#993).
const DeferNewerRecord DeferReason = "newer_record"

// DeferNewerSource is a FIRST-PARTY delivery (types.RawWebhook.FirstParty)
// from a source this build neither parses nor declares: one a newer build's
// producer added — a state-log domain given a wake feed, say — which a peer on
// that build parses, so the delivery is handed back to the fleet for it, never
// acked here as a source nothing parses ([Service.Handle]).
const DeferNewerSource DeferReason = "newer_source"

// DeferUnreadSetting is a delivery whose routing asks for a setting this node
// could not read, which a peer, or this node a moment later, can. Routed
// without it, an agent the company chose would be passed over in silence.
const DeferUnreadSetting DeferReason = "unread_setting"

// DeferUnreadAccounts is a module's delivery that came before this node read who
// each agent is at that vendor, which it does as it starts and a peer has done.
// Routed without it, an agent it names would be passed over in silence, and one
// that acted woken by its own doing.
const DeferUnreadAccounts DeferReason = "unread_accounts"

// DeferUnfetched is a module's delivery whose program did not look up now what the event
// leaves out ([ModuleOptions.Fetch]). Routed without it, whoever only the missing words
// name would be passed over, so it is tried again for some minutes.
const DeferUnfetched DeferReason = "unfetched"

// DeferNewerSettings is a delivery from a source this node has no parser for,
// taken by a node on newer settings (types.RawWebhook.SettingsAt): the app was
// connected since, and a peer routes it, or this node once it has caught up. An
// app sends its first events as it is connected, and many never send one again.
const DeferNewerSettings DeferReason = "newer_settings"

// Valid reports whether r is one of the reasons this build names.
func (r DeferReason) Valid() bool {
	return r == DeferNewerRecord || r == DeferNewerSource || r == DeferUnreadSetting || r == DeferUnreadAccounts ||
		r == DeferUnfetched || r == DeferNewerSettings
}

// clears reports whether this node may handle, a while later, what it passed for
// r: its settings change as it runs, it reads who its agents are, a vendor that was away
// comes back, and its build does not change. A reason a peer alone clears is tried again by no
// replay of this process.
func (r DeferReason) clears() bool {
	return r == DeferUnreadSetting || r == DeferUnreadAccounts || r == DeferUnfetched || r == DeferNewerSettings
}

// Deferral is a delivery this node cannot parse and a peer can: what a
// [Parser] answers instead of an error for a record newer than this build
// (also [Service.Handle]'s, where it has no parser). NEVER ACKED: every node
// shares ONE consumer group ([InboundGroup]), so an ack means no peer sees it
// and the newer build's wake is gone fleet-wide. PASSED with [queue.Pass] (no quiesce, no failure; returns spaced as a
// failure's are, to thirty seconds) and REPLAYED, since nothing steers a pass
// to a reading node: all 25 deliveries (about ten minutes) can go to older
// ones. The dead letter ([queue.RetiredTo]) is replayed and dropped by a node
// that reads it (replay.go). STILL LOST: a copy whose keep fails at every
// delivery past its budget (jetstream's keepRetries), and one no reading node
// replays before retention ends (`inbound_dead_lettered` names it).
type Deferral struct {
	Reason DeferReason
	// Err is what the parser met, for the log line.
	Err error

	// Until is when this node may handle it, where the parser knows. The delivery then waits
	// ASIDE for that and spends none of its tries ([queue.Aside]). Zero for a pass, and one is
	// passed too where no more may wait aside.
	Until time.Time
}

func (d *Deferral) Error() string {
	if d.Err == nil {
		return "notify: deferred to a peer (" + string(d.Reason) + ")"
	}
	return fmt.Sprintf("notify: deferred to a peer (%s): %v", d.Reason, d.Err)
}

func (d *Deferral) Unwrap() error { return d.Err }

// Defer is err as a deferral for reason: what a parser answers for a delivery
// this node cannot read and a peer can.
func Defer(reason DeferReason, err error) error {
	return &Deferral{Reason: reason, Err: err}
}

// deferralOf is the deferral err carries, if any.
func deferralOf(err error) (*Deferral, bool) {
	var d *Deferral
	if errors.As(err, &d) {
		return d, true
	}
	return nil, false
}
