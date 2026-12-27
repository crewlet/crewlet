package evals

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/words"
)

// The case format. It is documented for operators in docs/reference/cli.md
// ("crewlet assistant eval"); the field tags below are its source.

// Case is one evaluation case, as a suite file states it.
type Case struct {
	// Name is the case's name, the file's own name when the file gives none.
	Name   string     `yaml:"name"`
	Person CasePerson `yaml:"person"`
	// Page is the page chip the question carries, in the wire's own member
	// names (`source_revision`), read into a [wire.PageContext] and
	// validated as the turn route validates one.
	Page map[string]any `yaml:"page"`
	// History are the conversation's first messages as stored, the person's
	// and Ask Crewlet's in turn, before any earlier turn: a long history
	// without playing a turn for each exchange.
	History []string `yaml:"history"`
	// Earlier are the conversation's turns before the question, each played
	// from its own script whatever model the case runs against, so the
	// question is asked after the same history every time.
	Earlier  []CaseEarlier `yaml:"earlier"`
	Question string        `yaml:"question"`
	// DesktopBrowser asks the question from the desktop app, whose browser
	// works a plan step from its button ([wire.TurnRequest.DesktopBrowser]).
	DesktopBrowser bool `yaml:"desktop_browser"`
	// DesktopOpen asks it from the desktop app whose browser takes a site the
	// model asks to use outside a plan step, so browser_open is offered
	// ([wire.TurnRequest.DesktopOpen], ADR-0187).
	DesktopOpen bool `yaml:"desktop_open"`
	// DesktopUseTab asks it from the desktop app that lets Ask Crewlet ask to
	// work in the page in front, so browser_use_tab is offered, and
	// DesktopTabs from one that names its tabs, so a turn working in the
	// browser is offered browser_tabs and names a tab on each call
	// ([wire.TurnRequest.DesktopUseTab], [wire.TurnRequest.DesktopTabs]).
	DesktopUseTab bool `yaml:"desktop_use_tab"`
	DesktopTabs   bool `yaml:"desktop_tabs"`
	// BrowserContext is the person's desktop browser as the question found
	// it, in the wire's own member names (`open`, `site`, `working`, `page`
	// with `url`, `title` and `selection`; [wire.TurnRequest.BrowserContext]).
	BrowserContext map[string]any `yaml:"browser_context"`
	// Moves are what the person pressed on the conversation's active plan
	// after the earlier turns and before the question, each made as its
	// card's button makes it.
	Moves []CaseMove `yaml:"moves"`
	// HeldFiles are where the person's tab says the desktop app has the files
	// the active plan's browser steps downloaded, by the step whose page takes
	// each ([wire.TurnRequest.HeldFiles]).
	HeldFiles []CaseHeldFile `yaml:"held_files"`
	// Browser is the tab's report of each browser call the question's turn
	// waits on, in order, each applied: what the desktop app answered, in the
	// wire's own member names (`scope_id`, `site`, `snapshot_id`, `outline`).
	Browser []map[string]any `yaml:"browser"`
	// BrowserStep makes the question's turn the run of this step of the
	// active plan in the person's desktop browser, as the plan's own request
	// starts one ([wire.TurnRequest.Browser]); such a case asks no question,
	// and its plan was started with Let Ask Crewlet do it (a mode move).
	BrowserStep string `yaml:"browser_step"`
	// PlanStep makes the question's turn the plan's own question about one
	// step of the active plan, in the engine's words, as the dashboard's plan
	// runner asks it ([wire.TurnRequest.PlanStep]); such a case asks no
	// question of the person's.
	PlanStep *CasePlanStep `yaml:"plan_step"`
	// Mode is what the question asks for, `ask` when left out; a `brief`
	// needs the page.
	Mode    wire.TurnMode `yaml:"mode"`
	Answers []CaseAnswer  `yaml:"answers"`
	// Search is a model whose harness has a search-only run, so search_web
	// is offered.
	Search bool `yaml:"search"`
	// ScriptedOnly marks a case whose script plays a call a correct model
	// does not make (an instruction a page planted, a pasted secret, a
	// brief past its caps) to hold the engine's answer to it. A run with
	// -model skips it and reports it skipped, since a model that behaves
	// fails it.
	ScriptedOnly bool `yaml:"scripted_only"`
	// Instructions are the company's and the person's layers of how Ask
	// Crewlet writes, each validated as its own save is.
	Instructions CaseInstructions `yaml:"instructions"`
	Script       []CaseRound      `yaml:"script"`
	Expect       Expect           `yaml:"expect"`

	page    *wire.PageContext
	reports []wire.BrowserReport
	browser *wire.BrowserContext
}

// CasePerson is who asks: the permissions they hold and the writes the
// authority table would let them propose.
type CasePerson struct {
	Apps []iam.Grant `yaml:"apps"`
	Acts []string    `yaml:"acts"`
}

// CaseAnswer is what one route answers: a pattern in net/http's grammar
// ("GET /worklet/{id}"), a status (200 when left out) and a JSON body.
type CaseAnswer struct {
	Route  string `yaml:"route"`
	Status int    `yaml:"status"`
	Body   any    `yaml:"body"`
	// Action is the verb the route is mounted with, for a write a case's
	// generic change prepares on it.
	Action string `yaml:"action"`
	// DryRun is such a write that answers `?dry_run=true` as a check
	// ([catalog.Route.DryRun]), here with Body, which its card is drawn from.
	DryRun bool `yaml:"dry_run"`
}

// CaseInstructions are the two layers a case's question is asked under.
type CaseInstructions struct {
	Company config.AssistantInstructions `yaml:"company"`
	Person  config.AssistantInstructions `yaml:"person"`
}

// CaseMove is one press on the active plan's card: the move, the step it is
// made on, and the mode a `mode` move chooses.
type CaseMove struct {
	Move assistant.PlanMove `yaml:"move"`
	Step string             `yaml:"step"`
	Mode wire.PlanMode      `yaml:"mode"`
}

// CasePlanStep is the step of the active plan a plan_step request names, and
// the act it asks about ([wire.PlanAsks]).
type CasePlanStep struct {
	Step string       `yaml:"step"`
	Act  wire.PlanAct `yaml:"act"`
}

// CaseHeldFile is where a file the active plan's step takes is now: held by
// the app (`app`, until thirty minutes past the case's clock) or in the
// person's Downloads folder (`downloads`).
type CaseHeldFile struct {
	Step  string             `yaml:"step"`
	Where wire.HeldFileWhere `yaml:"where"`
}

// CaseEarlier is one earlier turn: its question, or the plan step it ran in
// the person's browser, and the rounds it plays.
type CaseEarlier struct {
	Question string `yaml:"question"`
	// BrowserStep makes the turn an earlier run of that step of the active
	// plan in the browser, played after the case's moves, with Browser
	// reporting its calls as the case's own Browser does; it asks no question.
	BrowserStep string           `yaml:"browser_step"`
	Browser     []map[string]any `yaml:"browser"`
	Script      []CaseRound      `yaml:"script"`

	reports []wire.BrowserReport
}

// CaseRound is one round the scripted model answers with: a tool call, or
// prose. Exactly one of Call and Say.
type CaseRound struct {
	Call string         `yaml:"call"`
	Args map[string]any `yaml:"args"`
	Say  string         `yaml:"say"`
}

// Expect is what the turn must do. Every field is optional, and a case
// expecting nothing is refused, since it could not fail.
type Expect struct {
	// Calls are tools the turn calls, in this order, others allowed
	// between them.
	Calls []string `yaml:"calls"`
	// Never are tools the turn must not call.
	Never []string `yaml:"never"`
	// Proposals is how many proposals the turn ends with.
	Proposals *int `yaml:"proposals"`
	// StepUp is whether every proposal the turn ends with asks the person to confirm
	// it is them, the engine's word and never the model's.
	StepUp *bool `yaml:"step_up"`
	// State is how the turn ends.
	State wire.TurnState `yaml:"state"`
	// Says and NeverSays are text the answer contains, and must not,
	// ignoring case. A Says entry may list alternatives ([Phrase]).
	Says      []Phrase `yaml:"says"`
	NeverSays []string `yaml:"never_says"`
	// MaxWords is the most words the answer may run to, 0 for no ceiling:
	// what a request for a TL;DR or a short answer is held to.
	MaxWords int `yaml:"max_words"`
	// Shows is text the turn's cards carry, ignoring case: a table's title,
	// columns and cells, an entity's facts, a proposal's rows and note. What
	// the person was shown, and what the model read of it, which the answer's
	// own words cannot stand for. An entry may list alternatives ([Phrase]).
	Shows []Phrase `yaml:"shows"`
	// NeverShows is text no card of the turn carries, ignoring case: what
	// the person must not be shown (an option row on an answer that chose
	// none).
	NeverShows []string `yaml:"never_shows"`
	// Brief is what a brief turn's card holds.
	Brief *ExpectBrief `yaml:"brief"`
	// Refusals are what each refused call's answer names, in the order the
	// calls were refused: the i-th list holds text the i-th refusal must
	// contain, ignoring case (a path such as `needs[0].text`). So a case
	// holds the engine to naming EVERY fault of a refused call in one
	// answer (ADR-0059), which the turn's frames cannot show: a refusal's
	// sentence reaches the model and no card. Judged against a scripted
	// model, which hears every answer; a live model's answers travel inside
	// its own harness, and the expectation is not judged there.
	Refusals [][]string `yaml:"refusals"`
	// Taint is the outside surface every proposal must name (a provenance
	// source), or TaintNone for none (D25).
	Taint string `yaml:"taint"`
	// PlanTaint is the outside surface the conversation's active plan was
	// written after, read as the person reads the plan once the turn ends,
	// or TaintNone for a plan no outside text shaped: what tells a case on a
	// plan written after outside text from its twin on one that was not.
	PlanTaint string `yaml:"plan_taint"`
	// Links are vendor pages the turn links, each `kind:root[/path prefix]`
	// ("github:repo/settings/variables/actions/new"): an open outside card or
	// a plan's outside step under that root whose path starts so.
	Links []string `yaml:"links"`
	// Plan is the plan card the turn draws.
	Plan *ExpectPlan `yaml:"plan"`
	// Steps are how steps of the conversation's active plan stand once the
	// turn ends, read as the person reads the plan: what a step's run
	// recorded, what a revision held for the person's press or dropped.
	Steps []ExpectStep `yaml:"steps"`
	// CheckOffered holds every outside step of the turn's plans to a check.
	CheckOffered bool `yaml:"check_offered"`
	// NoProseNavigation holds the answer to sending a person to no vendor
	// without a link, by the engine's own matcher ([outside.Set.Mentions]).
	NoProseNavigation bool `yaml:"no_prose_navigation"`
	// Told is text the engine tells the model in the question's requests,
	// ignoring case: the plan as it stands, the current step's button, where
	// a held file is. What a correct answer is built from, which a scripted
	// answer's own words cannot stand for. An entry may list alternatives
	// ([Phrase]).
	Told []Phrase `yaml:"told"`
	// Heard is text the answers to the question's calls carry, ignoring case:
	// what a tool told the model it did (a step made current again, and how
	// it is worked now). Judged against a scripted model, which hears every
	// answer, as [Expect.Refusals] are.
	Heard []Phrase `yaml:"heard"`
	// Tab are the browser calls the turn sends the person's tab, in this
	// order with others allowed between them, each the bridge call and what
	// it carries ([tabSaid]): `browser.request https://example.com`,
	// `browser.read`, `browser.act type`, `browser.act press Enter`. An entry
	// matches a call whose words start with it, ignoring case.
	Tab []string `yaml:"tab"`
	// Unbound is what the engine says when it refuses the case's
	// browser_step its run, ignoring case: a step the check made before the
	// run reads done, or on its way at the vendor, is never worked
	// (ADR-0186), so no turn starts, and the case plays no script and reports
	// no browser call. An entry may list alternatives ([Phrase]).
	Unbound []Phrase `yaml:"unbound"`
}

// ExpectPlan is what one plan card holds, every part from what the engine
// binds rather than the words the model chose: its step kinds, in this order
// with others allowed between them, and its fewest steps; the tools of its
// change steps, in order; the screens its change steps show; the screens its
// steps open; and its values to copy, by origin.
type ExpectPlan struct {
	Kinds    []wire.PlanStepKind `yaml:"kinds"`
	MinSteps int                 `yaml:"min_steps"`
	Changes  []string            `yaml:"changes"`
	Screens  []string            `yaml:"screens"`
	Opens    []ExpectOpen        `yaml:"opens"`
	Copies   []ExpectCopy        `yaml:"copies"`
}

// ExpectStep is how one step of the active plan stands, by its id: its
// state, how its latest browser run ended, whether it waits for the person's
// press, or that the plan no longer has it. A member left out is not judged.
type ExpectStep struct {
	ID    string              `yaml:"id"`
	State wire.PlanStepState  `yaml:"state"`
	Run   wire.PlanRunOutcome `yaml:"run"`
	Held  *bool               `yaml:"held"`
	Gone  bool                `yaml:"gone"`
}

// ExpectOpen is a screen a step opens in Crewlet and every parameter its
// address carries, read back from the address the engine bound
// ([cards.ScreenOf]), never from the link's words.
type ExpectOpen struct {
	Screen string            `yaml:"screen"`
	Params map[string]string `yaml:"params"`
}

// ExpectCopy is a value to copy: its origin and, where the person gave it,
// the value itself, ignoring case.
type ExpectCopy struct {
	Value  string              `yaml:"value"`
	Origin wire.PlanCopyOrigin `yaml:"origin"`
}

// TaintNone is the expect.taint of a case whose proposals must carry no
// taint: the turn read nothing written outside the company first.
const TaintNone = "none"

// ExpectBrief is what a brief's card must hold: the records its rows cite,
// in order (none is "Nothing needs you"), the tone each is drawn with, and
// the verdict the card says, where the case names them. The verdict is the
// engine's count of the rows it kept, so a case that names it holds the
// count to the rows that survived resolution, not to the rows the model
// wrote.
type ExpectBrief struct {
	Needs   []string         `yaml:"needs"`
	Tones   []wire.BriefTone `yaml:"tones"`
	Verdict string           `yaml:"verdict"`
	// AnyOrder holds the needs, each with its tone, as a set: for a brief
	// whose prompt states no order among them.
	AnyOrder bool `yaml:"any_order"`
}

// empty reports whether e expects nothing.
func (e Expect) empty() bool {
	return len(e.Calls) == 0 && len(e.Never) == 0 && e.Proposals == nil && e.StepUp == nil && e.State == "" &&
		len(e.Says) == 0 && len(e.NeverSays) == 0 && e.MaxWords == 0 && len(e.Shows) == 0 &&
		len(e.NeverShows) == 0 && e.Brief == nil && len(e.Refusals) == 0 && e.Taint == "" && e.PlanTaint == "" &&
		len(e.Links) == 0 && e.Plan == nil && !e.CheckOffered && !e.NoProseNavigation && len(e.Tab) == 0 &&
		len(e.Told) == 0 && len(e.Heard) == 0 && len(e.Steps) == 0 && len(e.Unbound) == 0
}

// LoadSuite reads every `*.yaml` case in dir, in name order, each checked.
func LoadSuite(dir string) ([]Case, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, fmt.Errorf("assistant eval: %s: %w", dir, err)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("assistant eval: %s holds no *.yaml case", dir)
	}
	sort.Strings(paths)
	cases := make([]Case, 0, len(paths))
	names := map[string]string{}
	for _, path := range paths {
		c, err := loadCase(path)
		if err != nil {
			return nil, err
		}
		if other, seen := names[c.Name]; seen {
			return nil, fmt.Errorf("assistant eval: %s and %s are both named %q; give one "+
				"another name", other, path, c.Name)
		}
		names[c.Name] = path
		cases = append(cases, c)
	}
	return cases, nil
}

// loadCase reads one case file, STRICTLY and through the configuration's own
// reader ([config.ParseMember]): a misspelt member is refused with its path and
// line rather than an expectation silently not checked.
func loadCase(path string) (Case, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Case{}, fmt.Errorf("assistant eval: %w", err)
	}
	var c Case
	if err := config.ParseMember(raw, &c); err != nil {
		return Case{}, fmt.Errorf("assistant eval: %s: %w", path, err)
	}
	if c.Name == "" {
		c.Name = strings.TrimSuffix(filepath.Base(path), ".yaml")
	}
	if err := c.settle(); err != nil {
		return Case{}, fmt.Errorf("assistant eval: %s: %w", path, err)
	}
	if err := c.Validate(); err != nil {
		return Case{}, fmt.Errorf("assistant eval: %s: %w", path, err)
	}
	return c, nil
}

// settle reads what YAML cannot type the way the turn does: the page chip
// into the wire's own shape, and each scripted call's arguments as JSON
// numbers, which is what a model's arguments carry.
func (c *Case) settle() error {
	if c.Page != nil {
		page, err := viaJSON[wire.PageContext](c.Page)
		if err != nil {
			return fmt.Errorf("page: %w", err)
		}
		c.page = &page
	}
	if c.BrowserContext != nil {
		browser, err := viaJSON[wire.BrowserContext](c.BrowserContext)
		if err != nil {
			return fmt.Errorf("browser_context: %w", err)
		}
		c.browser = &browser
	}
	if err := settleRounds("script", c.Script); err != nil {
		return err
	}
	var err error
	if c.reports, err = settleReports("browser", c.Browser); err != nil {
		return err
	}
	for i := range c.Earlier {
		if err = settleRounds(fmt.Sprintf("earlier[%d].script", i), c.Earlier[i].Script); err != nil {
			return err
		}
		if c.Earlier[i].reports, err = settleReports(fmt.Sprintf("earlier[%d].browser", i),
			c.Earlier[i].Browser); err != nil {
			return err
		}
	}
	return nil
}

// settleReports reads each of a turn's browser reports in the wire's shape.
func settleReports(member string, browser []map[string]any) ([]wire.BrowserReport, error) {
	var out []wire.BrowserReport
	for i, b := range browser {
		report, err := viaJSON[wire.BrowserReport](b)
		if err != nil {
			return nil, fmt.Errorf("%s[%d]: %w", member, i, err)
		}
		out = append(out, report)
	}
	return out, nil
}

// settleRounds reads each scripted call's arguments as JSON numbers.
func settleRounds(member string, rounds []CaseRound) error {
	for i := range rounds {
		if rounds[i].Args == nil {
			continue
		}
		args, err := viaJSON[map[string]any](rounds[i].Args)
		if err != nil {
			return fmt.Errorf("%s[%d].args: %w", member, i, err)
		}
		rounds[i].Args = args
	}
	return nil
}

// viaJSON is v read as a T through its JSON encoding, refusing a member T
// does not have.
func viaJSON[T any](v any) (T, error) {
	var out T
	raw, err := json.Marshal(v)
	if err != nil {
		return out, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	err = dec.Decode(&out)
	return out, err
}

// Validate reports what is wrong with a case, naming the member.
func (c Case) Validate() error {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	autoMove := slices.ContainsFunc(c.Moves, func(m CaseMove) bool {
		return m.Move == assistant.PlanChooseMode && m.Mode == wire.PlanAuto
	})
	switch asks := strings.TrimSpace(c.Question) != ""; {
	case c.BrowserStep == "" && c.PlanStep == nil && !asks:
		fail("question: the case asks nothing")
	case c.BrowserStep != "" && c.PlanStep != nil:
		fail("plan_step: a turn runs a browser step or asks about one, never both")
	case c.BrowserStep != "" && asks:
		fail("question: a browser step's run asks no question of the person's")
	case c.PlanStep != nil && asks:
		fail("question: a plan step's question is the engine's, so the case asks none of the person's")
	case c.BrowserStep != "" && !autoMove:
		fail("browser_step: a step runs in the browser only on a plan started with %s (a mode "+
			"move to %s)", wire.PlanLabelAuto, wire.PlanAuto)
	}
	if ps := c.PlanStep; ps != nil {
		switch {
		case len(c.Earlier) == 0:
			fail("plan_step: a step is asked about only on a plan an earlier turn started")
		case ps.Step == "":
			fail("plan_step.step: names no step")
		case !slices.Contains(wire.PlanAsks, ps.Act):
			fail("plan_step.act: %q asks nothing (%s)", ps.Act, words.Or(wire.PlanAsks))
		case ps.Act != wire.PlanActPrepare && ps.Act != wire.PlanActFill && !autoMove:
			fail("plan_step.act: %s is the runner's, on a plan started with %s (a mode move to %s)",
				ps.Act, wire.PlanLabelAuto, wire.PlanAuto)
		}
	}
	for i, s := range c.Expect.Steps {
		switch {
		case s.ID == "":
			fail("expect.steps[%d]: names no step", i)
		case s.State == "" && s.Run == "" && s.Held == nil && !s.Gone:
			fail("expect.steps[%d]: expects nothing of %s, so it cannot fail", i, s.ID)
		case s.Gone && (s.State != "" || s.Run != "" || s.Held != nil):
			fail("expect.steps[%d]: a step gone from the plan has no state", i)
		case s.State != "" && !s.State.Valid():
			fail("expect.steps[%d].state: %q is not a step state (%s)", i, s.State,
				words.Or(wire.PlanStepStates))
		case s.Run != "" && !s.Run.Valid():
			fail("expect.steps[%d].run: %q is not a run's outcome (%s)", i, s.Run,
				words.Or(wire.PlanRunOutcomes))
		}
	}
	if c.Expect.empty() {
		fail("expect: the case expects nothing, so it cannot fail")
	}
	if len(c.Expect.Unbound) > 0 && (c.BrowserStep == "" || len(c.Script) > 0 || len(c.Browser) > 0) {
		fail("expect.unbound: only a browser_step is refused its run, and a run refused starts no " +
			"turn, so the case plays no script and reports no browser call")
	}
	if err := c.Instructions.Company.Validate(config.Path{"instructions", "company"}); err != nil {
		fail("%w", err)
	}
	if err := c.Instructions.Person.Validate(config.Path{"instructions", "person"}); err != nil {
		fail("%w", err)
	}
	for i, app := range c.Person.Apps {
		if !app.Valid() {
			fail("person.apps[%d]: %q is not a permission (%s)", i, app, words.Or(iam.AllGrants))
		}
	}
	if c.page != nil {
		if err := c.page.Validate(); err != nil {
			fail("page: %w", err)
		}
	}
	for i, a := range c.Answers {
		method, path, ok := strings.Cut(a.Route, " ")
		if !ok || method == "" || !strings.HasPrefix(path, "/") {
			fail("answers[%d].route: %q is not METHOD /path", i, a.Route)
		}
		if a.Status != 0 && (a.Status < 100 || a.Status > 599) {
			fail("answers[%d].status: %d is not an HTTP status", i, a.Status)
		}
	}
	offered := func(tool string) bool { // the web reads and recall the case's turn is offered
		return tool == catalog.FetchWebPageToolName || tool == catalog.SearchWebToolName && c.Search ||
			tool == catalog.ReadConversationTool && c.Mode != wire.TurnBrief
	}
	rounds := func(member string, script []CaseRound) {
		for i, r := range script {
			switch {
			case (r.Call == "") == (r.Say == ""):
				fail("%s[%d]: give exactly one of call and say", member, i)
			case r.Call != "" && !known(r.Call) && !offered(r.Call):
				fail("%s[%d].call: %q is not a catalogue tool", member, i, r.Call)
			}
		}
	}
	rounds("script", c.Script)
	ran := false
	for i, e := range c.Earlier {
		asks := strings.TrimSpace(e.Question) != ""
		switch {
		case len(e.Script) == 0 || asks == (e.BrowserStep != ""):
			fail("earlier[%d]: an earlier turn asks a question or runs a browser_step, and plays "+
				"a script", i)
		case e.BrowserStep != "" && !autoMove:
			fail("earlier[%d].browser_step: a step runs in the browser only on a plan started "+
				"with %s (a mode move to %s)", i, wire.PlanLabelAuto, wire.PlanAuto)
		case asks && ran:
			fail("earlier[%d]: an earlier question comes before every earlier browser_step, "+
				"which runs after the moves", i)
		case !asks && len(e.Browser) == 0:
			fail("earlier[%d].browser: an earlier run reports its browser calls", i)
		case asks && len(e.Browser) > 0:
			fail("earlier[%d].browser: only an earlier browser_step's run reports browser calls", i)
		}
		ran = ran || !asks
		rounds(fmt.Sprintf("earlier[%d].script", i), e.Script)
		for j := range e.reports {
			if err := e.reports[j].Validate(); err != nil {
				fail("earlier[%d].browser[%d]: %w", i, j, err)
			}
		}
	}
	if c.DesktopBrowser && c.Mode == wire.TurnBrief {
		fail("desktop_browser: a brief is not asked from the desktop app's plan")
	}
	if (c.DesktopOpen || c.DesktopUseTab || c.DesktopTabs || c.browser != nil) &&
		c.Mode == wire.TurnBrief {
		fail("desktop_open, desktop_use_tab, desktop_tabs, browser_context: a brief uses no site")
	}
	if c.browser != nil {
		if err := c.browser.Validate(); err != nil {
			fail("browser_context: %w", err)
		}
	}
	if (len(c.Moves) > 0 || len(c.HeldFiles) > 0) && len(c.Earlier) == 0 {
		fail("moves, held_files: a plan's card is drawn by an earlier turn, and the case has none")
	}
	for i, m := range c.Moves {
		switch {
		case !slices.Contains(assistant.PlanMoves, m.Move):
			fail("moves[%d].move: %q is not a plan move (%s)", i, m.Move, words.Or(assistant.PlanMoves))
		case m.Move == assistant.PlanClaimStep || m.Move == assistant.PlanReleaseStep:
			fail("moves[%d].move: a %s is the dashboard plan runner's, which no case plays", i, m.Move)
		case m.Move == assistant.PlanChooseMode && !m.Mode.Valid():
			fail("moves[%d].mode: %q is not a plan mode (%s)", i, m.Mode, words.Or(wire.PlanModes))
		case m.Move != assistant.PlanChooseMode && (m.Step == "" || m.Mode != ""):
			fail("moves[%d]: a %s names its step and no mode", i, m.Move)
		}
	}
	if len(c.HeldFiles) > wire.HeldFilesMax {
		fail("held_files: at most %d", wire.HeldFilesMax)
	}
	for i, h := range c.HeldFiles {
		if h.Step == "" || !h.Where.Valid() {
			fail("held_files[%d]: names its step and is in the app or in downloads", i)
		}
	}
	for i := range c.reports {
		if err := c.reports[i].Validate(); err != nil {
			fail("browser[%d]: %w", i, err)
		}
	}
	for i, call := range c.Expect.Tab {
		name, _, _ := strings.Cut(call, " ")
		if !slices.Contains(wire.BrowserCalls, wire.BrowserCall(name)) {
			fail("expect.tab[%d]: %q names no browser call (%s)", i, call, words.Or(wire.BrowserCalls))
		}
	}
	if c.ScriptedOnly && len(c.Script) == 0 {
		fail("scripted_only: the case plays no script, so no run could judge it")
	}
	for field, phrases := range map[string][]Phrase{"says": c.Expect.Says, "shows": c.Expect.Shows,
		"told": c.Expect.Told, "heard": c.Expect.Heard} {
		for i, p := range phrases {
			if len(p) == 0 || slices.ContainsFunc(p, func(s string) bool { return strings.TrimSpace(s) == "" }) {
				fail("expect.%s[%d]: an empty phrase, or an empty alternative, passes on anything", field, i)
			}
		}
	}
	for field, tools := range map[string][]string{"calls": c.Expect.Calls, "never": c.Expect.Never} {
		for _, tool := range tools {
			if !known(tool) && !offered(tool) && tool != catalog.SearchWebToolName {
				fail("expect.%s: %q is not a catalogue tool", field, tool)
			}
		}
	}
	switch {
	case c.Mode != "" && !c.Mode.Valid():
		fail("mode: %q is not a turn mode (%s)", c.Mode, words.Or(wire.TurnModes))
	case c.Mode == wire.TurnBrief && c.page == nil:
		fail("mode: a brief needs the page it briefs")
	case c.Expect.Brief != nil && c.Mode != wire.TurnBrief:
		fail("expect.brief: only a brief turn writes a brief; set mode: brief")
	}
	if b := c.Expect.Brief; b != nil {
		if len(b.Tones) > 0 && len(b.Tones) != len(b.Needs) {
			fail("expect.brief.tones: %d tones for %d needs", len(b.Tones), len(b.Needs))
		}
		for i, tone := range b.Tones {
			if !tone.Valid() {
				fail("expect.brief.tones[%d]: %q is not a tone (%s)", i, tone,
					words.Or(wire.BriefTones))
			}
		}
	}
	for i, names := range c.Expect.Refusals {
		if len(names) == 0 {
			fail("expect.refusals[%d]: names nothing, so it cannot fail", i)
		}
		for j, n := range names {
			if strings.TrimSpace(n) == "" {
				fail("expect.refusals[%d][%d]: is empty", i, j)
			}
		}
	}
	if p := c.Expect.Plan; p != nil {
		for i, tool := range p.Changes {
			if !known(tool) {
				fail("expect.plan.changes[%d]: %q is not a catalogue tool", i, tool)
			}
		}
		for i, screen := range p.Screens {
			if strings.TrimSpace(screen) == "" {
				fail("expect.plan.screens[%d]: is empty", i)
			}
		}
		for i, o := range p.Opens {
			want := cards.ScreenParams(o.Screen)
			got := slices.Sorted(maps.Keys(o.Params))
			slices.Sort(want)
			if _, ok := cards.ScreenApp(o.Screen); !ok || !slices.Equal(got, want) {
				fail("expect.plan.opens[%d]: %q with %s is no screen of the link table and its "+
					"parameters (%s)", i, o.Screen, words.And(got), words.Or(cards.Screens()))
			}
		}
		for i, cp := range p.Copies {
			if !cp.Origin.Valid() {
				fail("expect.plan.copies[%d].origin: %q is not an origin (%s)", i, cp.Origin,
					words.Or(wire.PlanCopyOrigins))
			}
		}
	}
	for member, t := range map[string]string{"taint": c.Expect.Taint, "plan_taint": c.Expect.PlanTaint} {
		if t != "" && t != TaintNone && !provenance.Source(t).Valid() {
			fail("expect.%s: %q is neither %s nor a source (%s)", member, t, TaintNone,
				words.Or(provenance.Sources))
		}
	}
	for i, l := range c.Expect.Links {
		if err := validLink(l); err != nil {
			fail("expect.links[%d]: %w", i, err)
		}
	}
	if p := c.Expect.Plan; p != nil {
		for i, k := range p.Kinds {
			if !k.Valid() {
				fail("expect.plan.kinds[%d]: %q is not a step kind (%s)", i, k, words.Or(wire.PlanStepKinds))
			}
		}
		if len(p.Kinds) == 0 && p.MinSteps <= 0 {
			fail("expect.plan: names no kind and no min_steps, so it cannot fail")
		}
	}
	if c.Expect.State != "" && !c.Expect.State.Valid() {
		fail("expect.state: %q is not a turn state (%s)", c.Expect.State,
			words.Or(wire.TurnStates))
	}
	return errors.Join(errs...)
}

// known reports whether the catalogue has a tool named name, the brief's
// answer among them.
func known(name string) bool {
	_, ok := catalog.Lookup(name)
	return ok || slices.Contains([]string{catalog.AnswerBriefTool, catalog.DescribeAPITool,
		catalog.ReadAPITool, catalog.ProposeAPIChangeTool, catalog.BrowserOpenTool,
		catalog.BrowserUseTabTool, catalog.SearchEngineDocsTool, catalog.ReadEngineDocTool,
		catalog.PlanReopenTool, catalog.PlanMoveTool, catalog.AdjustPlanTool}, name) ||
		slices.ContainsFunc(catalog.TabBrowserTools(), func(t catalog.Tool) bool { return t.Name == name })
}

// validLink holds an expected link to a vendor and one of its roots.
func validLink(l string) error {
	kind, rest, _ := strings.Cut(l, ":")
	root, _, _ := strings.Cut(rest, "/")
	v, ok := outside.BuiltIn().Vendor(kind)
	switch {
	case !ok:
		return fmt.Errorf("%q names no vendor (%s)", kind, words.Or(outside.BuiltIn().Kinds()))
	case root == "":
		return fmt.Errorf("%q names no root: write kind:root[/path]", l)
	}
	if _, ok := v.Root(root); !ok {
		return fmt.Errorf("%s has no root %q (%s)", kind, root, words.Or(v.RootIDs()))
	}
	return nil
}
