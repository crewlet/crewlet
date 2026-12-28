// Package harnessprompt answers what a run's harness would ask the person at its
// terminal: before a step its settings hold for one, to have a plan approved, and with
// a question of its agent's own.
//
// # The run parks on it, as on a question of its own (ADR-3964)
//
// Nobody is at a box's terminal, and a person's answer can take a day. So the
// harness is told no at once, with what happens next, and the question goes on the
// run's record as its own `ask_and_wait` would write it
// ([sandbox.PendingStore.RecordAsk]). From there nothing here is special: the run's
// end parks it, its audience is resolved, the Inbox, chat and a push show it, and
// the answer is the run's next prompt. A call held open for the answer would hold
// the harness, its box and its bridge for as long, and lose the question to any
// restart.
//
// # The run takes the step again, never the engine
//
// A step is the harness's to take, in its box, as its agent asked. The answer
// records what it allows on the run ([sandbox.PendingRun.AllowedSteps]); the agent
// asks for the step again, its harness asks about it again, and this time is told
// yes. WHICH STEP IT IS is the tool and its input, whole ([sandbox.StepID]): a
// person who allowed one command did not allow another. Allowed once, it is let
// through once, and again only to the same call, whose first answer may have been
// lost.
//
// WORDS ALONE LET IT THROUGH ONCE TOO. The agent reads them and takes the step only
// where they say so, as it reads any answer; held to the options, a run told "yes,
// go ahead" would ask the same person the same question again. A step a person did
// not allow is asked about again when the agent tries it again, as at a terminal.
//
// # What the engine decides itself is not asked
//
// A tool of the engine's own, and a server's tool that waits for approval, has every
// call decided by the engine, which puts to a person what needs one. A setting that
// asks about it too would put one call to people twice, so its harness is told yes
// ([Asker.Decides]).
//
// # Before the harness's own review (ADR-4048)
//
// A harness that has each step reviewed by a model of its vendor's ([sandbox.AutoMode])
// refuses one that nobody asked for or allowed, and hands over a step only once it refused
// several. A person's yes to it is on the run's record, where that review can't see it, so
// such a harness asks here first ([Asker.Before]) and takes the step the person allowed.
//
// # A question of the agent's own
//
// A harness's question tool asks what the run cannot go on without, as `ask_and_wait`
// does, and is answered the same way. It may ask several at once, each with options of
// its own ([sandbox.Ask.Questions]), which a person answers together; one that takes a
// single option is an ordinary decision. A text longer than a person is shown is the
// agent's to shorten, since it wrote it for them, so it is told which.
//
// # Who is asked, and what they read
//
// Whoever the work is for ([sandbox.AskToRequester]), as at a terminal, or the
// seat's leads where nobody asked for it. A STEP AND A PLAN ARE PUT TO PEOPLE ALONE,
// the ones who lead the seat where an agent asked for the work, and no agent's reply
// answers one. They read the step whole, field by field; a value too long to show has
// its middle left out, and says so.
package harnessprompt

import (
	"context"
	"encoding/json"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
)

var log = logging.Get("harnessprompt")

// Runs is the run's record as an answer reads and writes it
// ([sandbox.PendingStore]).
type Runs interface {
	Get(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error)
	TakeStep(ctx context.Context, turnID, launch, step, call string) (bool, error)
	RecordAsk(ctx context.Context, turnID, launch string, ask sandbox.Ask) (sandbox.AskOutcome, error)
}

// Asker answers the prompts of one job's harness.
type Asker struct {
	// Runs is the run's record, nil while this node holds none: nobody can then be
	// asked.
	Runs Runs
	// Prompts reads and answers the job's harness ([sandbox.OpenedJob.Prompts]).
	Prompts sandbox.Prompts

	// TurnID and Launch name the job, and Seat is its seat's handle.
	TurnID, Launch, Seat string

	// Decides reports whether the engine decides every call of the tool the harness
	// shows its agent as name.
	Decides func(name string) bool

	// Recorded is told that a question went on the run's record, for whoever waits on
	// the run to look at it again.
	Recorded func(ctx context.Context)
}

// Answer answers one prompt, args as the harness handed it over, in the harness's
// own shape. closed is why nothing more of the run is served, "" while it is.
func (a Asker) Answer(ctx context.Context, args json.RawMessage, closed string) string {
	if closed != "" {
		return a.Prompts.Deny(closed)
	}
	asked, err := a.Prompts.Read(args)
	if err != nil {
		log.ErrorContext(ctx, "harness_prompt_unread", "turn_id", a.TurnID, "launch_id", a.Launch, "seat", a.Seat,
			"error", err.Error())
		return a.Prompts.Deny(sayUnread)
	}
	if asked.Kind == sandbox.PromptStep && a.Decides(asked.Tool) {
		return a.Prompts.Allow(asked)
	}
	if a.Runs == nil {
		return a.Prompts.Deny(said(asked.Kind).notAsked)
	}
	if asked.Kind == sandbox.PromptStep {
		may, err := a.Runs.TakeStep(ctx, a.TurnID, a.Launch, asked.Step, asked.Call)
		switch {
		case err != nil:
			return a.Prompts.Deny(a.notAsked(ctx, asked, err))
		case may:
			return a.Prompts.Allow(asked)
		}
	}
	return a.Prompts.Deny(a.ask(ctx, asked))
}

// Before answers what a harness that reviews each step itself asks of one first
// ([sandbox.PromptWiring.Before]), args as it handed them over, closed as [Asker.Answer]'s:
// whether the step is taken without that review. FOR A STEP A PERSON LET THE RUN TAKE, which
// the review could refuse again, and for a call the engine decides itself. All else is the
// review's to decide, a step whose record can't be read among it: nothing here is a refusal,
// and nothing here lets through what nobody allowed.
func (a Asker) Before(ctx context.Context, args json.RawMessage, closed string) string {
	asked, err := a.Prompts.Read(args)
	if err != nil {
		log.ErrorContext(ctx, "harness_step_unread", "turn_id", a.TurnID, "launch_id", a.Launch, "seat", a.Seat,
			"error", err.Error(), "detail", "the harness's own review decides the step")
		return a.Prompts.Before(false)
	}
	if closed != "" || asked.Kind != sandbox.PromptStep {
		return a.Prompts.Before(false)
	}
	may := a.Decides(asked.Tool)
	if !may && a.Runs != nil {
		if may, err = a.Runs.TakeStep(ctx, a.TurnID, a.Launch, asked.Step, asked.Call); err != nil {
			log.WarnContext(ctx, "harness_step_unrecorded", "turn_id", a.TurnID, "launch_id", a.Launch, "seat", a.Seat,
				"tool", asked.Tool, "error", err.Error(), "detail", "the harness's own review decides the step")
			may = false
		}
	}
	return a.Prompts.Before(may)
}

// ask puts asked to a person and is what the agent is told.
func (a Asker) ask(ctx context.Context, asked sandbox.PromptAsked) string {
	run, found, err := a.Runs.Get(ctx, a.TurnID)
	switch {
	case err != nil:
		return a.notAsked(ctx, asked, err)
	case !found:
		return sayEnded
	}
	ask, refusal := a.word(asked, sandbox.TaskEvidence(run.WorkItem))
	if refusal != "" {
		return refusal
	}
	ask.To, ask.Prompt = sandbox.AskToRequester, &sandbox.HarnessPrompt{Kind: asked.Kind, Step: asked.Step}
	outcome, err := a.Runs.RecordAsk(ctx, a.TurnID, a.Launch, ask)
	switch {
	case err != nil:
		return a.notAsked(ctx, asked, err)
	case outcome == sandbox.AskAlreadyAsked:
		return a.waits(ctx, asked)
	case outcome != sandbox.AskRecorded:
		return sayEnded
	}
	log.InfoContext(ctx, "harness_prompt_recorded", "turn_id", a.TurnID, "launch_id", a.Launch, "seat", a.Seat,
		"kind", string(asked.Kind), "tool", asked.Tool)
	if a.Recorded != nil {
		a.Recorded(ctx)
	}
	return said(asked.Kind).put
}

// waits is what the agent is told of asked where its job already waits on a person:
// for this very step, or for another question. One answer carries a run on, so it asks
// one at a time.
func (a Asker) waits(ctx context.Context, asked sandbox.PromptAsked) string {
	run, found, err := a.Runs.Get(ctx, a.TurnID)
	if err == nil && found && run.HarnessPrompt != nil && run.HarnessPrompt.Step == asked.Step {
		return said(asked.Kind).waitsAlready
	}
	return said(asked.Kind).waitsOnAnother
}

// notAsked is what the agent is told where the run's record failed with err: nobody was
// asked, and asking again may.
func (a Asker) notAsked(ctx context.Context, asked sandbox.PromptAsked, err error) string {
	log.WarnContext(ctx, "harness_prompt_unrecorded", "turn_id", a.TurnID, "launch_id", a.Launch, "seat", a.Seat,
		"kind", string(asked.Kind), "tool", asked.Tool, "error", err.Error(),
		"detail", "the harness was told nobody was asked, and to try again")
	return said(asked.Kind).notAsked
}
