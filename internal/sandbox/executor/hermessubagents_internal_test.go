package executor

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/prereqtest"
)

// A DELEGATION'S RESULT CUT SHORT STILL SAYS HOW ITS SUB-AGENTS ENDED: a status
// is read by its key where the JSON no longer parses, and a summary that quotes
// one, its quotes escaped, is none.
//
// Mutation: take a result that does not parse for one that says nothing, or
// look for the word with no key.
func TestAHermesResultCutShortSaysHowItsSubAgentsEnded(t *testing.T) {
	t.Parallel()
	const begun = `{"results": [{"task_index": 0, `
	for name, tc := range map[string]struct {
		output               string
		interrupted, limited bool
	}{
		"whole":              {begun + `"status": "interrupted", "summary": "s", "exit_reason": "interrupted"}]}`, true, false},
		"cut after a stop":   {begun + `"status": "interrupted", "summary": "s`, true, false},
		"cut after a limit":  {begun + `"status": "completed", "exit_reason": "max_iterations", "su`, false, true},
		"cut inside a quote": {begun + `"status": "completed", "summary": "it said \"status\": \"interrupted\" and`, false, false},
		"no delegation's":    {`delegation refused: interrupted, max_iterations`, false, false},
	} {
		if interrupted, limited := hermesEnded(tc.output); interrupted != tc.interrupted || limited != tc.limited {
			t.Errorf("%s: interrupted %v, limited %v; want %v, %v", name, interrupted, limited, tc.interrupted, tc.limited)
		}
	}
}

// A HERMES RUN WITH NO RECORD OF ITS RESPONSES CANNOT SAY a tool called after a
// delegation was no part of the same response, so what it heard is unknown; its
// words after one are a reply whatever the record says.
//
// Mutation: take the call for a reply, or the delegation for unheard.
func TestAHermesRunWithNoRecordOfItsResponsesIsUnknown(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]types.SubagentGap{"beside": types.SubagentUnknown, "later": types.SubagentUnknown, "besideok": ""} {
		lines := slices.DeleteFunc(subagentLines(t, Hermes{}, "0.23.3", name), func(l string) bool {
			return strings.Contains(l, `"crewlet.hermes_request"`)
		})
		if gap, _ := subagentsOf(Hermes{}, lines); gap != want {
			t.Errorf("%s, unrecorded: sub-agents %q, want %q", name, gap, want)
		}
	}
}

// A HERMES RESPONSE HEARS THE DELEGATIONS OF THOSE BEFORE IT, NEVER ITS OWN: a run
// ended in the call beside its delegation heard nothing, whatever its main agent
// answered before it delegated.
//
// Mutation: take every response for one after the delegation.
func TestAHermesResponseBeforeADelegationHearsNothing(t *testing.T) {
	t.Parallel()
	lines := subagentLines(t, Hermes{}, "0.23.3", "beside")
	at := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `"delegated":["`) })
	if at < 0 {
		t.Fatal("the record holds no response that delegated")
	}
	before := regexp.MustCompile(`"delegated":\[[^]]*\]`).ReplaceAllString(lines[at], `"delegated":[]`)
	if gap, _ := subagentsOf(Hermes{}, slices.Insert(slices.Clone(lines), at, before)); gap != types.SubagentCut {
		t.Errorf("with a response before it, sub-agents %q, want %q", gap, types.SubagentCut)
	}
}

// THE HERMES PLUGIN NAMES THE DELEGATIONS OF A RESPONSE, which Hermes hands it as
// dicts or as objects, and no other call.
//
// Mutation: name every call, or read dicts alone.
func TestTheHermesPluginNamesAResponsesDelegations(t *testing.T) {
	t.Parallel()
	recorded := hermesRecorded(t, `hooks["post_api_request"](session_id="run", api_request_id="r1", turn_id="t1", model="m", finish_reason="tool_calls", usage={},
  response={"assistant_message": {"tool_calls": [
    {"id": "a", "function": {"name": "delegate_task"}}, {"id": "b", "function": {"name": "terminal"}},
    N(id="c", function=N(name="delegate_task")), N(id="d", function=N(name="terminal")), {"id": "e", "name": "delegate_task"}]}})
`)
	if len(recorded) != 1 || !slices.Equal(recorded[0].Delegated, []string{"a", "c", "e"}) {
		t.Errorf("the plugin records %+v, want one response that delegates a, c and e", recorded)
	}
}

// THE HERMES PLUGIN SAYS HOW A COMMAND ENDED WHOSE ANSWER THE RUN'S STREAM CUTS,
// at 5,000 characters, before its exit code: that code, whatever it is, and the
// first and last of what a failed one printed. Never of a shorter answer, which
// the stream tells whole, nor of another tool's.
//
// Mutations: record every command; record a failed one's whole output; lose the
// code where words of Hermes's own follow the answer.
func TestTheHermesPluginSaysHowALongCommandEnded(t *testing.T) {
	t.Parallel()
	recorded := hermesRecorded(t, `import json
def done(call, output, code, tool="terminal", after=""):
    hooks["post_tool_call"](session_id="run", tool_name=tool, tool_call_id=call, args={},
      result=json.dumps({"output": output, "exit_code": code, "error": None}) + after)
long = "one\n" + "ok\n" * 3000 + "two tests failed"
done("failed", long, 2)
done("again", long, 2, after="\n\n[Tool loop warning: repeated_exact_failure_warning; count=2; stop]")
done("fine", long, 0)
done("short", "two tests failed", 2)
done("other", long, 2, tool="execute_code")
hooks["post_tool_call"](session_id="run", tool_name="terminal", tool_call_id="stub", args={}, result="[" + "x" * 6000 + "]")
`)
	var got []string
	for _, r := range recorded {
		if r.Command == nil {
			t.Fatalf("a line that is no command's: %+v", r)
		}
		c := *r.Command
		got = append(got, fmt.Sprintf("%s %d %t %d %d", c.CallID, c.Code, c.Over, len(c.Start), len(c.End)))
		if c.Code != 0 && (!strings.HasPrefix(c.Start, "one\nok\n") || !strings.HasSuffix(c.End, "ok\ntwo tests failed")) {
			t.Errorf("%s: told by %.20q and %q", c.CallID, c.Start, c.End[len(c.End)-20:])
		}
	}
	if want := []string{"failed 2 true 1024 1024", "again 2 true 1024 1024", "fine 0 false 0 0"}; !slices.Equal(got, want) {
		t.Errorf("the plugin records %q, want %q", got, want)
	}
}

// A COMMAND'S LINE IN THE PLUGIN'S RECORD IS NO RESPONSE of the model's: it adds
// nothing to what the run spent, and answers no delegation.
//
// Mutation: read it as a response with no usage.
func TestACommandsRecordIsNoResponseOfAHermesRun(t *testing.T) {
	t.Parallel()
	d := &hermesEvents{}
	d.Line([]byte(`{"type":"crewlet.hermes_request","line":{"command":{"tool_call_id":"call_1","exit_code":3,"start":"one","end":"","over":false}}}`))
	if _, ok := d.runSpend(); ok || d.recorded {
		t.Error("a command's record counts as a response of the model's")
	}
}

// hermesRecorded is what the run's Hermes plugin records of calls, Python that
// calls the hooks it registers, `hooks`, as Hermes does.
func hermesRecorded(t *testing.T, calls string) []hermesRequest {
	t.Helper()
	python := prereqtest.OnPath(t, "python3", "Hermes's plugin runs on it", "install python3")
	plugin, err := filepath.Abs("hermes_plugin.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	record, settings := filepath.Join(dir, "record.jsonl"), filepath.Join(dir, "settings.json")
	raw, _ := json.Marshal(map[string]string{"record": record})
	if err := os.WriteFile(settings, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	const probe = `import importlib.util, sys
from types import SimpleNamespace as N
spec = importlib.util.spec_from_file_location("p", sys.argv[1]); p = importlib.util.module_from_spec(spec); spec.loader.exec_module(p)
hooks = {}
class Ctx:
    def register_hook(self, name, fn, **kw):
        hooks[name] = fn
p.register(Ctx())
`
	cmd := exec.CommandContext(t.Context(), python, "-I", "-c", probe+calls, plugin) //nolint:gosec // the probe under test
	cmd.Env = append(os.Environ(), "CREWLET_HERMES_PLUGIN="+settings, "PYTHONDONTWRITEBYTECODE=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the plugin: %v\n%s", err, out)
	}
	lines, err := os.ReadFile(record) //nolint:gosec // the probe's own record
	if err != nil {
		t.Fatal(err)
	}
	var recorded []hermesRequest
	for line := range strings.Lines(string(lines)) {
		var r hermesRequest
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("the plugin's record: %v\n%s", err, line)
		}
		recorded = append(recorded, r)
	}
	return recorded
}
