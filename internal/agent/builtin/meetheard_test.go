package builtin_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// WHAT IS SAID IN A MEET IS IN THE TRANSCRIPT OF THE RUN THAT SAID OR HEARD IT, read
// off its harness's stream by the executor, which knows these tools' arguments and
// answers only as this package writes them: the run's own words lead the call that says
// them, and what others said is told of each tool that hands it over and of none that
// says it again.
//
// Mutation: rename an argument that holds a run's words or a field of the answer, or
// hand a colleague's words over from a tool the executor does not read.
func TestWhatIsSaidInAMeetIsInTheTranscriptOfItsRun(t *testing.T) {
	t.Parallel()
	claude := executor.Registered()[slices.Index(executor.Names(), executor.ClaudeCodeName)]
	const run = "agent-cto/" + sweepMeetRun
	messages := []string{"[heard 1 agent-ceo] Keep the flag.", "[heard 1 agent-ceo] It goes in the next release.",
		"[heard 2] Crewlet: Keep the flag.", "[heard 2] It goes in the next release.",
		"[heard 3 " + run + "] Keep the flag.", "[heard 3 " + run + "] It goes in the next release.",
		"[heard 4 agent-cto] Keep the flag.", "[heard 4 agent-cto] It goes in the next release.",
		"[heard 5 agent-ceo] put this outcome: Keep the flag.", "[heard 5 agent-ceo] It goes in the next release.",
		"[heard 6 ada] Keep the flag.", "[heard 6 ada] It goes in the next release.",
		"[heard 7 grace.hopper] Keep the flag.", "[heard 7 grace.hopper] It goes in the next release."}
	for name, want := range map[string]struct {
		says  string
		heard []string
	}{
		builtin.CallMeetTool:    {says: "message"},
		builtin.SpeakInMeetTool: {says: "text", heard: messages},
		builtin.WaitInMeetTool:  {heard: messages},
		builtin.CloseMeetTool:   {says: "meet_outcome", heard: messages},
		builtin.LeaveMeetTool: {says: "why", heard: []string{"[heard 1] Crewlet: Keep the flag.",
			"[heard 1] It goes in the next release."}},
		builtin.AnswerMeetOutcomeTool: {says: "missing", heard: messages},
		builtin.ReadMeetTool:          {},
	} {
		turn, _ := readerTurn(t)
		turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
		tool, args := meetTool(t, sweepMeets{words: "Keep the flag.\nIt goes in the next release."}, name), meetSweepArgs()[name]
		if want.says != "" {
			if props, _ := tool.Parameters()["properties"].(map[string]any); props[want.says] == nil {
				t.Errorf("%s takes no `%s`", name, want.says)
			}
			args[want.says] = "Ship it on Friday."
		}
		got, err := tool.CallForTurn(turnctx.WithJob(t.Context(), sweepJob), turn, args)
		if err != nil || got.Failed {
			t.Fatalf("%s = %+v, %v", name, got, err)
		}
		given, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := json.Marshal(got.Output)
		if err != nil {
			t.Fatal(err)
		}
		stream := claude.Events()
		stream.Line([]byte(`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"t1","name":"mcp__crewlet__` +
			name + `","input":` + string(given) + `}]}}`))
		stream.Line([]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":` +
			string(answer) + `}]}}`))
		lines := strings.Split(stream.Result().Transcript, "\n")
		if led := strings.HasPrefix(lines[0], "[tool 1] mcp__crewlet__"+name+": Ship it on Friday. (+"); led != (want.says != "") {
			t.Errorf("a run's call of %s opens %q", name, lines[0])
		}
		heard := slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return !strings.HasPrefix(l, "[heard ") })
		if !slices.Equal(heard, want.heard) {
			t.Errorf("the transcript of a run that called %s holds\n%s\nwant\n%s\nof its answer\n%s", name,
				strings.Join(heard, "\n"), strings.Join(want.heard, "\n"), got.Output)
		}
	}
}
