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
` + executor.HermesHooksStandIn + `m.register(Ctx())
with open(sys.argv[3], encoding="utf-8") as f:
    content = f.read()
call("post_tool_call", tool_name="skill_view", args={"name": sys.argv[2]},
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
        hooks.setdefault(name, []).append(fn)
m.register(Ctx())
def fire(name, **kw):
    for fn in hooks[name]:
        fn(**kw)
seen = []
fire("pre_llm_call", session_id="run", parent_session_id="")
fire("pre_llm_call", session_id="sub", parent_session_id="run")
fire("pre_llm_call", session_id="other", parent_session_id="")
seen.append(dict(m._turn))
fire("post_llm_call", session_id="sub")
seen.append(dict(m._turn))
fire("post_llm_call", session_id="run")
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

// hermesTurnProbe runs the plugin over one of the stores (argv[4]), in a
// process of its own as a run's gateway is, and fires the hooks argv[5] lists,
// one named `script` standing for what a held run's script writes, which the
// plugin looks for. It prints after each the plugin's turn and whether it marks
// a request open.
const hermesTurnProbe = `import importlib.util, json, os, sqlite3, sys, time
os.environ["CREWLET_HERMES_PLUGIN"] = sys.argv[2]
stores = {
    "rotated": [("run", None, "cli", "{}", "compression"), ("child", "run", "cli", "{}", None),
                ("branch", "run", "cli", '{"_branched_from": "run"}', None)],
    "run not ended by a compaction": [("run", None, "cli", "{}", None), ("child", "run", "cli", "{}", None),
                                      ("branch", "run", "cli", "{}", None)],
    "a tool's child": [("run", None, "cli", "{}", "compression"), ("child", "run", "tool", "{}", None),
                       ("branch", "run", "tool", "{}", None)],
}
home = os.environ["HERMES_HOME"] = sys.argv[3]
db = sqlite3.connect(os.path.join(home, "state.db"))
db.execute("create table sessions (id text primary key, parent_session_id text, source text, model_config text, "
           "end_reason text)")
db.executemany("insert into sessions values (?, ?, ?, ?, ?)", stores[sys.argv[4]])
db.commit()
db.close()
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
hooks = {}
class Ctx:
    def register_hook(self, hook, fn, **kw):
        hooks.setdefault(hook, []).append(fn)
m.register(Ctx())
seen = []
for step in json.loads(sys.argv[5]):
    for fn in hooks.get(step["hook"], []):
        fn(session_id=step["session"], parent_session_id="", api_request_id=step["request"], tool_name="terminal",
           result="x", user_message=step.get("message"), turn_id=step.get("turn"))
    if step["hook"] == "script":
        held = json.load(open(sys.argv[2]))["held"]
        with open(held["prompt"], "w", encoding="utf-8") as f:
            f.write(step["message"])
        waited = time.monotonic()
        # By the state the plugin writes as the last of a turn's end: its own mark comes before the request is over.
        while step["message"] == "left" and json.load(open(held["state"]))["running"] and time.monotonic() - waited < 10:
            time.sleep(0.02)
    with open(json.load(open(sys.argv[2]))["open"], encoding="utf-8") as f:
        seen.append({"running": m._turn["running"], "session": m._turn["session"], "open": bool(f.read())})
print(json.dumps(seen))
`

// hermesTurn is the plugin's own account of the run's turn, and whether it marks
// a model request open.
type hermesTurn struct {
	Running bool   `json:"running"`
	Session string `json:"session"`
	Open    bool   `json:"open"`
}

// hermesHook is one hook Hermes fires, for a session and a request of it.
type hermesHook struct {
	Hook    string `json:"hook"`
	Session string `json:"session"`
	Request string `json:"request"`
}

// hermesHeldHook is a [hermesHook] of a held run, with the message its turn
// answers and the turn's id, or what the run's script writes (`script`).
type hermesHeldHook struct {
	hermesHook
	Message string `json:"message"`
	Turn    string `json:"turn"`
}

// hermesTurns is the plugin's turn after each of the hooks fired over store
// ([hermesTurnProbe]).
func hermesTurns(t *testing.T, store string, fired ...hermesHook) []hermesTurn {
	t.Helper()
	return hermesTurnsIn(t, t.TempDir(), store, nil, fired)
}

// hermesTurnsIn is [hermesTurns] with the files of the plugin's settings in dir,
// those of its held work among them where held is set.
func hermesTurnsIn(t *testing.T, dir, store string, held map[string]any, fired any) []hermesTurn {
	t.Helper()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's plugin", "install python3")
	plugin, settings := hermesPluginOf(t, sandbox.RunRequest{})
	if held != nil {
		settings["held"] = held
	}
	settings["record"], settings["open"] = filepath.Join(dir, "record.jsonl"), filepath.Join(dir, "open")
	// A hand its launch turned off: its hook is registered, and hands nothing.
	settings["checkouts"] = map[string]any{"config": filepath.Join(dir, "config")}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"open": nil, "nested-off": nil, "settings.json": raw} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	steps, err := json.Marshal(fired)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(python, "-I", "-c", hermesTurnProbe, plugin, filepath.Join(dir, "settings.json"), t.TempDir(),
		store, string(steps)).Output()
	if err != nil {
		t.Fatalf("the probe: %v", err)
	}
	var seen []hermesTurn
	if err := json.Unmarshal(out, &seen); err != nil {
		t.Fatalf("the probe printed %q: %v", out, err)
	}
	return seen
}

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
	of := func(session string) hermesTurn { return hermesTurn{Running: true, Session: session} }
	for store, want := range map[string][]hermesTurn{
		"rotated":                       {of("run"), of("run"), {Session: "child"}, of("child")},
		"run not ended by a compaction": {of("run"), of("run"), of("run"), of("run")},
		"a tool's child":                {of("run"), of("run"), of("run"), of("run")},
	} {
		seen := hermesTurns(t, store, hermesHook{Hook: "pre_llm_call", Session: "run"},
			hermesHook{Hook: "post_llm_call", Session: "branch"}, hermesHook{Hook: "post_llm_call", Session: "child"},
			hermesHook{Hook: "pre_llm_call", Session: "child"})
		if !slices.Equal(seen, want) {
			t.Errorf("%s: after each hook the plugin's turn is %+v, want %+v", store, seen, want)
		}
	}
}

// A HOOK HERMES FIRED INTO NOTHING COSTS THE RUN NO TURN AND LEAVES NO REQUEST
// OPEN: a reload empties Hermes's hooks before it loads the plugins again. The
// next hook of a session the gateway turns for starts the turn; a subagent's, a
// branch's or an unknown one's never does, nor a request sent once the turn has
// ended, as a background review's is under the run's own session. A session's
// next request, or its turn's end, says its last is over; another's stays open.
//
// Mutation: drop missed from any hook or the store's word on whose a session is,
// start a known session's turn again, or drop either way a request is over, and
// a row goes red.
func TestAHookHermesFiredIntoNothingCostsTheRunNoTurn(t *testing.T) {
	t.Parallel()
	const start, end, sent, answered, result = "pre_llm_call", "post_llm_call", "pre_api_request", "post_api_request", "transform_tool_result"
	running, open, over := hermesTurn{Running: true, Session: "run"}, hermesTurn{Running: true, Session: "run", Open: true}, hermesTurn{Session: "run"}
	const plain = "run not ended by a compaction"
	for name, c := range map[string]struct {
		store string
		fired []hermesHook
		want  []hermesTurn
	}{
		"a request starts it":          {plain, []hermesHook{{sent, "run", "1"}, {answered, "run", "1"}}, []hermesTurn{open, running}},
		"an answer starts it":          {plain, []hermesHook{{answered, "run", "1"}}, []hermesTurn{running}},
		"a tool's result starts it":    {plain, []hermesHook{{result, "run", ""}}, []hermesTurn{running}},
		"a compaction's child does":    {"rotated", []hermesHook{{answered, "child", "1"}}, []hermesTurn{{Running: true, Session: "child"}}},
		"a subagent does not":          {plain, []hermesHook{{answered, "child", "1"}, {result, "run", ""}}, []hermesTurn{{}, running}},
		"a branch does not":            {"rotated", []hermesHook{{answered, "branch", "1"}}, []hermesTurn{{}}},
		"a tool's child does not":      {"a tool's child", []hermesHook{{answered, "child", "1"}}, []hermesTurn{{}}},
		"an unknown session does not":  {plain, []hermesHook{{answered, "other", "1"}}, []hermesTurn{{}}},
		"a review past an end alone":   {plain, []hermesHook{{end, "run", ""}, {answered, "run", "2"}}, []hermesTurn{over, over}},
		"a review past a whole turn":   {plain, []hermesHook{{start, "run", ""}, {end, "run", ""}, {answered, "run", "2"}}, []hermesTurn{running, over, over}},
		"the next request ends one":    {plain, []hermesHook{{sent, "run", "1"}, {sent, "run", "2"}, {answered, "run", "2"}}, []hermesTurn{open, open, running}},
		"the turn's end ends one":      {plain, []hermesHook{{sent, "run", "1"}, {end, "run", ""}}, []hermesTurn{open, over}},
		"a subagent's stays past both": {plain, []hermesHook{{start, "run", ""}, {sent, "child", "1"}, {sent, "run", "2"}, {answered, "run", "2"}, {end, "run", ""}}, []hermesTurn{running, open, open, open, {Session: "run", Open: true}}},
	} {
		if seen := hermesTurns(t, c.store, c.fired...); !slices.Equal(seen, c.want) {
			t.Errorf("%s: after each hook the plugin's turn is %+v, want %+v", name, seen, c.want)
		}
	}
}

// A HELD RUN'S TURN IS ALSO WHAT ITS SCRIPT SAYS OF IT, for the notes as for what
// the agent left running. One whose end reached nobody is over once its client has
// left, so no note is offered to an agent at rest, which Hermes refuses, and its
// own last request has its answer; a later one whose start reached nobody starts
// with the first request that answers the prompt the script has open, never with
// another's, such as a background review's; and one that opens before the last was
// seen to be over is under way all the same.
//
// Mutations, each red: leave the turn, or its request, under way as its client
// leaves; end another's request with it; start none with a request; start one with
// any request; end the last once the next has begun.
func TestAHeldHermesRunsTurnIsWhatItsScriptSaysToo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	brief, note := filepath.Join(dir, "brief"), filepath.Join(dir, "note")
	for path, text := range map[string]string{brief: "do the work", note: "it goes on"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := func(says string) hermesHeldHook { return hermesHeldHook{hermesHook{Hook: "script"}, says, ""} }
	hook := func(name, request, message, turn string) hermesHeldHook {
		return hermesHeldHook{hermesHook{Hook: name, Session: "run", Request: request}, message, turn}
	}
	seen := hermesTurnsIn(t, dir, "run not ended by a compaction", map[string]any{
		"state": filepath.Join(dir, "held.json"), "own": filepath.Join(dir, "own"), "prompt": filepath.Join(dir, "prompt")},
		[]hermesHeldHook{
			script(brief),
			hook("pre_llm_call", "", "do the work", "1"),
			hook("pre_api_request", "1", "do the work", "1"),
			script("left"),
			script(note),
			hook("pre_api_request", "2", "review what was done", "review"),
			hook("pre_api_request", "3", "it goes on", "2"),
			hook("post_llm_call", "", "it goes on", "2"),
			hook("pre_llm_call", "", "a command ended", "3"),
			hook("pre_llm_call", "", "another did", "4"),
			script(brief),
			hook("pre_llm_call", "", "do the work", "5"),
			hook("pre_api_request", "4", "do the work", "5"),
			hook("pre_api_request", "5", "a third did", "6"),
			script("left"),
		})
	running, over := hermesTurn{Running: true, Session: "run"}, hermesTurn{Session: "run"}
	asking := hermesTurn{Running: true, Session: "run", Open: true}
	want := []hermesTurn{{}, running, asking, over, over, {Session: "run", Open: true}, asking, over, running, running,
		running, running, asking, asking, {Session: "run", Open: true}}
	if !slices.Equal(seen, want) {
		t.Errorf("after each step the plugin's turn is\n%+v, want\n%+v", seen, want)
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
` + executor.HermesHooksStandIn + `m.register(Ctx())
call("pre_llm_call", session_id="main")
out, outlasted = [], []
for pause in json.loads(sys.argv[4]):
    time.sleep(pause)
    wave, over = [None] * int(sys.argv[5]), []
    def fire(i):
        t0 = time.monotonic()
        wave[i] = call("transform_tool_result", session_id="main", tool_name="terminal", result="cloned")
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
lost = open(json.load(open(sys.argv[2]))["record"]).read().count('"crewlet.request_lost"')
fire(last, "post_api_request", api_request_id="r1", usage={}, response={})
print(json.dumps({"polls": sum(t.name == "crewlet-notes" for t in threading.enumerate()), "lost": lost,
                  "open": open(sys.argv[3]).read(), "hooks": {n: len(f) for n, f in last.items()} ==
                  {n: len(f) for n, f in first.items()}}))
sys.stdout.flush()
os._exit(0)
`

// hermesNoneSentProbe loads the plugin argv[1] under the settings argv[2], fires the
// hooks argv[4] names, the open file argv[3] not to be written during the one after
// "unwritable", and prints that file.
const hermesNoneSentProbe = `import importlib.util, os, sys
os.environ["CREWLET_HERMES_PLUGIN"] = sys.argv[2]
hooks = {}
class Ctx:
    def register_hook(self, name, fn, **kw):
        hooks.setdefault(name, []).append(fn)
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
m.register(Ctx())
for name in sys.argv[4].split():
    if name == "unwritable":  # until the next hook has been fired
        m.open = lambda path, *a, **kw: open(path if path != sys.argv[3] else "", *a, **kw)
        continue
    for fn in hooks[name]:
        fn(session_id="s1", api_request_id="r1")
    vars(m).pop("open", None)
sys.stdout.write(open(sys.argv[3], encoding="utf-8").read())
`

// A HERMES RUN'S PLUGIN SAYS THAT NOTHING WAS SENT FROM ITS LOAD until its turn
// begins or a request is sent or over, whichever it hears first, and never over what
// another process of the run's wrote.
//
// Mutation: write it at no load, keep it past any of the hooks, take it for gone
// where its file could not be written, or write it where the file is there, and a
// case goes red.
func TestAHermesPluginSaysThatNoRequestWasSent(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's plugin", "install python3")
	plugin, _ := hermesPluginOf(t, sandbox.RunRequest{})
	const none, unanswered = executor.NoneSentMark + "\n", executor.UnansweredMark + "\n"
	for name, tc := range map[string]struct {
		before      *string
		fired, want string
	}{
		"loaded alone":               {want: none},
		"its turn begun":             {fired: "pre_llm_call"},
		"a request out":              {fired: "pre_api_request", want: unanswered},
		"a request refused":          {fired: "pre_api_request api_request_error"},
		"only a refusal heard":       {fired: "api_request_error"},
		"only an answer heard":       {fired: "post_api_request"},
		"a write that failed":        {fired: "unwritable pre_llm_call api_request_error"},
		"one that failed, and after": {fired: "unwritable pre_api_request api_request_error"},
		"another process's request":  {before: new(unanswered), want: unanswered},
		"another process's, over":    {before: new("")},
		"another process's, unasked": {before: new(none), want: none},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			open, file := filepath.Join(dir, "open"), filepath.Join(dir, "settings.json")
			settings, err := json.Marshal(map[string]any{"record": filepath.Join(dir, "record"), "open": open})
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(file, settings, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.before != nil {
				if err = os.WriteFile(open, []byte(*tc.before), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out, err := exec.Command(python, "-I", "-c", hermesNoneSentProbe, plugin, file, open, tc.fired).Output()
			if err != nil {
				t.Fatalf("the plugin's hooks: %v", err)
			}
			if string(out) != tc.want {
				t.Errorf("the open file holds %q, want %q", out, tc.want)
			}
		})
	}
}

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
