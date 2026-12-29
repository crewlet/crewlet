package plan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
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

// undoWithin is the time that an undo has of its own, however little was left of the call's.
// The account's lease outlasts both.
const undoWithin = 10 * time.Second

// Idless is a request that is not sent, because the answer to the one before it does not say
// the id of what it made.
type Idless struct {
	App string

	// Of is what was to bring it: edit.id.
	Of string
}

func (i *Idless) Error() string {
	return i.App + " made the one before it, and its answer doesn't say its id"
}

// Make sends the plan's requests in their order. THE FIRST THAT IS NOT MADE STOPS THE
// REST, since a later one may build on it, unless the program said that each stands by
// itself.
//
// A STAGED PLAN IS DONE OR IT ISN'T: where it stops before its last request took effect,
// what the others began is thrown away. left is why that may still be there, nil where it
// isn't.
func (p *Plan) Make(ctx context.Context) (done []Done, left error) {
	ids := map[string]string{}
	var stop error
	done = make([]Done, len(p.Sends))
	stopped := false
	for i, s := range p.Sends {
		done[i] = Done{Send: s, Outcome: NotSent}
		if stopped {
			continue
		}
		if done[i].Err = stop; stop == nil {
			done[i].Answer, done[i].Err = s.Now(ctx, ids)
			done[i].Outcome = became(done[i].Err)
		}
		if stopped = done[i].Outcome != Made && !p.Each; !stopped {
			stop = p.learn(s, done[i].Answer, ids)
		}
	}
	if !p.Staged || settled(done) {
		return done, nil
	}
	for i := range done {
		done[i].Err = sure(done[i].Err)
	}
	return done, p.undo(ctx, done, ids)
}

// sure is err of a staged plan that stopped early. EVERYBODY KNOWS WHAT CAME OF THAT, which is
// nothing, though a request on the way had no answer.
func sure(err error) error {
	no, ok := errors.AsType[*call.Error](err)
	if !ok || !no.Unsure {
		return err
	}
	known := *no
	known.Unsure = false
	return &known
}

// learn puts into ids what the answer to s brings of what any other request wants. AN ID THAT
// ISN'T THERE STOPS THE REST AT ONCE, those too that do without it: they would only leave more
// behind that nobody can go on from.
func (p *Plan) learn(s Send, answer *call.Answer, ids map[string]string) error {
	wanted := p.Sends
	if p.Undoes != nil {
		wanted = append(slices.Clip(wanted), *p.Undoes)
	}
	for _, k := range s.Reads {
		of := s.Name + "." + k.Name
		if s.Name == "" || !slices.ContainsFunc(wanted, func(o Send) bool { return slices.Contains(o.Wants, of) }) {
			continue
		}
		all := k.From.Values(answer.Doc)
		if len(all) != 1 || !ask.IsRef(all[0]) {
			return &Idless{App: p.App, Of: of}
		}
		ids[of] = all[0]
	}
	return nil
}

// undo throws away what a staged plan began that stopped before its last request.
func (p *Plan) undo(ctx context.Context, done []Done, ids map[string]string) error {
	switch {
	case !slices.ContainsFunc(done, func(d Done) bool { return d.Outcome == Made || d.Outcome == Unknown }):
		return nil // Nothing was begun.
	case p.Undoes == nil:
		return errors.New("the module says no request that would throw it away")
	}
	for _, of := range p.Undoes.Wants {
		if ids[of] == "" {
			return fmt.Errorf("nobody knows {%s}, which the request that throws it away needs", of)
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoWithin)
	defer cancel()
	_, err := p.Undoes.Now(ctx, ids)
	if no, ok := errors.AsType[*call.Error](err); ok && no.Outcome == module.Gone {
		return nil
	}
	return err
}

// settled reports whether the last of done was done, or may have been. NOBODY UNDOES WHAT MAY
// HAVE BEEN DONE: at an app where a draft and what is published have one id, that would
// delete what was just published.
func settled(done []Done) bool {
	last := done[len(done)-1].Outcome
	return last == Made || last == Unknown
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
	_, idless := errors.AsType[*Idless](err)
	switch {
	case capped:
		return growth.FailureCapExceeded
	case idless:
		return growth.FailureVendorUnavailable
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
