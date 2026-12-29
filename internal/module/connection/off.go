package connection

import (
	"context"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// WHAT TURNS AN AGENT OFF WHOSE ACCOUNT A PERSON MADE. The account is theirs and stays as it
// is. What Crewlet set there goes, and then what the agent signs in with.

// turnsOff reports an op that does it. TO REMOVE SUCH AN AGENT'S ACCOUNT IS THE SAME: Crewlet
// made none, so what there is to remove is what it knows of it.
func turnsOff(op seataccess.Op) bool {
	return op == seataccess.OpDisable || op == seataccess.OpRemove
}

// What of an agent may stay at its vendor, by the title that a person is told of it under.
const (
	webhookLeft    = "Webhook left behind"
	credentialLeft = "Credential left behind"
)

// offPart is one step of it: how it is drawn, and what does it.
type offPart struct {
	verb seataccess.StepVerb
	text string
	does func(*session, context.Context, seataccess.ApplyInput) (seataccess.StepResult, error)
}

// offParts are the steps in their order. The webhook goes first, while there is something to
// sign in with, and what the vendor is asked to end is out of the agent's box before that.
func (v vendor) offParts() []offPart {
	app := v.Module.Title
	forgets := offPart{seataccess.VerbRevoke, "Forget what it signs in to " + app + " with", (*session).forget}
	out := []offPart{forgets}
	if v.Module.Webhook.Registers(module.AddressAgent) {
		out = []offPart{{seataccess.VerbRemove, "Take its webhook away at " + app, (*session).unhook}, forgets}
	}
	if v.Module.Revokes() {
		out = append(out, offPart{seataccess.VerbRevoke, "End that at " + app, (*session).end})
	}
	return out
}

// offSteps are none for an agent that only works as the company: nothing is kept of it, and
// nothing of it is at the vendor.
func (v vendor) offSteps(op seataccess.Op) []seataccess.Step {
	if v.Module.AsCompany() {
		return nil
	}
	var out []seataccess.Step
	for _, part := range v.offParts() {
		out = append(out, seataccess.Step{Op: op, Verb: part.verb, By: seataccess.ByCrewlet, Text: part.text})
	}
	if v.Module.Agent != nil {
		out[len(out)-1].Note = v.Module.Agent.Leaves
	}
	return out
}

func (s *session) off(ctx context.Context, in seataccess.ApplyInput) (seataccess.StepResult, error) {
	return s.offParts()[in.Step.Index].does(s, ctx, in)
}
