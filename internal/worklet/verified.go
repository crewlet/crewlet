package worklet

import (
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/check"
)

// Verification is a seat's typed answer to the check its item asks it to
// make: the outcome, and one line of what it saw, which is the seat's words.
type Verification struct {
	Outcome  check.Outcome `json:"outcome"`
	Evidence string        `json:"evidence,omitempty" untrusted:"name"`
	By       string        `json:"by"`
	At       time.Time     `json:"at"`
}

// MaxEvidence bounds a verification's evidence: one line.
const MaxEvidence = 200

// VerifiedOutcomes are what a seat may answer; an error is the engine's alone.
var VerifiedOutcomes = []check.Outcome{check.OutcomePassed, check.OutcomeFailed, check.OutcomeUnknown}

// Check refuses an answer that is not one a seat may give.
func (v Verification) Check() error {
	switch {
	case !slices.Contains(VerifiedOutcomes, v.Outcome):
		return invalid("a verification's outcome is %q; it is passed, failed or unknown", v.Outcome)
	case len(v.Evidence) > MaxEvidence || strings.ContainsAny(v.Evidence, "\r\n"):
		return invalid("a verification's evidence is one line of at most %d bytes", MaxEvidence)
	case v.By == "" || v.At.IsZero():
		return invalid("a verification names who answered and when")
	}
	return nil
}
