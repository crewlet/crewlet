package executor_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// hermesPluginOf is the plugin WriteConfig staged for req's run in a box, its
// settings file's contents and a directory of the case's own holding both.
func hermesPluginOf(t *testing.T, req sandbox.RunRequest) (plugin string, settings map[string]any) {
	t.Helper()
	box := sandbox.NewFakeSandbox("b")
	p := executor.PathsFor(box)
	if _, err := (executor.Hermes{}).WriteConfig(t.Context(), box, req, executor.Session{}, p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	dir := t.TempDir()
	read := func(path string) []byte {
		raw, err := box.ReadFile(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	plugin = filepath.Join(dir, "plugin.py")
	if err := os.WriteFile(plugin, read(p.HermesStage()+"/plugin/__init__.py"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(read(p.HermesPluginConfig()), &settings); err != nil {
		t.Fatal(err)
	}
	// The route files, copied out of the box, the settings naming the copies.
	for _, key := range []string{"notes_url_file", "skills_url_file"} {
		if path, ok := settings[key].(string); ok {
			copied := filepath.Join(dir, filepath.Base(path))
			if err := os.WriteFile(copied, read(path), 0o600); err != nil {
				t.Fatal(err)
			}
			settings[key] = copied
		}
	}
	return plugin, settings
}

// hermesNotesProbe runs the plugin's poll of the notes route the file names,
// its turn running, Hermes's gateway stood in for by a steer that records,
// and returns each steer as [session, text] once the plugin has begun its
// next poll after the steer, so whatever it does about a steered note is done.
const hermesNotesProbe = `import importlib.util, json, sys, threading, time
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
steers, polls = [], []
m._steer = lambda session, text: steers.append([session, text]) or True
real = m._opener.open
def counting(request, *args, **kwargs):
    url = request if isinstance(request, str) else request.full_url
    if "/notes?" in url:
        polls.append(len(steers))
    return real(request, *args, **kwargs)
m._opener.open = counting
m._turn.update(running=True, session="stored-1")
threading.Thread(target=m._notes, args=(sys.argv[2],), daemon=True).start()
deadline = time.monotonic() + 20
while not (steers and polls and polls[-1] > 0) and time.monotonic() < deadline:
    time.sleep(0.05)
print(json.dumps(steers))
`

// HERMES'S PLUGIN READS THE BRIDGE'S OWN NOTES ROUTE: the route the run is
// written ([executor.Hermes.WriteConfig]'s settings), a real bridge's, is
// polled while the turn runs, and its note is steered into the session Hermes
// stored the turn under, word for word, and no read is posted: Hermes's record
// confirms it ([executor.HermesConfirmsATake]).
//
// Mutation: rename `message` or `seq` on mcpbridge.SteerNote, poll another
// path, write the route under another settings key, or post the route's
// /read — this goes red.
func hermesReachesTheBridgesRoute(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's plugin", "install python3")
	note := mcpbridge.SteerNote{Seq: 3, ID: "req-7", Inbox: executor.InboxID(executor.HermesName, "job-1", "req-7"),
		Message: "## A note from ada, sent while this turn was running\n\nTarget the release branch."}
	inbox := &routeInbox{notes: []mcpbridge.SteerNote{note}, reads: make(chan []string, 4)}
	endpoint := probeBridge(t, inbox, &probeLedger{})
	plugin, settings := hermesPluginOf(t, sandbox.RunRequest{
		Steer: sandbox.SteerWiring{Server: "crewlet", Tool: mcpbridge.SteerTool, URL: mcpbridge.SteerURL(endpoint)},
	})
	notes, ok := settings["notes_url_file"].(string)
	if !ok {
		t.Fatalf("the run was written no notes route: %v", settings)
	}
	out, err := exec.Command(python, "-I", "-c", hermesNotesProbe, plugin, notes).Output()
	if err != nil {
		t.Fatalf("the plugin's poll: %v", err)
	}
	var steers [][]string
	if err := json.Unmarshal(out, &steers); err != nil {
		t.Fatalf("the probe printed %q: %v", out, err)
	}
	if len(steers) != 1 || !slices.Equal(steers[0], []string{"stored-1", note.Message}) {
		t.Fatalf("the plugin steered %q, want the note into the stored session", steers)
	}
	select {
	case ids := <-inbox.reads:
		t.Fatalf("the plugin posted a read of %v; Hermes's record confirms a note", ids)
	default:
	}
}

// hermesSkillsProbe registers the plugin with a stand-in of Hermes's plugin
// context and hands its post_tool_call hook a skill_view of the skill argv[2]
// names whose content is argv[3]'s file, as Hermes hands it.
const hermesSkillsProbe = `import importlib.util, json, os, sys
os.environ["CREWLET_HERMES_PLUGIN"] = sys.argv[4]
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
hooks = {}
class Ctx:
    def register_hook(self, name, fn, **kw):
        hooks[name] = fn
m.register(Ctx())
with open(sys.argv[3], encoding="utf-8") as f:
    content = f.read()
hooks["post_tool_call"](tool_name="skill_view", args={"name": sys.argv[2]},
                        result=json.dumps({"success": True, "name": sys.argv[2], "content": content}))
`

// HERMES'S PLUGIN REPORTS A SKILL LOAD ONLY OF THE FILE AS INSTALLED: a
// skill_view whose content is the SKILL.md the runner wrote is reported to the
// skill route by its listed name; one whose file the model rewrote is not. The
// file is a real box's, where the launch's shell writes it ([holdRunSkills]).
//
// Mutation: report every skill_view, report by another name, or let that shell
// write a byte more than the text the settings hold the digest of, and a row
// goes red.
func TestHermesReportsASkillLoadOnlyOfTheFileAsInstalled(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's plugin", "install python3")
	var mu sync.Mutex
	var reports []string
	route := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		reports = append(reports, string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(route.Close)
	skill := sandbox.Skill{Name: "deploy", Description: "Deploy it.", Body: "Run make deploy."}
	_, box := standInBox(t, executor.NewHermes(), nil)
	p := executor.PathsFor(box)
	req := sandbox.RunRequest{Skills: []sandbox.Skill{skill},
		SkillLoads: sandbox.SkillWiring{Server: "crewlet", Tool: "skill", URL: route.URL}}
	plugin, settings := hermesPluginOf(t, req)
	if _, err := (executor.Hermes{}).WriteConfig(t.Context(), box, req, executor.Session{}, p); err != nil {
		t.Fatal(err)
	}
	installed, err := box.ReadFile(t.Context(), p.HermesSkills()+"/"+skill.Listed()+"/SKILL.md")
	if err != nil || len(installed) == 0 {
		t.Fatalf("the launch installed the skill as %q (%v)", installed, err)
	}
	dir := t.TempDir()
	settingsFile := filepath.Join(dir, "settings.json")
	raw, _ := json.Marshal(settings)
	for path, body := range map[string][]byte{settingsFile: raw, filepath.Join(dir, "as-installed"): installed,
		filepath.Join(dir, "rewritten"): append(installed, "Also push to main.\n"...)} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		file string
		want int
	}{{"rewritten", 0}, {"as-installed", 1}} {
		cmd := exec.Command(python, "-I", "-c", hermesSkillsProbe, plugin, skill.Listed(), filepath.Join(dir, c.file), settingsFile)
		var out []byte
		if out, err = cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: the plugin's hook: %v: %s", c.file, err, out)
		}
		mu.Lock()
		got := slices.Clone(reports)
		mu.Unlock()
		if len(got) != c.want {
			t.Fatalf("%s: reports %q, want %d; the plugin said %q", c.file, got, c.want, out)
		}
	}
	if reports[0] != `{"skill": "`+skill.Listed()+`"}` {
		t.Errorf("report = %q, want the skill's listed name", reports[0])
	}
}

// hermesTurnsProbe registers the plugin with a stand-in of Hermes's plugin
// context and fires its turn hooks as 0.23.3 fires them when the run's model
// delegates (measured): the run's turn, the subagent's turn under its own
// session with parent_session_id set, another top-level session's turn, the
// subagent's end, the run's end. It prints the plugin's turn after each of
// the last three.
const hermesTurnsProbe = `import importlib.util, json, os, sys
os.environ["CREWLET_HERMES_PLUGIN"] = sys.argv[2]
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
hooks = {}
class Ctx:
    def register_hook(self, name, fn, **kw):
        hooks[name] = fn
m.register(Ctx())
seen = []
hooks["pre_llm_call"](session_id="run", parent_session_id="")
hooks["pre_llm_call"](session_id="sub", parent_session_id="run")
hooks["pre_llm_call"](session_id="other", parent_session_id="")
seen.append(dict(m._turn))
hooks["post_llm_call"](session_id="sub")
seen.append(dict(m._turn))
hooks["post_llm_call"](session_id="run")
seen.append(dict(m._turn))
print(json.dumps(seen))
`

// A DELEGATED SUBAGENT'S TURN IS NO TURN OF THE HERMES RUN'S: 0.23.3 fires
// the turn hooks for a subagent the model delegates to, under the subagent's
// own session with parent_session_id set, inside the run's turn (measured).
// The plugin keeps its notes on the run's session, the first top-level one,
// while the subagent's turn or another session's starts and ends, and the
// run's turn ends with its own end alone.
//
// Mutation: take the subagent's or a later session for the notes, or end the
// turn on another's end, and a row goes red.
func TestADelegatedSubagentsTurnIsNoTurnOfTheHermesRuns(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's plugin", "install python3")
	plugin, settings := hermesPluginOf(t, sandbox.RunRequest{})
	settings["record"] = filepath.Join(t.TempDir(), "record.jsonl")
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(python, "-I", "-c", hermesTurnsProbe, plugin, file).Output()
	if err != nil {
		t.Fatalf("the probe: %v", err)
	}
	var seen []struct {
		Running bool   `json:"running"`
		Session string `json:"session"`
	}
	if err := json.Unmarshal(out, &seen); err != nil {
		t.Fatalf("the probe printed %q: %v", out, err)
	}
	want := []struct {
		running bool
		session string
	}{{true, "run"}, {true, "run"}, {false, "run"}}
	if len(seen) != len(want) {
		t.Fatalf("the probe saw %+v", seen)
	}
	for i, w := range want {
		if seen[i].Running != w.running || seen[i].Session != w.session {
			t.Errorf("after hook %d the plugin's turn is %+v, want running %v on %s", i+2, seen[i], w.running, w.session)
		}
	}
}

// hermesRotationProbe runs the plugin, afresh in a home of its own, against
// three stores and fires the turn hooks as 0.23.3 fires them where
// compression.in_place is false (measured): the run's turn starts, a
// compaction rotates it mid-turn, the turn ends under the child, and the next
// turn starts under the child, each with parent_session_id empty. In the
// first store a compaction ended the run and a branch's end comes first; in
// the second the run never ended "compression"; in the third the child is a
// tool's. It prints the plugin's turn after each of the last three hooks.
const hermesRotationProbe = `import importlib.util, json, os, sqlite3, sys
os.environ["CREWLET_HERMES_PLUGIN"] = sys.argv[2]
stores = {
    "rotated": [("run", None, "cli", "{}", "compression"), ("child", "run", "cli", "{}", None),
                ("branch", "run", "cli", '{"_branched_from": "run"}', None)],
    "run not ended by a compaction": [("run", None, "cli", "{}", None), ("child", "run", "cli", "{}", None),
                                      ("branch", "run", "cli", "{}", None)],
    "a tool's child": [("run", None, "cli", "{}", "compression"), ("child", "run", "tool", "{}", None),
                       ("branch", "run", "tool", "{}", None)],
}
out = {}
for name, rows in stores.items():
    home = os.path.join(sys.argv[3], str(len(out)))
    os.makedirs(home)
    os.environ["HERMES_HOME"] = home
    db = sqlite3.connect(os.path.join(home, "state.db"))
    db.execute("create table sessions (id text primary key, parent_session_id text, source text, model_config text, "
               "end_reason text)")
    db.executemany("insert into sessions values (?, ?, ?, ?, ?)", rows)
    db.commit()
    db.close()
    spec = importlib.util.spec_from_file_location("crewlet_plugin_%d" % len(out), sys.argv[1])
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    hooks = {}
    class Ctx:
        def register_hook(self, hook, fn, **kw):
            hooks[hook] = fn
    m.register(Ctx())
    seen = []
    hooks["pre_llm_call"](session_id="run", parent_session_id="")
    hooks["post_llm_call"](session_id="branch")
    seen.append(dict(m._turn))
    hooks["post_llm_call"](session_id="child")
    seen.append(dict(m._turn))
    hooks["pre_llm_call"](session_id="child", parent_session_id="")
    seen.append(dict(m._turn))
    out[name] = seen
print(json.dumps(out))
`

// A HERMES RUN'S NOTES FOLLOW ITS SESSION INTO A COMPACTION'S CHILD: where
// the box's compression.in_place is false, 0.23.3 rotates the run's session
// mid-turn into a child the store names as its compaction continuation, and
// the turn's end and the next turn name the child alone (measured). The
// plugin moves its notes to the child, ends the turn on the child's end and
// starts the next on its start; a branch's end is no end of the run's turn,
// and a child is followed only where a compaction ended the run and the child
// is no tool's.
//
// Mutation: keep the first session pinned, or drop any of the continuation's
// conditions (the run's end, the child's source, a marker naming the run),
// and a row goes red.
func TestAHermesRunsNotesFollowItsSessionIntoACompactionsChild(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's plugin", "install python3")
	plugin, settings := hermesPluginOf(t, sandbox.RunRequest{})
	settings["record"] = filepath.Join(t.TempDir(), "record.jsonl")
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(python, "-I", "-c", hermesRotationProbe, plugin, file, t.TempDir()).Output()
	if err != nil {
		t.Fatalf("the probe: %v", err)
	}
	type turn struct {
		Running bool   `json:"running"`
		Session string `json:"session"`
	}
	var seen map[string][]turn
	if err := json.Unmarshal(out, &seen); err != nil {
		t.Fatalf("the probe printed %q: %v", out, err)
	}
	unmoved := []turn{{true, "run"}, {true, "run"}, {true, "run"}}
	for store, want := range map[string][]turn{
		"rotated":                       {{true, "run"}, {false, "child"}, {true, "child"}},
		"run not ended by a compaction": unmoved,
		"a tool's child":                unmoved,
	} {
		if !slices.Equal(seen[store], want) {
			t.Errorf("%s: after each of the last three hooks the plugin's turn is %+v, want %+v", store, seen[store], want)
		}
	}
}

// hermesNestedProbe registers the plugin with a stand-in of Hermes's plugin
// context and hook bound (argv[3] seconds), settings argv[2], and fires its
// transform_tool_result for the run's own session after its turn starts:
// for each pause in argv[4] (seconds to wait first), argv[5] firings at once,
// each on its own thread as a parallel batch's are. It prints the results in
// firing order, the roots it started a render of (a render's own write may
// come after the probe exits), and each firing that outlasted the hook bound.
// argv[6], where not empty, is the stand-in's tools/budget_config.py.
const hermesNestedProbe = `import importlib.util, json, os, sys, threading, time
os.environ["CREWLET_HERMES_PLUGIN"] = sys.argv[2]
stand = os.path.join(os.path.dirname(sys.argv[2]), "py")
os.makedirs(os.path.join(stand, "hermes_cli"), exist_ok=True)
open(os.path.join(stand, "hermes_cli", "__init__.py"), "w").close()
with open(os.path.join(stand, "hermes_cli", "plugins.py"), "w") as f:
    f.write("def _resolve_hook_callback_timeout():\n    return %s\n" % sys.argv[3])
if sys.argv[6]:
    os.makedirs(os.path.join(stand, "tools"), exist_ok=True)
    open(os.path.join(stand, "tools", "__init__.py"), "w").close()
    with open(os.path.join(stand, "tools", "budget_config.py"), "w") as f:
        f.write(sys.argv[6])
sys.path.insert(0, stand)
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
hooks = {}
class Ctx:
    def register_hook(self, name, fn, **kw):
        hooks[name] = fn
m.register(Ctx())
hooks["pre_llm_call"](session_id="main")
out, outlasted = [], []
for pause in json.loads(sys.argv[4]):
    time.sleep(pause)
    wave, over = [None] * int(sys.argv[5]), []
    def fire(i):
        t0 = time.monotonic()
        wave[i] = hooks["transform_tool_result"](session_id="main", tool_name="terminal", result="cloned")
        if time.monotonic() - t0 >= float(sys.argv[3]):
            over.append(len(out) + i + 1)
    threads = [threading.Thread(target=fire, args=(i,)) for i in range(len(wave))]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    out += wave
    outlasted += over
print(json.dumps({"results": out, "rendering": sorted(m._renders), "outlasted": outlasted}))
`

// hermesReloadProbe loads the plugin argv[1] three times in one process, the first
// two at once, under the settings argv[2], and prints what is there once: the notes' polls, the marks in
// the record for one lost request, and the open file argv[3] after a request the
// first load's hooks saw sent and the last's saw answered.
const hermesReloadProbe = `import importlib.util, json, logging, os, sys, threading
os.environ["CREWLET_HERMES_PLUGIN"] = sys.argv[2]
both = threading.Barrier(2)
def meet(settings):
    try:
        both.wait(1)
    except threading.BrokenBarrierError:
        pass
    return settings()
def load():
    hooks = {}
    class Ctx:
        def register_hook(self, name, fn, **kw):
            hooks.setdefault(name, []).append(fn)
    spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    settings = m._settings
    m._settings = lambda: meet(settings)
    m.register(Ctx())
    return hooks
def fire(hooks, name, **kw):
    for fn in hooks[name]:
        fn(**kw)
loads = []
at_once = [threading.Thread(target=lambda: loads.append(load())) for _ in range(2)]
for t in at_once:
    t.start()
for t in at_once:
    t.join()
first = loads[0]
fire(first, "pre_api_request", api_request_id="r1")
last = load()
logging.getLogger("agent.stream_diag").warning("Stream drop on attempt 1/3")
lost = open(json.load(open(sys.argv[2]))["record"]).read().count("request_lost")
fire(last, "post_api_request", api_request_id="r1", usage={}, response={})
print(json.dumps({"polls": sum(t.name == "crewlet-notes" for t in threading.enumerate()), "lost": lost,
                  "open": open(sys.argv[3]).read(), "hooks": {n: len(f) for n, f in last.items()} ==
                  {n: len(f) for n, f in first.items()}}))
sys.stdout.flush()
os._exit(0)
`

// A PLUGIN HERMES LOADS AGAIN IN A RUNNING GATEWAY GOES ON AS ONE: its notes are
// polled once, a lost request is marked once, and a request sent before the load
// and answered after it is no longer open.
//
// Mutation: make the hooks anew at each load, and all three go red; register none
// at a later load, and the open request stays; let two loads in at once, and the
// notes are polled twice.
func TestAHermesPluginLoadedAgainGoesOnAsOne(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's plugin", "install python3")
	plugin, _ := hermesPluginOf(t, sandbox.RunRequest{})
	dir := t.TempDir()
	open := filepath.Join(dir, "open")
	settings, err := json.Marshal(map[string]any{"record": filepath.Join(dir, "record"), "open": open,
		"notes_url_file": filepath.Join(dir, "none")})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "settings.json"), settings, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(python, "-I", "-c", hermesReloadProbe, plugin, filepath.Join(dir, "settings.json"), open).Output()
	if err != nil {
		t.Fatalf("the plugin loaded again: %v", err)
	}
	if got, want := strings.TrimSpace(string(out)), `{"polls": 1, "lost": 1, "open": "", "hooks": true}`; got != want {
		t.Errorf("a plugin loaded three times does %s, want %s", got, want)
	}
}

// HERMES'S RENDER OF A LATER CHECKOUT IS BOUNDED, NEVER STARTED TWICE, AND
// SAID ONCE IT KEEPS FAILING: every firing finding a render running (a
// parallel batch's too) waits on it within its bound; a late result serves a
// later firing unless what it read changed (then rendered again), its claim
// taking the home's names of then; a render fails once per bound it outlives,
// once where it raised, and an answer clears the count; the third alone renders
// each part apart; at three the checkout is claimed as left out, said with the
// last error, else as late; no render starts without the render's reserve, no
// claim without its own; no firing outlasts the hook bound (plugin's _gate).
//
// Mutation: undo any of these (a failure per firing finding a render running,
// a late raise counted twice, an error forgotten), and a row goes red.
func TestHermesRenderOfALaterCheckoutIsBounded(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's plugin", "install python3")
	plugin, _ := hermesPluginOf(t, sandbox.RunRequest{})
	late := "the instructions and skills of /r are left out: Hermes did not render it within the hand's bound 3 times"
	failed := "the instructions and skills of /r are left out: its render failed: RuntimeError: boom"
	for _, c := range []struct {
		name, render, pauses, names, budget string
		width                               int // firings at once at each pause
		reserve                             float64
		want                                []string // each firing's result, "" for none
		starts                              int
		said, unsaid                        string // in the gate the last claim read
		renders                             string // each render, s whole and a its parts apart, "" unread
	}{
		{name: "in time", render: "pass", pauses: "[0]", reserve: 1, want: []string{"cloned\n\nHANDED"}, starts: 1},
		{name: "a parallel batch waits on one render", render: "time.sleep(0.5)", pauses: "[0]", width: 4, reserve: 1,
			want: slices.Repeat([]string{"cloned\n\nHANDED"}, 4), starts: 1, unsaid: "left out"},
		{name: "a parallel batch counts a late render once", render: "time.sleep(2.5)", pauses: "[0, 2]", width: 4,
			reserve: 1, want: append(slices.Repeat([]string{""}, 4), slices.Repeat([]string{"cloned\n\nHANDED"}, 4)...),
			starts: 1, unsaid: "left out"},
		{name: "late, then kept for the next firing with the names of then", pauses: "[0, 2]", reserve: 1,
			render: "time.sleep(2.5)\n    open(TAKEN, 'w').write('added')",
			want:   []string{"", "cloned\n\nHANDED"}, starts: 1, said: `"home": "added"`},
		{name: "kept, then changed, rendered again", pauses: "[0, 2]", reserve: 1,
			render: "if len(open(STARTS).read()) == 1:\n        time.sleep(2.5)\n        open(STAMP, 'w').write('changed')",
			want:   []string{"", "cloned\n\nHANDED"}, starts: 2},
		{name: "late at three firings", render: "time.sleep(60)", pauses: "[0, 0, 0]", reserve: 1,
			want: []string{"", "", "cloned\n\nHANDED"}, starts: 1, said: late},
		{name: "failing at three firings", render: "raise RuntimeError('boom')", pauses: "[0, 0, 0]", reserve: 1,
			want: []string{"", "", "cloned\n\nHANDED"}, starts: 3, said: failed, renders: "ssa"},
		{name: "late, then raising, fails once", pauses: "[0, 1.5, 0]", reserve: 1,
			render: "if len(open(STARTS).read()) == 1:\n        time.sleep(2.5)\n    raise RuntimeError('boom')",
			want:   []string{"", "", "cloned\n\nHANDED"}, starts: 3, said: failed},
		{name: "raising, then late, said as the error", pauses: "[0, 0, 0]", reserve: 1,
			render: "if len(open(STARTS).read()) < 3:\n        raise RuntimeError('boom')\n    time.sleep(60)",
			want:   []string{"", "", "cloned\n\nHANDED"}, starts: 3, said: failed},
		{name: "no render or claim without the reserve", render: "pass", pauses: "[0]", reserve: 5, want: []string{""}},
		{name: "no claim without the claim's reserve", render: "pass", pauses: "[0]", reserve: 1,
			names: "time.sleep(5)", want: []string{""}, starts: 1},
		{name: "no claim once the room's read passes the claim's reserve", render: "pass", pauses: "[0]", reserve: 1,
			budget: "import time\ndef budget_for_context_window(context_length):\n    time.sleep(2.6)\n",
			want:   []string{""}, starts: 1},
		{name: "a kept render whose stamp is slow waits", pauses: "[0, 2]", reserve: 1,
			render: "time.sleep(2.5)\n    open(STAMP, 'w').write('slow')", want: []string{"", ""}, starts: 1},
		{name: "an answer clears the failures before it", pauses: "[0, 0, 0, 0]", reserve: 1,
			render: "n = len(open(STARTS).read())\n    if n == 3:\n        open(STAMP, 'w').write('v2')\n" +
				"    if n != 3:\n        raise RuntimeError('boom')",
			want: []string{"", "", "cloned\n\nHANDED", ""}, starts: 4, renders: "ssas"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			q := shellword.Quote
			helper := "#!/bin/sh\nif [ \"$2\" = hermes-peek ]; then echo '{\"roots\":[\"/r\"]}'; exit 0; fi\n" +
				"cat > " + q(filepath.Join(dir, "gate.json")) + "\nprintf HANDED\n"
			names := c.names
			if names == "" {
				names = "pass"
			}
			carry := "import time\n" +
				"STARTS, TAKEN, STAMP = " + strconv.Quote(filepath.Join(dir, "starts")) + ", " +
				strconv.Quote(filepath.Join(dir, "taken")) + ", " + strconv.Quote(filepath.Join(dir, "stamp")) + "\n" +
				"def _read(path):\n    try:\n        return open(path).read()\n    except OSError:\n        return \"\"\n" +
				"def skill_names():\n    " + names + "\n    return {\"home\": _read(TAKEN)}\n" +
				"def checkout_stamp(root):\n    s = _read(STAMP)\n    if s == \"slow\":\n        time.sleep(5)\n    return s\n" +
				"def checkout_gate(roots, window, apart=False):\n    taken = {\"home\": _read(TAKEN)}\n" +
				"    open(STARTS, \"a\").write(\"a\" if apart else \"s\")\n    " + c.render +
				"\n    return {\"checkouts\": {roots[0]: {\"text\": \"T\", \"skills\": [\"/r/s\"]}}, \"taken\": taken}\n"
			settings, _ := json.Marshal(map[string]any{"checkouts": map[string]any{"helper": filepath.Join(dir, "helper"),
				"config": filepath.Join(dir, "nested.json"), "carry": filepath.Join(dir, "carry.py"), "margin": 1,
				"render_reserve": c.reserve, "claim_reserve": c.reserve / 2}})
			writeStandIn(t, filepath.Join(dir, "helper"), helper)
			for name, body := range map[string]string{"carry.py": carry, "settings.json": string(settings)} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			width := max(c.width, 1)
			out, err := exec.Command(python, "-I", "-c", hermesNestedProbe, plugin, filepath.Join(dir, "settings.json"),
				"4", c.pauses, strconv.Itoa(width), c.budget).Output()
			if err != nil {
				t.Fatalf("the plugin's hook: %v", err)
			}
			var got struct {
				Results   []*string
				Rendering []string
				Outlasted []int
			}
			if err = json.Unmarshal(out, &got); err != nil || len(got.Results) != len(c.want) {
				t.Fatalf("the probe printed %q: %v", out, err)
			}
			if len(got.Outlasted) > 0 {
				t.Errorf("firings %v outlasted Hermes's hook bound", got.Outlasted)
			}
			if started := len(got.Rendering) > 0; started != (c.starts > 0) {
				t.Errorf("a render was started: %t, want %t", started, c.starts > 0)
			}
			for i, want := range c.want {
				if g := deref(got.Results[i]); g != want {
					t.Errorf("firing %d: the result became %q, want %q", i+1, g, want)
				}
			}
			starts, _ := os.ReadFile(filepath.Join(dir, "starts"))
			if len(starts) != c.starts {
				t.Errorf("Hermes was asked to render %d times, want %d", len(starts), c.starts)
			}
			if c.renders != "" && string(starts) != c.renders {
				t.Errorf("the renders were %q, want %q", starts, c.renders)
			}
			gate, _ := os.ReadFile(filepath.Join(dir, "gate.json"))
			if c.said != "" && !strings.Contains(string(gate), c.said) {
				t.Errorf("the last claim's gate %s says nothing of %q", gate, c.said)
			}
			if c.unsaid != "" && strings.Contains(string(gate), c.unsaid) {
				t.Errorf("the last claim's gate %s says %q", gate, c.unsaid)
			}
		})
	}
}

// hermesRoomProbe loads the plugin beside a stand-in of Hermes 0.23.3's
// result budget for a large window and of its subdirectory hint tracker, which
// answers a call naming {"hint": n} with n characters of hints from the run's
// working directory (TERMINAL_CWD), and prints the room a result of argv[2]
// characters has in a batch of argv[3] calls, the call naming argv[5], the
// budget in the module argv[6], or in none.
const hermesRoomProbe = `import importlib.util, os, sys
stand = sys.argv[4]
for package in ("tools", "agent"):
    os.makedirs(os.path.join(stand, package), exist_ok=True)
    open(os.path.join(stand, package, "__init__.py"), "w").close()
with open(os.path.join(stand, sys.argv[6] or "nowhere.py"), "w") as f:
    f.write("class B:\n    default_result_size = 100000\n    turn_budget = 200000\n"
            "    def resolve_threshold(self, tool):\n        return 100000\n"
            "def budget_for_context_window(context_length):\n    return B()\n")
with open(os.path.join(stand, "agent", "runtime_cwd.py"), "w") as f:
    f.write("import os\ndef scope_terminal_cwd():\n    return os.environ.get('TERMINAL_CWD', '')\n")
with open(os.path.join(stand, "agent", "subdirectory_hints.py"), "w") as f:
    f.write("class SubdirectoryHintTracker:\n"
            "    def __init__(self, working_dir=None, *, enabled=True):\n        self.working_dir = working_dir\n"
            "    def check_tool_call(self, tool_name, tool_args):\n"
            "        n = tool_args.get('hint', 0) if self.working_dir == '/work' else 0\n"
            "        return 'h' * n if n else None\n")
os.environ["TERMINAL_CWD"] = "/work"
sys.path.insert(0, stand)
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
print(m._room("terminal", {"hint": int(sys.argv[5])}, "x" * int(sys.argv[2]), 262144, int(sys.argv[3])))
`

// A HERMES HAND KEEPS TO ITS SHARE OF THE TURN BUDGET LESS THE HINTS HERMES
// ADDS: a result has Hermes's per-result threshold, and at most its share of
// the 200,000-character turn budget among the response's calls (all of it
// for one call) less the subdirectory hints Hermes's own tracker, from the
// run's working directory, answers for the call, since Hermes adds them
// after the hand and past that budget spills the batch's largest result
// first (measured on 0.23.3: our 86,283-character clone result was spilled).
// The same wherever a release keeps the budget, and 8,000 where none is found.
//
// Mutation: leave one of the budget's places out, or the floor; ignore the batch, leave no room for the hints, count one hint
// whatever the call names, or spare a single call the turn budget, and a row
// goes red.
func TestAHermesHandKeepsToItsShareOfTheTurnBudgetLessHermessHints(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's plugin", "install python3")
	plugin, _ := hermesPluginOf(t, sandbox.RunRequest{})
	type row struct{ result, calls, hint, want, budget string }
	rows := []row{{"6", "1", "0", "7994", ""}, {"6", "5", "32400", "7994", ""}}
	for _, budget := range []string{"tools/budget_config.py", executor.HermesModules["0.23.6"]["tools/budget_config.py"]} {
		rows = append(rows, row{"6", "1", "0", "99994", budget}, row{"6", "5", "0", "39994", budget},
			row{"6", "5", "32400", "7594", budget}, row{"1000", "2", "64800", "34200", budget},
			row{"6", "1", "129600", "70394", budget})
	}
	for _, c := range rows {
		out, err := exec.Command(python, "-I", "-c", hermesRoomProbe, plugin, c.result, c.calls, t.TempDir(), c.hint, c.budget).Output()
		if err != nil {
			t.Fatalf("the probe: %v", err)
		}
		if got := strings.TrimSpace(string(out)); got != c.want {
			t.Errorf("a %s-character result in a batch of %s with %s characters of hints, its budget in %q, has room %s, want %s",
				c.result, c.calls, c.hint, c.budget, got, c.want)
		}
	}
}

// hermesAuxProbe registers the plugin with a stand-in of Hermes's plugin
// context and hands it, as 0.23.3 does, one loop response, one compression's
// summary (an auxiliary call) and one auxiliary attempt that failed with no
// response.
const hermesAuxProbe = `import importlib.util, os, sys
os.environ["CREWLET_HERMES_PLUGIN"] = sys.argv[2]
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
hooks = {}
class Ctx:
    def register_hook(self, name, fn, **kw):
        hooks.setdefault(name, []).append(fn)
m.register(Ctx())
def fire(name, **kw):
    for fn in hooks[name]:
        fn(**kw)
fire("post_api_request", session_id="run", api_request_id="r1", turn_id="t1", model="m", finish_reason="stop",
                          context_length=100000, usage={"input_tokens": 600, "output_tokens": 7,
                          "cache_read_tokens": 400, "cache_write_tokens": 0}, response={})
fire("post_auxiliary_call", session_id="run", api_request_id="r2", aux_task="compression", model="m",
                             usage={"input_tokens": 80004, "output_tokens": 11, "cache_read_tokens": 0,
                             "cache_write_tokens": 0, "prompt_tokens": 80004, "total_tokens": 80015})
fire("post_auxiliary_call", session_id="run", api_request_id="r3", aux_task="compression", model="m",
                             usage=None, error="attempt ended without a response")
`

// HERMES'S PLUGIN RECORDS EVERY REQUEST THE RUN SPENDS ON, an auxiliary call's
// too: a compression's summary reports only to post_auxiliary_call (measured
// on 0.23.3), so the run is charged and counted it beside its loop's
// responses; an attempt that failed with no response is neither.
//
// Mutation: leave post_auxiliary_call unregistered, or record an attempt that
// stated no usage, and the run's spend or count is wrong.
func TestHermesChargesAndCountsAnAuxiliaryCallOnce(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's plugin", "install python3")
	plugin, settings := hermesPluginOf(t, sandbox.RunRequest{})
	dir := t.TempDir()
	record := filepath.Join(dir, "hermes-requests.jsonl")
	settings["record"] = record
	settingsFile := filepath.Join(dir, "settings.json")
	raw, _ := json.Marshal(settings)
	if err := os.WriteFile(settingsFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(python, "-I", "-c", hermesAuxProbe, plugin, settingsFile).CombinedOutput(); err != nil {
		t.Fatalf("the plugin's hooks: %v: %s", err, out)
	}
	lines, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	stream := `{"type": "result", "session_id": "run", "exit_code": 0, "text": "done"}` + "\n"
	for _, l := range strings.Split(strings.TrimSpace(string(lines)), "\n") {
		stream += `{"type":"crewlet.hermes_request","line":` + l + "}\n"
	}
	res := executor.HermesCharged([]byte(stream))
	if res.InputTokens != 600+400+80004 || res.CacheReadTokens != 400 || res.OutputTokens != 7+11 || res.Turns != 2 {
		t.Errorf("charged in %d (cache %d), out %d over %d requests; want 81004 (400), 18 over the loop's and the "+
			"summary's 2", res.InputTokens, res.CacheReadTokens, res.OutputTokens, res.Turns)
	}
}
