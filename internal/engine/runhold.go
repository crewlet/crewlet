package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// holdNamed is how many pieces of its work a note names to the agent, which
// chooses among them by id: more than a person's screen names, within what a
// note of a few KiB carries.
const holdNamed = 20

// runHold is [mcpbridge.Session.Hold] for job of run turnID in handle's seat:
// the row's hold moved by the box's report ([sandbox.RunHold.Next]) and, where
// the agent is to be asked or told, the words for it, what it named drawn
// under boundary. A run the row no longer has working is told to end.
func (e *Engine) runHold(turnID, job, handle string, boundary provenance.Boundary,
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
		_, live, err := rt.pending.StepHold(ctx, turnID, job,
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
		word := mcpbridge.HoldWord{Do: answer.Do}
		if answer.Do != sandbox.HoldStop {
			word.WaitSeconds = max(int(min(answer.Wait, sandbox.HoldBeat)/time.Second), 1)
		}
		switch answer.Do {
		case sandbox.HoldSay:
			word.Said, word.Say = answer.Said, holdMessage(answer, report.Work, held, handle, boundary)
		case sandbox.HoldStop:
			word.Why = answer.Why
		}
		return word, nil
	}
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

// holdMessage is what the main agent is asked or told about the work it left
// running. The names are its own words, a command line or a description, so
// they are drawn fenced as a run's are, under boundary.
func holdMessage(a sandbox.HoldAnswer, work []sandbox.HeldWork, held time.Duration, handle string,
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
				kind = "shell"
			}
			list = append(list, strings.TrimSuffix(fmt.Sprintf("- %s (%s): %s", w.ID, kind, w.Name), ": "))
		}
		if more := len(work) - len(list); more > 0 {
			list = append(list, fmt.Sprintf("- and %d more", more))
		}
		b.WriteString(provenance.Executor(handle).Fence(boundary, strings.Join(list, "\n")) + "\n")
	}
	choose := func() {
		b.WriteString("Call " + tool + " with your choice, then end your turn:\n" +
			"- `then: \"end\"` where this work does not need their results. All of them are stopped for good: a later " +
			"run may find the files they left, never the processes.\n" +
			"- `then: \"keep_open\"` to wait for them, or for the ones you name in `wait_for`. You get another turn " +
			"when one of those finishes.\n" +
			"A message, a colleague's answer, a watched item or a schedule starts your next turn without this run " +
			"staying open.\n")
	}
	switch a.Why {
	case sandbox.WhyFinished:
		b.WriteString("Finished since you ended your turn: " + strings.Join(a.Named, ", ") + ". Read the result and go on with it.\n")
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
		choose()
		b.WriteString("If you do not choose, the run stays open for all of it.\n")
	case sandbox.WhyCheck:
		fmt.Fprintf(&b, "This run has been held open for %s by work that is still running:\n", config.DurationWords(max(held.Round(time.Minute), time.Minute)))
		still()
		b.WriteString("Check that it is still getting somewhere, then choose again.\n")
		choose()
		b.WriteString("If you do not choose, the run ends with this turn and all of it is stopped.\n")
	default:
		b.WriteString("You ended your turn while work you started is still running:\n")
		still()
		choose()
		b.WriteString("If you do not choose, sub-agents are waited for and shells are stopped.\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}
