package executor_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// agyCountStep is one done step of an agy job's stream, at index.
func agyCountStep(index, typ string) string {
	return `{"event":"step_update","step_update":{"conversation_id":"0b5e0000-0000-4000-8000-000000000001",` +
		`"step_index":` + index + `,"state":"DONE","step_type":"` + typ + `","usage":{"input_tokens":1,"output_tokens":1}}}`
}

// A CAPPED AGY RUN IS COUNTED LIVE BY THE REQUESTS IT SENT: while a background
// command runs, agy's stream stops at the command's `tool ACTIVE` step
// (measured on 1.5.30), so the live count of a capped run is the larger of the
// stream's and the PreInvocation firings its box recorded with the stream's
// checkpoints, never lowered; an uncapped run records none and is counted off
// its stream.
//
// Mutations: the stream alone; the firings alone; the checkpoints left off the
// firings; a smaller record lowering the count; an uncapped run read off the
// box.
func TestACappedAgyRunIsCountedLiveByTheRequestsItSent(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.AntigravityCLI{})
	frozen := []string{`{"event":"init","conversation_id":"0b5e0000-0000-4000-8000-000000000001",` +
		`"init":{"cwd":"/tmp/r","tools":[]}}`, agyCountStep("1", "checkpoint"), agyCountStep("2", "agent_response"),
		`{"event":"step_update","step_update":{"conversation_id":"0b5e0000-0000-4000-8000-000000000001",` +
			`"step_index":3,"state":"ACTIVE","step_type":"tool"}}`}
	for _, tc := range []struct {
		name    string
		stream  []string
		fired   []string // the record as each read finds it
		turnCap int
		want    int
	}{
		{name: "three sent, the stream frozen", stream: frozen, fired: []string{"\n\n\n"}, turnCap: 30, want: 4},
		{name: "fewer recorded than the stream shows", turnCap: 30, want: 3, fired: []string{"\n"},
			stream: append(append([]string{}, frozen...), agyCountStep("4", "agent_response"))},
		{name: "a smaller record later", stream: frozen, fired: []string{"\n\n\n", "\n"}, turnCap: 30, want: 4},
		{name: "uncapped", stream: frozen, fired: []string{"\n\n\n"}, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := box(t, runner)
			p := paths(b)
			b.Put(executor.AntigravityCLI{}.Output(p).Stdout, strings.Join(tc.stream, "\n")+"\n")
			c := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: tc.turnCap}))
			var got sandbox.RequestCount
			for _, fired := range tc.fired {
				b.Put(p.AgyFired(), fired)
				var err error
				if got, err = c.Read(t.Context(), b); err != nil {
					t.Fatal(err)
				}
			}
			if got.Requests != tc.want {
				t.Errorf("the live count reads %+v, want %d requests", got, tc.want)
			}
		})
	}
}
