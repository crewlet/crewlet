package executor_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A RUN SHOWS THAT ITS HERMES WAITS FOR AN ADDRESS WHILE IT WAITS, held or not: the
// line is in the run's stream before the address answers, and the transcript then holds
// the wait and its end once each, in that order, though the model answers before the next
// look at what the plugin wrote.
//
// Mutations, each red: add the plugin's lines only once the client is over; leave the
// count of those added unwritten; look no more once the client is over.
func TestAHermesRunShowsThatItWaitsForItsModel(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]bool{"held": true, "not held": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, route := heldHermesBox(t, `[{"offline":["model.example.com",443],"say":"it is done"}]`, nil, endRun)
			req := sandbox.RunRequest{Brief: "ask the model"}
			if held {
				req.Hold = route.url
			}
			handle, err := runner.Start(t.Context(), box, req)
			if err != nil {
				t.Fatal(err)
			}
			waitForText(t, executor.PathsFor(box).Result(), `"crewlet.model_wait"`)
			plantFile(t, filepath.Join(box.Home(), "network"), "")
			awaitEnd(t, runner, box, handle)
			res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatal(err)
			}
			waits, back, said := "waiting for the model: model.example.com:443 has taken no connection since ",
				"model.example.com:443 takes connections again after ", "it is done"
			for _, once := range []string{waits, back, "Hermes waits up to 6 hours"} {
				if n := strings.Count(res.Transcript, once); n != 1 {
					t.Errorf("the transcript holds %q %d times, want once:\n%s", once, n, res.Transcript)
				}
			}
			for _, event := range []string{`"crewlet.model_wait"`, `"crewlet.model_back"`} {
				if n := strings.Count(boxFile(t, box, executor.PathsFor(box).Result()), event); n != 1 {
					t.Errorf("the stream holds %s %d times, want once", event, n)
				}
			}
			if strings.Index(res.Transcript, waits) > strings.Index(res.Transcript, back) {
				t.Errorf("the wait's end stands before the wait:\n%s", res.Transcript)
			}
			if !res.Success || res.Text != said {
				t.Errorf("the run collects success %v, %q (%q)", res.Success, res.Text, res.Error)
			}
		})
	}
}

// waitForText waits for the file at path to hold text, failing the case after 1,500
// looks 20 ms apart.
func waitForText(t *testing.T, path, text string) {
	t.Helper()
	for range 1500 {
		if strings.Contains(boxFileIfAny(path), text) {
			return
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
	t.Fatalf("waited for %s to hold %s", path, text)
}

// hermesWaitProbe loads the plugin (argv[1]) with its waits file at argv[2], runs argv[3],
// which has wait, back and answered to tell it what a Hermes does, and prints what it wrote.
const hermesWaitProbe = `import importlib.util, json, logging, os, sys
settings = sys.argv[2] + ".settings"
json.dump({"waits": sys.argv[2]}, open(settings, "w"))
os.environ["CREWLET_HERMES_PLUGIN"] = settings
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
plugin = importlib.util.module_from_spec(spec)
spec.loader.exec_module(plugin)
hooks = []
class Ctx:
    def register_hook(self, name, fn):
        hooks.append((name, fn))
plugin.register(Ctx())
log = logging.getLogger("agent.conversation_loop")
def wait(host, port=443, left=21600.0):
    log.warning("%sNetwork unreachable (%s:%s) — waiting for connectivity, budget %.0fs left %s", "[t] ", host, port, left, "-")
def back(host, port=443):
    log.warning("%sNetwork back (%s:%s) after %.0fs — resuming the API call", "[t] ", host, port, 9.0)
def answered(url):
    for name, fn in hooks:
        if name == "post_api_request":
            fn(base_url=url)
exec(sys.argv[3])
for line in open(sys.argv[2]) if os.path.exists(sys.argv[2]) else ():
    said = json.loads(line)
    print(said["type"].removeprefix("crewlet.model_"), said["line"]["at"], said["line"].get("minutes", ""), end="; ")
`

// A WAIT IS SAID ONCE FOR ITS ADDRESS AND ENDS ONCE, however many turns wait for it, and
// one whose turn a person's note redirected ends with the next request answered there.
// What Hermes warns of besides is no wait, and a file that can't be written fails nothing.
//
// Mutations, each red: say it for every turn; end it for an answer from another address;
// take any warning that names the network for one; leave the port out.
func TestAHermesWaitIsSaidOnceForItsAddress(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "Hermes's plugin runs on it", "install python3")
	plugin, _ := hermesPluginOf(t, sandbox.RunRequest{})
	for name, c := range map[string]struct{ does, want string }{
		"one turn":             {`wait("a"); back("a")`, "wait a:443 360; back a:443 ;"},
		"three turns":          {`wait("a"); wait("a"); wait("a"); back("a"); back("a")`, "wait a:443 360; back a:443 ;"},
		"again later":          {`wait("a"); back("a"); wait("a", left=90.0)`, "wait a:443 360; back a:443 ; wait a:443 2;"},
		"two addresses":        {`wait("a"); wait("a", 8080); back("a")`, "wait a:443 360; wait a:8080 360; back a:443 ;"},
		"an address of digits": {`wait("::1", 80); answered("http://[::1]/v1")`, "wait [::1]:80 360; back [::1]:80 ;"},
		"answered there":       {`wait("a"); answered("https://a/v1")`, "wait a:443 360; back a:443 ;"},
		"answered elsewhere":   {`wait("a"); answered("https://b/v1"); answered(None)`, "wait a:443 360;"},
		"again, answered elsewhere since": {`wait("a"); answered("https://b/v1"); wait("a"); wait("a"); back("a")`,
			"wait a:443 360; wait a:443 360; back a:443 ;"},
		"again, answered nowhere since": {`answered("https://b/v1"); wait("a"); wait("a"); back("a"); answered("https://b/v1"); wait("a"); wait("a")`,
			"wait a:443 360; back a:443 ; wait a:443 360;"},
		"a warning like it":   {`log.warning("%sNetwork unreachable (%s:%s), asked again in %.0fs", "[t] ", "a", 443, 5.0)`, ""},
		"no wait":             {`log.warning("Network unreachable"); log.warning("%s", "Network back (a:443) after 9s"); back("a")`, ""},
		"nowhere to write it": {`os.mkdir(sys.argv[2]); wait("a"); os.rmdir(sys.argv[2]); wait("a")`, "wait a:443 360;"},
	} {
		cmd := exec.CommandContext(t.Context(), python, "-I", "-B", "-c", hermesWaitProbe, plugin, filepath.Join(t.TempDir(), "waits"), c.does) //nolint:gosec // the probe under test
		var errs strings.Builder
		cmd.Stderr = &errs
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: the plugin: %v\n%s", name, err, errs.String())
		}
		if got := strings.TrimSpace(string(out)); got != c.want {
			t.Errorf("%s: it wrote %q, want %q", name, got, c.want)
		}
	}
}

// A LINE ON A WAIT THAT THE STREAM HOLDS TWICE IS READ ONCE, since a script ended between
// adding it and counting it adds it again; one that names no address is none, and a second
// wait is shown as the first was.
//
// Mutation: read every line.
func TestAHermesWaitTheStreamHoldsTwiceIsReadOnce(t *testing.T) {
	t.Parallel()
	const first = `{"type":"crewlet.model_wait","line":{"at":"a:443","since":1798000000,"minutes":90}}` + "\n"
	const later = `{"type":"crewlet.model_wait","line":{"at":"a:443","since":1798009000,"minutes":60}}` + "\n"
	const back = `{"type":"crewlet.model_back","line":{"at":"a:443","seconds":125}}` + "\n"
	shown := executor.Hermes{}.Parse([]byte("\n" + first + "\n" + first + `{"type":"crewlet.model_wait","line":{}}` + "\n" + back + back + later)).Transcript
	for words, want := range map[string]int{"waiting for the model: a:443": 2, "Hermes waits up to 90 minutes": 1,
		"Hermes waits up to 1 hour ": 1, "a:443 takes connections again after 2m5s": 1, "2026-12-23 04:26 UTC": 1} {
		if n := strings.Count(shown, words); n != want {
			t.Errorf("the transcript holds %q %d times, want %d:\n%s", words, n, want, shown)
		}
	}
}
