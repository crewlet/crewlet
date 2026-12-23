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
	// MaxTextChars bounds, in code points, a text event's committed text, a
	// prompt's answer and the text a copy hands back: 2,000 characters, the
	// paste a panel takes at once, and one bound, so what a person may type
	// and what they may copy agree. Four-byte characters take 8,000 bytes as
	// a panel's JSON writes them, inside MaxBatchBytes. Typed a key a call
	// where the focus takes no inserted text, the box's guard read before
	// each, 2,000 take 10 to 30 s (both pins), longer on a loaded machine: a
	// person's typing comes a batch at a time, and a paste goes as no key but
	// into a date.
	MaxTextChars = 2_000
)

// MaxBatchSeq is the highest seq a batch takes: 2^53 - 1, the most a
// JavaScript number holds exactly (Number.MAX_SAFE_INTEGER). The box reads a
// batch's seq as one, and its outcome and the tag of the frame showing it carry
// that seq back, so a seq past it would come back naming another batch.
const MaxBatchSeq = 1<<53 - 1

// Batch is a person's input as their panel sends it: its Seq, from 1 to
// MaxBatchSeq in each epoch of their control, the Boot of the frames and state
// its ids were read from, and its Events, 1 to MaxBatchEvents.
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
// Modifiers and Frame; a wheel's point, DX and DY (each within MaxWheelDelta),
// Modifiers and Frame; a key event's Action (a KeyAction), Key or Code, and
// Modifiers; a text event's Text, Source and, on a space typed, Modifiers; a
// tab event's Tab, put in view; a nav event's Action (a NavAction); a dialog
// event's Dialog and Action (a DialogAction), and a prompt's answer as Text; a
// select event's Select and the one Value chosen, at most MaxOptionValueBytes,
// left out where it is an option's empty value; a confirm_field's Field; and a
// copy and a release, none. A point is a pointer, since 0 is one.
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
	// Key is a key event's named key; Code, only with Alt, Control or Meta
	// among its Modifiers, the key it names by its place ([KeyCode]).
	Key  NamedKey `json:"key,omitzero"`
	Code KeyCode  `json:"code,omitzero"`
	// Text is what a person typed, pasted or composed, 1 to MaxTextChars code
	// points with LF and TAB its only controls, as Source says it came; or,
	// accepting a prompt, their answer, so bounded, left out to take the
	// prompt's own default. Of a person's text only one space typed names
	// Modifiers, Shift alone: Shift changes no space's text but what a page
	// reads of its key (Shift+Space scrolls up), and any other character
	// arrives as what Shift made of it.
	Text   string     `json:"text,omitzero" untrusted:"fence"`
	Source TextSource `json:"source,omitzero"`
	Tab    string     `json:"tab,omitzero"`
	Dialog string     `json:"dialog,omitzero"`
	Select string     `json:"select,omitzero"`
	Value  string     `json:"value,omitzero" untrusted:"name"`
	// Field is the id a confirm_field names, which the person lets their
	// words into for the hold, while the box names it so: an unknown field's
	// (f), the document's of a focus that takes keys alone (p), or a prompt's
	// dialog's (d).
	Field string `json:"field,omitzero"`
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
	EventMouse        EventKind = "mouse"
	EventWheel        EventKind = "wheel"
	EventKey          EventKind = "key"
	EventText         EventKind = "text"
	EventTab          EventKind = "tab"
	EventNav          EventKind = "nav"
	EventDialog       EventKind = "dialog"
	EventSelect       EventKind = "select"
	EventConfirmField EventKind = "confirm_field"
	EventCopy         EventKind = "copy"
	EventRelease      EventKind = "release"
)

// EventKinds is every kind of event this build reads.
func EventKinds() []EventKind {
	return []EventKind{EventMouse, EventWheel, EventKey, EventText, EventTab, EventNav, EventDialog, EventSelect,
		EventConfirmField, EventCopy, EventRelease}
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

// KeyAction is what a key event does with its key: presses it, lets it go,
// or both.
type KeyAction string

// The keyboard's actions.
const (
	KeyDown  KeyAction = "down"
	KeyUp    KeyAction = "up"
	KeyPress KeyAction = "press"
)

// KeyActions is every key action.
func KeyActions() []KeyAction { return []KeyAction{KeyDown, KeyUp, KeyPress} }

// Valid reports whether a is a key action.
func (a KeyAction) Valid() bool { return slices.Contains(KeyActions(), a) }

// NamedKey is a key a key event names, spelled as the browser names it: the
// keys that type no text, which committed text cannot carry.
type NamedKey string

// The named keys.
const (
	KeyEnter       NamedKey = "Enter"
	KeyTab         NamedKey = "Tab"
	KeyBackspace   NamedKey = "Backspace"
	KeyDelete      NamedKey = "Delete"
	KeyEscape      NamedKey = "Escape"
	KeyArrowUp     NamedKey = "ArrowUp"
	KeyArrowDown   NamedKey = "ArrowDown"
	KeyArrowLeft   NamedKey = "ArrowLeft"
	KeyArrowRight  NamedKey = "ArrowRight"
	KeyHome        NamedKey = "Home"
	KeyEnd         NamedKey = "End"
	KeyPageUp      NamedKey = "PageUp"
	KeyPageDown    NamedKey = "PageDown"
	KeyInsert      NamedKey = "Insert"
	KeyF1          NamedKey = "F1"
	KeyF2          NamedKey = "F2"
	KeyF3          NamedKey = "F3"
	KeyF4          NamedKey = "F4"
	KeyF5          NamedKey = "F5"
	KeyF6          NamedKey = "F6"
	KeyF7          NamedKey = "F7"
	KeyF8          NamedKey = "F8"
	KeyF9          NamedKey = "F9"
	KeyF10         NamedKey = "F10"
	KeyF11         NamedKey = "F11"
	KeyF12         NamedKey = "F12"
	KeyShift       NamedKey = "Shift"
	KeyControl     NamedKey = "Control"
	KeyAlt         NamedKey = "Alt"
	KeyMeta        NamedKey = "Meta"
	KeyContextMenu NamedKey = "ContextMenu"
)

// NamedKeys is every named key.
func NamedKeys() []NamedKey {
	return []NamedKey{KeyEnter, KeyTab, KeyBackspace, KeyDelete, KeyEscape, KeyArrowUp, KeyArrowDown, KeyArrowLeft,
		KeyArrowRight, KeyHome, KeyEnd, KeyPageUp, KeyPageDown, KeyInsert, KeyF1, KeyF2, KeyF3, KeyF4, KeyF5, KeyF6,
		KeyF7, KeyF8, KeyF9, KeyF10, KeyF11, KeyF12, KeyShift, KeyControl, KeyAlt, KeyMeta, KeyContextMenu}
}

// Valid reports whether k is a named key.
func (k NamedKey) Valid() bool { return slices.Contains(NamedKeys(), k) }

// KeyCode is a key that types a character, by its place on a US layout as
// the browser names it (KeyboardEvent.code): a letter's, KeyA to KeyZ; a
// digit's, Digit0 to Digit9; punctuation's, Minus to Backquote; Space; or a
// keypad operator's. A key event names one only under Alt, Control or Meta: a
// shortcut, which a page reads as that key and the character it bears on that
// layout, the box's keyboard (Playwright's), while text a person types
// arrives committed, whatever their layout. That keyboard has no ISO layout's
// extra key (IntlBackslash), and plays the keypad's digits and point as the
// keys they move by with NumLock off, so none of them is one.
type KeyCode string

// The key codes.
const (
	CodeKeyA   KeyCode = "KeyA"
	CodeKeyB   KeyCode = "KeyB"
	CodeKeyC   KeyCode = "KeyC"
	CodeKeyD   KeyCode = "KeyD"
	CodeKeyE   KeyCode = "KeyE"
	CodeKeyF   KeyCode = "KeyF"
	CodeKeyG   KeyCode = "KeyG"
	CodeKeyH   KeyCode = "KeyH"
	CodeKeyI   KeyCode = "KeyI"
	CodeKeyJ   KeyCode = "KeyJ"
	CodeKeyK   KeyCode = "KeyK"
	CodeKeyL   KeyCode = "KeyL"
	CodeKeyM   KeyCode = "KeyM"
	CodeKeyN   KeyCode = "KeyN"
	CodeKeyO   KeyCode = "KeyO"
	CodeKeyP   KeyCode = "KeyP"
	CodeKeyQ   KeyCode = "KeyQ"
	CodeKeyR   KeyCode = "KeyR"
	CodeKeyS   KeyCode = "KeyS"
	CodeKeyT   KeyCode = "KeyT"
	CodeKeyU   KeyCode = "KeyU"
	CodeKeyV   KeyCode = "KeyV"
	CodeKeyW   KeyCode = "KeyW"
	CodeKeyX   KeyCode = "KeyX"
	CodeKeyY   KeyCode = "KeyY"
	CodeKeyZ   KeyCode = "KeyZ"
	CodeDigit0 KeyCode = "Digit0"
	CodeDigit1 KeyCode = "Digit1"
	CodeDigit2 KeyCode = "Digit2"
	CodeDigit3 KeyCode = "Digit3"
	CodeDigit4 KeyCode = "Digit4"
	CodeDigit5 KeyCode = "Digit5"
	CodeDigit6 KeyCode = "Digit6"
	CodeDigit7 KeyCode = "Digit7"
	CodeDigit8 KeyCode = "Digit8"
	CodeDigit9 KeyCode = "Digit9"

	CodeMinus        KeyCode = "Minus"
	CodeEqual        KeyCode = "Equal"
	CodeBracketLeft  KeyCode = "BracketLeft"
	CodeBracketRight KeyCode = "BracketRight"
	CodeBackslash    KeyCode = "Backslash"
	CodeSemicolon    KeyCode = "Semicolon"
	CodeQuote        KeyCode = "Quote"
	CodeComma        KeyCode = "Comma"
	CodePeriod       KeyCode = "Period"
	CodeSlash        KeyCode = "Slash"
	CodeBackquote    KeyCode = "Backquote"
	CodeSpace        KeyCode = "Space"

	CodeNumpadDivide   KeyCode = "NumpadDivide"
	CodeNumpadMultiply KeyCode = "NumpadMultiply"
	CodeNumpadSubtract KeyCode = "NumpadSubtract"
	CodeNumpadAdd      KeyCode = "NumpadAdd"
)

// KeyCodes is every key code.
func KeyCodes() []KeyCode {
	return []KeyCode{CodeKeyA, CodeKeyB, CodeKeyC, CodeKeyD, CodeKeyE, CodeKeyF, CodeKeyG, CodeKeyH, CodeKeyI, CodeKeyJ,
		CodeKeyK, CodeKeyL, CodeKeyM, CodeKeyN, CodeKeyO, CodeKeyP, CodeKeyQ, CodeKeyR, CodeKeyS, CodeKeyT, CodeKeyU,
		CodeKeyV, CodeKeyW, CodeKeyX, CodeKeyY, CodeKeyZ, CodeDigit0, CodeDigit1, CodeDigit2, CodeDigit3, CodeDigit4,
		CodeDigit5, CodeDigit6, CodeDigit7, CodeDigit8, CodeDigit9, CodeMinus, CodeEqual, CodeBracketLeft,
		CodeBracketRight, CodeBackslash, CodeSemicolon, CodeQuote, CodeComma, CodePeriod, CodeSlash, CodeBackquote,
		CodeSpace, CodeNumpadDivide, CodeNumpadMultiply, CodeNumpadSubtract, CodeNumpadAdd}
}

// Valid reports whether c is a key code.
func (c KeyCode) Valid() bool { return slices.Contains(KeyCodes(), c) }

// TextSource is how a person's committed text came: typed key by key,
// pasted, or composed by an input method.
type TextSource string

// The sources of committed text.
const (
	SourceTyped TextSource = "typed"
	SourcePaste TextSource = "paste"
	SourceIME   TextSource = "ime"
)

// TextSources is every source of committed text.
func TextSources() []TextSource { return []TextSource{SourceTyped, SourcePaste, SourceIME} }

// Valid reports whether s is a source of committed text.
func (s TextSource) Valid() bool { return slices.Contains(TextSources(), s) }

// Modifier is a key held through a mouse, wheel, key or text event.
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
	// RefusedSensitiveField is a key, text or copy where the page's focus
	// is on a field the box reads as holding a secret, which no person's
	// word lets text into, or text where the focus names itself one;
	// RefusedUnknownField one the box cannot read, a prompt's answer, or
	// text where the focus takes keys alone, outside every field, whose
	// document's own key listeners the box cannot read: the outcome's field
	// names it, the document (its page's or a frame's) or the dialog, until
	// a confirm_field names that id; RefusedNoSelection a copy with nothing
	// selected.
	RefusedSensitiveField RefusalReason = "sensitive_field"
	RefusedUnknownField   RefusalReason = "unknown_field"
	RefusedNoSelection    RefusalReason = "no_selection"
	// RefusedKeysOnly is text where the focus takes no inserted text, a date
	// or time field's segments, a field the box cannot read that takes none
	// (a canvas) or a document's own key listeners outside every field, each
	// character typed as its key, at a character no key the box presses
	// types (past printable ASCII, a line feed, a tab), or a paste but into
	// a date's segments, whose characters would each be a key the person
	// never pressed.
	RefusedKeysOnly RefusalReason = "keys_only"
	// RefusedPickerHidden is a press, a key or text holding a space that the
	// box finds would open a date, time or colour input's picker or a
	// select's popup, which the screen hides while it stays open, taking
	// every key; a press on a select is offered instead.
	RefusedPickerHidden RefusalReason = "picker_hidden"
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
	// RefusedNoAnswer is an event the box never sent, as the page, or a frame
	// that may have the focus, did not answer what it asked first within its
	// bound, and RefusedPageUnresponsive one the browser did not finish within
	// it, which may still take effect.
	RefusedNoAnswer         RefusalReason = "no_answer"
	RefusedPageUnresponsive RefusalReason = "page_unresponsive"
	// RefusedUndeclared is a batch the box's build cannot read whole: a kind,
	// a member, a value or a bound it does not know, at its first event.
	RefusedUndeclared RefusalReason = "undeclared"
)

// RefusalReasons is every reason a box of this build refuses an event with.
func RefusalReasons() []RefusalReason {
	return []RefusalReason{RefusedDialogOpen, RefusedTabChanged, RefusedFrameUnknown, RefusedOutOfView,
		RefusedSensitiveField, RefusedUnknownField, RefusedKeysOnly, RefusedNoSelection, RefusedPickerHidden,
		RefusedNoDialog, RefusedNoSelect, RefusedOptionUnknown, RefusedNoTab, RefusedNavFailed, RefusedPageCrashed,
		RefusedBootChanged, RefusedNotHeld, RefusedNoAnswer, RefusedPageUnresponsive, RefusedUndeclared}
}

// Valid reports whether r is a reason a box of this build refuses with.
func (r RefusalReason) Valid() bool { return slices.Contains(RefusalReasons(), r) }
