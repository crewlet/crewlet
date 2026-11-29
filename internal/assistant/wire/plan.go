package wire

import (
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/words"
)

// SetupPlanCard is an engine setup a person goes through one step at a time
// (an integration's connection, ADR-0183): its steps and each
// one's state are the engine's, built from the setup's own requirements and
// guide, never from a model's words. The drawer redraws it from the plan
// route as the setup moves; each change it leads to is the person's approval.
type SetupPlanCard struct {
	// Setup names what is set up: "integration" and its kind ("google_play").
	Setup string `json:"setup"`
	Kind  string `json:"kind"`
	// Title is the plan in a few words ("Set up Google Play"), Source what
	// its steps were read from.
	Title  string `json:"title"`
	Source string `json:"source"`
	// Open is the setup's own page in Crewlet, the form a step fills.
	Open    Link       `json:"open"`
	Steps   []PlanStep `json:"steps"`
	Stopped bool       `json:"stopped"`
}

// PlanStep is one step of a plan.
type PlanStep struct {
	// ID is the step's identity within its plan: the requirement it answers,
	// or the guide step's position ("step-3") for one answering none.
	ID    string        `json:"id"`
	Title string        `json:"title"`
	Where string        `json:"where"`
	Kind  PlanStepKind  `json:"kind"`
	State PlanStepState `json:"state"`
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
	// Copy are the values the person copies to the vendor (an identity's
	// email and the role to give it).
	Copy []PlanCopy `json:"copy,omitempty"`
	// Check is the step's last check, nil before any.
	Check *PlanCheck `json:"check,omitempty"`
	// Open is the page in Crewlet the step is taken on, nil for a step taken
	// only at the vendor.
	Open *Link `json:"open,omitempty"`
}

// PlanCopy is one value a person copies.
type PlanCopy struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// PlanCheck is what a step's check came to, in plain words.
type PlanCheck struct {
	Outcome PlanCheckOutcome `json:"outcome"`
	Said    string           `json:"said"`
	At      string           `json:"at"`
}

// PlanStepKind is how a step is taken.
type PlanStepKind string

const (
	// PlanFirst is another setup that comes first (Google Cloud).
	PlanFirst PlanStepKind = "first"
	// PlanForm is a setting on Crewlet's form the engine proposes, approved
	// by the person.
	PlanForm PlanStepKind = "form"
	// PlanHandOff is a field the person fills and saves themselves: a
	// credential, or a value only they know. The assistant points at it.
	PlanHandOff PlanStepKind = "hand_off"
	// PlanOutside is a step at the vendor.
	PlanOutside PlanStepKind = "outside"
	// PlanCrewlet is a step on one of Crewlet's own pages with no field.
	PlanCrewlet PlanStepKind = "crewlet"
)

// PlanStepKinds are the five.
var PlanStepKinds = []PlanStepKind{PlanFirst, PlanForm, PlanHandOff, PlanOutside, PlanCrewlet}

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
	// PlanInProgress and PlanChecking are the drawer's own, while a step's
	// change waits on approval or its check runs; the engine never sends them.
	PlanInProgress PlanStepState = "in_progress"
	PlanChecking   PlanStepState = "checking"
)

// PlanStepStates are the eight.
var PlanStepStates = []PlanStepState{PlanDone, PlanNext, PlanWaiting, PlanFailed, PlanOptional,
	PlanSkipped, PlanInProgress, PlanChecking}

// Valid reports whether s is a state this build knows.
func (s PlanStepState) Valid() bool { return slices.Contains(PlanStepStates, s) }

// PlanCheckOutcome is what a check came to.
type PlanCheckOutcome string

// What a check came to: met, still missing, not seen from the engine.
const (
	PlanCheckDone      PlanCheckOutcome = "done"
	PlanCheckMissing   PlanCheckOutcome = "missing"
	PlanCheckUnchecked PlanCheckOutcome = "unchecked"
	// PlanCheckAttested is a step with nothing to check that the person
	// said they did.
	PlanCheckAttested PlanCheckOutcome = "attested"
)

// PlanCheckOutcomes are the four.
var PlanCheckOutcomes = []PlanCheckOutcome{PlanCheckDone, PlanCheckMissing, PlanCheckUnchecked,
	PlanCheckAttested}

// Valid reports whether o is an outcome this build knows.
func (o PlanCheckOutcome) Valid() bool { return slices.Contains(PlanCheckOutcomes, o) }

// PlanSetupIntegration is [SetupPlanCard.Setup] for an integration.
const PlanSetupIntegration = "integration"

// validate holds a plan to its closed sets: unique steps, a form step with a
// value and no hand-off carrying one.
func (p *SetupPlanCard) validate() error {
	if p.Setup != PlanSetupIntegration || p.Kind == "" || p.Title == "" || len(p.Steps) == 0 {
		return fmt.Errorf("%w: a setup plan names its setup, kind, title and steps", ErrInvalid)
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
		case (s.Kind == PlanForm) != (s.Value != ""):
			return fmt.Errorf("%w: a plan step carries a value exactly when it is a form step", ErrInvalid)
		case s.Check != nil && !s.Check.Outcome.Valid():
			return fmt.Errorf("%w: plan check outcome %q is not one of %s", ErrInvalid,
				s.Check.Outcome, words.Or(PlanCheckOutcomes))
		}
		if s.Outside != nil {
			if err := s.Outside.validate(); err != nil {
				return err
			}
		}
		seen[s.ID] = true
	}
	return nil
}
