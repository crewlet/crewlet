package wire

import (
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/words"
)

// PlanCard is a plan a person goes through one step at a time: an
// integration's setup, built by the engine from the setup itself (ADR-0183),
// or a goal Ask Crewlet composed from typed steps the engine bound
// (ADR-0184). Each step's state is the engine's, computed when the card is
// read; each change it leads to is one approval of the person's.
type PlanCard struct {
	// PlanID is the plan's identity, which every revision of it keeps.
	PlanID uuid.UUID  `json:"plan_id"`
	Source PlanSource `json:"source"`
	// Setup names what a setup plan sets up: "integration" and its kind
	// ("google_play"); both empty for a goal plan.
	Setup string `json:"setup,omitempty"`
	Kind  string `json:"kind,omitempty"`
	// Title is the plan in a few words ("Set up Google Play"), a goal plan's
	// the model's, shown as a title only; From is what its steps came from.
	Title string `json:"title"`
	From  string `json:"from"`
	// Revision is 1 for a plan's first card and one more for each revision;
	// Revised is what this revision changed, nil on the first.
	Revision int           `json:"revision"`
	Revised  *PlanRevision `json:"revised,omitempty"`
	// Open is a setup plan's own page in Crewlet, the form a step fills.
	Open    *Link      `json:"open,omitempty"`
	Steps   []PlanStep `json:"steps"`
	Stopped bool       `json:"stopped"`
	// Taint is the surface (one of provenance.Sources) whose words the turn
	// had read before it composed or revised a goal plan, absent for none:
	// each step that revision wrote says so.
	Taint provenance.Source `json:"taint,omitempty"`
	// Mode is how the person chose to work a plan whose steps the desktop
	// browser can do, absent until their first press on one of the two ways,
	// which starts the plan (ADR-0186).
	Mode PlanMode `json:"mode,omitempty"`
	// Proceeded is the revision the person last chose [PlanAuto] on.
	Proceeded int `json:"proceeded,omitempty"` //wiregate:absent-is-zero no revision was proceeded with Let Ask Crewlet do it
	// Version counts the moves recorded on the plan: a client draws an answer
	// only where its version is no older than the one it drew.
	Version int `json:"version,omitempty"` //wiregate:absent-is-zero a plan nobody moved yet
	// Seat is the agent a setup plan sets the integration up for, the
	// person's goal, absent where they named none: the plan then carries
	// that agent's own steps to the end.
	Seat *PlanSeat `json:"seat,omitempty"`
	// Goal is what the plan is for and whether it holds now, as the engine
	// reads it; absent on a goal plan, whose last step is its goal.
	Goal *PlanGoal `json:"goal,omitempty"`
}

// PlanSeat is one agent's access a setup plan reaches for: the agent and the
// level the person's words settle, which Ask Crewlet names and the engine
// binds against the integration's own levels (ADR-0183).
type PlanSeat struct {
	Handle string `json:"handle"`
	Name   string `json:"name"`
	// Lane is the agent's lane at the integration, LaneName its vendor's name.
	Lane     string `json:"lane"`
	LaneName string `json:"lane_name"`
	// Level is the lane's level by its id and LevelName by its name, both
	// empty where the person's words settle none yet.
	Level     string `json:"level,omitempty"`
	LevelName string `json:"level_name,omitempty"`
}

// PlanGoal is a plan's goal as the engine reads it now: what it is, whether
// it holds, and, where it does not, what still blocks it in one line.
type PlanGoal struct {
	Said   string `json:"said"`
	Met    bool   `json:"met"`
	Blocks string `json:"blocks,omitempty"`
}

// PlanMode is how the person works a plan: the dashboard works each step in
// turn, a browser step in the desktop browser and a key the browser step
// downloaded saved where the plan names, the person approving, signing in
// and confirming who they are ([PlanAuto]); or the person does each step,
// guided by its words and links ([PlanGuide]). Neither weakens a gate: the
// desktop app asks before each browser step and every risky action in it,
// and every change still waits on its approval.
type PlanMode string

const (
	// PlanAuto is [PlanLabelAuto].
	PlanAuto PlanMode = "auto"
	// PlanGuide is [PlanLabelGuide].
	PlanGuide PlanMode = "guide"
)

// PlanModes are the two, in declaration order.
var PlanModes = []PlanMode{PlanAuto, PlanGuide}

// Valid reports whether m is a mode this build knows.
func (m PlanMode) Valid() bool { return slices.Contains(PlanModes, m) }

// PlanSource is where a plan's steps come from.
type PlanSource string

const (
	// PlanFromSetup is an integration's own setup, built by the engine.
	PlanFromSetup PlanSource = "setup"
	// PlanFromGoal is a goal Ask Crewlet composed from typed steps.
	PlanFromGoal PlanSource = "goal"
)

// PlanSources are the two.
var PlanSources = []PlanSource{PlanFromSetup, PlanFromGoal}

// Valid reports whether s is a source this build knows.
func (s PlanSource) Valid() bool { return slices.Contains(PlanSources, s) }

// PlanRevision is what one revision of a goal plan changed, and why.
type PlanRevision struct {
	// Added and Edited are step ids of the revision's steps.
	Added  []string `json:"added,omitempty"`
	Edited []string `json:"edited,omitempty"`
	// Dropped are the steps taken out since the person chose how to work the
	// plan, this revision's among them, each with the revision and the
	// reason that took it out.
	Dropped []PlanDropped `json:"dropped,omitempty"`
	// Reason is the model's one plain line, shown as "Updated after: <reason>".
	Reason string `json:"reason"`
}

// PlanDropped is a step a revision took out, and why.
type PlanDropped struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Reason   string `json:"reason"`
	Revision int    `json:"revision"`
}

// PlanStep is one step of a plan.
type PlanStep struct {
	// ID is the step's identity within its plan: the requirement it answers,
	// or the guide step's position ("step-3") for one answering none.
	ID    string `json:"id"`
	Title string `json:"title"`
	// Authored says an installed module's file words the title: a model reads it
	// as its author's, never as the engine's.
	Authored bool          `json:"authored,omitempty"` //wiregate:absent-is-false the engine or the plan's own author words most steps
	Where    string        `json:"where"`
	Kind     PlanStepKind  `json:"kind"`
	State    PlanStepState `json:"state"`
	// Text is the step in plain words, as the setup's guide says it.
	Text string `json:"text,omitempty"`
	// Field is the requirement the step answers, "" for none; Label its
	// name on the form.
	Field string `json:"field,omitempty"`
	Label string `json:"label,omitempty"`
	// Value is what a form step proposes, never a credential: the value
	// written and its words ("true", "On").
	Value     string `json:"value,omitempty"`
	ValueSaid string `json:"value_said,omitempty"`
	// Outside is the vendor page an outside step is taken at.
	Outside *OpenOutsideCard `json:"outside,omitempty"`
	// Browser is how the outside step is worked in the person's desktop
	// browser, absent for any other step; Run is how its latest run there
	// ended it, absent before one ended it through browser_end.
	Browser *PlanBrowser `json:"browser,omitempty"`
	Run     *PlanRun     `json:"run,omitempty"`
	// Copy are the values the person copies to the vendor (an identity's
	// email and the role to give it).
	Copy []PlanCopy `json:"copy,omitempty"`
	// Check is the step's last check, nil before any.
	Check *PlanCheck `json:"check,omitempty"`
	// Open is the page in Crewlet the step is taken on, nil for a step taken
	// only at the vendor.
	Open *Link `json:"open,omitempty"`
	// Change is a change step's proposal: its tool and, once prepared, the
	// proposal and where it stands.
	Change *PlanChange `json:"change,omitempty"`
	// Verify is how a step no check can see will be verified, in one line.
	Verify string `json:"verify,omitempty"`
	// CheckSpec is a check step's check, or an outside step's verification,
	// as internal/check's Spec spells it; its last result is Check.
	CheckSpec map[string]any `json:"check_spec,omitempty"`
	// Integration is the integration a setup step sets up.
	Integration string `json:"integration,omitempty"`
	// Added is the revision of a goal plan that added the step.
	Added int `json:"added,omitempty"` //wiregate:absent-is-zero a setup plan's step was added by no revision
	// Reopenable says the step is done by what the plan recorded of it, so
	// the reopen move makes it current again; a step Crewlet reads from what
	// is set up now is done by that read, and reopening it changes nothing.
	Reopenable bool `json:"reopenable"`
	// Watch is how the plan sees the step done when nobody acts on it in the
	// plan, absent for a step only the person's word or its own action does.
	Watch PlanWatch `json:"watch,omitempty"`
	// AwaitsPress says the dashboard works the step only at the person's own
	// press: the model's reopen made it current again, or a revision after
	// the person chose [PlanAuto] added or changed it (ADR-0186).
	AwaitsPress bool `json:"awaits_press,omitempty"` //wiregate:absent-is-false the runner may start most steps by itself
	// Claim is the runner act a tab of the person's took on the step and has
	// not been asked to take again since (ADR-0186): any tab runs that act
	// again only after the person's own press on the step.
	Claim *PlanClaim `json:"claim,omitempty"`
	// Presses counts the presses recorded that asked the runner for the step
	// again: the person's Continue or Try again on the card, Let Ask Crewlet
	// do it on the step under way, or the same asked of Ask Crewlet in the
	// chat. A tab follows a press it did not make from the count rising, and a
	// press since the step's last run ([PlanRun.Presses]) asks for one more
	// run of a step a check refuted (ADR-0186).
	Presses int `json:"presses,omitempty"` //wiregate:absent-is-zero no press asked for the step
}

// PlanClaim is one runner act a tab takes on a step of a running plan: the
// act, the round it follows and the tab that takes it. It is the body of the
// `claim` and `release` moves and what the step then records. Round is the run
// or change the act follows ("" for a step's first): a run a check since
// refuted runs again in the round of the run it follows.
type PlanClaim struct {
	Act   PlanAct `json:"act"`
	Round string  `json:"round,omitempty"`
	Tab   string  `json:"tab"`
}

// PlanAct is a one-shot act of the dashboard's plan runner on a step: it
// starts the step's browser run, saves a key the desktop app holds, or asks
// Ask Crewlet about the step in the engine's words ([PlanAsks]).
type PlanAct string

const (
	// PlanActBrowser starts the step's run in the desktop browser.
	PlanActBrowser PlanAct = "browser"
	// PlanActSaveKey saves the key the desktop app holds for the step.
	PlanActSaveKey PlanAct = "save_key"
	// PlanActPrepare asks Ask Crewlet to prepare a goal step's change.
	PlanActPrepare PlanAct = "prepare"
	// PlanActFill asks Ask Crewlet to do a setup step whose form the
	// dashboard filled.
	PlanActFill PlanAct = "fill"
	// PlanActAsk asks Ask Crewlet to do a step in Crewlet that needs choices:
	// it prepares the change from the goal, or asks the person one question.
	PlanActAsk PlanAct = "ask"
	// PlanActMissing asks Ask Crewlet to put one question to the person about
	// a step its runs did that Crewlet's check since still reads missing.
	PlanActMissing PlanAct = "missing"
	// PlanActUnconfirmed asks the same about a step no check has confirmed
	// within [PlanWatchAskAfter].
	PlanActUnconfirmed PlanAct = "unconfirmed"
)

// PlanActs are the seven.
var PlanActs = []PlanAct{PlanActBrowser, PlanActSaveKey, PlanActPrepare, PlanActFill, PlanActAsk,
	PlanActMissing, PlanActUnconfirmed}

// Valid reports whether a is an act this build knows.
func (a PlanAct) Valid() bool { return slices.Contains(PlanActs, a) }

// PlanAsks are the acts that ask Ask Crewlet about a step ([PlanStepRequest]).
var PlanAsks = []PlanAct{PlanActPrepare, PlanActFill, PlanActAsk, PlanActMissing, PlanActUnconfirmed}

// PlanAskQuestions are the questions the engine asks for each act in
// [PlanAsks], recorded as the turn's question. They hold no word of the
// plan's: its titles are its author's, so they reach the turn only beside the
// question as the plan's own, never as the person's (ADR-0186). Built at
// first use, not at init: Gitlet's push hook is this binary, and pays every
// package's init (cmd/crewlet's hookinit_test.go).
var PlanAskQuestions = sync.OnceValue(func() map[PlanAct]string {
	return map[PlanAct]string{
		PlanActPrepare: "Prepare this plan step's change for my approval.",
		PlanActFill:    "Do this setup step with the value the plan filled in.",
		PlanActAsk: "Do this plan step for my goal: prepare its change, or ask me one question " +
			"where my goal does not settle it.",
		PlanActMissing: "This plan step was done in my browser, but Crewlet's check since still " +
			"reads it missing. Tell me the one thing that blocks it, from what the last run found, " +
			"and what fixes it.",
		PlanActUnconfirmed: "Crewlet has checked this plan step for " +
			strconv.Itoa(int(PlanWatchAskAfter.Minutes())) + " minutes and still cannot confirm it. " +
			"Ask me one question, with the recommended option first, on how to go on.",
	}
})

// Validate holds a claim to a known act, a round that names a run or change
// by id, and a tab named by its own id.
func (c PlanClaim) Validate() error {
	switch {
	case !c.Act.Valid():
		return fmt.Errorf("%w: a claim's act is one of %s", ErrInvalid, words.Or(PlanActs))
	case c.Round != "" && uuid.Validate(c.Round) != nil:
		return fmt.Errorf("%w: a claim's round is the id of the run or change it follows", ErrInvalid)
	case uuid.Validate(c.Tab) != nil:
		return fmt.Errorf("%w: a claim names its tab by the id the tab minted for itself", ErrInvalid)
	}
	return nil
}

// PlanStepRequest asks a turn about one step of a running plan, in the
// engine's words ([PlanAskQuestions]): [TurnRequest]'s `plan_step`, sent with
// no question of the person's own.
type PlanStepRequest struct {
	CardID uuid.UUID `json:"card_id"`
	Step   string    `json:"step"`
	Act    PlanAct   `json:"act"`
}

// TurnAsked is the plan step a turn's question asked about in the engine's
// words ([PlanStepRequest]): the plan asked it, never the person, so the drawer
// and every later turn read that question as the plan's, and it moves no plan
// (ADR-0186).
type TurnAsked struct {
	PlanID uuid.UUID `json:"plan_id"`
	Step   string    `json:"step"`
	Act    PlanAct   `json:"act"`
}

// Validate holds a request to a card, a step and an act that asks.
func (r *PlanStepRequest) Validate() error {
	if r.CardID == uuid.Nil || r.Step == "" || len(r.Step) > PageIDMaxBytes ||
		!slices.Contains(PlanAsks, r.Act) {
		return fmt.Errorf("%w: plan_step names its plan card, its step and an act, one of %s",
			ErrInvalid, words.Or(PlanAsks))
	}
	return nil
}

// PlanWatch is how a plan sees a step done without the person's word: its
// own check, run again ([PlanWatchCheck]), or a read of what is set up now,
// on each read of the plan ([PlanWatchRead]). A step the person acts on in
// the plan itself (a change to approve, a value to paste) has none.
type PlanWatch string

const (
	// PlanWatchCheck is a step whose check move runs a real check: a goal
	// step's check_spec, or a setup step's requirement.
	PlanWatchCheck PlanWatch = "check"
	// PlanWatchRead is a step the plan reads from what is set up now.
	PlanWatchRead PlanWatch = "read"
)

// PlanWatches are the two.
var PlanWatches = []PlanWatch{PlanWatchCheck, PlanWatchRead}

// Valid reports whether w is a watch this build knows.
func (w PlanWatch) Valid() bool { return slices.Contains(PlanWatches, w) }

// PlanChange is a change step's proposal (ADR-0051): prepared only once the
// step is next, previewed from the object as it is then.
type PlanChange struct {
	// Tool and Args are the write the change is proposed with, as its own
	// call takes them; Summary the engine's words for the call.
	Tool    string         `json:"tool"`
	Args    map[string]any `json:"args,omitempty"`
	Summary string         `json:"summary"`
	// Screen is the screen that shows what the change changes.
	Screen *Link `json:"screen,omitempty"`
	// ProposalID and ProposalState are the proposal once prepared.
	ProposalID    *uuid.UUID    `json:"proposal_id,omitempty"`
	ProposalState ProposalState `json:"proposal_state,omitempty"`
}

// PlanCopy is one value a person copies.
type PlanCopy struct {
	Label string `json:"label"`
	Value string `json:"value"`
	// Origin is whose words the value is, absent for a setup's own.
	Origin PlanCopyOrigin `json:"origin,omitempty"`
}

// PlanCopyOrigin is whose words a goal plan's value to copy is.
type PlanCopyOrigin string

const (
	// CopyFromPerson is in the person's own words in this conversation.
	CopyFromPerson PlanCopyOrigin = "person"
	// CopyFromEngine is a value the engine holds for the company.
	CopyFromEngine PlanCopyOrigin = "engine"
	// CopyFromAssistant is anything else, drawn with the plan's taint.
	CopyFromAssistant PlanCopyOrigin = "assistant"
)

// PlanCopyOrigins are the three.
var PlanCopyOrigins = []PlanCopyOrigin{CopyFromPerson, CopyFromEngine, CopyFromAssistant}

// Valid reports whether o is an origin this build knows.
func (o PlanCopyOrigin) Valid() bool { return slices.Contains(PlanCopyOrigins, o) }

// PlanCheck is what a step's check came to, in plain words.
type PlanCheck struct {
	Outcome PlanCheckOutcome `json:"outcome"`
	Said    string           `json:"said"`
	At      string           `json:"at"`
	// Authored says an installed module's file words part of Said, as [PlanStep.Authored].
	Authored bool `json:"authored,omitempty"` //wiregate:absent-is-false the engine words most checks
}

// PlanStepKind is how a step is taken.
type PlanStepKind string

const (
	// PlanFirst is another setup that comes first (Google Cloud).
	PlanFirst PlanStepKind = "first"
	// PlanChangeStep is a change the engine proposes, approved by the
	// person: a setup's form setting, or a goal plan's write.
	PlanChangeStep PlanStepKind = "change"
	// PlanHandOff is a field the person fills and saves themselves: a
	// credential, or a value only they know. The assistant points at it.
	PlanHandOff PlanStepKind = "hand_off"
	// PlanOutside is a step at the vendor.
	PlanOutside PlanStepKind = "outside"
	// PlanCrewlet is a step on one of Crewlet's own pages with no field.
	PlanCrewlet PlanStepKind = "crewlet"
	// PlanCheckStep is a read-only check of something the plan needs.
	PlanCheckStep PlanStepKind = "check"
	// PlanWait sets a check aside until a time.
	PlanWait PlanStepKind = "wait"
	// PlanSetup is a whole integration's setup as one step of a goal plan.
	PlanSetup PlanStepKind = "setup"
)

// PlanStepKinds are the eight.
var PlanStepKinds = []PlanStepKind{PlanFirst, PlanChangeStep, PlanHandOff, PlanOutside, PlanCrewlet,
	PlanCheckStep, PlanWait, PlanSetup}

// Valid reports whether k is a kind this build knows.
func (k PlanStepKind) Valid() bool { return slices.Contains(PlanStepKinds, k) }

// PlanStepState is where a step stands.
type PlanStepState string

// The states a step is in: done, the one next, waiting behind it, failed its
// last check, optional, or skipped by the person.
const (
	PlanDone     PlanStepState = "done"
	PlanNext     PlanStepState = "next"
	PlanWaiting  PlanStepState = "waiting"
	PlanFailed   PlanStepState = "failed"
	PlanOptional PlanStepState = "optional"
	PlanSkipped  PlanStepState = "skipped"
	// PlanSetAside is a wait before its time; PlanNotNeeded a change whose
	// preview found nothing to change.
	PlanSetAside  PlanStepState = "set_aside"
	PlanNotNeeded PlanStepState = "not_needed"
	// PlanInProgress is the drawer's own, while a step's change waits on
	// approval. PlanChecking is the drawer's while a step's check runs, and the
	// engine's for a step whose last check found its target still in progress.
	PlanInProgress PlanStepState = "in_progress"
	PlanChecking   PlanStepState = "checking"
)

// PlanStepStates are the ten.
var PlanStepStates = []PlanStepState{PlanDone, PlanNext, PlanWaiting, PlanFailed, PlanOptional,
	PlanSkipped, PlanSetAside, PlanNotNeeded, PlanInProgress, PlanChecking}

// Valid reports whether s is a state this build knows.
func (s PlanStepState) Valid() bool { return slices.Contains(PlanStepStates, s) }

// PlanCheckOutcome is what a check came to.
type PlanCheckOutcome string

// What a check came to: met, still missing, not seen from the engine, still
// in progress at the vendor.
const (
	PlanCheckDone      PlanCheckOutcome = "done"
	PlanCheckMissing   PlanCheckOutcome = "missing"
	PlanCheckUnchecked PlanCheckOutcome = "unchecked"
	PlanCheckPending   PlanCheckOutcome = "pending"
	// PlanCheckUnread is a check whose read did not happen this time (it
	// failed, or the vendor did not answer): it says nothing either way, so
	// the step keeps checking, where unchecked is one Crewlet cannot make.
	PlanCheckUnread PlanCheckOutcome = "unread"
	// PlanCheckAttested is a step with nothing to check that the person
	// said they did.
	PlanCheckAttested PlanCheckOutcome = "attested"
)

// PlanCheckOutcomes are the six.
var PlanCheckOutcomes = []PlanCheckOutcome{PlanCheckDone, PlanCheckMissing, PlanCheckUnchecked,
	PlanCheckPending, PlanCheckUnread, PlanCheckAttested}

// Valid reports whether o is an outcome this build knows.
func (o PlanCheckOutcome) Valid() bool { return slices.Contains(PlanCheckOutcomes, o) }

// The plan card's own words for its buttons and its two modes, which the
// model names when it tells the person what to press; the drawer draws
// exactly these (contract/assistant.ts). Open is followed by the link's
// label. Continue and Try again pick up a step the plan works itself, where
// nothing started it in this view or what did came back undone.
const (
	PlanLabelDone      = "I've done it"
	PlanLabelShowField = "Show me the field"
	PlanLabelPrepare   = "Prepare"
	PlanLabelApprove   = "Approve"
	PlanLabelDoIt      = "Do it"
	PlanLabelCheck     = "Check"
	PlanLabelOpen      = "Open"
	PlanLabelAuto      = "Let Ask Crewlet do it"
	PlanLabelGuide     = "Walk me through it"
	PlanLabelContinue  = "Continue"
	PlanLabelRetry     = "Try again"
	PlanLabelReopen    = "Do it again"
)

// PlanRunsByItself is how many browser runs of one step the dashboard starts
// by itself on a running plan: its first, and one more where a check after a
// finished run reads the step missing. Past it, it asks the person (ADR-0186).
const PlanRunsByItself = 2

// PlanWatchAskAfter is how long the dashboard watches a step done in the
// browser, or a change applied, that no check confirms, before it asks the
// person, still watching: the engine's own wait on Google applying a grant
// (googlecloud.GrantSettle; Google documents 2 and up to 7 minutes).
const PlanWatchAskAfter = 10 * time.Minute

// PlanCheckGap is the least time between two runs of one step's check by one
// person: a vendor probe spends the integration's allowance, and a second
// check inside it answers what the first did. The dashboard's runner takes a
// check this recent as the step's state before it starts a browser run.
const PlanCheckGap = 10 * time.Second

// PlanSetupIntegration is [PlanCard.Setup] for an integration.
const PlanSetupIntegration = "integration"

// validate holds a plan to its closed sets: its source's shape, unique
// steps, a value only on a setup's change step, and each body valid.
func (p *PlanCard) validate() error {
	switch {
	case p.PlanID == uuid.Nil || !p.Source.Valid() || p.Title == "" || len(p.Steps) == 0 || p.Revision < 1:
		return fmt.Errorf("%w: a plan names its id, source, title, revision and steps", ErrInvalid)
	case (p.Source == PlanFromSetup) != (p.Setup == PlanSetupIntegration && p.Kind != ""):
		return fmt.Errorf("%w: a setup plan, and only one, names its setup and kind", ErrInvalid)
	case (p.Revision == 1) != (p.Revised == nil):
		return fmt.Errorf("%w: a plan says what it revised exactly from its second revision", ErrInvalid)
	case p.Taint != "" && !p.Taint.Valid():
		return fmt.Errorf("%w: plan taint %q is not one of %s", ErrInvalid, p.Taint,
			words.Or(provenance.Sources))
	case p.Seat != nil && (p.Source != PlanFromSetup || p.Seat.Handle == "" || p.Seat.Name == "" ||
		p.Seat.Lane == "" || p.Seat.LaneName == "" || (p.Seat.Level == "") != (p.Seat.LevelName == "")):
		return fmt.Errorf("%w: only a setup plan names a seat, by its handle, name and lane, and a "+
			"level by both its id and its name", ErrInvalid)
	case p.Goal != nil && p.Goal.Said == "":
		return fmt.Errorf("%w: a plan's goal says what it is", ErrInvalid)
	}
	seen := map[string]bool{}
	for _, s := range p.Steps {
		switch {
		case s.ID == "" || s.Title == "" || seen[s.ID]:
			return fmt.Errorf("%w: every plan step has its own id and a title", ErrInvalid)
		case !s.Kind.Valid():
			return fmt.Errorf("%w: plan step kind %q is not one of %s", ErrInvalid, s.Kind,
				words.Or(PlanStepKinds))
		case !s.State.Valid():
			return fmt.Errorf("%w: plan step state %q is not one of %s", ErrInvalid, s.State,
				words.Or(PlanStepStates))
		case (s.Kind == PlanChangeStep) != (s.Change != nil):
			return fmt.Errorf("%w: a plan step carries a change exactly when it is a change step", ErrInvalid)
		case s.Value != "" && (s.Kind != PlanChangeStep || p.Source != PlanFromSetup):
			return fmt.Errorf("%w: only a setup's change step carries a value", ErrInvalid)
		case s.Change != nil && s.Change.ProposalState != "" && !s.Change.ProposalState.Valid():
			return fmt.Errorf("%w: plan proposal state %q is not one of %s", ErrInvalid,
				s.Change.ProposalState, words.Or(ProposalStates))
		case s.Check != nil && !s.Check.Outcome.Valid():
			return fmt.Errorf("%w: plan check outcome %q is not one of %s", ErrInvalid,
				s.Check.Outcome, words.Or(PlanCheckOutcomes))
		case s.Watch != "" && !s.Watch.Valid():
			return fmt.Errorf("%w: plan step watch %q is not one of %s", ErrInvalid, s.Watch,
				words.Or(PlanWatches))
		case s.Claim != nil && !s.Claim.Act.Valid():
			return fmt.Errorf("%w: plan step claim act %q is not one of %s", ErrInvalid, s.Claim.Act,
				words.Or(PlanActs))
		}
		for _, c := range s.Copy {
			if (c.Origin != "" || p.Source == PlanFromGoal) && !c.Origin.Valid() {
				return fmt.Errorf("%w: a goal plan's value to copy says whose it is, one of %s", ErrInvalid,
					words.Or(PlanCopyOrigins))
			}
		}
		if s.Outside != nil {
			if err := s.Outside.validate(); err != nil {
				return err
			}
		}
		if s.Browser != nil && (s.Kind != PlanOutside || s.Outside == nil) {
			return fmt.Errorf("%w: only an outside step with its page is worked in a browser", ErrInvalid)
		}
		if s.Browser != nil {
			if err := s.Browser.validate(); err != nil {
				return err
			}
		}
		if s.Run != nil && s.Browser == nil {
			return fmt.Errorf("%w: only a step worked in a browser has a run", ErrInvalid)
		}
		if s.Run != nil {
			if err := s.Run.Validate(); err != nil {
				return err
			}
		}
		seen[s.ID] = true
	}
	return nil
}
