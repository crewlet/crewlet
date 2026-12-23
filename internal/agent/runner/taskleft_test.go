package runner_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/runner"
)

// A RUN CARRIED ON IS TOLD THAT ITS TASK IS OVER, WHATEVER CARRIES IT ON and in
// whichever session: after a person's answer, a lost box, a replaced sign-in, and a
// reviewer's send-back. The notice of the end may have found it waiting or its box
// gone, and nothing keeps it. A task still the seat's, and one that could not be read,
// tell nothing and stop nothing.
//
// Mutations: tell it in the fresh brief alone, and a session continued in its box works
// on; in a round carried on alone, and a send-back does; end the launch on a failed
// read, and a tracker that does not answer stops every seat's work.
func TestACarriedOnRunIsToldItsTaskIsOver(t *testing.T) {
	t.Parallel()
	const over = "ENG-7 was set to cancelled by ceo while this work was under way."
	reads := map[string]struct {
		read func(context.Context) (*prompts.TaskLeft, error)
		told bool
	}{
		"over": {func(context.Context) (*prompts.TaskLeft, error) {
			return &prompts.TaskLeft{Key: "ENG-7", Finished: "cancelled", By: "ceo"}, nil
		}, true},
		"still its seat's": {func(context.Context) (*prompts.TaskLeft, error) { return nil, nil }, false},
		"not read": {func(context.Context) (*prompts.TaskLeft, error) {
			return nil, errors.New("the estate did not answer")
		}, false},
	}
	relaunches := map[string]func(t *testing.T, opts buildOpts) runner.AgentRunRequest{
		"a lost box": func(t *testing.T, opts buildOpts) runner.AgentRunRequest {
			return freshRelaunch(t, runner.Resume{Lost: lostWithItsBox()}, opts)
		},
		"a send-back": func(t *testing.T, opts buildOpts) runner.AgentRunRequest {
			return sentBackAfresh(t, runner.Resume{}, "name the channel", opts)
		},
	}
	for _, carry := range inBoxCarries {
		relaunches[carry.name] = func(t *testing.T, opts buildOpts) runner.AgentRunRequest {
			resume := runner.Resume{}
			carry.set(&resume, true)
			return relaunchOf(t, resume, &playLauncher{}, opts)
		}
	}
	for how, relaunch := range relaunches {
		for what, c := range reads {
			t.Run(how+", "+what, func(t *testing.T) {
				t.Parallel()
				req := relaunch(t, buildOpts{left: c.read})
				briefs := []string{req.Brief}
				if req.Continue != nil && req.Continue.SessionID != "" {
					briefs = append(briefs, req.Continue.Brief)
				}
				for i, brief := range briefs {
					if told := strings.Count(brief, over); told > 1 || (told == 1) != c.told {
						t.Errorf("brief %d tells the end %d times, want told: %v\n%s", i, told, c.told, brief)
					}
				}
			})
		}
	}
}
