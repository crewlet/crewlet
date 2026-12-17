package screen

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/holderask"
	"github.com/crewlet/crewlet/internal/jsonwhole"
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
// its tabs, the dialogs, select and file chooser its pages opened, the boot
// and rev it was numbered under), the newest check-in, when the relay was
// last heard, who watches, each person once, at most [MaxViewWatchers] of
// them sorted by name and a count of the rest, at most [MaxWatchersMore], and
// a person's control of the browser as its job's control shows it, with
// whether the hub serves control at all. The tabs, dialogs, select, file
// chooser, boot and rev are left out of a view no watch asked for.
type View struct {
	Outcome       ViewOutcome          `json:"outcome"`
	Running       browser.RunState     `json:"running"`
	Tabs          []browser.Tab        `json:"tabs,omitempty"`
	Dialogs       []browser.Dialog     `json:"dialogs,omitempty"`
	FileChooser   *browser.FileChooser `json:"file_chooser,omitempty"`
	Select        *browser.Select      `json:"select,omitempty"`
	Boot          string               `json:"boot,omitempty"`
	Rev           int64                `json:"rev,omitzero"`
	Checkin       *Checkin             `json:"checkin"`
	RelaySeen     time.Time            `json:"relay_seen,omitzero"`
	Watchers      []Watcher            `json:"watchers"`
	WatchersMore  int                  `json:"watchers_more"`
	Control       *control.View        `json:"control"`
	ControlServed bool                 `json:"control_served"`
}

// sameView reports whether a and b show a person the same, when the relay was
// last heard aside: that moves on every post and poll, and a view sent for it
// alone would be sent with every frame.
func sameView(a, b View) bool {
	switch {
	case a.Outcome != b.Outcome, a.Running != b.Running, a.Boot != b.Boot, a.Rev != b.Rev,
		a.WatchersMore != b.WatchersMore, (a.Checkin == nil) != (b.Checkin == nil),
		a.ControlServed != b.ControlServed, (a.Control == nil) != (b.Control == nil):
		return false
	case a.Checkin != nil && *a.Checkin != *b.Checkin, a.Control != nil && *a.Control != *b.Control:
		return false
	}
	return slices.Equal(a.Tabs, b.Tabs) && slices.Equal(a.Watchers, b.Watchers)
}

// samePage reports whether a and b show a person the same page: the same tabs
// and dialogs, numbered under the same boot and rev.
func samePage(a, b View) bool {
	return a.Boot == b.Boot && a.Rev == b.Rev && slices.Equal(a.Tabs, b.Tabs) && slices.Equal(a.Dialogs, b.Dialogs)
}

// frame is a frame a hub keeps, as it crosses the fleet: its metadata and its
// JPEG, which encoding/json carries as base64.
type frame struct {
	Meta browser.FrameMeta `json:"meta"`
	JPEG []byte            `json:"jpeg"`
}

// after is f as it is handed on in place of last, which nobody was handed, nil
// for none: where both are of one boot it is now the first to show last's
// batches of a person's input, so its tag lists them too
// (browser.BatchTag.After), and a person whose connection lags has their input
// measured by the frame they did see. f itself is never changed, since every
// stream of a job shares it.
func (f *frame) after(last *frame) *frame {
	if last == nil || last.Meta.Batch == nil || last.Meta.Boot != f.Meta.Boot {
		return f
	}
	next := *f
	next.Meta.Batch = f.Meta.Batch.After(last.Meta.Batch)
	return &next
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

// MaxNodeWatchers bounds the people one node's watch names: far past the
// people one node serves watching one agent, so a renewal seals under 32 KiB,
// 24 KiB of that their names of [MaxWatcherNameBytes], each byte escaped at
// worst six-fold. A viewer's node counts the people past it rather than
// naming them.
const MaxNodeWatchers = 64

// maxMore bounds the count of a node's people past [MaxNodeWatchers] a watch
// carries: far past the people any company holds, and small enough that the
// hub's count over its leases cannot overflow.
const maxMore = math.MaxInt32

// MaxWatchersMore is the most a hub's view counts past the people it names
// ([View.WatchersMore]): [MaxWatchNodes] leases at their bounds, each naming
// [MaxNodeWatchers] people and counting maxMore past them, less the
// [MaxViewWatchers] the view names.
const MaxWatchersMore = MaxWatchNodes*(maxMore+MaxNodeWatchers) - MaxViewWatchers

// The hub's count fits an int: a negative constant does not compile.
const _ = uint(math.MaxInt - MaxWatchersMore)

// MaxWatcherNameBytes bounds a watcher's name, in bytes: internal/iam's
// MaxLogin, the bound of every name iam.ActorFor gives, which a case holds
// equal to it.
const MaxWatcherNameBytes = 64

// viewMode is what a view request asks of the seat's holder.
type viewMode string

// The modes.
const (
	// modeRead asks for the browser's state and takes no lease.
	modeRead viewMode = "read"
	// modeWatch takes or renews the asking node's lease, naming its people.
	modeWatch viewMode = "watch"
	// modeUnwatch drops the asking node's lease.
	modeUnwatch viewMode = "unwatch"
)

// Valid reports whether this build answers the mode.
func (m viewMode) Valid() bool { return m == modeRead || m == modeWatch || m == modeUnwatch }

// after is what an asker last took of a job's screen: the hub it took it from,
// and the publications that carried the frame and the view it holds.
type after struct {
	Hub    string `json:"hub"`
	FrameN int64  `json:"frame_n"`
	ViewN  int64  `json:"view_n"`
}

// viewRequest is a watch of a seat's browser, or a read of its state, as a
// viewer's node asks the seat's holder, signed under [ViewChannel]. Read whole
// or not at all: it makes the holder act ([viewRequest.UnmarshalJSON]).
type viewRequest struct {
	V int `json:"v"`
	// ID and Deadline bind the request against a replay
	// (internal/signedask); Deadline binds nothing else.
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`
	// BudgetMS is how long the asker waits for the reply, as its own clock
	// measured it (signedask.WaitMS), which the holder counts from the
	// request's arrival on its own clock: it answers nothing once that is
	// spent (signedask.Due), and waits for its budget only its share of it
	// (sandbox.ShareLeft), the box read's rule.
	BudgetMS int64 `json:"budget_ms"`
	// Holder is the incarnation the seat's lease names, the only process
	// that answers; Node the asker's node, whose lease a watch is.
	Holder   string    `json:"holder"`
	Node     string    `json:"node"`
	Seat     uuid.UUID `json:"seat"`
	TurnID   string    `json:"turn_id"`
	LaunchID uuid.UUID `json:"launch_id"`
	Mode     viewMode  `json:"mode"`
	// Order is the number the asker's node drew as it decided a watch or an
	// unwatch, which orders the node's watches and unwatches at the hub
	// ([Hub.Watch]); zero for a read, which takes no lease.
	Order int64 `json:"order"`
	// Watchers are the distinct people the asker's streams of the job show,
	// at most MaxNodeWatchers, and More the count of the rest: both empty
	// unless the mode is watch.
	Watchers []Watcher `json:"watchers"`
	More     int       `json:"more"`
	After    after     `json:"after"`

	// undeclared is the first member the request carried that this build
	// does not declare, as a JSON pointer, empty for one read whole.
	undeclared string
}

// Binding is the id and the deadline the request was minted under. A watch or
// an unwatch changes the hub's leases, and no replay of one outlives the
// process it named: [viewRequest.Holder] is the holder's incarnation, new at
// every boot, and a restarted holder answers moved and changes nothing
// ([viewServer]). Within one process, the guard takes each id once
// (internal/signedask).
func (r viewRequest) Binding() (string, time.Time) { return r.ID, r.Deadline }

// About is the seat whose holder the request is for, and its run.
func (r viewRequest) About() (uuid.UUID, string) { return r.Seat, r.TurnID }

// Bound is the request bound to one ask of a seat's holder
// (internal/browser/holderask).
func (r viewRequest) Bound(b holderask.Binding) viewRequest {
	r.V, r.ID, r.Deadline, r.BudgetMS, r.Holder = b.V, b.ID, b.Deadline, b.BudgetMS, b.Holder
	return r
}

// UnmarshalJSON decodes the request as json.Unmarshal would, and records the
// first member it carries that no field declares, at any depth
// ([viewRequest.undeclared], [jsonwhole.FirstUndeclared]): recorded rather
// than refused here, so the request still decodes with the incarnation and run
// it names for the holder to answer and log, as the box read's request does.
func (r *viewRequest) UnmarshalJSON(data []byte) error {
	type declared viewRequest // the fields alone, without this method
	if err := json.Unmarshal(data, (*declared)(r)); err != nil {
		return err
	}
	r.undeclared = jsonwhole.FirstUndeclared[declared](data)
	return nil
}

// check is the bound the request breaks, empty for one within every bound: a
// mode this build answers, a seat, a launch, a run, an asking node and a wait,
// a number above zero to watch or unwatch and none to read, people only for a
// watch, at most MaxNodeWatchers of them, each a person with a name of at most
// MaxWatcherNameBytes, and a count of the rest from zero to [maxMore].
func (r viewRequest) check() string {
	switch {
	case !r.Mode.Valid():
		return "mode is none of read, watch and unwatch"
	case r.Seat == uuid.Nil || r.LaunchID == uuid.Nil || r.TurnID == "" || r.Node == "":
		return "the request names no seat, launch, run or asking node"
	case r.BudgetMS <= 0 || r.BudgetMS > int64(math.MaxInt64/time.Millisecond):
		return "budget_ms is no wait"
	case r.After.FrameN < 0 || r.After.ViewN < 0:
		return "after names a publication below zero"
	case (r.Mode == modeRead) != (r.Order == 0) || r.Order < 0:
		return "order is a number above zero to watch or unwatch, and none to read"
	case r.More < 0 || r.More > maxMore:
		return fmt.Sprintf("more is %d, below zero or past %d", r.More, maxMore)
	case r.Mode != modeWatch && (len(r.Watchers) > 0 || r.More > 0):
		return "watchers are named only to watch"
	case len(r.Watchers) > MaxNodeWatchers:
		return fmt.Sprintf("watchers names %d people, past %d", len(r.Watchers), MaxNodeWatchers)
	}
	for i, w := range r.Watchers {
		switch {
		case w.Person == uuid.Nil:
			return fmt.Sprintf("watchers[%d] names no person", i)
		case len(w.Name) > MaxWatcherNameBytes:
			return fmt.Sprintf("watchers[%d]'s name is %d bytes, past %d", i, len(w.Name), MaxWatcherNameBytes)
		}
	}
	return ""
}

// holderAnswer is the holder's word on a view request, a closed list: the
// asker's judge makes a person's outcome of it and the run's record.
type holderAnswer string

// The holder's answers.
const (
	// answerReady and answerHelperSilent are a serving hub's own view: its
	// relay heard, or silent past RelaySilent.
	answerReady        holderAnswer = "ready"
	answerHelperSilent holderAnswer = "helper_silent"
	// answerNoScreen is a job whose opening here serves no browser.
	answerNoScreen holderAnswer = "no_screen"
	// answerNotRunning is a seat held here with no opening of the job.
	answerNotRunning holderAnswer = "not_running"
	// answerMoved is a seat this node does not hold, not yet or no longer,
	// or a request naming another process of this node.
	answerMoved holderAnswer = holderask.Moved
	// answerUndeclared is a request of another build: a version, or a
	// member, this build does not read.
	answerUndeclared holderAnswer = holderask.Undeclared
	// answerInvalid is a request past one of its bounds.
	answerInvalid holderAnswer = holderask.Invalid
	// answerBusy is a watch whose reply's weight the node's answer budget
	// did not free in time, its lease renewed, or a request whose asker's
	// wait was spent before it could be answered, which changed nothing.
	answerBusy holderAnswer = "busy"
	// answerOvertaken is a watch or an unwatch older than its node's live
	// lease, or than its unwatch while the hub remembers it: it changed
	// nothing ([Hub.Watch]).
	answerOvertaken holderAnswer = "overtaken"
)

// holderAnswers is every answer this build gives.
var holderAnswers = []holderAnswer{answerReady, answerHelperSilent, answerNoScreen, answerNotRunning,
	answerMoved, answerUndeclared, answerInvalid, answerBusy, answerOvertaken}

// Valid reports whether this build gives the answer.
func (a holderAnswer) Valid() bool { return slices.Contains(holderAnswers, a) }

// viewReply is the holder's answer to a view request, signed under
// [ViewChannel]: the request it answers, the holder's word and why, and for a
// serving hub its id and count of publications, with the view and the frame as
// of that count where the asker lacks them. A report: a member this build does
// not declare is ignored.
type viewReply struct {
	V       int          `json:"v"`
	Request string       `json:"request"`
	Holder  string       `json:"holder"`
	Answer  holderAnswer `json:"answer"`
	Why     string       `json:"why,omitempty"`
	Hub     string       `json:"hub,omitempty"`
	N       int64        `json:"n,omitzero"`
	View    *View        `json:"view,omitempty"`
	Frame   *frame       `json:"frame,omitempty"`
}

// Answers is the id of the request the reply answers.
func (r viewReply) Answers() string { return r.Request }

// Said is the reply in internal/browser/holderask's words.
func (r viewReply) Said() holderask.Said {
	return holderask.Said{V: r.V, Holder: r.Holder, Answer: string(r.Answer), Why: r.Why}
}

// Foreign is the reply as another build's answer, saying why: undeclared, with
// nothing of this build's shape, which its members may not mean.
func (r viewReply) Foreign(why string) viewReply {
	return viewReply{V: r.V, Request: r.Request, Holder: r.Holder, Answer: answerUndeclared, Why: why}
}
