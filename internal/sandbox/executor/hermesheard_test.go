package executor_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// hermesHeardProbe loads the plugin (argv[1]) beside the Hermes modules under
// argv[2], fires its hooks as a turn of two requests does, argv[4] run between
// them, and prints the record (argv[3]) it left. Each writer then warns of a
// loss as Hermes does, so what the plugin said is held to what it marks.
const hermesHeardProbe = `import importlib, importlib.util, json, logging, os, sys
sys.path.insert(0, sys.argv[2])
settings = os.path.join(sys.argv[2], "settings.json")
json.dump({"record": sys.argv[3]}, open(settings, "w"))
os.environ["CREWLET_HERMES_PLUGIN"] = settings
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
plugin = importlib.util.module_from_spec(spec)
spec.loader.exec_module(plugin)
hooks = {}
class Ctx:
    def register_hook(self, name, fn):
        hooks.setdefault(name, []).append(fn)
plugin.register(Ctx())
def fire(name, **kw):
    for fn in hooks[name]:
        fn(**kw)
fire("pre_api_request", api_request_id="r1")
exec(sys.argv[4])
fire("pre_api_request", api_request_id="r2")
fire("post_llm_call")
for module, warn, args in (("agent.stream_diag", "log_stream_retry", ("drop", 1, 3)),
                           ("agent.turn_recovery", "log_api_error_attempt", (1, 3, "APIConnectionError"))):
    try:
        getattr(importlib.import_module(module), warn)(*args)
    except (ImportError, AttributeError):
        pass
print(" ".join(json.loads(line)["type"].removeprefix("crewlet.request_lost") or "lost"
               for line in open(sys.argv[3])) if os.path.exists(sys.argv[3]) else "nothing")
`

// WHETHER A RUN WOULD HEAR OF A REQUEST ITS HERMES LOST IS ASKED OF THE HERMES
// THAT RUNS: its two warnings still hold the words the plugin reads, and the
// logger each writes to lets a warning through to the plugin. What cannot be
// looked up is not heard, and a no is for good, since a loss may have gone by.
//
// Mutation: take either warning's words, the attempts', a level, a filter or the
// way up as given; say it once a request; take back a no; or listen anew at each
// load, and a row goes red.
func TestAHermesRunSaysWhetherItHearsALostRequest(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "Hermes's plugin runs on it", "install python3")
	plugin, _ := hermesPluginOf(t, sandbox.RunRequest{})
	const stream = `import logging
logger = logging.getLogger(__name__)
def log_stream_retry(kind, attempt, most):
    logger.warning("Stream %s on attempt %s/%s — retrying. error_type=%s", kind, attempt, most, "ReadError")
`
	const call = `import logging
logger = logging.getLogger("agent.conversation_loop")
def log_api_error_attempt(retry, most, kind):
    _attempt = f"attempt {retry}/{most}"
    logger.warning("API call failed (%s) error_type=%s %s summary=%s", _attempt, kind, "-", "-")
`
	in := func(source, old, to string) string {
		if !strings.Contains(source, old) {
			t.Fatalf("the stand-in lacks %q", old)
		}
		return strings.Replace(source, old, to, 1)
	}
	for name, c := range map[string]struct{ stream, call, between, want string }{
		"as Hermes warns":           {stream, call, "", "_heard lost lost"},
		"its warnings above a drop": {stream, call, `logging.getLogger("agent").setLevel(logging.ERROR)`, "_heard _unread"},
		"the stream's reworded":     {in(stream, "Stream %s on attempt", "Stream %s at try"), call, "", "_unread lost"},
		"the call's reworded":       {stream, in(call, "API call failed", "Call failed"), "", "_unread lost"},
		"the attempts reworded":     {stream, in(call, `f"attempt `, `f"try `), "", "_unread lost"},
		"another logger":            {in(stream, "__name__", `"hermes.stream"`), call, "", "_unread lost"},
		"a logger below, cut off":   {in(stream, "__name__)", "__name__ + '.x')\nlogger.propagate = False"), call, "", "_unread lost"},
		"a logger below":            {in(stream, "__name__)", "__name__ + '.x')"), call, "", "_heard lost lost"},
		"a logger that filters":     {in(stream, "__name__)\n", "__name__)\nlogger.addFilter(lambda entry: False)\n"), call, "", "_unread lost"},
		"a warning not found":       {in(stream, "log_stream_retry", "log_retry"), call, "", "_unread lost"},
		"a warning wrapped":         {stream + "import functools\nlog_stream_retry = functools.partial(log_stream_retry)\n", call, "", "_unread lost lost"},
		"off between, then on": {stream, call, `lg = logging.getLogger("agent.stream_diag"); lg.disabled = True
fire("pre_api_request", api_request_id="r3")
lg.disabled = False`, "_heard _unread lost lost"},
		"lost as the plugins load again": {stream, call, `hooks.clear()
importlib.import_module("agent.stream_diag").log_stream_retry("drop", 1, 3)
plugin = importlib.util.module_from_spec(spec)
spec.loader.exec_module(plugin)
plugin.register(Ctx())`, "_heard lost lost lost"},
	} {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "agent"), 0o700); err != nil {
			t.Fatal(err)
		}
		for file, source := range map[string]string{"__init__.py": "", "stream_diag.py": c.stream, "turn_recovery.py": c.call} {
			if err := os.WriteFile(filepath.Join(dir, "agent", file), []byte(source), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.CommandContext(t.Context(), python, "-I", "-B", "-c", hermesHeardProbe, plugin, dir, filepath.Join(dir, "record"), c.between) //nolint:gosec // the probe under test
		var errs strings.Builder
		cmd.Stderr = &errs
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: the plugin: %v\n%s", name, err, errs.String())
		}
		if got := strings.TrimSpace(string(out)); got != c.want {
			t.Errorf("%s: the record says %q, want %q", name, got, c.want)
		}
	}
}

// A HERMES RUN IS SHORT FOR LOST REQUESTS ONLY WHERE IT LOST ONE OR COULD NOT
// HEAR OF ONE: what the plugin wrote goes through the run's script, which takes
// none of its marks for a response, to the run's figure. The release is one
// nobody measured, since only the run's own word counts.
//
// Mutation: hand a mark on as a response's line, or judge by the release, and a
// row goes red.
func TestAHermesRunThatHearsItsLossesIsNotShort(t *testing.T) {
	t.Parallel()
	const response = `{"turn_id":"s:t:1","tool_calls":0,"usage":{"input_tokens":100,"output_tokens":10}}` + "\n"
	const heard, unheard = `{"type":"crewlet.request_lost_heard"}` + "\n", `{"type":"crewlet.request_lost_unread"}` + "\n"
	const lost = executor.LostRequestMark + "\n"
	h := harnessOf(t, executor.HermesName)
	for name, c := range map[string]struct {
		record string
		want   types.SpendGapWhy
	}{
		"heard":                 {heard + response, ""},
		"heard, one lost":       {heard + lost + response, types.SpendWhyRequestLost},
		"nothing said":          {response, types.SpendWhyLostUnread},
		"never heard":           {unheard + response, types.SpendWhyLostUnread},
		"heard until it ceased": {heard + response + unheard, types.SpendWhyLostUnread},
		"lost, then it ceased":  {heard + lost + response + unheard, types.SpendWhyRequestLost},
	} {
		added := recordsAdded(t, h, nil, func(p executor.Paths) map[string]string {
			return map[string]string{p.HermesRecord(): c.record}
		})
		// The box here has no Hermes store: one that agrees stands in for it.
		stored := strings.Replace(added, `{"type":"crewlet.hermes_spent"}`,
			`{"type":"crewlet.hermes_spent","before":[0,0,0,0,0],"after":[1,100,10,0,0]}`, 1)
		if stored == added {
			t.Fatalf("%s: the script says nothing of the store:\n%s", name, added)
		}
		runner, b := reportedRun(t, h, stored)
		b.Put(executor.PathsFor(b).SessionRecord(), "id 9a8b7c6d-0000-4000-8000-000000000001\ncontinued no\nwhy \nrelease 99.0.0\n")
		res, _ := collectedFrom(t, runner, b, nil)
		if res.SpendGapWhy != c.want || res.InputTokens != 100 || res.OutputTokens != 10 {
			t.Errorf("%s: charged %d/%d, marked %q, want 100/10 and %q", name, res.InputTokens, res.OutputTokens, res.SpendGapWhy, c.want)
		}
	}
}
