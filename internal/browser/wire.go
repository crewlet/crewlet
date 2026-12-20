package browser

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/words"
)

// The wire a box's relay posts its browser on (the package doc, "The box's
// screen on the wire"). config.json renders the bounds the box keeps from
// these, so one constant decides both sides.
const (
	// FrameHeader carries a frame's metadata, one JSON object, beside its
	// JPEG, and FrameType is the one body a frame is.
	FrameHeader = "X-Crewlet-Frame"
	FrameType   = "image/jpeg"
	// MaxFrameBytes is three times the largest frame measured, 167 KB at
	// the fit and quality below, and inside httprelay.MaxBody, which a frame
	// relayed to the seat's holder crosses.
	MaxFrameBytes = 512 << 10
	// MaxFrameWidth by MaxFrameHeight is the viewport a box's browser lays
	// its page out at, so a frame shows the page at its own size, at JPEG
	// quality FrameQuality, which keeps text legible under the byte bound.
	MaxFrameWidth  = 1280
	MaxFrameHeight = 800
	FrameQuality   = 70
	// WatchFPS is how many slots a second a watched box's frames are paced
	// to unless it is asked ControlFPS: enough to follow what a model does
	// to a page, at the cost of one capture a slot while it changes, two
	// where the first passes MaxFrameBytes and is taken again smaller, and
	// none while it is still. A slot opens 1000/WatchFPS ms after the last
	// frame sent, and its capture's own time comes on top.
	WatchFPS = 2
	// ControlFPS is how many slots a second a watched box's frames are paced
	// to while a person holds its browser, its box plays their input and its
	// check-in names this rate (internal/browser/control): what a person
	// driving a page needs to see their own input follow it, five times the
	// watch rate. The first frame showing a batch of theirs that draws takes
	// no slot (internal/browser/boxhelper/live), so a box sends more while
	// such batches come faster than its slots. Measured (ADR-0191), a moving
	// page went at 6.8 to 6.9 frames a second, each slot plus a 46 to 48 ms
	// capture, and a batch's frame came at p50 108 ms, set by that first
	// frame: a faster pace would capture more and show input no sooner, and
	// half the pace would move a page at about four frames a second.
	ControlFPS = 10
	// MaxFrameMetaBytes bounds FrameHeader: its fourteen fields, a tag of
	// MaxTagBatches batches among them, take under 700 bytes.
	MaxFrameMetaBytes = 1 << 10
	// MaxDeviceSize bounds a frame's device width and height and its offset
	// from the top, and a person's point in CSS pixels ([Event]), and
	// MinPageScale and MaxPageScale a frame's page scale: far past the
	// viewport and the zoom a box's browser shows a page at, so only a
	// number no page has is refused.
	MaxDeviceSize = 8192
	MinPageScale  = 0.1
	MaxPageScale  = 10.0
	// MaxStateBytes bounds a state, with room past its tabs: 32 tabs at
	// their address bound pass 16 KiB alone. The box fits a longer one,
	// addresses to origins first, then titles. MaxCheckinBytes bounds a
	// check-in, which takes about 120 bytes.
	MaxStateBytes   = 64 << 10
	MaxCheckinBytes = 1 << 10
	// MaxTabs, MaxTitleChars and MaxURLBytes bound a state's tabs.
	MaxTabs       = 32
	MaxTitleChars = 200
	MaxURLBytes   = 2048
	// MaxPollAnswerBytes bounds a poll's answer, the largest the bridge
	// sends a relay, and so what the relay reads of any answer.
	MaxPollAnswerBytes = 256 << 10
	// ReportRate is the most states, and the most check-ins, a job's relay
	// posts a second, each at least 1/ReportRate of a second after the last:
	// a page changes faster only in bursts nobody reads.
	ReportRate = 10
	// RelayWiringVersion is the shape of [RelayWiring] this build writes.
	RelayWiringVersion = 1
)

// HubHeader names, on every answer a job's serving hub gives its relay, that
// hub's id, as a poll's answer does ([PollAnswer]): so the relay knows which
// hub took a post or refused it for good, and posts it again only to a hub
// that has not answered it.
const HubHeader = "X-Crewlet-Hub"

// The bounds of a person's hold on a box's browser (the package doc's "A
// person's hold on the wire").
const (
	// ArmLimit is how long a take waits for the model's running call before
	// the box stops it: the longest call the pinned browser server bounds, a
	// navigation's 60 seconds and its load's 5, with 25 seconds to spare.
	// Not every call is bounded (a script awaiting the page's own promise is
	// not), so without it one call could keep a take waiting indefinitely.
	ArmLimit = 90 * time.Second
	// IdleLimit is how long past the box first saying it holds the browser,
	// or past the person's newest batch queued since, the seat's holder ends
	// a person's control as idle: the maintainer's five minutes without
	// input, so a browser held from a forgotten tab comes back to its agent.
	IdleLimit = 5 * time.Minute
	// IdleWarn is how long past the same instant a person's client warns
	// them that control ends at IdleLimit: a minute before, time to act or
	// let go. The take's answer hands it to the caller, which counts it on
	// its own clock, from held and again from each batch it sends.
	IdleWarn = IdleLimit - time.Minute
	// MaxHoldWordsBytes bounds each of a hold's sentences, in UTF-8 bytes:
	// eight times the 512 the engine's longest stays under (a stopped call's,
	// naming the holder twice, at a seat handle's width). A hold whose three
	// run to it, escaped at their worst at six bytes a byte, takes 73,848 of
	// relay.sock's 81,920 header bytes, so its record crosses whole.
	MaxHoldWordsBytes = 4 << 10
)

// The bounds of a hold's report (the package doc's "A person's hold on the
// wire"), which config.json renders for the box, so it fits its report where
// the hub reads it.
const (
	// MaxOutcomeBytes bounds an outcome's body, a hold's report: a state's
	// bound, the most of one box post the hub reads whole. A report at every
	// bound below, each title at four bytes a character, takes about 53 KB,
	// so it fits with a fifth to spare; the box fits its report to it all the
	// same, tabs left out first, should a bound below ever grow past it.
	MaxOutcomeBytes = 64 << 10
	// MaxReportOrigins bounds the origins a report names, the first: room for
	// the sites a person goes to by hand, one at a time, so a report that
	// reaches it is of a page redirecting through many, the rest noise; at
	// every bound the report still fits MaxOutcomeBytes.
	MaxReportOrigins = 64
	// MaxOriginBytes bounds one origin: the longest a page commits to by name,
	// https, a host at DNS's 253 bytes and the root's dot, and a five-digit
	// port; the box says a longer one, which no DNS name resolves to, by its
	// scheme alone.
	MaxOriginBytes = len("https://") + 254 + len(":65535")
	// MaxReportTabs bounds the tabs a report names each way, opened and
	// closed, the rest counted: more than a person opens in a hold, and the
	// most of each the model is told of, so it reads lines, not a list.
	MaxReportTabs = 16
)

// The bounds of the dialogs a box's state names (the package doc's "The box's
// screen on the wire"). A prompt's default is bounded as a title is
// ([MaxTitleChars]).
const (
	// MaxDialogs is how many open dialogs a state names: the page in view's,
	// whose page a person acts in, and the newest others'. Four at their
	// bounds take under 20 KiB of [MaxStateBytes] at four bytes a character,
	// so the tabs keep the rest.
	MaxDialogs = 4
	// MaxDialogMessageChars bounds a dialog's message, in characters, its
	// lines kept: five titles' worth, past the line or two a question a
	// person answers runs to, so a longer message shows its start, cut.
	MaxDialogMessageChars = 1000
)

// JPEGHeaderBytes is how far into a frame image/jpeg reads its header, here
// and in the box, which drops a frame whose header lies further: the most one
// marker segment takes, so an encoder's tables and one segment of metadata
// fit before the frame header, and a box can make the check read no more.
const JPEGHeaderBytes = 64 << 10

// WireVersion is the shape of every message on the wire this build reads and
// writes: a later one is refused, never read short of what it says, and a
// poll's answer carries it.
const WireVersion = 1

// Why is why the wire refuses what a box sent, as the bridge answers it.
type Why string

// The reasons a box's post or poll is refused.
const (
	WhyNotJPEG    Why = "not_jpeg"
	WhyDimensions Why = "dimensions"
	WhyMetadata   Why = "metadata"
	WhyState      Why = "state"
	WhyCheckin    Why = "checkin"
	WhyQuery      Why = "query"
	WhyReport     Why = "report"
	WhyOutcome    Why = "outcome"
)

// Valid reports whether w is a reason the wire refuses with.
func (w Why) Valid() bool {
	switch w {
	case WhyNotJPEG, WhyDimensions, WhyMetadata, WhyState, WhyCheckin, WhyQuery, WhyReport, WhyOutcome:
		return true
	}
	return false
}

// Invalid is what a box sent that the wire refuses whole: Why, which the
// bridge answers, and Rule, the bound it broke in the engine's words, never
// the box's.
type Invalid struct {
	Why  Why
	Rule string
}

func (e *Invalid) Error() string { return "browser: " + string(e.Why) + ": " + e.Rule }

// refuse is an *Invalid of why, its rule formatted.
func refuse(why Why, format string, args ...any) error {
	return &Invalid{Why: why, Rule: fmt.Sprintf(format, args...)}
}

// TooFast is a post past its job's or its node's rate, to be sent again no
// sooner than RetryAfter. Its text names no wait: the bridge says it, rounded
// up, as its Retry-After, and the engine's speller of a wait in words
// (statelog.SpokenWait) is in nothing internal/sandbox may link.
type TooFast struct {
	RetryAfter time.Duration
}

func (e *TooFast) Error() string { return "browser: posted faster than it is taken" }

// ErrScreenClosed is what a job's screen answers once the opening it served
// has ended: the relay is to ask again, and reach the opening that serves now.
var ErrScreenClosed = errors.New("browser: the job's screen is closed")

// ErrHoldUnread is a poll a job's screen cannot answer yet, since the seat's
// holder has not read who controls the job's browser: an answer stating no
// hold would release one the box may keep. The bridge answers it as a 503 to
// ask again.
var ErrHoldUnread = errors.New("browser: who controls the job's browser is not read yet")

// FrameCapture is how a frame was taken: by the screencast, or by one capture
// of the page.
type FrameCapture string

// The ways a frame is taken.
const (
	CaptureScreencast FrameCapture = "screencast"
	CaptureScreenshot FrameCapture = "screenshot"
)

// Valid reports whether c is a way a frame is taken.
func (c FrameCapture) Valid() bool { return c == CaptureScreencast || c == CaptureScreenshot }

// FrameMeta is a frame's metadata, as [FrameHeader] carries it: the boot and
// number it was made under, the tab it shows, how and when it was taken, its
// JPEG's size, the page's layout it maps clicks through, its bytes, and the
// batches of a person's input it is the first to show, nil for none.
type FrameMeta struct {
	V            int          `json:"v"`
	Boot         string       `json:"boot"`
	Seq          int64        `json:"seq"`
	Tab          string       `json:"tab"`
	Capture      FrameCapture `json:"capture"`
	AtMS         int64        `json:"at_ms"`
	Width        int          `json:"width"`
	Height       int          `json:"height"`
	DeviceWidth  int          `json:"device_width"`
	DeviceHeight int          `json:"device_height"`
	OffsetTop    int          `json:"offset_top"`
	PageScale    float64      `json:"page_scale"`
	Bytes        int          `json:"bytes"`
	Batch        *BatchTag    `json:"batch,omitempty"`
}

// BatchTag lists the batches of a person's input a frame is the first to show
// (the package doc's "The box's screen on the wire"): the Seqs of Epoch's,
// rising, at most [MaxTagBatches], and BoxMS from the relay's handing the last
// of them over to the frame, both instants the box's clock, which nothing
// compares with another. Only the box knows which those are: a batch between
// two of them drew nothing, was refused, or is one the box let go.
type BatchTag struct {
	Epoch int64   `json:"epoch"`
	Seqs  []int64 `json:"seqs"`
	BoxMS int64   `json:"box_ms"`
}

// Newest is the last batch a parsed tag lists, the one its BoxMS times.
func (t BatchTag) Newest() int64 { return t.Seqs[len(t.Seqs)-1] }

// After is t as the tag of a frame handed on in place of one tagged last that
// nobody was handed: the first now to show last's batches too, it lists them
// before its own, the newest [MaxTagBatches] of them all, at t's BoxMS. A nil
// t is last itself. A last of another epoch, its hold over, or whose batches
// do not all come before t's adds nothing.
func (t *BatchTag) After(last *BatchTag) *BatchTag {
	switch {
	case t == nil:
		return last
	case last == nil || last.Epoch != t.Epoch || last.Newest() >= t.Seqs[0]:
		return t
	}
	seqs := slices.Concat(last.Seqs, t.Seqs)
	return &BatchTag{Epoch: t.Epoch, Seqs: seqs[max(0, len(seqs)-MaxTagBatches):], BoxMS: t.BoxMS}
}

// rising is whether seqs lists 1 to MaxTagBatches batches of a person's input,
// each numbered past the one before.
func rising(seqs []int64) bool {
	last := int64(0)
	for _, seq := range seqs {
		if seq <= last || seq > MaxBatchSeq {
			return false
		}
		last = seq
	}
	return len(seqs) >= 1 && len(seqs) <= MaxTagBatches
}

// ParseFrameMeta reads header, a frame's [FrameHeader], for a body of body
// bytes. A report: a key it does not declare is ignored. Every field must be
// within its bound and bytes the body's length, or the frame is refused
// whole, why metadata.
func ParseFrameMeta(header string, body int) (FrameMeta, error) {
	if len(header) > MaxFrameMetaBytes {
		return FrameMeta{}, refuse(WhyMetadata, "the metadata is %d bytes, past %d", len(header), MaxFrameMetaBytes)
	}
	var m FrameMeta
	if err := json.Unmarshal([]byte(header), &m); err != nil {
		return FrameMeta{}, refuse(WhyMetadata, "the metadata is no JSON object of its fields")
	}
	switch {
	case m.V < 1 || m.V > WireVersion:
		return FrameMeta{}, refuse(WhyMetadata, "v is %d, and this build reads %d", m.V, WireVersion)
	case !lowerHex(m.Boot, 16):
		return FrameMeta{}, refuse(WhyMetadata, "boot is not 16 lower-case hex digits")
	case m.Seq < 1:
		return FrameMeta{}, refuse(WhyMetadata, "seq is %d, below 1", m.Seq)
	case !numbered(m.Tab, 't'):
		return FrameMeta{}, refuse(WhyMetadata, "tab is not t and 1 to 9 digits")
	case !m.Capture.Valid():
		return FrameMeta{}, refuse(WhyMetadata, "capture is neither %s nor %s", CaptureScreencast, CaptureScreenshot)
	case m.AtMS < 0:
		return FrameMeta{}, refuse(WhyMetadata, "at_ms is %d, below 0", m.AtMS)
	case m.Width < 1 || m.Width > MaxFrameWidth || m.Height < 1 || m.Height > MaxFrameHeight:
		return FrameMeta{}, refuse(WhyMetadata, "the frame is %d by %d, outside 1 to %d by 1 to %d", m.Width, m.Height,
			MaxFrameWidth, MaxFrameHeight)
	case m.DeviceWidth < 1 || m.DeviceWidth > MaxDeviceSize || m.DeviceHeight < 1 || m.DeviceHeight > MaxDeviceSize:
		return FrameMeta{}, refuse(WhyMetadata, "the device is %d by %d, outside 1 to %d", m.DeviceWidth,
			m.DeviceHeight, MaxDeviceSize)
	case m.OffsetTop < 0 || m.OffsetTop > MaxDeviceSize:
		return FrameMeta{}, refuse(WhyMetadata, "offset_top is %d, outside 0 to %d", m.OffsetTop, MaxDeviceSize)
	case !(m.PageScale >= MinPageScale && m.PageScale <= MaxPageScale):
		return FrameMeta{}, refuse(WhyMetadata, "page_scale is %g, outside %g to %g", m.PageScale, MinPageScale,
			MaxPageScale)
	case m.Bytes != body || body < 1 || body > MaxFrameBytes:
		return FrameMeta{}, refuse(WhyMetadata, "bytes is %d, and the body %d, at most %d", m.Bytes, body,
			MaxFrameBytes)
	case m.Batch != nil && (m.Batch.Epoch < 1 || !rising(m.Batch.Seqs)):
		return FrameMeta{}, refuse(WhyMetadata, "the batch tag's epoch is %d and its seqs are %s: the epoch is "+
			"from 1, and the seqs 1 to %d, rising, from 1 to %d", m.Batch.Epoch,
			words.AndMore(m.Batch.Seqs, MaxTagBatches), MaxTagBatches, MaxBatchSeq)
	case m.Batch != nil && (m.Batch.BoxMS < 0 || m.Batch.BoxMS > MaxLatencyMS):
		return FrameMeta{}, refuse(WhyMetadata, "the batch tag's box_ms is %d, outside 0 to %d", m.Batch.BoxMS,
			MaxLatencyMS)
	}
	return m, nil
}

// CheckJPEG holds frame to the JPEG m names: it begins with a start of image
// and ends with an end of image, and image/jpeg reads its header within its
// first JPEGHeaderBytes (a baseline, extended or progressive frame), why
// not_jpeg where any of that fails; and that header's size is m's, why
// dimensions where it is not. It reads the markers up to the frame header and
// decodes no pixel.
func CheckJPEG(frame []byte, m FrameMeta) error {
	if !bytes.HasPrefix(frame, []byte{0xff, 0xd8}) || !bytes.HasSuffix(frame, []byte{0xff, 0xd9}) {
		return refuse(WhyNotJPEG, "the frame does not begin and end as a JPEG")
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(frame[:min(len(frame), JPEGHeaderBytes)]))
	if err != nil {
		return refuse(WhyNotJPEG, "no JPEG frame header image/jpeg reads within the first %d bytes", JPEGHeaderBytes)
	}
	if cfg.Width != m.Width || cfg.Height != m.Height {
		return refuse(WhyDimensions, "the JPEG is %d by %d, and its metadata says %d by %d", cfg.Width, cfg.Height,
			m.Width, m.Height)
	}
	return nil
}

// RunState is what a box's browser is doing, as its state says: running,
// launching again after a crash, or crashed out until the box's next ensure.
// A supervisor that does not answer is the relay's check-in to report
// ([SupervisorAbsent]), never a state.
type RunState string

// The states a box's browser is in.
const (
	RunStateRunning    RunState = "running"
	RunStateRestarting RunState = "restarting"
	RunStateCrashedOut RunState = "crashed_out"
)

// RunStates is every state a box's browser is in.
func RunStates() []RunState {
	return []RunState{RunStateRunning, RunStateRestarting, RunStateCrashedOut}
}

// Valid reports whether s is a state a box's browser is in.
func (s RunState) Valid() bool { return slices.Contains(RunStates(), s) }

// State is the box's state of its browser: the boot it numbers under, its
// rev, what the browser is doing, its tabs, the dialogs its pages have open,
// the file chooser a page opened and the popup select it offers while a
// person holds the browser, each nil for none, and the hold it keeps for a
// person, nil for none. A report: keys it does not declare are ignored.
type State struct {
	V           int          `json:"v"`
	Boot        string       `json:"boot"`
	Rev         int64        `json:"rev"`
	Running     RunState     `json:"running"`
	Tabs        []Tab        `json:"tabs"`
	Dialogs     []Dialog     `json:"dialogs"`
	FileChooser *FileChooser `json:"file_chooser"`
	Select      *Select      `json:"select"`
	Hold        *StateHold   `json:"hold"`
}

// DialogType is what a dialog a page opened asks: an alert acknowledged, a
// confirm accepted or dismissed, a prompt's line of text, or whether to leave
// the page (beforeunload).
type DialogType string

// The types of dialog a page opens.
const (
	DialogAlert        DialogType = "alert"
	DialogConfirm      DialogType = "confirm"
	DialogPrompt       DialogType = "prompt"
	DialogBeforeUnload DialogType = "beforeunload"
)

// DialogTypes is every type of dialog a page opens.
func DialogTypes() []DialogType {
	return []DialogType{DialogAlert, DialogConfirm, DialogPrompt, DialogBeforeUnload}
}

// Valid reports whether t is a type of dialog a page opens.
func (t DialogType) Valid() bool { return slices.Contains(DialogTypes(), t) }

// Dialog is a dialog open on one of the state's tabs: its id in the state's
// boot, the tab, its type, its message, Cut where the box cut it to fit, and
// a prompt's default answer, empty for every other type. The message and the
// default are the page's words.
type Dialog struct {
	ID      string     `json:"id"`
	Tab     string     `json:"tab"`
	Type    DialogType `json:"type"`
	Message string     `json:"message" untrusted:"fence"`
	Cut     bool       `json:"cut"`
	Default string     `json:"default" untrusted:"name"`
}

// FileChooser is the file chooser a page opened on one of the state's tabs
// while a person held the browser, and whether it takes several files. The
// box sets nothing on it, so nothing reaches the box from the person.
type FileChooser struct {
	Tab      string `json:"tab"`
	Multiple bool   `json:"multiple"`
}

// Select is the popup select a page offers on one of the state's tabs while a
// person holds the browser: its id in the state's boot, the tab, Cut where
// the box left options out to fit, and the options, at most
// [MaxSelectOptions]. One value is chosen of it, as a popup select takes one.
type Select struct {
	ID      string   `json:"id"`
	Tab     string   `json:"tab"`
	Cut     bool     `json:"cut"`
	Options []Option `json:"options"`
}

// Option is one option of a select: the value a choice names exactly, at most
// [MaxOptionValueBytes], its label, one line of at most [MaxTitleChars]
// characters, and whether it is selected or disabled. Both are the page's
// words.
type Option struct {
	Value    string `json:"value" untrusted:"name"`
	Label    string `json:"label" untrusted:"name"`
	Selected bool   `json:"selected"`
	Disabled bool   `json:"disabled"`
}

// HoldPhase is how far a box's hold for a person has come: arming while the
// model's running call finishes, at most [ArmLimit], then held, every call of
// the model's refused.
type HoldPhase string

// The phases of a box's hold.
const (
	HoldArming HoldPhase = "arming"
	HoldHeld   HoldPhase = "held"
)

// HoldPhases is every phase a box's hold is in.
func HoldPhases() []HoldPhase { return []HoldPhase{HoldArming, HoldHeld} }

// Valid reports whether p is a phase a box's hold is in.
func (p HoldPhase) Valid() bool { return slices.Contains(HoldPhases(), p) }

// StateHold is the box's own word on the hold it keeps: the job and the epoch
// of the person's control it holds under, and its phase. A claim like the rest
// of the state, which the seat's holder takes for its own job's live epoch
// alone.
type StateHold struct {
	Job   string    `json:"job"`
	Epoch int64     `json:"epoch"`
	Phase HoldPhase `json:"phase"`
}

// Tab is one tab of a box's browser: Front is the page in view, at most one.
// TitleCut and URLCut say the box cut its title or replaced its address by
// its origin to fit.
type Tab struct {
	ID       string `json:"id"`
	Title    string `json:"title" untrusted:"name"`
	TitleCut bool   `json:"title_cut"`
	URL      string `json:"url" untrusted:"name"`
	URLCut   bool   `json:"url_cut"`
	Front    bool   `json:"front"`
	Loading  bool   `json:"loading"`
	Crashed  bool   `json:"crashed"`
}

// ParseState reads a state, refusing it whole, why state, past any bound:
// MaxStateBytes; a boot of 16 lower-case hex digits and a rev from 1; a
// state the browser is in; at most MaxTabs tabs, none named twice, at most
// one in front, each title at most MaxTitleChars characters, its controls
// aside, each address at most MaxURLBytes, with no user name or password. On
// a tab it lists: at most MaxDialogs dialogs, none named twice, each of a type
// a page opens, its message at most MaxDialogMessageChars characters, lines
// counted, other controls aside, its default as a title; a file chooser; and
// a select of an id s and 1 to 9 digits, at most MaxSelectOptions options,
// each value at most MaxOptionValueBytes and label at most MaxTitleChars. A
// hold names a job by its lower-case UUID, an epoch from 1 and a hold's phase.
func ParseState(body []byte) (State, error) {
	if len(body) > MaxStateBytes {
		return State{}, refuse(WhyState, "the state is %d bytes, past %d", len(body), MaxStateBytes)
	}
	var s State
	if err := json.Unmarshal(body, &s); err != nil {
		return State{}, refuse(WhyState, "the state is no JSON object of its fields")
	}
	switch {
	case s.V < 1 || s.V > WireVersion:
		return State{}, refuse(WhyState, "v is %d, and this build reads %d", s.V, WireVersion)
	case !lowerHex(s.Boot, 16):
		return State{}, refuse(WhyState, "boot is not 16 lower-case hex digits")
	case s.Rev < 1:
		return State{}, refuse(WhyState, "rev is %d, below 1", s.Rev)
	case !s.Running.Valid():
		return State{}, refuse(WhyState, "running is none of %s, %s and %s", RunStateRunning, RunStateRestarting,
			RunStateCrashedOut)
	case len(s.Tabs) > MaxTabs:
		return State{}, refuse(WhyState, "the state names %d tabs, past %d", len(s.Tabs), MaxTabs)
	case len(s.Dialogs) > MaxDialogs:
		return State{}, refuse(WhyState, "the state names %d dialogs, past %d", len(s.Dialogs), MaxDialogs)
	case s.Hold != nil && !uuidText(s.Hold.Job):
		return State{}, refuse(WhyState, "the hold's job is no lower-case UUID")
	case s.Hold != nil && s.Hold.Epoch < 1:
		return State{}, refuse(WhyState, "the hold's epoch is %d, below 1", s.Hold.Epoch)
	case s.Hold != nil && !s.Hold.Phase.Valid():
		return State{}, refuse(WhyState, "the hold's phase is neither %s nor %s", HoldArming, HoldHeld)
	}
	front := 0
	for i, tab := range s.Tabs {
		if err := checkTab(i, tab, s.Tabs[:i]); err != nil {
			return State{}, err
		}
		if tab.Front {
			front++
		}
	}
	if front > 1 {
		return State{}, refuse(WhyState, "%d tabs are in front, and at most one page is in view", front)
	}
	for i, d := range s.Dialogs {
		if err := checkDialog(i, d, s.Dialogs[:i], s.Tabs); err != nil {
			return State{}, err
		}
	}
	if s.FileChooser != nil && !listsTab(s.Tabs, s.FileChooser.Tab) {
		return State{}, refuse(WhyState, "the file chooser names a tab the state does not list")
	}
	if s.Select != nil {
		if err := checkSelect(*s.Select, s.Tabs); err != nil {
			return State{}, err
		}
	}
	return s, nil
}

// checkSelect holds a state's select to its bounds and to a tab of tabs.
func checkSelect(s Select, tabs []Tab) error {
	switch {
	case !numbered(s.ID, 's'):
		return refuse(WhyState, "the select's id is not s and 1 to 9 digits")
	case !listsTab(tabs, s.Tab):
		return refuse(WhyState, "the select names a tab the state does not list")
	case len(s.Options) > MaxSelectOptions:
		return refuse(WhyState, "the select offers %d options, past %d", len(s.Options), MaxSelectOptions)
	}
	for i, o := range s.Options {
		switch {
		case len(o.Value) > MaxOptionValueBytes:
			return refuse(WhyState, "option %d's value is %d bytes, past %d", i, len(o.Value), MaxOptionValueBytes)
		case titleChars(o.Label) > MaxTitleChars:
			return refuse(WhyState, "option %d's label is %d characters, past %d", i, titleChars(o.Label),
				MaxTitleChars)
		}
	}
	return nil
}

// checkDialog holds the i-th dialog to its bounds and to a tab of tabs, and
// to an id none of before names.
func checkDialog(i int, d Dialog, before []Dialog, tabs []Tab) error {
	switch {
	case !numbered(d.ID, 'd'):
		return refuse(WhyState, "dialog %d's id is not d and 1 to 9 digits", i)
	case !listsTab(tabs, d.Tab):
		return refuse(WhyState, "dialog %d names a tab the state does not list", i)
	case !d.Type.Valid():
		return refuse(WhyState, "dialog %d's type is none of %s, %s, %s and %s", i, DialogAlert, DialogConfirm,
			DialogPrompt, DialogBeforeUnload)
	case messageChars(d.Message) > MaxDialogMessageChars:
		return refuse(WhyState, "dialog %d's message is %d characters, past %d", i, messageChars(d.Message),
			MaxDialogMessageChars)
	case titleChars(d.Default) > MaxTitleChars:
		return refuse(WhyState, "dialog %d's default is %d characters, past %d", i, titleChars(d.Default),
			MaxTitleChars)
	}
	for j, other := range before {
		if other.ID == d.ID {
			return refuse(WhyState, "dialogs %d and %d have one id", j, i)
		}
	}
	return nil
}

// listsTab reports whether one of tabs is the tab id names.
func listsTab(tabs []Tab, id string) bool {
	return slices.ContainsFunc(tabs, func(tab Tab) bool { return tab.ID == id })
}

// checkTab holds the i-th tab to its bounds, and to an id none of before
// names.
func checkTab(i int, tab Tab, before []Tab) error {
	switch {
	case !numbered(tab.ID, 't'):
		return refuse(WhyState, "tab %d's id is not t and 1 to 9 digits", i)
	case titleChars(tab.Title) > MaxTitleChars:
		return refuse(WhyState, "tab %d's title is %d characters, past %d", i, titleChars(tab.Title), MaxTitleChars)
	case len(tab.URL) > MaxURLBytes:
		return refuse(WhyState, "tab %d's address is %d bytes, past %d", i, len(tab.URL), MaxURLBytes)
	case carriesUser(tab.URL):
		return refuse(WhyState, "tab %d's address carries a user name or password", i)
	}
	for j, other := range before {
		if other.ID == tab.ID {
			return refuse(WhyState, "tabs %d and %d have one id", j, i)
		}
	}
	return nil
}

// titleChars is how many characters a title is: its code points, C0 and C1
// controls (and DEL) aside, which the box strips before it counts.
func titleChars(title string) int {
	n := 0
	for _, r := range title {
		if !unicode.IsControl(r) {
			n++
		}
	}
	return n
}

// messageChars is how many characters a dialog's message is: its code points,
// its line feeds and tabs counted and its other controls aside, which the box
// strips, keeping its lines.
func messageChars(message string) int {
	n := 0
	for _, r := range message {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			n++
		}
	}
	return n
}

// carriesUser reports whether address names a user, with a password or
// without: an @ in its authority, from its scheme's // up to a path, a query
// or a fragment, whatever scheme wraps it (view-source:, blob:), each read as
// the address it wraps. It reads bytes, as the box does before it sends a
// state (live's state.mjs), never through net/url, which refuses an escape
// Chromium keeps (%zz) and so would take such an address with its user whole.
func carriesUser(address string) bool {
	for {
		scheme, rest, ok := strings.Cut(address, ":")
		if !ok || !isScheme(scheme) {
			return false
		}
		authority, hierarchical := strings.CutPrefix(rest, "//")
		if !hierarchical {
			address = rest
			continue
		}
		if end := strings.IndexAny(authority, "/?#"); end >= 0 {
			authority = authority[:end]
		}
		return strings.Contains(authority, "@")
	}
}

// isScheme reports whether s is a URL's scheme: a letter, then letters,
// digits, plus signs, hyphens and dots (RFC 3986).
func isScheme(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):
		default:
			return false
		}
	}
	return true
}

// SupervisorPresence is whether a box's supervisor answers its relay.
type SupervisorPresence string

// A box's supervisor answers its relay, or nothing does.
const (
	SupervisorAnswering SupervisorPresence = "answering"
	SupervisorAbsent    SupervisorPresence = "absent"
)

// SupervisorPresences is every presence a check-in says of a box's supervisor.
func SupervisorPresences() []SupervisorPresence {
	return []SupervisorPresence{SupervisorAnswering, SupervisorAbsent}
}

// Valid reports whether p says whether a supervisor answers.
func (p SupervisorPresence) Valid() bool { return slices.Contains(SupervisorPresences(), p) }

// Play is a part of a person's control a box's helper plays, which its
// check-in names: hold, a supervisor keeping the model off the browser while
// a person holds it, and batch, applying their input under that hold.
type Play string

// The parts a box's helper plays: PlayHold a box that holds the model off
// while a person holds its browser, PlayBatch one that applies their input.
const (
	PlayHold  Play = "hold"
	PlayBatch Play = "batch"
)

// Plays is every part this build reads a box naming.
func Plays() []Play { return []Play{PlayHold, PlayBatch} }

// Valid reports whether p is a part this build reads.
func (p Play) Valid() bool { return slices.Contains(Plays(), p) }

// Checkin is whether a job's model connection holds its box's browser, and
// since when by the box's clock, as the relay reports it; Supervisor says
// whether the supervisor that would know answers the relay at all, Plays
// what of a person's control its helper plays, as that supervisor says, none
// on the relay's own check-in, and Rates the frame rates a second its relay
// takes a watch at, none from a relay that takes WatchFPS alone.
type Checkin struct {
	V          int                `json:"v"`
	Job        string             `json:"job"`
	Connected  bool               `json:"connected"`
	SinceMS    int64              `json:"since_ms"`
	Supervisor SupervisorPresence `json:"supervisor"`
	Plays      []Play             `json:"plays"`
	Rates      []int              `json:"rates"`
}

// ParseCheckin reads a check-in for job, the hub's launch, refusing it whole,
// why checkin, past MaxCheckinBytes, of another job, or saying neither that
// a supervisor answers nor that none does. Its plays are read as this build
// knows them, each once: a part a later build plays is dropped, as a report's
// key this build does not declare is, and the rest kept; and its rates as
// this build asks them, WatchFPS and ControlFPS, each once, any other dropped.
func ParseCheckin(body []byte, job string) (Checkin, error) {
	if len(body) > MaxCheckinBytes {
		return Checkin{}, refuse(WhyCheckin, "the check-in is %d bytes, past %d", len(body), MaxCheckinBytes)
	}
	var c Checkin
	if err := json.Unmarshal(body, &c); err != nil {
		return Checkin{}, refuse(WhyCheckin, "the check-in is no JSON object of its fields")
	}
	switch {
	case c.V < 1 || c.V > WireVersion:
		return Checkin{}, refuse(WhyCheckin, "v is %d, and this build reads %d", c.V, WireVersion)
	case job == "" || c.Job != job:
		return Checkin{}, refuse(WhyCheckin, "the check-in is not this job's")
	case c.SinceMS < 0:
		return Checkin{}, refuse(WhyCheckin, "since_ms is %d, below 0", c.SinceMS)
	case !c.Supervisor.Valid():
		return Checkin{}, refuse(WhyCheckin, "supervisor is neither %s nor %s", SupervisorAnswering, SupervisorAbsent)
	}
	var known []Play
	for _, p := range c.Plays {
		if p.Valid() && !slices.Contains(known, p) {
			known = append(known, p)
		}
	}
	c.Plays = known
	var rates []int
	for _, fps := range c.Rates {
		if (fps == WatchFPS || fps == ControlFPS) && !slices.Contains(rates, fps) {
			rates = append(rates, fps)
		}
	}
	c.Rates = rates
	return c, nil
}

// PollQuery is what a relay's poll names: the hub it last heard from, empty
// at first, the level of the answer it last read, and After, the cursor that
// hub last gave it, which passes every command up to it. NamesAfter is
// whether it named one: a relay names none to a hub that has given it no
// cursor, and one of a build that reads no commands names none at all, After
// then 0.
type PollQuery struct {
	Hub        string
	Level      int
	After      int64
	NamesAfter bool
}

// ParsePollQuery reads a poll's query: hub, empty or 32 lower-case hex digits,
// and level, a whole number, each exactly once; after, a whole number, at most
// once, its absence read as 0; and no other parameter, since a parameter this
// build does not declare asks for what it cannot answer.
func ParsePollQuery(q url.Values) (PollQuery, error) {
	for key, values := range q {
		if key != "hub" && key != "level" && key != "after" {
			return PollQuery{}, refuse(WhyQuery, "a poll takes hub, level and after alone")
		}
		if len(values) != 1 {
			return PollQuery{}, refuse(WhyQuery, "%s is named %d times", key, len(values))
		}
	}
	hub, level := q.Get("hub"), q.Get("level")
	if !q.Has("hub") || !q.Has("level") {
		return PollQuery{}, refuse(WhyQuery, "a poll names both hub and level")
	}
	if hub != "" && !lowerHex(hub, 32) {
		return PollQuery{}, refuse(WhyQuery, "hub is neither empty nor 32 lower-case hex digits")
	}
	n, err := strconv.Atoi(level)
	if !digits(level) || err != nil {
		return PollQuery{}, refuse(WhyQuery, "level is not a whole number")
	}
	var after int64
	if q.Has("after") {
		a := q.Get("after")
		if after, err = strconv.ParseInt(a, 10, 64); !digits(a) || err != nil {
			return PollQuery{}, refuse(WhyQuery, "after is not a whole number")
		}
	}
	return PollQuery{Hub: hub, Level: n, After: after, NamesAfter: q.Has("after")}, nil
}

// Watch is whether anybody watches a job's browser, and the most frames a
// second the box is to send while they do.
type Watch struct {
	On  bool `json:"on"`
	FPS int  `json:"fps"`
}

// PollAnswer is a poll's answer: the hub that answers and its level, which
// the relay names in its next poll, the watch, a person's hold on the
// browser, null while nobody holds it, and the commands the hub queued for
// the box past the poll's after, in their order, with the Cursor that passes
// them: the last one's seq, or where it carries none the newest seq the hub
// numbered. Every field is sent, false, 0 and an empty list among them.
type PollAnswer struct {
	V        int       `json:"v"`
	Hub      string    `json:"hub"`
	Level    int       `json:"level"`
	Watch    Watch     `json:"watch"`
	Hold     *Hold     `json:"hold"`
	Cursor   int64     `json:"cursor"`
	Commands []Command `json:"commands"`
}

// CommandKind is what a command tells a box.
type CommandKind string

// The kinds of command.
const (
	// CommandEnded is how a person's hold ended, in the engine's words, which
	// the box tells the model once.
	CommandEnded CommandKind = "ended"
	// CommandTold is that the model was told how the hold at its epoch ended
	// another way, a run's wait for the hand-back answering it, so the box
	// tells it no more.
	CommandTold CommandKind = "told"
	// CommandBatch is a person's input ([Batch]), which the box applies.
	CommandBatch CommandKind = "batch"
)

// CommandKinds is every kind of command this build's wire carries.
func CommandKinds() []CommandKind { return []CommandKind{CommandEnded, CommandTold, CommandBatch} }

// Valid reports whether k is a kind of command this build's wire carries.
func (k CommandKind) Valid() bool { return slices.Contains(CommandKinds(), k) }

// Command is one command a hub queues for its box, numbered from 1 a hub
// (Seq), which waits until a poll's after passes it: its kind, the epoch of
// the person's control it is about, and for ended the engine's words for how
// that control ended, empty for told, each always sent; and a batch's own seq
// (Batch), Boot and Events ([Batch.Command]), which a command of another kind
// leaves out.
type Command struct {
	Seq    int64       `json:"seq"`
	Kind   CommandKind `json:"kind"`
	Epoch  int64       `json:"epoch"`
	Words  string      `json:"words"`
	Batch  int64       `json:"batch,omitzero"` //wiregate:absent-is-zero a batch's seq is at least 1, and no other kind has one
	Boot   string      `json:"boot,omitzero"`
	Events []Event     `json:"events,omitzero"`
}

// The words a box closes what it tells the model of the ends with, once
// after them all (the package doc's "A person's hold on the wire"): true of
// every end, whoever held the browser and however it ended.
const (
	// SnapshotWords tells the model the page it last read may be gone.
	SnapshotWords = "Take a fresh snapshot before you act: the page may have changed while they had it."
	// NotRunWords tells it the call the box answered in the server's place
	// was never made.
	NotRunWords = "This browser call was not run; make it again if you still need it."
	// ClosingWords are both, in that order.
	ClosingWords = SnapshotWords + " " + NotRunWords
)

// The words that close every refusal of a call while a person holds the
// browser, which the brief a run with a browser is given repeats, so what it
// is promised is what it is told: true of every hold, however it ends.
const (
	// OtherWorkWords tells the model what to do while a person holds it: its
	// other work, or the wait its run's surface offers a browser seat.
	OtherWorkWords = "Do other work, or call " + toolname.WaitForBrowser + " to wait until they hand it back."
	// GoOnWords tells it a person's control never ends its run.
	GoOnWords = "Never end your run because a person has your browser."
)

// The words a box tells the model the tabs in that were opened and closed
// while the holds it tells of lived, after the ends' own: a line of
// TabsWords, then a line a tab, OpenedWords or ClosedWords and the tab's
// title and origin in a page's fence, and MoreWords counting the rest, its one
// %d the count. The engine's, as the closing words are.
const (
	TabsWords   = "Tabs opened or closed while a person had your browser:"
	OpenedWords = "Opened"
	ClosedWords = "Closed"
	MoreWords   = "And %d more tabs."
)

// OutcomeKind is what an outcome a box posts reports.
type OutcomeKind string

// The outcomes a box posts: OutcomeHoldReport a hold's report ([HoldReport]),
// OutcomeBatch a batch's ([Outcome]).
const (
	OutcomeHoldReport OutcomeKind = "hold_report"
	OutcomeBatch      OutcomeKind = "outcome"
)

// Valid reports whether k is an outcome this build reads.
func (k OutcomeKind) Valid() bool { return k == OutcomeHoldReport || k == OutcomeBatch }

// HoldReport is a box's report of one hold of a person's, posted once as the
// hold ends: the epoch it held under, and its own ID, which the box draws as
// it makes it, so a post repeated after its answer was lost is taken once and
// an epoch's hold placed again after it lapsed is a second report; where the
// person took the browser, the origins any tab's main frame committed to and
// the tabs opened and closed, each list at most [MaxReportTabs], More counting
// those left out; how many calls of the model it refused, and whether it cut
// one off at [ArmLimit]; and Hubs, how many hubs' answers stated it, which the
// relay adds. A report, the box's word: keys it does not declare are ignored.
type HoldReport struct {
	V            int           `json:"v"`
	T            OutcomeKind   `json:"t"`
	Epoch        int64         `json:"epoch"`
	ID           string        `json:"id"`
	Origins      []string      `json:"origins" untrusted:"name"`
	TabsOpened   []ReportedTab `json:"tabs_opened"`
	TabsClosed   []ReportedTab `json:"tabs_closed"`
	More         int64         `json:"more"`
	ModelRefused int64         `json:"model_refused"`
	Cut          bool          `json:"cut"`
	Hubs         int64         `json:"hubs"`
}

// ReportedTab is a tab a hold's report names: its id, and its title and
// origin, an opened tab's as the hold ended and a closed one's as it closed.
type ReportedTab struct {
	ID     string `json:"id"`
	Title  string `json:"title" untrusted:"name"`
	Origin string `json:"origin" untrusted:"name"`
}

// ParseHoldReport reads an outcome's body as a hold's report, refusing it
// whole, why report, past any bound: MaxOutcomeBytes; t a hold's report; an
// epoch of at least 1 and an id of 16 lower-case hex digits; at most
// MaxReportOrigins origins and MaxReportTabs tabs each way, each origin at
// most MaxOriginBytes and carrying no user name or password, each tab's id a
// tab's, its title within MaxTitleChars and its origin an origin's bound; and
// counts of zero or more. Never trimmed: the box fits its report to these
// before it sends it.
func ParseHoldReport(body []byte) (HoldReport, error) {
	if len(body) > MaxOutcomeBytes {
		return HoldReport{}, refuse(WhyReport, "the report is %d bytes, past %d", len(body), MaxOutcomeBytes)
	}
	var r HoldReport
	if err := json.Unmarshal(body, &r); err != nil {
		return HoldReport{}, refuse(WhyReport, "the report is no JSON object of its fields")
	}
	switch {
	case r.V < 1 || r.V > WireVersion:
		return HoldReport{}, refuse(WhyReport, "v is %d, and this build reads %d", r.V, WireVersion)
	case r.T != OutcomeHoldReport:
		return HoldReport{}, refuse(WhyReport, "t is %q, and this build reads %s alone", r.T, OutcomeHoldReport)
	case r.Epoch < 1:
		return HoldReport{}, refuse(WhyReport, "epoch is %d, below 1", r.Epoch)
	case !lowerHex(r.ID, 16):
		return HoldReport{}, refuse(WhyReport, "id is not 16 lower-case hex digits")
	case len(r.Origins) > MaxReportOrigins:
		return HoldReport{}, refuse(WhyReport, "the report names %d origins, past %d", len(r.Origins),
			MaxReportOrigins)
	case len(r.TabsOpened) > MaxReportTabs || len(r.TabsClosed) > MaxReportTabs:
		return HoldReport{}, refuse(WhyReport, "the report names %d tabs opened and %d closed, past %d each",
			len(r.TabsOpened), len(r.TabsClosed), MaxReportTabs)
	case r.More < 0 || r.ModelRefused < 0 || r.Hubs < 0:
		return HoldReport{}, refuse(WhyReport, "more, model_refused and hubs are %d, %d and %d, one below 0",
			r.More, r.ModelRefused, r.Hubs)
	}
	for i, origin := range r.Origins {
		if why := originRule(origin); why != "" {
			return HoldReport{}, refuse(WhyReport, "origin %d %s", i, why)
		}
	}
	for i, tab := range slices.Concat(r.TabsOpened, r.TabsClosed) {
		switch why := originRule(tab.Origin); {
		case !numbered(tab.ID, 't'):
			return HoldReport{}, refuse(WhyReport, "tab %d's id is not t and 1 to 9 digits", i)
		case titleChars(tab.Title) > MaxTitleChars:
			return HoldReport{}, refuse(WhyReport, "tab %d's title is %d characters, past %d", i,
				titleChars(tab.Title), MaxTitleChars)
		case why != "":
			return HoldReport{}, refuse(WhyReport, "tab %d's origin %s", i, why)
		}
	}
	return r, nil
}

// originRule is the bound a report's origin breaks, as the words that follow
// naming it, or "" for one within them: at most MaxOriginBytes, and no user
// name or password, which a state's address never carries either.
func originRule(origin string) string {
	switch {
	case len(origin) > MaxOriginBytes:
		return fmt.Sprintf("is %d bytes, past %d", len(origin), MaxOriginBytes)
	case carriesUser(origin):
		return "carries a user name or password"
	}
	return ""
}

// Hold is a person's hold on a box's browser, as each poll's answer restates
// it: the job, the epoch of their control, how long past this answer the box
// keeps it unless restated (TTLMS), and the engine's words to the model for a
// call refused while held, for one stopped at [ArmLimit], and for an end the
// box never heard. It names no holder and no start: the words carry both, as
// the engine renders them. Every field is sent.
type Hold struct {
	Job     string `json:"job"`
	Epoch   int64  `json:"epoch"`
	TTLMS   int64  `json:"ttl_ms"`
	Refusal string `json:"refusal"`
	Cut     string `json:"cut"`
	Lost    string `json:"lost"`
}

// RelayWiring is the one file a job's relay is started on: the version of its
// shape, the route its run's bridge serves the job's browser on, holding the
// run's token, and the job's launch.
type RelayWiring struct {
	V   int    `json:"v"`
	URL string `json:"url"`
	Job string `json:"job"`
}

// lowerHex reports whether s is n lower-case hex digits.
func lowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// uuidText reports whether s is a UUID as the engine writes one: 32 lower-case
// hex digits in groups of 8, 4, 4, 4 and 12, joined by hyphens.
func uuidText(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case (c < '0' || c > '9') && (c < 'a' || c > 'f'):
			return false
		}
	}
	return true
}

// numbered reports whether s is an id the box numbers within one boot, a tab's
// (t) or a dialog's (d): prefix and 1 to 9 decimal digits, since the box draws
// a new boot rather than a tenth digit.
func numbered(s string, prefix byte) bool {
	return len(s) >= 2 && len(s) <= 10 && s[0] == prefix && digits(s[1:])
}

// wordID reports whether s is an id a person's word names (Event's Field): an
// unknown field's (f), a document's (p) or a prompt's dialog's (d).
func wordID(s string) bool {
	return numbered(s, 'f') || numbered(s, 'p') || numbered(s, 'd')
}

// digits reports whether s is one or more decimal digits.
func digits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
