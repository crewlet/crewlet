package executor_test

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// agyInbox is a run's notes as a real bridge serves them, rendered as an
// Antigravity CLI hook's answer.
type agyInbox struct{ probeInbox }

func (*agyInbox) Take(_ context.Context, event string, _ *sandbox.NoteCall) string {
	return executor.HookAnswer(executor.AntigravityCLIName, event, probeTake,
		[]executor.HookNote{{By: "ada", Message: probeNote}})
}

// agyReachesTheBridgesRoute is Antigravity CLI's case of a real box's notes
// reaching the bridge (TestARealBoxsNotesReachTheBridgesRoute): the hooks and
// take config a run is written ([executor.AntigravityCLI.WriteConfig]), each
// hook's take played as the note helper plays it, against a real bridge:
// PreInvocation takes between steps and Stop at the finish, each answered in
// 1.5.30's shape, the note then the take's token.
//
// Mutation: point a hook at another config, drop a hook, or render the answer
// in another harness's shape.
func agyReachesTheBridgesRoute(t *testing.T) {
	t.Parallel()
	endpoint := probeBridge(t, &agyInbox{}, &probeLedger{})
	box := sandbox.NewFakeSandbox("b")
	box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if cmd == executor.NoteHelperUname {
			return sandbox.ExecResult{Stdout: "Linux x86_64\n"}, nil
		}
		return sandbox.ExecResult{}, nil
	}
	p := executor.PathsFor(box)
	if _, err := (executor.AntigravityCLI{}).WriteConfig(t.Context(), box, sandbox.RunRequest{
		MCPServers: map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: endpoint}},
		Steer:      sandbox.SteerWiring{Server: "crewlet", Tool: mcpbridge.SteerTool, URL: mcpbridge.SteerURL(endpoint)},
	}, executor.Session{ID: "s"}, p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	raw, _ := box.ReadFile(t.Context(), p.AgyTakeConfig())
	var take struct{ Endpoint, Tool, Notes string }
	if err := json.Unmarshal(raw, &take); err != nil || take.Endpoint != endpoint || take.Tool != mcpbridge.SteerTool ||
		take.Notes != mcpbridge.SteerURL(endpoint) {
		t.Fatalf("the take config %s (%v): want the run's endpoint, steer_take and the notes route", raw, err)
	}
	if !handedProgram(t, box, p.AgyNoteHelper()) {
		t.Error("the run was written no note helper")
	}
	hooks := agyHookCommands(t, box, p)
	want := "'" + p.AgyNoteHelper() + "' '-adapter' 'agy-hook' '-config' '" + p.AgyTakeConfig() + "'"
	for _, event := range []string{"PreInvocation", "Stop"} {
		if !strings.Contains(hooks[event], want) {
			t.Errorf("the %s hook runs %q, want the run's note helper on its take config", event, hooks[event])
		}
		boundary := mcpbridge.SteerEventToolBatch
		if event == "Stop" {
			boundary = mcpbridge.SteerEventFinish
		}
		answer := callHookTool(t, take.Endpoint, take.Tool, map[string]any{"event": boundary, "agent": ""})
		var got struct {
			Take  string `json:"crewlet_take"`
			Steps []struct {
				System struct {
					Message string `json:"systemMessage"`
				} `json:"systemMessage"`
			} `json:"injectSteps"`
			Decision, Reason string
		}
		if err := json.Unmarshal([]byte(answer), &got); err != nil || !strings.Contains(got.Take, probeTake) {
			t.Fatalf("the %s hook was answered %q (%v)", event, answer, err)
		}
		handed := got.Reason
		if event == "PreInvocation" {
			if len(got.Steps) != 1 {
				t.Fatalf("the %s hook was answered %q, want one injected step", event, answer)
			}
			handed = got.Steps[0].System.Message
		} else if got.Decision != "continue" {
			t.Errorf("the finish was answered %+v, want a continue", got)
		}
		if handed != probeNote+"\n\n"+got.Take {
			t.Errorf("the %s hook hands %q, want the note then its token", event, handed)
		}
	}
}

// agyHookCommands is each event's first note helper command in the hooks a
// run's stage holds, by event; the refusal hook's group is none of them.
func agyHookCommands(t *testing.T, box *sandbox.FakeSandbox, p executor.Paths) map[string]string {
	t.Helper()
	raw, err := box.ReadFile(t.Context(), p.AgyStage()+"/.agents/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	var named map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &named); err != nil || len(named) != 1 {
		t.Fatalf("the stage's hooks are %s (%v), want one name's", raw, err)
	}
	commands := map[string]string{}
	for _, events := range named {
		for _, event := range slices.Sorted(maps.Keys(events)) {
			if event == "PreToolUse" {
				continue
			}
			var list []struct{ Type, Command string }
			if err := json.Unmarshal(events[event], &list); err != nil || len(list) == 0 {
				t.Fatalf("the %s hooks are %s (%v), want a flat list", event, events[event], err)
			}
			commands[event] = list[0].Command
		}
	}
	return commands
}
