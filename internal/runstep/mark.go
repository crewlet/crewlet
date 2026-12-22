package runstep

import (
	"slices"

	"github.com/crewlet/crewlet/internal/activityline"
)

// Cause is whose fault a review says a step looks like.
type Cause string

const (
	// CauseAgent is a mistake of the agent's own.
	CauseAgent Cause = "agent"
	// CauseSetup is the company's setup: a tool, an access, a limit or an
	// instruction that is missing or wrong.
	CauseSetup Cause = "setup"
	// CauseCrewlet is a likely bug in Crewlet itself.
	CauseCrewlet Cause = "crewlet"
)

// Causes are every cause a review may name.
var Causes = []Cause{CauseAgent, CauseSetup, CauseCrewlet}

// Valid reports whether c is a cause this build names.
func (c Cause) Valid() bool { return slices.Contains(Causes, c) }

// WhyLimit bounds [Mark.Why], in bytes: the sentence it is asked to be, in any
// script, with room for the path or the error it quotes.
const WhyLimit = 600

// Mark is what a review says of one step. The step is kept with it: the list it
// was picked from is on no record.
type Mark struct {
	Step  Step  `json:"step"`
	Cause Cause `json:"cause"`

	// Why is the review's own sentence, written about a tool's words, so
	// anybody's: empty where it gave none.
	Why string `json:"why,omitempty" untrusted:"fence"`

	// Problem is which problem the step is: one value for every step that went
	// wrong alike, in any run, and empty where its words are too few to tell.
	Problem string `json:"problem,omitempty"`
}

// NewMark is step marked with cause and its problem, and with why redacted, on
// one line and within [WhyLimit].
func NewMark(step Step, cause Cause, why string) Mark {
	return Mark{Step: step, Cause: cause, Why: within(string(activityline.Redact(why)), WhyLimit),
		Problem: problemOf(step)}
}
