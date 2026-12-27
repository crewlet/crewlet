package plan

import (
	"context"
	"errors"
	"slices"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
)

// Outcome is what became of one request of a plan.
type Outcome string

const (
	// Made is one that the vendor did.
	Made Outcome = "made"

	// Refused is one that the vendor said no to.
	Refused Outcome = "refused"

	// Unknown is one that went out, where no answer says whether it was done.
	Unknown Outcome = "unknown"

	// NotSent is one that never went out.
	NotSent Outcome = "not_sent"
)

// Outcomes is every outcome.
var Outcomes = []Outcome{Made, Refused, Unknown, NotSent}

// Valid reports whether o is an outcome this build knows.
func (o Outcome) Valid() bool { return slices.Contains(Outcomes, o) }

// Done is one request of a plan once it was its turn. Answer is there where it was made,
// and Err where it was tried and was not.
type Done struct {
	Send
	Outcome Outcome
	Answer  *call.Answer
	Err     error
}

// Make sends the plan's requests in their order. THE FIRST THAT IS NOT MADE STOPS THE
// REST, since a later one may build on it, unless the program said that each stands by
// itself.
func (p *Plan) Make(ctx context.Context) []Done {
	out, stopped := make([]Done, len(p.Sends)), false
	for i, s := range p.Sends {
		out[i] = Done{Send: s, Outcome: NotSent}
		if stopped {
			continue
		}
		out[i].Answer, out[i].Err = s.Now(ctx)
		out[i].Outcome = became(out[i].Err)
		stopped = out[i].Outcome != Made && !p.Each
	}
	return out
}

// became is what became of a request that err was answered to.
func became(err error) Outcome {
	no, _ := errors.AsType[*call.Error](err)
	switch {
	case err == nil:
		return Made
	case no != nil && no.Unsure:
		return Unknown
	case no != nil && no.Status != 0:
		return Refused
	}
	return NotSent
}

// why is why not all of done were made: the first one that may have been done all the
// same, else the first that was not.
func why(done []Done) error {
	var first error
	for _, d := range done {
		if d.Outcome == Unknown {
			return d.Err
		}
		if first == nil {
			first = d.Err
		}
	}
	return first
}

// FailureOf is why a call or a request of it came to nothing, in the access log's words.
func FailureOf(err error) growth.Failure {
	no, ok := errors.AsType[*call.Error](err)
	_, capped := errors.AsType[*Capped](err)
	switch {
	case capped:
		return growth.FailureCapExceeded
	case ok && no.Unsure:
		return growth.FailureUnknownOutcome
	case errors.Is(err, context.DeadlineExceeded):
		return growth.FailureTimedOut
	case !ok:
		return growth.FailureEngineError
	}
	switch no.Outcome {
	case module.Refused, module.Forbidden:
		return growth.FailureUnauthorized
	case module.Busy:
		return growth.FailureRateLimited
	case module.Down:
		return growth.FailureVendorUnavailable
	}
	return growth.FailureVendorRefused
}
