package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/words"
)

// holdNamed is how many pieces of its work a note names to the agent, which
// chooses among them by id: more than a person's screen names, within what a
// note of a few KiB carries.
const holdNamed = 20

// runHold is [mcpbridge.Session.Hold] for job of run turnID in handle's seat:
// the row's hold moved by the box's report ([sandbox.RunHold.Next]) and, where
// the agent is to be asked or told, the words for it, what it named drawn
// under boundary. A run the row no longer has working is told to end; a
// person's question asked while it is held is put to them. shellLimit is what its
// harness does to a shell left running ([sandbox.ShellLimiter]).
func (e *Engine) runHold(turnID, job, handle, shellLimit string, boundary provenance.Boundary,
) func(context.Context, sandbox.HoldReport) (mcpbridge.HoldWord, error) {
	return func(ctx context.Context, report sandbox.HoldReport) (mcpbridge.HoldWord, error) {
		rt := e.sandbox.Load()
		if rt == nil || rt.pending == nil {
			return mcpbridge.HoldWord{}, fmt.Errorf("%w (%w)", errNoRunStore, coord.ErrUnavailable)
		}
		// READ PER REPORT, so a changed interval reaches a run already held.
		check := holdCheckOf(e.Company(), handle)
		var answer sandbox.HoldAnswer
		var held time.Duration
		hold, live, err := rt.pending.StepHold(ctx, turnID, job,
			func(h sandbox.RunHold, now coord.StoreNow[coord.InRuns]) sandbox.RunHold {
				h, answer = h.Next(report, check, now)
				held = 0
				if !h.HeldSince.IsZero() {
					held = coord.StoredOn[coord.InRuns](now.Shown()).Since(h.HeldSince)
				}
				return h
			})
		switch {
		case err != nil:
			return mcpbridge.HoldWord{}, err
		case !live:
			return mcpbridge.HoldWord{Do: sandbox.HoldStop}, nil
		}
		if hold.ToPut() {
			// A PERSON'S QUESTION ASKED WHILE HELD is put to them now, not once the
			// run parks; a put that fails is finished at the next report (ADR-0213).
			if putErr := rt.coordinator.PutHeld(ctx, turnID, job); putErr != nil {
				log.WarnContext(ctx, "seat_run_question_unput", "turn_id", turnID, "error", putErr.Error(),
					"detail", "the question the held run asked was not put to its audience; the box's next "+
						"report tries again")
			}
		}
		word := mcpbridge.HoldWord{Do: answer.Do}
		if answer.Do != sandbox.HoldStop {
			word.WaitSeconds = max(int(min(answer.Wait, sandbox.HoldBeat)/time.Second), 1)
		}
		switch answer.Do {
		case sandbox.HoldSay:
			say := holdMessage(answer, report.Work, held, handle, shellLimit, boundary)
			if answer.Why == sandbox.WhyAnswered {
				if say, err = e.heldAnswerSay(ctx, rt, turnID, boundary); err != nil {
					return mcpbridge.HoldWord{}, err
				}
			}
			if len(answer.Untold) > 0 {
				say = holdFinished(answer.Untold) + "\n" + say
			}
			word.Said, word.Say = answer.Said, say
		case sandbox.HoldStop:
			word.Why = answer.Why
		}
		return word, nil
	}
}

// heldAnswerSay is what the agent of run turnID is told of the answer its
// question was given while it was held: what a resume tells a run carried on
// with an answer ([runner.Asked.Continuation]), so the words do not depend on
// whether the run was still held when they came.
func (e *Engine) heldAnswerSay(ctx context.Context, rt *sandboxRuntime, turnID string,
	boundary provenance.Boundary) (string, error) {

	run, ok, err := rt.pending.Get(ctx, turnID)
	switch {
	case err != nil:
		return "", err
	case !ok:
		return "", fmt.Errorf("engine: run %s left its row before its answer was said", turnID)
	}
	asked, err := rt.coordinator.HeldAnswer(run)
	if err != nil {
		return "", err
	}
	return runnerAsked(asked, nil).Continuation(boundary), nil
}

// holdCheckOf is how often a held run of handle's seat is asked about again:
// the seat's own interval, else the company's.
func holdCheckOf(c *Company, handle string) time.Duration {
	if s := seatSandbox(c, handle); s != nil && s.HoldCheckSeconds != nil {
		return time.Duration(*s.HoldCheckSeconds) * time.Second
	}
	if c == nil || c.Config == nil {
		return (*config.SandboxProvider)(nil).HoldCheck()
	}
	return c.Config.Providers.Sandbox.HoldCheck()
}

// holdFinished tells an agent of work of its own that ended, whether during its
// turn or since.
func holdFinished(ids []string) string {
	return "Work you started has finished: " + strings.Join(ids, ", ") + ". Read the result and go on with it."
}

// holdMessage is what the main agent is asked or told about the work it left
// running. The names are its own words, a command line or a description, so
// they are drawn fenced as a run's are, under boundary. With a shell among it
// the agent is told shellLimit, its harness's own bound on one.
func holdMessage(a sandbox.HoldAnswer, work []sandbox.HeldWork, held time.Duration, handle, shellLimit string,
	boundary provenance.Boundary) string {

	const tool = "`" + builtin.FinishRunTool + "`"
	var b strings.Builder
	still := func() {
		var list []string
		for _, w := range sandbox.ShownWork(work, holdNamed) {
			kind := "kind unknown"
			switch w.Kind {
			case sandbox.WorkSubagent:
				kind = "sub-agent"
			case sandbox.WorkShell:
				// Hermes's plugin reads "<id> (shell)" as one that still runs (_TELLS_OF_AN_END).
				kind = "shell"
			}
			list = append(list, strings.TrimSuffix(fmt.Sprintf("- %s (%s): %s", w.ID, kind, w.Name), ": "))
		}
		if more := len(work) - len(list); more > 0 {
			list = append(list, fmt.Sprintf("- and %d more", more))
		}
		b.WriteString(provenance.Executor(handle).Fence(boundary, strings.Join(list, "\n")) + "\n")
		if shellLimit != "" && slices.ContainsFunc(work, func(w sandbox.HeldWork) bool { return w.Kind == sandbox.WorkShell }) {
			b.WriteString(shellLimit + "\n")
		}
	}
	choose := func(offer string) {
		b.WriteString("Call " + tool + " " + offer + ", then end your turn:\n" +
			"- `then: \"end\"` where this work does not need their results. All of them are stopped for good: a later " +
			"run may find the files they left, never the processes.\n" +
			"- `then: \"keep_open\"` to wait for them, or for the ones you name in `wait_for`. You get another turn " +
			"when one of those finishes.\n" +
			"A message, a colleague's answer, a watched item or a schedule starts your next turn without this run " +
			"staying open.\n")
	}
	switch a.Why {
	case sandbox.WhyFinished:
		b.WriteString(holdFinished(a.Named) + "\n")
		if len(work) > 0 {
			b.WriteString("Still running:\n")
			still()
		}
		b.WriteString("End your turn when you are done: the run stays open only for what you chose to wait for and is " +
			"still running. Call " + tool + " first to choose again.\n")
	case sandbox.WhyUnlisted:
		b.WriteString("You chose to wait for " + strings.Join(a.Named, ", ") + ", which is not among what is still running: it " +
			"has finished, or that is not its id. If it finished, read its result.\n")
		if len(work) == 0 {
			b.WriteString("Nothing is still running. End your turn when you are done.\n")
			break
		}
		b.WriteString("Still running:\n")
		still()
		choose("with your choice")
		b.WriteString("If you do not choose, the run stays open for all of it.\n")
	case sandbox.WhyCheck:
		fmt.Fprintf(&b, "This run has been held open for %s by work that is still running:\n", config.DurationWords(max(held.Round(time.Minute), time.Minute)))
		still()
		b.WriteString("Check that it is still getting somewhere, then choose again.\n")
		choose("with your choice")
		b.WriteString("If you do not choose, the run ends with this turn and all of it is stopped.\n")
	default:
		b.WriteString("You ended your turn while work you started is still running:\n")
		still()
		if a.Stands != "" {
			// WHAT IT CHOSE IS SAID BACK, so the agent need not remember it, and
			// what silence means for each part of the list.
			chose, rest := "to end the run", words.AndMore(a.Named, holdNamed)
			if a.Stands == sandbox.HoldKeepOpen {
				chose = "to keep the run open"
				if len(a.Waits) > 0 {
					chose = "to wait for " + words.AndMore(a.Waits, holdNamed)
				}
			}
			b.WriteString("You chose " + chose + ", and have not chosen for " + rest + ".\n")
			choose("with a choice for all of this work")
			b.WriteString("If you do not choose, your earlier choice stands for the rest; of " + rest +
				", sub-agents are waited for and shells are stopped.\n")
			break
		}
		choose("with your choice")
		b.WriteString("If you do not choose, sub-agents are waited for and shells are stopped.\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}
