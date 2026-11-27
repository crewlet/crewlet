package screen

import (
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
)

// FleetWireVersion is the shape of what this package sends between nodes, apart
// from the box's wire (browser.WireVersion), which is another shape.
const FleetWireVersion = 1

// liveValidity is how long a live message is believed after it was sealed,
// before the allowance a receiver adds for two clocks ([ClockAllowance]): the
// assistant frame's thirty seconds, for its reason, so a message delayed in a
// busy broker still lands on a receiver whose clock agrees. It refuses no copy
// on its own: what keeps a copy harmless is that it is another hub's or no
// newer than what its follower took.
const liveValidity = 30 * time.Second

// Watcher is a person watching a seat's browser, as a viewer's node names them
// to the hub: their id, and the name they are shown under.
type Watcher struct {
	Person uuid.UUID `json:"person"`
	Name   string    `json:"name"`
}

// Checkin is whether a job's model connection holds its box's browser, whether
// a supervisor answers the relay, and since when by the hub's clock.
type Checkin struct {
	Connected  bool                       `json:"connected"`
	Supervisor browser.SupervisorPresence `json:"supervisor"`
	Since      time.Time                  `json:"since"`
}

// View is a hub's account of its job's browser between nodes: whether it hears
// the box's relay, the newest state the box sent (what its browser is doing,
// its tabs, the boot and rev it was numbered under), the newest check-in, when
// the relay was last heard, and who watches, each person once, at most
// [MaxViewWatchers] of them sorted by name and a count of the rest. The tabs,
// boot and rev are left out of a view no watch asked for.
type View struct {
	Outcome      ViewOutcome      `json:"outcome"`
	Running      browser.RunState `json:"running"`
	Tabs         []browser.Tab    `json:"tabs,omitempty"`
	Boot         string           `json:"boot,omitempty"`
	Rev          int64            `json:"rev,omitzero"`
	Checkin      *Checkin         `json:"checkin"`
	RelaySeen    time.Time        `json:"relay_seen,omitzero"`
	Watchers     []Watcher        `json:"watchers"`
	WatchersMore int              `json:"watchers_more"`
}

// sameView reports whether a and b show a person the same, when the relay was
// last heard aside: that moves on every post and poll, and a view sent for it
// alone would be sent with every frame.
func sameView(a, b View) bool {
	switch {
	case a.Outcome != b.Outcome, a.Running != b.Running, a.Boot != b.Boot, a.Rev != b.Rev,
		a.WatchersMore != b.WatchersMore, (a.Checkin == nil) != (b.Checkin == nil):
		return false
	case a.Checkin != nil && *a.Checkin != *b.Checkin:
		return false
	}
	return slices.Equal(a.Tabs, b.Tabs) && slices.Equal(a.Watchers, b.Watchers)
}

// frame is a frame a hub keeps, as it crosses the fleet: its metadata and its
// JPEG, which encoding/json carries as base64.
type frame struct {
	Meta browser.FrameMeta `json:"meta"`
	JPEG []byte            `json:"jpeg"`
}

// liveKind is what a live message carries.
type liveKind string

// The kinds of live message.
const (
	// liveFrame carries the hub's newest frame.
	liveFrame liveKind = "frame"
	// liveView carries the hub's view.
	liveView liveKind = "view"
	// liveClosed says the hub closed while watched: its opening ended.
	liveClosed liveKind = "closed"
)

// Valid reports whether this build knows the kind.
func (k liveKind) Valid() bool { return k == liveFrame || k == liveView || k == liveClosed }

// liveMessage is what a hub broadcasts on its job's live subject while
// watched, sealed one way under [FrameChannel]: whose it is (the launch and
// the hub), its number among what the hub broadcast, counted from one as it is
// sent, and the frame or the view it carries, or neither for a close. The
// launch is inside the seal because the seal does not cover the subject.
type liveMessage struct {
	V        int       `json:"v"`
	LaunchID uuid.UUID `json:"launch_id"`
	Hub      string    `json:"hub"`
	N        int64     `json:"n"`
	Until    time.Time `json:"until"`
	Kind     liveKind  `json:"kind"`
	Frame    *frame    `json:"frame,omitempty"`
	View     *View     `json:"view,omitempty"`
}

// Expires is the instant [signedask.OneWay] judges the message by.
func (m liveMessage) Expires() time.Time { return m.Until }
