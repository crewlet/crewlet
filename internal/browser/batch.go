package browser

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"unicode"
	"unicode/utf8"
)

// The rate a person's input is taken at (the package doc's "A person's
// input"), charged on the seat's holder to the job's bucket.
const (
	// BatchRate is how many batches a second one job takes, and BatchBurst
	// how many beside them at once: a panel sends what one 50 ms window
	// gathered, twenty a second, and a burst of four lets a batch retried
	// across a slow answer through beside the next. A retry pays as a batch.
	BatchRate  = 20
	BatchBurst = 4
)

// The bounds on how fast a person's batches showed: as their panel measured
// it, carried beside a later batch ([LatencySample]), and as the box tags a
// frame ([BatchTag]).
const (
	// MaxLatencySamples is the most samples one batch carries: a panel hands
	// each on with the next batch it sends, so a batch sent every window of
	// BatchRate carries one or two, and sixteen leave room for a panel that
	// held them through 800 ms of batches.
	MaxLatencySamples = 16
	// MaxTagBatches is the most batches one tag lists: the most samples a
	// panel hands back at once.
	MaxTagBatches = MaxLatencySamples
	// MaxLatencyMS bounds a sample and a tag's box_ms: a minute, past the
	// five seconds a box's frame is posted for while the next waits
	// (internal/browser/boxhelper/live's FrameGiveUpMS) and the lease a
	// panel waits at most to send a person's input (internal/coord's
	// BrowserControlTTL), so a larger figure is a clock that jumped, refused
	// rather than averaged. The largest measured (ADR-0191), a 64-event
	// batch's, was 305 ms, under a hundredth of it.
	MaxLatencyMS = 60_000
)

// BatchFault is why a batch is refused before any of it is played: a closed
// word for its first fault, never what an event carried.
type BatchFault string

// The faults a batch is refused for.
const (
	// FaultBody is a body that is no JSON object of a batch's members.
	FaultBody BatchFault = "body"
	// FaultKeys is a member this build does not declare, one its event's
	// kind or action does not take, modifiers on a text but one space typed,
	// or a key and a code both.
	FaultKeys BatchFault = "keys"
	// FaultCount is a batch of no event or of more than MaxBatchEvents.
	FaultCount BatchFault = "count"
	// FaultKind is an event of a kind this build does not read.
	FaultKind BatchFault = "kind"
	// FaultMissing is a member left out that is required: a batch's seq or
	// boot, or one its event's kind requires.
	FaultMissing BatchFault = "missing"
	// FaultValue is a value off its closed list, a modifier named twice, a
	// code without Alt, Control or Meta, a text's modifiers but Shift alone,
	// or text not UTF-8 or holding a control but the line feed and the tab.
	FaultValue BatchFault = "value"
	// FaultBounds is a number or a text past its bound.
	FaultBounds BatchFault = "bounds"
	// FaultID is an id off its grammar, or a frame of another boot than its
	// batch's.
	FaultID BatchFault = "id"
	// FaultLatency is more latency samples than MaxLatencySamples, or one
	// of no earlier batch or past MaxLatencyMS.
	FaultLatency BatchFault = "latency"
)

// BatchFaults is every fault a batch is refused for.
func BatchFaults() []BatchFault {
	return []BatchFault{FaultBody, FaultKeys, FaultCount, FaultKind, FaultMissing, FaultValue, FaultBounds,
		FaultID, FaultLatency}
}

// Valid reports whether f is a fault a batch is refused for.
func (f BatchFault) Valid() bool { return slices.Contains(BatchFaults(), f) }

// BatchRefusal is a batch refused whole: the Index of the event at fault, -1
// for a fault outside every event, and Why. It carries nothing the batch
// did, so it may be logged and answered.
type BatchRefusal struct {
	Index int
	Why   BatchFault
}

func (r *BatchRefusal) Error() string {
	if r.Index < 0 {
		return "browser: the batch is refused: " + string(r.Why)
	}
	return "browser: the batch's event " + strconv.Itoa(r.Index) + " is refused: " + string(r.Why)
}

// eventMembers is every kind's members by their wire names, as the box reads
// them (internal/browser/boxhelper/control's KINDS): those it requires, then
// those it may set.
var eventMembers = map[EventKind][2][]string{
	EventMouse:        {{"action", "x", "y", "frame"}, {"button", "clicks", "modifiers"}},
	EventWheel:        {{"x", "y", "dx", "dy", "frame"}, {"modifiers"}},
	EventKey:          {{"action"}, {"key", "code", "modifiers"}},
	EventText:         {{"text", "source"}, {"modifiers"}},
	EventTab:          {{"tab"}, nil},
	EventNav:          {{"action"}, nil},
	EventDialog:       {{"dialog", "action"}, {"text"}},
	EventSelect:       {{"select"}, {"value"}},
	EventConfirmField: {{"field"}, nil},
	EventCopy:         {nil, nil},
	EventRelease:      {nil, nil},
}

// set is the members e sets, by their wire names: a member left out is its
// zero, as the wire leaves it out.
func (e Event) set() map[string]bool {
	return map[string]bool{
		"action": e.Action != "", "x": e.X != nil, "y": e.Y != nil, "button": e.Button != "",
		"clicks": e.Clicks != 0, "modifiers": e.Modifiers != nil, "frame": e.Frame != nil, "dx": e.DX != nil,
		"dy": e.DY != nil, "key": e.Key != "", "code": e.Code != "", "text": e.Text != "", "source": e.Source != "",
		"tab": e.Tab != "", "dialog": e.Dialog != "", "select": e.Select != "", "value": e.Value != "",
		"field": e.Field != "",
	}
}

// CheckBatch holds b to the lists and bounds the box reads a batch against,
// and the samples beside it to theirs, answering its first fault, nil for
// none: a seq from 1 to MaxBatchSeq, a boot of 16 lower-case hex digits, 1 to
// MaxBatchEvents events, and each event to its kind's members and bounds
// (Event); then at most MaxLatencySamples samples, each of an earlier batch
// of the epoch, from 0 to MaxLatencyMS. Both ends of the seat's holder's
// channel run it: the node serving the person before it asks, the holder
// before it queues.
func CheckBatch(b Batch, latency []LatencySample) *BatchRefusal {
	switch {
	case b.Seq == 0 || b.Boot == "":
		return &BatchRefusal{Index: -1, Why: FaultMissing}
	case b.Seq < 0 || b.Seq > MaxBatchSeq:
		return &BatchRefusal{Index: -1, Why: FaultBounds}
	case !lowerHex(b.Boot, 16):
		return &BatchRefusal{Index: -1, Why: FaultID}
	case len(b.Events) < 1 || len(b.Events) > MaxBatchEvents:
		return &BatchRefusal{Index: -1, Why: FaultCount}
	}
	for i, e := range b.Events {
		if why := checkEvent(e, b.Boot); why != "" {
			return &BatchRefusal{Index: i, Why: why}
		}
	}
	if len(latency) > MaxLatencySamples {
		return &BatchRefusal{Index: -1, Why: FaultLatency}
	}
	for _, s := range latency {
		if s.Seq < 1 || s.Seq >= b.Seq || s.KeyToPaintMS < 0 || s.KeyToPaintMS > MaxLatencyMS {
			return &BatchRefusal{Index: -1, Why: FaultLatency}
		}
	}
	return nil
}

// checkEvent is e's first fault in a batch of boot, "" for none: its kind,
// then its members, then each member's value.
func checkEvent(e Event, boot string) BatchFault {
	members, ok := eventMembers[e.Kind]
	if !ok {
		return FaultKind
	}
	set := e.set()
	for name, on := range set {
		if on && !slices.Contains(members[0], name) && !slices.Contains(members[1], name) {
			return FaultKeys
		}
	}
	for _, name := range members[0] {
		if !set[name] {
			return FaultMissing
		}
	}
	switch e.Kind {
	case EventMouse:
		return checkMouse(e, boot)
	case EventWheel:
		if why := checkPoint(e, boot); why != "" {
			return why
		}
		if !within(*e.DX, -MaxWheelDelta, MaxWheelDelta) || !within(*e.DY, -MaxWheelDelta, MaxWheelDelta) {
			return FaultBounds
		}
	case EventKey:
		return checkKey(e)
	case EventText:
		if why := textFault(e.Text); why != "" {
			return why
		}
		if !e.Source.Valid() {
			return FaultValue
		}
		return shiftFault(e)
	case EventTab:
		if !numbered(e.Tab, 't') {
			return FaultID
		}
	case EventNav:
		if !NavAction(e.Action).Valid() {
			return FaultValue
		}
	case EventDialog:
		return checkDialogEvent(e)
	case EventSelect:
		switch {
		case !numbered(e.Select, 's'):
			return FaultID
		case len(e.Value) > MaxOptionValueBytes:
			return FaultBounds
		}
	case EventConfirmField:
		if !wordID(e.Field) {
			return FaultID
		}
	}
	return ""
}

// checkMouse is a mouse event's first fault past its kind's members: its
// action, its point, its button (required on all but a move) and its clicks
// (only on a down or a click).
func checkMouse(e Event, boot string) BatchFault {
	action := MouseAction(e.Action)
	switch {
	case !action.Valid():
		return FaultValue
	case e.Button == "" && action != MouseMove:
		return FaultMissing
	case e.Button != "" && !e.Button.Valid():
		return FaultValue
	case e.Clicks != 0 && action != MouseDown && action != MouseClick:
		return FaultKeys
	case e.Clicks < 0 || e.Clicks > MaxClicks:
		return FaultBounds
	}
	return checkPoint(e, boot)
}

// checkPoint is a pointer event's first fault in its point, its frame and its
// modifiers: viewport pixels from 0 to MaxDeviceSize, a frame of the batch's
// boot from seq 1.
func checkPoint(e Event, boot string) BatchFault {
	switch {
	case !within(*e.X, 0, MaxDeviceSize) || !within(*e.Y, 0, MaxDeviceSize):
		return FaultBounds
	case e.Frame.Boot != boot:
		return FaultID
	case e.Frame.Seq < 1:
		return FaultBounds
	}
	return modifiersFault(e.Modifiers)
}

// checkKey is a key event's first fault past its kind's members: its action,
// and a named key or, only under Alt, Control or Meta, a code, not both.
func checkKey(e Event) BatchFault {
	switch {
	case !KeyAction(e.Action).Valid():
		return FaultValue
	case e.Key != "" && e.Code != "":
		return FaultKeys
	case e.Key == "" && e.Code == "":
		return FaultMissing
	case e.Key != "" && !e.Key.Valid():
		return FaultValue
	case e.Code != "" && !e.Code.Valid():
		return FaultValue
	}
	if why := modifiersFault(e.Modifiers); why != "" {
		return why
	}
	if e.Code != "" && !slices.ContainsFunc(e.Modifiers, func(m Modifier) bool { return m != ModifierShift }) {
		return FaultValue
	}
	return ""
}

// checkDialogEvent is a dialog event's first fault past its kind's members:
// its dialog's id, its action, and text, a prompt's answer, only accepting.
func checkDialogEvent(e Event) BatchFault {
	switch {
	case !numbered(e.Dialog, 'd'):
		return FaultID
	case !DialogAction(e.Action).Valid():
		return FaultValue
	case e.Text != "" && DialogAction(e.Action) != DialogAccept:
		return FaultKeys
	case e.Text != "":
		return textFault(e.Text)
	}
	return ""
}

// modifiersFault is the fault of an event's modifiers: each one of the list,
// named once.
func modifiersFault(m []Modifier) BatchFault {
	for i, mod := range m {
		if !mod.Valid() || slices.Contains(m[:i], mod) {
			return FaultValue
		}
	}
	return ""
}

// shiftFault is the fault of a text event's modifiers, "" for none: only one
// space typed names any, and Shift alone ([Event]'s Text), since under Alt,
// Control or Meta a key types nothing.
func shiftFault(e Event) BatchFault {
	switch {
	case e.Modifiers == nil:
		return ""
	case e.Text != " " || e.Source != SourceTyped:
		return FaultKeys
	case !slices.Equal(e.Modifiers, []Modifier{ModifierShift}):
		return FaultValue
	}
	return ""
}

// textFault is the fault of text a person commits: UTF-8, its only controls
// the line feed and the tab, and 1 to MaxTextChars code points.
func textFault(text string) BatchFault {
	if !utf8.ValidString(text) {
		return FaultValue
	}
	for _, r := range text {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return FaultValue
		}
	}
	if n := utf8.RuneCountInString(text); n < 1 || n > MaxTextChars {
		return FaultBounds
	}
	return ""
}

// within reports whether v is a finite number from least to most.
func within(v, least, most float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= least && v <= most
}

// LatencySample is how fast one earlier batch of a person's showed, as their
// panel measured it and hands it on beside a later batch of the epoch: the Seq
// it measured, and KeyToPaintMS from the first thing they did of it but move
// the pointer, or their word where it waited on one, to the first paint showing
// it, of the frame whose tag ([BatchTag]) lists it or, where the panel never
// painted that one, of the next it painted, on the panel's clock at both ends.
type LatencySample struct {
	Seq          int64 `json:"seq"`
	KeyToPaintMS int64 `json:"key_to_paint_ms"`
}

// BatchResult is what became of a batch the box read: applied whole; refused
// at one event, those before it applied; or out of order, none of it applied,
// a batch before it missing.
type BatchResult string

// The results a box answers a batch with.
const (
	BatchApplied    BatchResult = "applied"
	BatchRefused    BatchResult = "refused"
	BatchOutOfOrder BatchResult = "out_of_order"
)

// BatchResults is every result a box answers a batch with.
func BatchResults() []BatchResult { return []BatchResult{BatchApplied, BatchRefused, BatchOutOfOrder} }

// Valid reports whether r is a result a box answers a batch with.
func (r BatchResult) Valid() bool { return slices.Contains(BatchResults(), r) }

// Outcome is a box's answer to one batch of a person's input, posted through
// the bridge's outcome verb: the epoch and seq of the batch; its Result; how
// many of its events it Applied; on a refusal the Index of the event refused,
// the Reason, for an unknown field the Field a confirm_field names, and for a
// text refused part way how many of its code points it Typed first, so the
// rest is what a person sends again, though after page_unresponsive the next
// one, or all the rest where it is inserted whole, may have gone too; the text
// a copy read, at most MaxTextChars code points, CopiedCut where the box cut
// it; and out of order, the seq Expected next, past its own. A report, the
// box's word: keys it does not declare are ignored.
type Outcome struct {
	V         int           `json:"v"`
	T         OutcomeKind   `json:"t"`
	Epoch     int64         `json:"epoch"`
	Seq       int64         `json:"seq"`
	Result    BatchResult   `json:"result"`
	Applied   int           `json:"applied"`
	Index     *int          `json:"index"`
	Reason    RefusalReason `json:"reason"`
	Field     string        `json:"field"`
	Typed     int           `json:"typed"`
	Copied    string        `json:"copied" untrusted:"fence"`
	CopiedCut bool          `json:"copied_cut"`
	Expected  int64         `json:"expected"`
}

// ParseOutcome reads an outcome's body as a batch's, refusing it whole, why
// outcome, past any bound: MaxOutcomeBytes; t a batch's outcome; an epoch and
// a seq of at least 1; a result a box answers with and 0 to MaxBatchEvents
// applied, applied whole at least 1, since a batch holds an event; an index,
// the count applied, and a reason only refused, the field of an unknown field
// only there, f, p or d and digits, and the code points a text typed, at most
// MaxTextChars, only there; copied text, at most MaxTextChars code points,
// and its cut only where something was applied; and expected, past the seq,
// only out of order, nothing applied: a box gives a batch it answers out of
// order up for good, so the next is numbered past it.
func ParseOutcome(body []byte) (Outcome, error) {
	if len(body) > MaxOutcomeBytes {
		return Outcome{}, refuse(WhyOutcome, "the outcome is %d bytes, past %d", len(body), MaxOutcomeBytes)
	}
	var o Outcome
	if err := json.Unmarshal(body, &o); err != nil {
		return Outcome{}, refuse(WhyOutcome, "the outcome is no JSON object of its fields")
	}
	switch {
	case o.V < 1 || o.V > WireVersion:
		return Outcome{}, refuse(WhyOutcome, "v is %d, and this build reads %d", o.V, WireVersion)
	case o.T != OutcomeBatch:
		return Outcome{}, refuse(WhyOutcome, "t is %q, and this build reads %s here", o.T, OutcomeBatch)
	case o.Epoch < 1 || o.Seq < 1:
		return Outcome{}, refuse(WhyOutcome, "epoch and seq are %d and %d, one below 1", o.Epoch, o.Seq)
	case !o.Result.Valid():
		return Outcome{}, refuse(WhyOutcome, "result is none of %s, %s and %s", BatchApplied, BatchRefused,
			BatchOutOfOrder)
	case o.Applied < 0 || o.Applied > MaxBatchEvents:
		return Outcome{}, refuse(WhyOutcome, "applied is %d, outside 0 to %d", o.Applied, MaxBatchEvents)
	case o.Typed < 0 || o.Typed > MaxTextChars:
		return Outcome{}, refuse(WhyOutcome, "typed is %d, outside 0 to %d", o.Typed, MaxTextChars)
	case utf8.RuneCountInString(o.Copied) > MaxTextChars:
		return Outcome{}, refuse(WhyOutcome, "copied is %d characters, past %d",
			utf8.RuneCountInString(o.Copied), MaxTextChars)
	case o.CopiedCut && o.Copied == "":
		return Outcome{}, refuse(WhyOutcome, "copied_cut is set with nothing copied")
	}
	if why := o.resultRule(); why != "" {
		return Outcome{}, refuse(WhyOutcome, "a result %s %s", o.Result, why)
	}
	return o, nil
}

// resultRule is the rule o's members break for its result, as the words that
// follow naming it, or "" for none.
func (o Outcome) resultRule() string {
	refused := o.Result == BatchRefused
	switch {
	case refused != (o.Index != nil) || refused != (o.Reason != ""):
		return "carries an index and a reason only refused"
	case refused && (*o.Index < 0 || *o.Index >= MaxBatchEvents || *o.Index != o.Applied):
		return "names an index outside the batch, or other than the count applied before it"
	case refused && !o.Reason.Valid():
		return "names a reason a box does not refuse with"
	case (o.Reason == RefusedUnknownField) != (o.Field != ""):
		return "names a field only for an unknown field"
	case o.Field != "" && !wordID(o.Field):
		return "names a field that is not f, p or d and 1 to 9 digits"
	case o.Typed != 0 && !refused:
		return "counts a text's characters typed, though it refused none"
	case (o.Result == BatchOutOfOrder) != (o.Expected != 0):
		return "names the seq expected only out of order"
	case o.Result == BatchOutOfOrder && (o.Expected <= o.Seq || o.Applied != 0):
		return "expects a seq at or below its own, or applied something"
	case o.Result == BatchApplied && o.Applied < 1:
		return "applied no event, though a batch holds one"
	case o.Copied != "" && o.Applied < 1:
		return "hands back a copy with nothing applied"
	}
	return ""
}

// OutcomeKindOf is the kind of outcome body reports, its t, refusing, why
// report, past MaxOutcomeBytes, a body that is no JSON object, or a kind this
// build does not read.
func OutcomeKindOf(body []byte) (OutcomeKind, error) {
	if len(body) > MaxOutcomeBytes {
		return "", refuse(WhyReport, "the outcome is %d bytes, past %d", len(body), MaxOutcomeBytes)
	}
	var head struct {
		T OutcomeKind `json:"t"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		return "", refuse(WhyReport, "the outcome is no JSON object of its fields")
	}
	if !head.T.Valid() {
		return "", refuse(WhyReport, "t is %q, and this build reads %s and %s", head.T, OutcomeHoldReport,
			OutcomeBatch)
	}
	return head.T, nil
}
