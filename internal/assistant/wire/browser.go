package wire

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/words"
)

// A PLAN STEP WORKED IN THE PERSON'S DESKTOP BROWSER (ADR-0186). The desktop
// app's browser is driven only through its own bridge, from the person's own
// dashboard tab, one plan step at a time: the person starts the step's scope
// with a click, the turn is bound to it, and each browser call is a page-side
// action the tab claims, runs through the bridge and reports.

// BrowserMaxSites is the most sites one step's scope names: the desktop
// bridge's own bound on `browser.begin`.
const BrowserMaxSites = 5

// BrowserOutlineMaxBytes is the longest page outline a browser report
// carries, in bytes: what the model reads of one tool result, so the tab cuts
// a longer page and the model scrolls for the rest.
const BrowserOutlineMaxBytes = 16 << 10

// BrowserFileNameMaxBytes is the longest file name a report names, and
// BrowserMaxFiles the most names one report carries.
const (
	BrowserFileNameMaxBytes = 255
	BrowserMaxFiles         = 4
)

// PlanBrowser is how an outside step is worked in the person's desktop
// browser: the sites and first page the engine allows, from the vendor's own
// allowlist, and the step whose field takes a file the step downloads.
type PlanBrowser struct {
	// Sites are the hosts the step's scope may open, the step's own page's
	// host first, at most [BrowserMaxSites].
	Sites []string `json:"sites"`
	// URL is the page the browser opens first: the step's vendor page.
	URL string `json:"url"`
	// Upload is the plan step whose page takes the file this step downloads,
	// "" for a step that yields no file; Field is the setup form's field
	// there, "" where that page is an agent's identity sheet, which takes
	// one file.
	Upload string `json:"upload,omitempty"`
	Field  string `json:"field,omitempty"`
	// Seat is the agent whose own form at an installed module holds Field, by its
	// handle, "" for a field of the company's form.
	Seat string `json:"seat,omitempty"`
	// Identity is the agent and the lane whose identity takes that file,
	// where the upload page is an agent's identity sheet.
	Identity *PlanBrowserIdentity `json:"identity,omitempty"`
}

// PlanBrowserIdentity is the agent identity a browser step's file is for: the
// agent by its handle and its name, and the lane by its key and its vendor's
// name, as the plan step's button names them.
type PlanBrowserIdentity struct {
	Seat     string `json:"seat"`
	Agent    string `json:"agent"`
	Lane     string `json:"lane"`
	LaneName string `json:"lane_name"`
}

// validate holds a browser binding to https hosts, a first page on one of
// them, and the bridge's bound.
func (b *PlanBrowser) validate() error {
	if len(b.Sites) == 0 || len(b.Sites) > BrowserMaxSites {
		return fmt.Errorf("%w: a step's browser names 1 to %d sites", ErrInvalid, BrowserMaxSites)
	}
	for _, s := range b.Sites {
		if s == "" || strings.ContainsAny(s, "/:@ ") {
			return fmt.Errorf("%w: a browser site is a host name, not %q", ErrInvalid, s)
		}
	}
	if !strings.HasPrefix(b.URL, "https://") || !slices.Contains(b.Sites, hostOf(b.URL)) {
		return fmt.Errorf("%w: a step's first browser page is https on one of its sites", ErrInvalid)
	}
	if b.Field != "" && b.Upload == "" {
		return fmt.Errorf("%w: a step's upload field is on its upload step", ErrInvalid)
	}
	if b.Seat != "" && b.Field == "" {
		return fmt.Errorf("%w: a step's file goes to a field of the agent's form", ErrInvalid)
	}
	if i := b.Identity; i != nil && (b.Upload == "" || b.Field != "" || i.Seat == "" ||
		i.Agent == "" || i.Lane == "" || i.LaneName == "") {
		return fmt.Errorf("%w: a step's upload identity names its agent and lane on its upload "+
			"step, with no field", ErrInvalid)
	}
	return nil
}

// PlanRunSaidMaxRunes bounds a run's line: one sentence under its step.
const PlanRunSaidMaxRunes = 200

// PlanRun is how a step's latest run in the person's desktop browser ended
// it through browser_end: the turn and its outcome, which the engine
// validated. A run whose turn ended any other way left the step as it was.
type PlanRun struct {
	TurnID  uuid.UUID      `json:"turn_id"`
	Outcome PlanRunOutcome `json:"outcome"`
	// Said is the run's one plain line, as the engine recorded it from the
	// model's words or its own: what the step did, or what it needs.
	Said string `json:"said"`
	// At is when the engine recorded it, RFC 3339 in UTC.
	At string `json:"at"`
	// Replaces is the identity the step's upload page kept when a done run
	// ended (an agent's key the new one replaces), "" for none: that page's
	// step is done only once another identity is kept there. For an agent's own
	// form at a module it is the agent, whose setup stood already: nothing says
	// which key that form holds, so the person says the step is done.
	Replaces string `json:"replaces,omitempty"`
	// Attempt is which run of the step since it was last made current this
	// was, from 1: the dashboard runs a step again by itself only once after
	// a check refuted a finished run (ADR-0186).
	Attempt int `json:"attempt"`
	// Presses is the step's [PlanStep.Presses] when the run ended: a press
	// recorded since asks for one more run of a step a check refuted.
	Presses int `json:"presses,omitempty"` //wiregate:absent-is-zero a run no press preceded
}

// PlanRunOutcome is how a run ended its step, judged on the step's own goal
// alone: a later step of the plan is never part of it.
type PlanRunOutcome string

const (
	// PlanRunDone is a step the run did, which the plan then counts done.
	PlanRunDone PlanRunOutcome = "done"
	// PlanRunNotDone is a step the run could not do; it stays current.
	PlanRunNotDone PlanRunOutcome = "not_done"
	// PlanRunAlready is a step whose goal the run found already met on the
	// page, so it did nothing: the plan counts it done, drawn already so. A
	// step that brings a file is never already so (ADR-0186).
	PlanRunAlready PlanRunOutcome = "already"
)

// PlanRunOutcomes are the three.
var PlanRunOutcomes = []PlanRunOutcome{PlanRunDone, PlanRunNotDone, PlanRunAlready}

// Valid reports whether o is an outcome this build knows.
func (o PlanRunOutcome) Valid() bool { return slices.Contains(PlanRunOutcomes, o) }

// Finished reports an outcome that leaves its step's goal met: done by the
// run, or already so.
func (o PlanRunOutcome) Finished() bool { return o == PlanRunDone || o == PlanRunAlready }

// Validate holds a run to a turn, a known outcome and one bounded line.
func (r *PlanRun) Validate() error {
	switch {
	case r.TurnID == uuid.Nil || !r.Outcome.Valid():
		return fmt.Errorf("%w: a plan run names its turn and one of %s", ErrInvalid,
			words.Or(PlanRunOutcomes))
	case !utf8.ValidString(r.Said) || utf8.RuneCountInString(r.Said) > PlanRunSaidMaxRunes ||
		strings.ContainsAny(r.Said, "\n\r"):
		return fmt.Errorf("%w: a plan run's line is one line of at most %d characters", ErrInvalid,
			PlanRunSaidMaxRunes)
	}
	return nil
}

// TurnBrowser is the plan step a turn worked in the person's desktop browser
// ([BrowserRequest]), by its plan and step: the drawer draws the turn inside
// that step.
type TurnBrowser struct {
	PlanID uuid.UUID `json:"plan_id"`
	Step   string    `json:"step"`
}

// hostOf is an https address's host, "" for anything else.
func hostOf(address string) string {
	rest, ok := strings.CutPrefix(address, "https://")
	if !ok {
		return ""
	}
	host, _, _ := strings.Cut(rest, "/")
	host, _, _ = strings.Cut(host, "?")
	host, _, _ = strings.Cut(host, "#")
	return host
}

// BrowserRequest asks a turn to work one plan step in the person's desktop
// browser, under the scope the app started there: [TurnRequest]'s
// `browser`, sent with no question of the person's own.
type BrowserRequest struct {
	// CardID is the plan card, and Step the outside step on it.
	CardID uuid.UUID `json:"card_id"`
	Step   string    `json:"step"`
	// ScopeID is the desktop app's scope for the step (`browser.begin`).
	ScopeID uuid.UUID `json:"scope_id"`
}

// Validate holds a request to a card, a step and a scope.
func (r *BrowserRequest) Validate() error {
	if r.CardID == uuid.Nil || r.ScopeID == uuid.Nil || r.Step == "" ||
		len(r.Step) > PageIDMaxBytes {
		return fmt.Errorf("%w: browser names its plan card, its step and its scope", ErrInvalid)
	}
	return nil
}

// HeldFilesMax is the most files a question reports: a plan's file steps,
// with room to spare.
const HeldFilesMax = 4

// HeldFileWhere is where a file a plan step downloaded is now.
type HeldFileWhere string

const (
	// HeldInApp is a file the desktop app holds for its plan step, until a time.
	HeldInApp HeldFileWhere = "app"
	// HeldInDownloads is one the app saved to the person's Downloads folder.
	HeldInDownloads HeldFileWhere = "downloads"
)

// Valid reports whether w is a place this build knows.
func (w HeldFileWhere) Valid() bool { return w == HeldInApp || w == HeldInDownloads }

// HeldFile is where a file one of the conversation's plan steps downloaded
// is now, as the person's tab reads it from the desktop app ([TurnRequest]'s
// `held_files`): never its name or its bytes, so nothing of the site's
// reaches the model through it.
type HeldFile struct {
	// PlanID and Step are the plan step whose page takes the file.
	PlanID uuid.UUID     `json:"plan_id"`
	Step   string        `json:"step"`
	Where  HeldFileWhere `json:"where"`
	// Until is when the app moves a file it holds to Downloads.
	Until *time.Time `json:"until,omitempty"`
}

// ValidateHeldFiles holds a question's held files to their bound, a plan
// step each, a known place, and a time for a file the app holds.
func ValidateHeldFiles(files []HeldFile) error {
	if len(files) > HeldFilesMax {
		return fmt.Errorf("%w: a question reports at most %d held files", ErrInvalid, HeldFilesMax)
	}
	for _, f := range files {
		switch {
		case f.PlanID == uuid.Nil || f.Step == "" || len(f.Step) > PageIDMaxBytes:
			return fmt.Errorf("%w: a held file names its plan and its step", ErrInvalid)
		case !f.Where.Valid():
			return fmt.Errorf("%w: a held file is in the app or in Downloads, not %q", ErrInvalid,
				f.Where)
		case (f.Where == HeldInApp) != (f.Until != nil):
			return fmt.Errorf("%w: a held file says until when exactly while the app holds it",
				ErrInvalid)
		}
	}
	return nil
}

// BrowserMethod and BrowserActionPath are a browser action's request: a call
// of the desktop bridge the tab holding the step's scope makes, never sent to
// the engine, its call's name under the path (`/browser-actions/browser.read`)
// and its arguments as the body (ADR-0186).
const (
	BrowserMethod     = "BROWSER"
	BrowserActionPath = "/browser-actions/"
)

// BrowserCall is one call a browser action makes of the desktop bridge.
type BrowserCall string

const (
	// BrowserRead reads the page as an outline (`browser.read`).
	BrowserRead BrowserCall = "browser.read"
	// BrowserAct takes one step citing the latest snapshot (`browser.act`).
	BrowserAct BrowserCall = "browser.act"
	// BrowserHandoff hands the page to the person until they press Continue
	// (`browser.handoff`).
	BrowserHandoff BrowserCall = "browser.handoff"
	// BrowserEnd ends the step's scope (`browser.end`).
	BrowserEnd BrowserCall = "browser.end"
	// BrowserOpen asks the person, in the app, to let Ask Crewlet use one
	// site outside a plan step (`browser.request`); allowed, the app's scope
	// on that site binds the rest of the turn.
	BrowserOpen BrowserCall = "browser.request"
	// BrowserUseTab asks the person, in the app, to let Ask Crewlet work in
	// the page they have in front, outside a plan step, loading nothing
	// (`browser.useTab`); allowed, the app's scope on that page's site binds
	// the rest of the turn, in that tab.
	BrowserUseTab BrowserCall = "browser.useTab"
	// BrowserTabs lists the tabs on sites the engine may read (`browser.tabs`).
	BrowserTabs BrowserCall = "browser.tabs"
)

// BrowserCalls are the seven, in declaration order.
var BrowserCalls = []BrowserCall{BrowserRead, BrowserAct, BrowserHandoff, BrowserEnd, BrowserOpen,
	BrowserUseTab, BrowserTabs}

// Valid reports whether c is a call this build makes.
func (c BrowserCall) Valid() bool { return slices.Contains(BrowserCalls, c) }

// BrowserCode is why the desktop bridge refused a call: its own error codes.
type BrowserCode string

// The bridge's codes: a method the app lacks, arguments it refused, a click
// it needed, the person's no (or a rule's), nothing to act on now, a spent
// snapshot, a prompt closed unanswered, and anything else.
const (
	BrowserUnsupported BrowserCode = "unsupported"
	BrowserInvalid     BrowserCode = "invalid"
	BrowserActivation  BrowserCode = "activation"
	BrowserDenied      BrowserCode = "denied"
	BrowserUnavailable BrowserCode = "unavailable"
	BrowserStale       BrowserCode = "stale"
	BrowserCancelled   BrowserCode = "cancelled"
	BrowserFailed      BrowserCode = "failed"
)

// BrowserCodes are the eight, in declaration order.
var BrowserCodes = []BrowserCode{BrowserUnsupported, BrowserInvalid, BrowserActivation, BrowserDenied,
	BrowserUnavailable, BrowserStale, BrowserCancelled, BrowserFailed}

// Valid reports whether c is a code this build knows.
func (c BrowserCode) Valid() bool { return slices.Contains(BrowserCodes, c) }

// Ends reports a refusal after which the step's scope is gone: the browser
// closed, the person stopped it, or the tab ended it past the report window.
// The dashboard ends its scope on the same codes (ASSISTANT_BROWSER_ENDING_CODES).
func (c BrowserCode) Ends() bool { return c == BrowserUnavailable || c == BrowserCancelled }

// BrowserReport is what the person's browser answered a browser action, on
// its [ActionReport]: the page after a read or a step, or the bridge's
// refusal. A file a step downloaded is named, never carried: its bytes go
// from the desktop app to the dashboard's own form and nowhere else.
type BrowserReport struct {
	// Code is the bridge's refusal, absent for a call it carried out.
	Code BrowserCode `json:"code,omitempty"`
	// URL and Title are the page's, once the call answered them.
	URL   string `json:"url,omitempty"`
	Title string `json:"title,omitempty"`
	// SnapshotID is a read's snapshot, which the next step cites.
	SnapshotID *uuid.UUID `json:"snapshot_id,omitempty"`
	// Outline is a read's page as its accessibility outline, at most
	// [BrowserOutlineMaxBytes]; elements carry `[ref=N]`.
	Outline string `json:"outline,omitempty"`
	// Attached are the names of the files the step downloaded since the
	// tab's last report, each put on the plan step's own upload field;
	// Ready those the tab holds for the plan's upload step, which the
	// person saves there; and Downloads those no field took, which the
	// desktop app saved to the person's Downloads folder.
	Attached  []string `json:"attached,omitempty"`
	Ready     []string `json:"ready,omitempty"`
	Downloads []string `json:"downloads,omitempty"`
	// ScopeID and Site are the app's answer to an allowed browser.request or
	// browser.useTab: the scope the rest of the turn works in, and the one
	// site it holds.
	ScopeID *uuid.UUID `json:"scope_id,omitempty"`
	Site    string     `json:"site,omitempty"`
	// TabID is the tab the call worked in, or the one a scope's first page
	// is in, where the app says.
	TabID *uuid.UUID `json:"tab_id,omitempty"`
	// Tabs are the tabs browser.tabs listed, on sites the engine may read,
	// and OtherTabs how many others there are, named to nobody.
	Tabs      []BrowserTab `json:"tabs,omitempty"`
	OtherTabs int          `json:"other_tabs,omitempty"`
}

// Files is how many files the report names.
func (b *BrowserReport) Files() int { return len(b.Attached) + len(b.Ready) + len(b.Downloads) }

// Held is how many of them reached the person's tab for the plan's upload
// step: put on its field, or held for it. A file left for Downloads is not.
func (b *BrowserReport) Held() int { return len(b.Attached) + len(b.Ready) }

// Validate holds a report to its bounds and a known code.
func (b *BrowserReport) Validate() error {
	switch {
	case b.Code != "" && !b.Code.Valid():
		return fmt.Errorf("%w: browser code %q is not one of %s", ErrInvalid, b.Code,
			words.Or(BrowserCodes))
	case len(b.Outline) > BrowserOutlineMaxBytes || !utf8.ValidString(b.Outline):
		return fmt.Errorf("%w: a browser outline is UTF-8 of at most %d bytes", ErrInvalid,
			BrowserOutlineMaxBytes)
	case len(b.URL) > PageValueMaxBytes*8 || len(b.Title) > PageValueMaxBytes:
		return fmt.Errorf("%w: a browser page's address and title are one line each", ErrInvalid)
	case b.Files() > BrowserMaxFiles:
		return fmt.Errorf("%w: a browser report names at most %d files", ErrInvalid, BrowserMaxFiles)
	case b.TabID != nil && *b.TabID == uuid.Nil:
		return fmt.Errorf("%w: a browser report names its tab by its id", ErrInvalid)
	}
	if err := validateTabs(b.Tabs, b.OtherTabs); err != nil {
		return err
	}
	if len(b.Site) > PageValueMaxBytes || strings.ContainsAny(b.Site, "/\\ \n\r@") ||
		!utf8.ValidString(b.Site) {
		return fmt.Errorf("%w: a browser request's site is one host name", ErrInvalid)
	}
	for _, name := range slices.Concat(b.Attached, b.Ready, b.Downloads) {
		if name == "" || len(name) > BrowserFileNameMaxBytes || strings.ContainsAny(name, "/\\\n\r") ||
			!utf8.ValidString(name) {
			return fmt.Errorf("%w: a downloaded file is named by its base name, at most %d bytes",
				ErrInvalid, BrowserFileNameMaxBytes)
		}
	}
	return nil
}
