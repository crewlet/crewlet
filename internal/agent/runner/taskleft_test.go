package runner_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/runner"
)

// A RUN IS TOLD THAT ITS TASK IS OVER, WHATEVER STARTS IT OR CARRIES IT ON and in
// whichever session: as its turn's first, after a person's answer, a lost box, a
// replaced sign-in, and a reviewer's send-back. The notice of the end may have come
// before there was a run, or found it waiting or its box gone, and nothing keeps it.
// A task still the seat's, and one that could not be read, tell nothing and stop
// nothing.
//
// Mutations: tell it in the fresh brief alone, and a session continued in its box works
// on; in a round carried on alone, and a send-back and a first run do; end the launch
// on a failed read, and a tracker that does not answer stops every seat's work.
func TestARunIsToldItsTaskIsOver(t *testing.T) {
	t.Parallel()
	const over = "ENG-7 was set to cancelled by ceo after this work was asked for."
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
	launches := map[string]func(t *testing.T, opts buildOpts) runner.AgentRunRequest{
		"a first run": func(t *testing.T, opts buildOpts) runner.AgentRunRequest {
			_, req := launch(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}, opts, 1, "", nil)
			return req
		},
		"a lost box": func(t *testing.T, opts buildOpts) runner.AgentRunRequest {
			return freshRelaunch(t, runner.Resume{Lost: lostWithItsBox()}, opts)
		},
		"a send-back": func(t *testing.T, opts buildOpts) runner.AgentRunRequest {
			return sentBackAfresh(t, runner.Resume{}, "name the channel", opts)
		},
	}
	for _, carry := range inBoxCarries {
		launches[carry.name] = func(t *testing.T, opts buildOpts) runner.AgentRunRequest {
			resume := runner.Resume{}
			carry.set(&resume, true)
			return relaunchOf(t, resume, &playLauncher{}, opts)
		}
	}
	for how, launched := range launches {
		for what, c := range reads {
			t.Run(how+", "+what, func(t *testing.T) {
				t.Parallel()
				req := launched(t, buildOpts{left: c.read})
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
