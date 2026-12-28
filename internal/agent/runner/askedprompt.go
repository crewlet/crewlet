package runner

import (
	"strings"

	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A PROMPT OF THE RUN'S HARNESS, ANSWERED ([Asked.Prompt]): the run is told the answer
// as it is told any, and then what it may do, since the harness goes by what the engine
// tells it of the step and the agent has to take the step again
// (internal/harnessprompt). The words are the engine's, never the option's, which a
// person reads.

// Which call takes the step: the engine lets through the very one that was asked about,
// and any other is a step nobody was asked about. A run that remembers it makes it again,
// and a fresh one reads it off what the person was shown ([Asked.promptShown]).
const (
	callAgain = "make the same call again, with exactly the same input"
	callShown = "make that call, with exactly the input shown above"
)

// promptContinuation is [Asked.Continuation] for a prompt of the run's harness.
func (a Asked) promptContinuation(b provenance.Boundary) string {
	return "## You were stopped until a person answered, and they have\n\n" + a.promptAsked(b) +
		a.answered(b) + "\n\n" + a.promptNext(callAgain) + "\n\n" + carryOn
}

// promptReseed is [Asked.Reseed] for one.
func (a Asked) promptReseed(b provenance.Boundary) string {
	return "## A run before you on this task was stopped until a person answered, and they have\n\n" +
		a.promptAsked(b) + a.promptShown(b) + a.answered(b) + "\n\n" + a.promptNext(callShown) + "\n\n" +
		happened + "\n\n" + a.workLeft()
}

// promptAsked is the engine's question about the step or the plan, as the person read it.
func (a Asked) promptAsked(b provenance.Boundary) string {
	return "They were asked: " + a.asked(b) + "\n\n"
}

// promptShown is what the person was shown of the step or the plan, for a run that does
// not remember it: "" where the question carried nothing beside it.
func (a Asked) promptShown(b provenance.Boundary) string {
	if shown := strings.TrimSpace(a.Prompt.Shown); shown != "" {
		return "They were shown:\n\n" + provenance.Neutralise(b, shown) + "\n\n"
	}
	return ""
}

// promptNext is what the run does with a person's answer to a prompt, call being how it
// takes the step.
func (a Asked) promptNext(call string) string {
	if a.Prompt.Kind == sandbox.PromptPlan {
		switch a.Prompt.Choice {
		case sandbox.PromptApprove:
			return "The plan is approved: carry it out."
		case sandbox.PromptDecline:
			return "The plan is declined: do not carry it out. Put another plan to them, or say in your report why " +
				"nothing was done."
		}
		return "Carry the plan out only if their answer approves it. If it asks for changes, enter plan mode, " +
			"change the plan and put it to them again."
	}
	switch a.Prompt.Choice {
	case sandbox.PromptOnce:
		return "To take the step, " + call + ": it goes through once."
	case sandbox.PromptEach:
		return "To take the step, " + call + ": it goes through each time in this run."
	case sandbox.PromptDeny:
		return "Do not take the step, and do not reach the same result another way: go on without it, and say in " +
			"your report what was left out."
	}
	return "If their answer allows the step, " + call + ": it goes through once. If it does not, go on without it, " +
		"and do not reach the same result another way."
}

// askAgain is what the run is to do with a refused reply: ask again for less, or carry
// on and say the reply never reached it. A prompt of its harness's is asked again by the
// run trying it again, since the reply allowed and denied nothing.
func (a Asked) askAgain() string {
	switch {
	case a.Prompt == nil:
		return askAgain
	case a.Prompt.Kind == sandbox.PromptPlan:
		return "The plan was neither approved nor declined. Put it to them again, or carry on without it and say in " +
			"your report that the reply never reached you."
	}
	return "The step was neither allowed nor denied. If you still need it, make the same call again, which asks " +
		"them again. Otherwise carry on without it, and say in your report that the reply never reached you."
}
