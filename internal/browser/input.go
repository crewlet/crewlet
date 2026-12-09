package browser

import (
	"slices"
	"time"
)

// A person's input to a seat's browser: a batch of events their panel sends,
// which the seat's holder queues for its box as a command of kind batch, and
// the box reads whole against these lists and bounds, applies in order once
// each under a held hold of the command's epoch, and answers
// (internal/browser/boxhelper/control's "Input"). config.json renders the
// bounds, so one constant decides both sides.
const (
	// InputBudget is how long a person's input waits for its answer: past two
	// seconds a person reads the page as not answering and acts again. The
	// box holds a batch that came past a gap as long, from its arrival, for
	// the one missing, which may yet come in order: no longer, since the
	// panel has had its answer by then. A gap's out_of_order so reaches the
	// person past the budget, by the hops back.
	InputBudget = 2 * time.Second
	// MaxBatchEvents is the most events one batch carries: a 50 ms window of
	// typing, or a second of a drag sampled at 60 Hz, fits, and the box's bound
	// on each event keeps a batch's longest play finite.
	MaxBatchEvents = 64
	// MaxBatchBytes bounds a batch as a panel sends it: 64 mouse events take
	// about 9 KiB, and 2,000 characters of committed text at most 8 KiB.
	MaxBatchBytes = 16 << 10
	// MaxOutcomeRecords is how many answers of an epoch the box keeps, the
	// newest, to answer a batch sent again from: a retry window of three
	// seconds at 20 batches a second.
	MaxOutcomeRecords = 64
	// MaxWheelDelta bounds a wheel event's dx and dy each way: a hundred
	// notches of 100 px, past any one flick.
	MaxWheelDelta = 10_000
	// MaxClicks bounds a press's click count: a triple click selects a
	// paragraph, the longest run of clicks a browser's own selection reads.
	MaxClicks = 3
	// MaxSelectOptions bounds the options a box offers of a select, past any
	// list a person scrolls through, and MaxOptionValueBytes an option's
	// value, past any a form names one with: an option whose value is longer,
	// or repeats an earlier option's, is left out, so a choice names one
	// option. A label is cut to MaxTitleChars, one line the panel shows, as a
	// tab's title is.
	MaxSelectOptions    = 500
	MaxOptionValueBytes = 256
)

// Batch is a person's input as their panel sends it: its Seq, from 1 in each
// epoch of their control, the Boot of the frames and state its ids were read
// from, and its Events, 1 to MaxBatchEvents.
type Batch struct {
	Seq    int64   `json:"seq"`
	Boot   string  `json:"boot"`
	Events []Event `json:"events"`
}

// Command is b as the command a hub queues for its box under epoch.
func (b Batch) Command(epoch int64) Command {
	return Command{Kind: CommandBatch, Epoch: epoch, Batch: b.Seq, Boot: b.Boot, Events: b.Events}
}

// Event is one event of a person's input, every kind's members in one struct,
// each left out where its kind has none: a mouse event's Action (a
// MouseAction), point (X, Y, viewport CSS pixels from 0 to MaxDeviceSize),
// Button (on all but a move), Clicks (1 to MaxClicks, on a down or a click),
// Modifiers and Frame; a wheel's point, DX and DY (each within
// MaxWheelDelta), Modifiers and Frame; a tab event's Tab, put in view; a nav
// event's Action (a NavAction); a dialog event's Dialog and Action (a
// DialogAction); a select event's Select and the one Value chosen, at most
// MaxOptionValueBytes, left out where it is an option's empty value; and a
// release, none. A point is a pointer, since 0 is one.
type Event struct {
	Kind   EventKind   `json:"kind"`
	Action string      `json:"action,omitzero"`
	X      *float64    `json:"x,omitzero"`
	Y      *float64    `json:"y,omitzero"`
	Button MouseButton `json:"button,omitzero"`
	Clicks int         `json:"clicks,omitzero"` //wiregate:absent-is-zero no count, which a down or a click reads as one
	// Modifiers are the keys held through the event, each at most once.
	Modifiers []Modifier `json:"modifiers,omitzero"`
	Frame     *FrameRef  `json:"frame,omitzero"`
	DX        *float64   `json:"dx,omitzero"`
	DY        *float64   `json:"dy,omitzero"`
	Tab       string     `json:"tab,omitzero"`
	Dialog    string     `json:"dialog,omitzero"`
	Select    string     `json:"select,omitzero"`
	Value     string     `json:"value,omitzero" untrusted:"name"`
}

// FrameRef names the frame a point was mapped on, by its boot and seq: the
// box acts on a point only while that frame's tab is still in view.
type FrameRef struct {
	Boot string `json:"boot"`
	Seq  int64  `json:"seq"`
}

// EventKind is what one event of a person's input does.
type EventKind string

// The kinds of event a person's input carries.
const (
	EventMouse   EventKind = "mouse"
	EventWheel   EventKind = "wheel"
	EventTab     EventKind = "tab"
	EventNav     EventKind = "nav"
	EventDialog  EventKind = "dialog"
	EventSelect  EventKind = "select"
	EventRelease EventKind = "release"
)

// EventKinds is every kind of event this build reads.
func EventKinds() []EventKind {
	return []EventKind{EventMouse, EventWheel, EventTab, EventNav, EventDialog, EventSelect, EventRelease}
}

// Valid reports whether k is a kind of event this build reads.
func (k EventKind) Valid() bool { return slices.Contains(EventKinds(), k) }

// MouseAction is what a mouse event does.
type MouseAction string

// The mouse's actions.
const (
	MouseMove  MouseAction = "move"
	MouseDown  MouseAction = "down"
	MouseUp    MouseAction = "up"
	MouseClick MouseAction = "click"
)

// MouseActions is every mouse action.
func MouseActions() []MouseAction { return []MouseAction{MouseMove, MouseDown, MouseUp, MouseClick} }

// Valid reports whether a is a mouse action.
func (a MouseAction) Valid() bool { return slices.Contains(MouseActions(), a) }

// MouseButton is the button a mouse event presses or lets go.
type MouseButton string

// The mouse's buttons.
const (
	ButtonLeft   MouseButton = "left"
	ButtonMiddle MouseButton = "middle"
	ButtonRight  MouseButton = "right"
)

// MouseButtons is every button.
func MouseButtons() []MouseButton { return []MouseButton{ButtonLeft, ButtonMiddle, ButtonRight} }

// Valid reports whether b is a button.
func (b MouseButton) Valid() bool { return slices.Contains(MouseButtons(), b) }

// Modifier is a key held through a mouse or wheel event.
type Modifier string

// The modifiers, spelled as the browser names its keys.
const (
	ModifierAlt     Modifier = "Alt"
	ModifierControl Modifier = "Control"
	ModifierMeta    Modifier = "Meta"
	ModifierShift   Modifier = "Shift"
)

// Modifiers is every modifier.
func Modifiers() []Modifier {
	return []Modifier{ModifierAlt, ModifierControl, ModifierMeta, ModifierShift}
}

// Valid reports whether m is a modifier.
func (m Modifier) Valid() bool { return slices.Contains(Modifiers(), m) }

// NavAction is where a nav event takes the tab in view.
type NavAction string

// The navigations a person makes.
const (
	NavBack    NavAction = "back"
	NavForward NavAction = "forward"
	NavReload  NavAction = "reload"
)

// NavActions is every navigation.
func NavActions() []NavAction { return []NavAction{NavBack, NavForward, NavReload} }

// Valid reports whether a is a navigation.
func (a NavAction) Valid() bool { return slices.Contains(NavActions(), a) }

// DialogAction is how a dialog event answers a page's dialog.
type DialogAction string

// The answers to a dialog.
const (
	DialogAccept  DialogAction = "accept"
	DialogDismiss DialogAction = "dismiss"
)

// DialogActions is every answer to a dialog.
func DialogActions() []DialogAction { return []DialogAction{DialogAccept, DialogDismiss} }

// Valid reports whether a is an answer to a dialog.
func (a DialogAction) Valid() bool { return slices.Contains(DialogActions(), a) }

// RefusalReason is why a box applied none of a batch from one event on,
// which its answer names with that event's index.
type RefusalReason string

// Why a box refuses an event.
const (
	// RefusedDialogOpen is a point or a choice on a tab whose page shows a
	// dialog.
	RefusedDialogOpen RefusalReason = "dialog_open"
	// RefusedTabChanged is a point mapped on a frame of a tab no longer in
	// view.
	RefusedTabChanged RefusalReason = "tab_changed"
	// RefusedFrameUnknown is a point mapped on a frame older than the last
	// the box keeps, or of another boot.
	RefusedFrameUnknown RefusalReason = "frame_unknown"
	// RefusedOutOfView is a point outside its frame's viewport.
	RefusedOutOfView RefusalReason = "out_of_view"
	// RefusedNoDialog, RefusedNoSelect and RefusedNoTab name a dialog, a
	// select or a tab the box does not have open, or a page when none is in
	// view; RefusedOptionUnknown a value the select offered none of.
	RefusedNoDialog      RefusalReason = "no_dialog"
	RefusedNoSelect      RefusalReason = "no_select"
	RefusedOptionUnknown RefusalReason = "option_unknown"
	RefusedNoTab         RefusalReason = "no_tab"
	// RefusedNavFailed is a navigation that did not commit within the box's
	// bound, and RefusedPageCrashed a page that crashed.
	RefusedNavFailed   RefusalReason = "nav_failed"
	RefusedPageCrashed RefusalReason = "page_crashed"
	// RefusedBootChanged is a batch made against another boot, at its first
	// event.
	RefusedBootChanged RefusalReason = "boot_changed"
	// RefusedNotHeld is an event with no held hold of its batch's epoch, as
	// it began or at any call it made.
	RefusedNotHeld RefusalReason = "not_held"
	// RefusedPageUnresponsive is an event the browser did not finish within
	// the box's bound.
	RefusedPageUnresponsive RefusalReason = "page_unresponsive"
	// RefusedUndeclared is a batch the box's build cannot read whole: a kind,
	// a member, a value or a bound it does not know, at its first event.
	RefusedUndeclared RefusalReason = "undeclared"
)

// RefusalReasons is every reason a box of this build refuses an event with.
func RefusalReasons() []RefusalReason {
	return []RefusalReason{RefusedDialogOpen, RefusedTabChanged, RefusedFrameUnknown, RefusedOutOfView,
		RefusedNoDialog, RefusedNoSelect, RefusedOptionUnknown, RefusedNoTab, RefusedNavFailed,
		RefusedPageCrashed, RefusedBootChanged, RefusedNotHeld, RefusedPageUnresponsive, RefusedUndeclared}
}

// Valid reports whether r is a reason a box of this build refuses with.
func (r RefusalReason) Valid() bool { return slices.Contains(RefusalReasons(), r) }
