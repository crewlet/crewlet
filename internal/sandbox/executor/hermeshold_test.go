package executor_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// hermesHeldStandIn is Hermes with a gateway that outlives its client: `chat`
// starts it where none serves, and its turns run there, in front of the run's
// own plugin and a registry of commands, as the steps the case planted say.
const hermesHeldStandIn = "#!/bin/sh\n" +
	"case \"$1\" in --version) echo 'Hermes Agent v0.23.3 (2026.9.24)'; exit 0;; chat) ;;\n" +
	"--run-module) shift 4; [ \"$2\" != connects ] || { echo 'crewlet-carry none'; exit 0; }; [ \"$2\" != gate ] || { echo '{}' > \"$4\"; echo 'crewlet-carry ok'; exit 0; }\n" +
	"echo 'crewlet-carry ok'; exit 0;;\n" +
	"*) exit 0;; esac\n" +
	"exec python3 -I \"$HOME/hermes-stand-in.py\" \"$@\"\n"

// hermesHeldPython is what [hermesHeldStandIn] runs: a client that hands its
// prompt to the gateway and prints what it answers, and the gateway.
const hermesHeldPython = `import contextlib, importlib.util, json, logging, os, signal, socket, subprocess, sys, time, types
HOME = os.environ["HOME"]
SOCKET = HOME + "/gw"

def client(argv):
    with open(argv[argv.index("--query-file") + 1]) as f:
        prompt = f.read()
    with open(HOME + "/prompts", "a") as f:
        f.write(json.dumps([prompt, argv[argv.index("-c") + 1]]) + "\n")
    print(json.dumps({"type": "system", "subtype": "init"}), flush=True)
    print("Session: s", file=sys.stderr)
    at = socket.socket(socket.AF_UNIX)
    if not os.path.exists(HOME + "/started"):
        open(HOME + "/started", "w").close()
        with open(HOME + "/gateway.err", "a") as err:
            subprocess.Popen([sys.executable, "-I", __file__, "gateway"], start_new_session=True, stdin=subprocess.DEVNULL,
                             stdout=subprocess.DEVNULL, stderr=err)
        while not os.path.exists(SOCKET):
            time.sleep(0.02)
    said = ""
    try:
        at.connect(SOCKET)
        at.sendall(json.dumps(prompt).encode() + b"\n")
        said = at.makefile().read()
    except OSError:
        pass
    if not said:
        said = json.dumps({"type": "result", "text": "", "exit_code": 1, "error": "Gateway disconnected"}) + "\n"
    if os.path.exists(HOME + "/leaves-one") and prompt.startswith("HOLDNOTE"):
        subprocess.Popen([sys.executable, "-I", __file__, "left"], stdin=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    sys.stdout.write(said)
    sys.exit(json.loads(said.splitlines()[-1])["exit_code"])

class Registry:
    @staticmethod
    def _oneshot_completion_wait_seconds():
        return 600.0
    def __init__(self):
        self.shells, self.quiet, self._completion_consumed, self._poll_observed = {}, set(), set(), set()
    def list_sessions(self):
        return [{"session_id": k, "command": c, "status": s, "notify_on_complete": k not in self.quiet}
                for k, (c, s) in self.shells.items()]
    def is_completion_consumed(self, shell):
        return shell in self._completion_consumed

def gateway():
    registry = Registry()
    sys.modules["tools"] = types.ModuleType("tools")
    if not os.path.exists(HOME + "/no-registry"):
        sys.modules["tools.process_registry"] = types.SimpleNamespace(process_registry=registry)
    if os.path.exists(HOME + "/no-mark"):
        del registry._completion_consumed
    if os.path.exists(HOME + "/no-wait"):
        del Registry._oneshot_completion_wait_seconds
    home = os.environ["HERMES_HOME"]
    with open("left", "w") as f:
        f.write("[")  # a file named as the script's word that its client has left, its text in every message of Hermes's own
    spec = importlib.util.spec_from_file_location("plugin", home + "/plugins/crewlet-runner/__init__.py")
    plugin = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(plugin)
    if os.path.exists(HOME + "/asked-late"):
        plugin._REST_ASK_SECONDS = plugin._REST_ASK_MOST_SECONDS = 3600
    else:
        plugin._REST_ASK_SECONDS = 0.1
    at_work = {"turn": False, "asked": 0}

    class Client:
        async def rpc(self, call, **kw):
            at_work["asked"] += 1
            if at_work["asked"] == 3:
                open(HOME + "/asked-thrice", "w").close()
            if os.path.exists(HOME + "/one-unknown"):
                return {"running": False, "pending": [{"status": "unknown"}] + [{"status": "started"}] * at_work["turn"]}
            return {"running": at_work["turn"], "pending": []}

    @contextlib.asynccontextmanager
    async def connect(endpoint):
        yield Client()

    sys.modules["hermes_constants"] = types.SimpleNamespace(get_hermes_home=lambda: home)
    sys.modules["hermes_cli"] = types.ModuleType("hermes_cli")
    sys.modules["hermes_cli.gateway_client"] = types.SimpleNamespace(connect_gateway=connect)
    sys.modules["hermes_cli.gateway_runtime"] = types.SimpleNamespace(
        attachable=lambda found: True, gateway_profile_home=lambda at: at,
        discover_gateway_endpoint=lambda at: types.SimpleNamespace(endpoint=at))
    hooks = []
    plugin.register(types.SimpleNamespace(register_hook=lambda name, fn: hooks.append((name, fn))))

    def goes(*_):
        # The lock goes a while before the process, longer than the run's script looks away from its ask.
        with open(os.environ["CREWLET_HERMES_PLUGIN"]) as f:
            open(json.load(f)["held"]["state"] + ".lock").close()
        time.sleep(3)
        os._exit(0)

    if os.path.exists(HOME + "/goes-slowly"):
        signal.signal(signal.SIGTERM, goes)
    if os.path.exists(HOME + "/ends-its-turn"):
        signal.signal(signal.SIGTERM, lambda *_: open(HOME + "/told-to-go", "w").close())

    lost = set()

    def fire(name, besides=(), **kw):
        for hook, fn in hooks:
            if hook == name and name not in lost and name not in besides:
                fn(session_id="s", **kw)

    def listed():
        with open(os.environ["CREWLET_HERMES_PLUGIN"]) as f, open(json.load(f)["held"]["state"]) as said:
            return json.load(said)

    began = {}

    def tick():
        now = int(time.time() * 1000)
        while int(time.time() * 1000) <= now:
            pass
        return int(time.time() * 1000)

    def awaits(name):
        while name and not os.path.exists(HOME + "/" + name):
            time.sleep(0.02)

    turns = []

    def turn(step, message, opened=lambda: None):
        at_work["turn"] = True
        lost.clear()
        lost.update(step.get("unheard", []))
        turns.append(message)
        try:
            return worked(step, {"user_message": message, "turn_id": "turn %d" % len(turns)}, opened)
        finally:
            at_work["turn"] = False

    def worked(step, of, opened):
        out = []
        fire("pre_llm_call", **of)
        opened()
        fire("pre_api_request", api_call_count=1, **of)
        if "offline" in step:
            log, at = logging.getLogger("agent.conversation_loop"), step["offline"]
            log.warning("%sNetwork unreachable (%s:%s) \u2014 waiting for connectivity, budget %.0fs left %s", "", *at, 21600.0, "-")
            awaits("network")
            log.warning("%sNetwork back (%s:%s) after %.0fs \u2014 resuming the API call", "", *at, 7.0)
        for shell, command in step.get("shells", {}).items():
            # At a millisecond of its own, apart from its turn's opening and its end.
            began[shell] = tick()
            registry.shells[shell] = (command, "running")
            tick()
        with open(HOME + "/began", "w") as f:
            json.dump(began, f)
        registry.quiet.update(step.get("quiet", []))
        # Each of the turn's requests, by what goes unheard of it; one "refused" has a failure for its answer.
        for n, unheard in enumerate(step.get("rounds", []), 1):
            if n > 1:
                fire("pre_api_request", unheard, api_call_count=n, **of)
            if "refused" in unheard:
                fire("api_request_error", api_call_count=n, turn_id=of["turn_id"])
                continue
            fire("post_api_request", unheard, api_call_count=n, turn_id=of["turn_id"], usage={"input_tokens": 1, "output_tokens": 1},
                 response={"assistant_message": {"tool_calls": [{"id": "r"}]}})
        for i, (name, args, result, *when) in enumerate(step.get("calls", [])):
            call = "call_%d" % i
            for name_of in when:
                awaits(name_of)
            fire("post_tool_call", tool_name=name, args=args, result=result, tool_call_id=call, status="ok")
            out += [{"type": "tool_use", "name": name, "tool_call_id": call, "input": args},
                    {"type": "tool_result", "name": name, "tool_call_id": call, "output": result, "is_error": False}]
        awaits(step.get("until"))
        while "listed" in step and not {w["id"] for w in listed()["work"]} >= set(step["listed"]):
            time.sleep(0.02)
        for shell in step.get("ends", []):
            registry.shells[shell] = (registry.shells[shell][0], "exited")
        if step.get("keeps_no_polls"):
            del registry._poll_observed
        elif step.get("polls"):
            registry._poll_observed.update(step["polls"])
        if step.get("unwritten"):
            moves = os.replace
            def refused(*_):
                os.replace = moves
                raise OSError("no room for the state, once")
            os.replace = refused
        if step.get("dies"):
            os._exit(0)
        if "say" not in step:
            if not step.get("unsaid"):
                fire("on_session_end")
            return ""
        if getattr(Registry, "_oneshot_completion_wait_seconds", lambda: 0)() > 0 and any(s == "running" for _, s in registry.shells.values()):
            open(HOME + "/waited-by-hermes", "w").close()
        fire("post_llm_call", assistant_response=step["say"])
        fire("on_session_end")
        out += [{"type": "text", "text": step["say"]},
                {"type": "result", "text": step["say"], "exit_code": step.get("code", 0)}]
        return "".join(json.dumps(o) + "\n" for o in out)

    with open("/proc/self/stat") as f:
        born = f.read().rpartition(")")[2].split()[19]
    with open(home + "/gateway.pid", "w") as f:
        f.write('{"pid": %d, "start_time": %s}' % (os.getpid(), born))
    with open(HOME + "/steps.json") as f:
        steps = json.load(f)
    serves = socket.socket(socket.AF_UNIX)
    serves.bind(SOCKET + ".next")
    serves.listen(4)
    os.rename(SOCKET + ".next", SOCKET)
    for step in steps:
        conn, _ = serves.accept()
        said = turn(step, json.loads(conn.makefile().readline()))

        def answers():
            conn.sendall(said.encode())
            conn.shutdown(socket.SHUT_RDWR)
            conn.close()

        if "next" in step:
            # A turn of Hermes's own that opened by the time the client has its answer.
            turn(step["next"], step["next"]["message"], answers)
        else:
            answers()
        if any(shell not in registry.__dict__.get("_completion_consumed", ()) for shell in step.get("ends", [])):
            open(HOME + "/told-by-hermes", "w").close()
        for then in step.get("rest", []):
            awaits(then.get("when"))
            for shell in then.get("ends", []):
                registry.shells[shell] = (registry.shells[shell][0], "exited")
                if shell not in registry.__dict__.get("_completion_consumed", ()):
                    open(HOME + "/told-by-hermes", "w").close()
            if then.get("dies"):
                os._exit(0)
            if then.get("queued") and not listed()["opens"]:
                open(HOME + "/not-awaited", "w").close()
            if "own" in then:
                turn(then["own"], then["own"]["message"])
    awaits("told-to-go")

def left():
    for _ in range(3000):
        if os.path.exists(HOME + "/run-over"):
            return
        time.sleep(0.02)
    open(HOME + "/outwaited", "w").close()

{"gateway": gateway, "left": left}.get(sys.argv[1], lambda: client(sys.argv[1:]))()
`

// heldHermesBox is a box with [hermesHeldStandIn], its turns steps, and a hold
// route answering answers; as each report lands, seen is called with it, its
// number, from 1, and what makes a file the steps await.
func heldHermesBox(t *testing.T, steps string, seen func(mark func(string), n int, r heldReportBody),
	answers ...string) (*executor.Runner, sandbox.Sandbox, *holdRoute) {
	t.Helper()
	prereqtest.OnPath(t, "python3", "the stand-in Hermes loads the run's plugin", "install python3")
	runner, box := standInBox(t, executor.NewHermes(), map[string]string{"hermes": hermesHeldStandIn})
	plantFile(t, filepath.Join(box.Home(), "hermes-stand-in.py"), hermesHeldPython)
	plantFile(t, filepath.Join(box.Home(), "steps.json"), steps)
	route := newHoldRoute(t, answers...)
	route.seen = func(n int, r heldReportBody) {
		if seen != nil {
			seen(func(name string) { plantFile(t, filepath.Join(box.Home(), name), "") }, n, r)
		}
	}
	return runner, box, route
}

// heldHermes runs req there to its end.
func heldHermes(t *testing.T, req sandbox.RunRequest, steps string, seen func(mark func(string), n int, r heldReportBody),
	answers ...string) (sandbox.Sandbox, sandbox.Result, []heldReportBody) {
	t.Helper()
	runner, box, route := heldHermesBox(t, steps, seen, answers...)
	req.Hold = route.url
	_, res := runToEnd(t, runner, box, req)
	if t.Failed() {
		t.Logf("the run's log:\n%s", boxFile(t, box, executor.PathsFor(box).Err()))
	}
	return box, res, route.all()
}

// hermesPrompts is every prompt a client of the run gave, each with its session.
func hermesPrompts(t *testing.T, box sandbox.Sandbox) (prompts [][2]string) {
	t.Helper()
	for line := range strings.Lines(boxFile(t, box, box.Home()+"/prompts")) {
		var p [2]string
		if err := json.Unmarshal([]byte(line), &p); err != nil {
			t.Fatal(err)
		}
		prompts = append(prompts, p)
	}
	return prompts
}

// boxHolds is whether box's home holds name.
func boxHolds(t *testing.T, box sandbox.Sandbox, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(box.Home(), name))
	return err == nil
}

const (
	holdOn   = `{"do":"hold","wait_seconds":300}`
	sayNote  = `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1,"wait_seconds":300}`
	endRun   = `{"do":"end","why":"chosen"}`
	finished = `{"do":"end","why":"finished"}`
)

// atRest is reports but for the beats of a note's turn.
func atRest(reports []heldReportBody) []heldReportBody {
	return slices.DeleteFunc(slices.Clone(reports), func(r heldReportBody) bool { return r.Working && len(r.Work) == 0 })
}

// A HELD HERMES RUN ASKS THE ENGINE WHAT BECOMES OF ITS SHELLS: the ones its
// plugin lists, at once as one ends; the engine's note is a turn of its own on
// the same session, said heard once it is over, whose answer is the run's, and
// the report after it names what ended that it did not; and the engine's end takes
// no turn after it.
//
// Mutations, each red: say the note unheard after its turn; give the note on a
// session of its own; leave a shell's end to Hermes to tell.
func TestAHeldHermesRunAsksTheEngineAndEndsOnItsWord(t *testing.T) {
	t.Parallel()
	watch := sandbox.HeldWork{ID: "p1", Kind: sandbox.WorkShell, Name: "make watch"}
	tests := sandbox.HeldWork{ID: "p2", Kind: sandbox.WorkShell, Name: "make test"}
	box, res, reports := heldHermes(t, sandbox.RunRequest{Brief: "fan out"},
		`[{"shells":{"p1":"make watch","p2":"make test"},"say":"both run","rest":[{"when":"go","ends":["p2"]}]},{"say":"after the note"}]`,
		func(mark func(string), n int, _ heldReportBody) {
			if n == 1 {
				mark("go")
			}
		}, holdOn, sayNote, endRun)
	want := []heldReportBody{{Work: []sandbox.HeldWork{watch, tests}}, {Work: []sandbox.HeldWork{watch}},
		{Work: []sandbox.HeldWork{watch}, Said: 1, Untold: []string{"p2"}}}
	if got := atRest(reports); len(got) < 3 || !reflect.DeepEqual(got[:3], want) {
		t.Errorf("it reported %+v, want %+v", got, want)
	}
	if got := hermesPrompts(t, box); len(got) != 2 || got[0][0] != "fan out" || got[1][0] != "HOLDNOTE 1: what becomes of it?" ||
		got[0][1] == "" || got[0][1] != got[1][1] {
		t.Errorf("its clients were given %q, want the brief and the note on one session", got)
	}
	if boxHolds(t, box, "told-by-hermes") {
		t.Error("Hermes tells its agent of a shell's end the engine tells it of")
	}
	if !res.Success || res.Text != "after the note" || res.HoldSaid != 1 {
		t.Errorf("the run collects success %v, %q (%q), note %d heard", res.Success, res.Text, res.Error, res.HoldSaid)
	}
}

// HERMES'S OWN WAIT FOR A SHELL ITS AGENT LEFT RUNNING IS OFF IN A HELD RUN, whose
// engine waits and asks instead, and as the person has it in any other.
//
// Mutations, each red: leave it on; switch it off in every run.
func TestHermesWaitsForAShellItselfWhereTheRunIsNotHeld(t *testing.T) {
	t.Parallel()
	const steps = `[{"shells":{"p1":"make watch"},"say":"it runs"}]`
	for name, held := range map[string]bool{"held": true, "not held": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, route := heldHermesBox(t, steps, nil, endRun)
			req := sandbox.RunRequest{Brief: "watch it"}
			if held {
				req.Hold = route.url
			}
			if _, res := runToEnd(t, runner, box, req); !res.Success || res.Text != "it runs" {
				t.Fatalf("the run collects success %v, %q (%q)", res.Success, res.Text, res.Error)
			}
			if waits := boxHolds(t, box, "waited-by-hermes"); waits == held {
				t.Errorf("Hermes waits for the shell itself: %v", waits)
			}
		})
	}
}

// A HERMES RUN THAT LEAVES NOTHING RUNNING ASKS ONCE, for what its agent may have
// chosen of a shell that has ended, and ends on its answer.
//
// Mutation: report no run that left nothing.
func TestAHermesRunThatLeavesNothingAsksOnce(t *testing.T) {
	t.Parallel()
	box, res, reports := heldHermes(t, sandbox.RunRequest{Brief: "go"}, `[{"say":"done"}]`, nil, endRun)
	if len(reports) != 1 || len(reports[0].Work) != 0 || len(reports[0].Untold) != 0 || len(hermesPrompts(t, box)) != 1 || !res.Success || res.Text != "done" {
		t.Errorf("it reported %+v and collects %v, %q (%q)", reports, res.Success, res.Text, res.Error)
	}
}

// A SHELL THAT ENDED BEFORE THE AGENT RESTED IS TOLD OF ONCE, by one side: the
// engine, which is told what ended, where Hermes had not looked yet; Hermes, where
// the turn it had queued for it opens. So is one that ran on at the rest and ended
// in the engine's note's turn.
//
// Mutations, each red: leave out what ended; leave its end to Hermes too; keep it
// as ended after a turn that named it; take a heartbeat's word for its end; say it
// before a queued turn could open; leave the marks of a rest on; tell of one the
// agent polled, or leave that one to Hermes; need a release to keep its polls.
func TestAShellThatEndedBeforeTheRestIsToldOfOnce(t *testing.T) {
	t.Parallel()
	note := func(n int) string {
		return fmt.Sprintf(`{"do":"say","say":"Work you started has finished: p1.","said":%d,"wait_seconds":300}`, n)
	}
	// Each turn after the first awaits its own beat, which takes an answer.
	for name, c := range map[string]struct {
		steps   string
		answers []string
		untold  [][]string
		text    string
	}{
		"Hermes had not looked": {`[{"shells":{"p1":"make test"},"ends":["p1"],"say":"it runs"},{"until":"beat1","say":"it passed"}]`,
			[]string{note(1), holdOn, finished}, [][]string{{"p1"}, nil}, "it passed"},
		"Hermes had its turn queued": {`[{"shells":{"p1":"make test"},"ends":["p1"],"say":"it runs",
			"rest":[{"queued":true,"own":{"message":"[Background process p1 completed]","until":"beat1","say":"it passed"}}]}]`,
			[]string{holdOn, finished}, [][]string{nil}, "it passed"},
		"Hermes had a heartbeat of it queued": {`[{"shells":{"p1":"make test"},"ends":["p1"],"say":"it runs",
			"rest":[{"queued":true,"own":{"message":"[Background process p1 heartbeat #1]","until":"beat1","say":"it goes on"}}]},
			{"until":"beat2","say":"it passed"}]`,
			[]string{holdOn, note(1), holdOn, finished}, [][]string{{"p1"}, nil}, "it passed"},
		"Hermes had word of its watch queued": {`[{"shells":{"p1":"make test"},"ends":["p1"],"say":"it runs",
			"rest":[{"queued":true,"own":{"message":"[IMPORTANT: Watch patterns disabled for process p1 — too many matches]","until":"beat1","say":"it goes on"}}]},
			{"until":"beat2","say":"it passed"}]`,
			[]string{holdOn, note(1), holdOn, finished}, [][]string{{"p1"}, nil}, "it passed"},
		"the agent polled it": {`[{"shells":{"p1":"make test"},"ends":["p1"],"polls":["p1"],"say":"it passed"}]`,
			[]string{finished}, [][]string{nil}, "it passed"},
		"polled on a release that keeps no polls": {`[{"shells":{"p1":"make test"},"ends":["p1"],"keeps_no_polls":true,"say":"it ran"},
			{"until":"beat1","say":"it passed"}]`,
			[]string{note(1), holdOn, finished}, [][]string{{"p1"}, nil}, "it passed"},
		"it ended in the note's turn": {`[{"shells":{"p1":"make test"},"say":"it runs"},{"until":"beat1","ends":["p1"],"say":"noted"},
			{"until":"beat2","say":"it passed"}]`,
			[]string{sayNote, holdOn, note(2), holdOn, finished}, [][]string{nil, {"p1"}, nil}, "it passed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			beats := 0
			box, res, reports := heldHermes(t, sandbox.RunRequest{Brief: "test it"}, c.steps,
				func(mark func(string), _ int, r heldReportBody) {
					if r.Working {
						beats++
						mark(fmt.Sprintf("beat%d", beats))
					}
				}, c.answers...)
			if boxHolds(t, box, "told-by-hermes") {
				t.Error("Hermes tells of the end as well")
			}
			if boxHolds(t, box, "not-awaited") {
				t.Error("the run is at rest with a turn Hermes had queued still to open")
			}
			var untold [][]string
			for _, r := range slices.DeleteFunc(slices.Clone(reports), func(r heldReportBody) bool { return r.Working }) {
				untold = append(untold, r.Untold)
			}
			if !reflect.DeepEqual(untold, c.untold) || !res.Success || res.Text != c.text {
				t.Errorf("at rest it told %q as ended and collects %v, %q (%q), want %q and %q", untold, res.Success, res.Text,
					res.Error, c.untold, c.text)
			}
		})
	}
}

// ONE THAT ENDS WHILE THE AGENT RESTS IS TOLD OF ONCE TOO: by the note its turn
// opens with, or at the next rest where that note said it still ran, or was about
// another. Its end gives no note of its own, and one the agent did not ask to hear
// of, or polled in that turn, is told of by nobody.
//
// Mutations, each red: forget what ended as the turn opens; tell of it though the
// note did, or though it was polled or read; take a note's word that it runs for its
// end, or a read of another's, or one that says it runs; tell of one unasked.
func TestAShellThatEndedInTheRestIsToldOfOnce(t *testing.T) {
	t.Parallel()
	say := func(n int, text string) string {
		return fmt.Sprintf(`{"do":"say","say":%q,"said":%d,"wait_seconds":300}`, text, n)
	}
	ended := func(n int, id string) string {
		return say(n, "Work you started has finished: "+id+". Read the result and go on with it.")
	}
	const (
		one  = "You ended your turn while work you started is still running:\n- p1 (shell): make test"
		both = one + "\n- p2 (shell): make watch"
	)
	// A rest's first step awaits the report it follows, whose answer is given by then.
	for name, c := range map[string]struct {
		steps   string
		answers []string
		untold  [][]string
	}{
		"as the note that asks of it is given": {`[{"shells":{"p1":"make test"},"say":"it runs","rest":[{"when":"report1","ends":["p1"]}]},
			{"until":"beat1","say":"kept open"},{"until":"beat2","say":"it passed"}]`,
			[]string{say(1, one), holdOn, ended(2, "p1"), holdOn, finished}, [][]string{nil, {"p1"}, nil}},
		"with another still running": {`[{"shells":{"p1":"make test","p2":"make watch"},"say":"they run",
			"rest":[{"when":"report1","ends":["p1"]}]},{"until":"beat1","say":"p2 matters"},{"until":"beat2","say":"it passed"}]`,
			[]string{say(1, both), holdOn, ended(2, "p1"), holdOn, finished}, [][]string{nil, {"p1"}, nil}},
		"long before the note of another": {`[{"shells":{"p1":"make test","p2":"make watch"},"say":"they run",
			"rest":[{"when":"report1","ends":["p1"]},{"when":"report2","ends":["p2"]}]},
			{"until":"beat1","say":"p2 is done"},{"until":"beat2","say":"it passed"}]`,
			[]string{holdOn, holdOn, ended(1, "p2"), holdOn, ended(2, "p1"), holdOn, finished},
			[][]string{nil, nil, nil, {"p1"}, nil}},
		"told of by the note": {`[{"shells":{"p1":"make test"},"say":"it runs","rest":[{"when":"report1","ends":["p1"]}]},
			{"until":"beat1","say":"it passed"}]`,
			[]string{holdOn, ended(1, "p1"), holdOn, finished}, [][]string{nil, nil, nil}},
		"and polled in the note's turn": {`[{"shells":{"p1":"make test"},"say":"it runs","rest":[{"when":"report1","ends":["p1"]}]},
			{"until":"beat1","polls":["p1"],"say":"it passed"}]`,
			[]string{say(1, one), holdOn, finished}, [][]string{nil, nil}},
		"and read in the note's turn": {`[{"shells":{"p1":"make test"},"say":"it runs","rest":[{"when":"report1","ends":["p1"]}]},
			{"until":"beat1","calls":[["process_manage",{"action":"wait","session_id":"p1"},"{\"status\": \"exited\", \"exit_code\": 0}"]],"say":"it passed"}]`,
			[]string{say(1, one), holdOn, finished}, [][]string{nil, nil}},
		"and another read in the note's turn": {`[{"shells":{"p1":"make test"},"say":"it runs","rest":[{"when":"report1","ends":["p1"]}]},
			{"until":"beat1","calls":[["process_manage",{"action":"log","session_id":"p0"},"{\"status\": \"exited\", \"exit_code\": 0}"],
			["process_manage",{"action":"wait","session_id":"p1"},"{\"status\": \"timeout\"}"],["process_manage",{"action":"list"},"none"]],"say":"kept open"},
			{"until":"beat2","say":"it passed"}]`,
			[]string{say(1, one), holdOn, ended(2, "p1"), holdOn, finished}, [][]string{nil, {"p1"}, nil}},
		"and killed too late in the note's turn": {`[{"shells":{"p1":"make test"},"say":"it runs","rest":[{"when":"report1","ends":["p1"]}]},
			{"until":"beat1","calls":[["process_manage",{"action":"kill","session_id":"p1"},"{\"status\": \"already_exited\", \"exit_code\": 0}"]],"say":"it passed"}]`,
			[]string{say(1, one), holdOn, finished}, [][]string{nil, nil}},
		"and one of two read in the note's turn": {`[{"shells":{"p1":"make test","p2":"make watch"},"say":"they run",
			"rest":[{"when":"report1","ends":["p1","p2"]}]},
			{"until":"beat1","calls":[["process_manage",{"action":"wait","session_id":"p1"},"{\"status\": \"exited\", \"exit_code\": 0}"]],"say":"p1 is done"},
			{"until":"beat2","say":"it passed"}]`,
			[]string{say(1, both), holdOn, ended(2, "p2"), holdOn, finished}, [][]string{nil, {"p2"}, nil}},
		"unasked": {`[{"shells":{"p1":"make test"},"quiet":["p1"],"say":"it runs","rest":[{"when":"report1","ends":["p1"]}]},
			{"until":"beat1","say":"it passed"}]`,
			[]string{say(1, one), holdOn, finished}, [][]string{nil, nil}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			beats, rests := 0, 0
			box, res, reports := heldHermes(t, sandbox.RunRequest{Brief: "test it"}, c.steps,
				func(mark func(string), _ int, r heldReportBody) {
					if r.Working {
						beats++
						mark(fmt.Sprintf("beat%d", beats))
						return
					}
					rests++
					mark(fmt.Sprintf("report%d", rests))
				}, c.answers...)
			if boxHolds(t, box, "told-by-hermes") {
				t.Error("Hermes tells of the end as well")
			}
			var untold [][]string
			for _, r := range slices.DeleteFunc(slices.Clone(reports), func(r heldReportBody) bool { return r.Working }) {
				untold = append(untold, r.Untold)
			}
			if !reflect.DeepEqual(untold, c.untold) || !res.Success || res.Text != "it passed" {
				t.Errorf("at rest it told %q as ended and collects %v, %q (%q), want %q", untold, res.Success, res.Text,
					res.Error, c.untold)
			}
		})
	}
}

// A TURN HERMES OPENS OF ITS OWN IS ON THE RUN'S RECORD AS ONE OF THE RUN'S,
// which no client streamed: what opened it, each call once, a server's tool
// among them, and its answer, the run's newest. It is Hermes's own though its
// message holds the run's brief, since no prompt was open, and the run reports
// its agent at work meanwhile.
//
// Mutations, each red: leave a prompt open once taken; leave its calls out; keep
// the answer before it; report it as rest.
func TestATurnOfHermessOwnIsOnTheRunsRecord(t *testing.T) {
	t.Parallel()
	_, res, reports := heldHermes(t, sandbox.RunRequest{Brief: "fan out"},
		`[{"shells":{"p1":"make watch"},"say":"it runs","rest":[{"when":"go","own":{"message":"[proc_9 completed] fan out",
		"calls":[["terminal",{"command":"cat report"},"{\"output\": \"all green\", \"exit_code\": 0}"],
		["mcp__crewlet__post",{"text":"ship it"},"posted"]],"until":"go2","say":"the tests passed"}}]}]`,
		func(mark func(string), n int, r heldReportBody) {
			if n == 1 {
				mark("go")
			}
			if r.Working {
				mark("go2")
			}
		}, holdOn, holdOn, endRun)
	if len(reports) != 3 || !reports[1].Working || reports[2].Working {
		t.Errorf("it reported %+v; want rest, the turn at work, rest", reports)
	}
	if !res.Success || res.Text != "the tests passed" {
		t.Errorf("the run collects success %v, %q (%q)", res.Success, res.Text, res.Error)
	}
	shown := res.Transcript
	for _, once := range []string{"Hermes opened this turn itself", "cat report", "ship it", "the tests passed"} {
		if n := strings.Count(shown, once); n != 1 {
			t.Errorf("the record holds %q %d times, want once:\n%s", once, n, shown)
		}
	}
}

// WHAT HERMES TELLS NOBODY OF A TURN COSTS A HELD RUN NOTHING: it empties its
// hooks while it loads its plugins again, and fires into nothing meanwhile. A turn
// the script gave, the brief's or a note's, is over once its client has left, so
// the run asks of what it left, and is not held for good for an agent at work; a
// turn Hermes opens of its own next is on the record; and a note's turn whose
// start was lost starts with its first request, so a command that ended in it is
// told of.
//
// Mutations, each red: have the script say nothing as the brief's client leaves, or
// as a note's does; look for that word never; take it for a prompt's file; take the
// next turn for the one before; start no turn with a request.
func TestATurnHermesToldNobodyOfIsStillTheRuns(t *testing.T) {
	t.Parallel()
	const ends = `"unheard":["post_llm_call","on_session_end"]`
	watch := []sandbox.HeldWork{{ID: "p1", Kind: sandbox.WorkShell, Name: "make watch"}}
	for name, c := range map[string]struct {
		steps string
		text  string
		last  heldReportBody
	}{
		"the end of the brief's": {`[{"shells":{"p1":"make watch"},"say":"it runs",` + ends + `}]`, "it runs",
			heldReportBody{Work: watch}},
		"the end of a note's": {`[{"shells":{"p1":"make watch"},"say":"it runs"},{"say":"after the note",` + ends + `}]`,
			"after the note", heldReportBody{Work: watch, Said: 1}},
		"the start of a note's": {`[{"shells":{"p1":"make watch"},"say":"it runs"},
			{"shells":{"p2":"make test"},"listed":["p2"],"ends":["p2"],"say":"after the note","unheard":["pre_llm_call"]}]`,
			"after the note", heldReportBody{Work: watch, Said: 1, Untold: []string{"p2"}}},
		"the end of one, with Hermes's own next": {`[{"shells":{"p1":"make watch","p2":"make test"},"ends":["p2"],"say":"it runs",` + ends + `,
			"next":{"message":"[Background process p2 completed]","until":"at work","say":"it passed"}}]`,
			"it passed", heldReportBody{Work: watch}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			notes := strings.Contains(c.text, "note")
			runner, box, route := heldHermesBox(t, c.steps, func(mark func(string), _ int, r heldReportBody) {
				if r.Working {
					mark("at work")
				}
			})
			route.judge = func(r heldReportBody) string {
				switch {
				case r.Working:
					return holdOn
				case notes && r.Said == 0:
					return sayNote
				}
				return endRun
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
			reports := route.all()
			if last := reports[len(reports)-1]; !reflect.DeepEqual(last, c.last) || !res.Success || res.Text != c.text {
				t.Errorf("the run's last report is %+v and it collects %v, %q (%q), want %+v and %q; its log:\n%s", last,
					res.Success, res.Text, res.Error, c.last, c.text, boxFile(t, box, executor.PathsFor(box).Err()))
			}
		})
	}
}

// A TURN OF HERMES'S OWN IS READ AS EVERY LINE OF THE STREAM IS: a credential a
// command of it printed is blanked in the record, and a long answer is cut.
//
// Mutations, each red: add the plugin's lines to the record past the stream's
// reader; write them uncut.
func TestATurnOfHermessOwnIsBlankedAndCutAsTheStreamIs(t *testing.T) {
	t.Parallel()
	secret := "sk-ant-api03-" + strings.Repeat("Q7", 20)
	box, res, _ := heldHermes(t, sandbox.RunRequest{Brief: "fan out"},
		`[{"shells":{"p1":"make watch"},"say":"it runs","rest":[{"when":"go","own":{"message":"[proc_9 completed] key `+secret+`",
		"calls":[["terminal",{"command":"env"},"KEY=`+secret+` `+strings.Repeat("long ", 4000)+`"]],"until":"go2","say":"read with `+secret+`"}}]}]`,
		func(mark func(string), n int, r heldReportBody) {
			if n == 1 {
				mark("go")
			}
			if r.Working {
				mark("go2")
			}
		}, holdOn, holdOn, endRun)
	if !strings.Contains(res.Transcript, "read with") || strings.Contains(res.Transcript, secret) ||
		strings.Count(res.Transcript, "long ") > 1001 {
		t.Errorf("the record holds the credential %v and %d of 4000 words, want none and at most 1001:\n%.2000s",
			strings.Contains(res.Transcript, secret), strings.Count(res.Transcript, "long "), res.Transcript)
	}
	if n := strings.Count(boxFile(t, box, executor.PathsFor(box).Result()), "long "); n == 0 || n > 1001 {
		t.Errorf("the run's stream holds %d of 4000 words, want at most 1001, as the client cuts a turn's", n)
	}
}

// A TURN OF HERMES'S OWN STANDS WHERE IT OPENED, before a note's turn that waited
// for it, though the note's client had started by then; the note's answer is
// then the newest, and the run's.
//
// Mutation: add its lines once the note's client is over.
func TestATurnOfHermessOwnStandsWhereItOpened(t *testing.T) {
	t.Parallel()
	_, res, _ := heldHermes(t, sandbox.RunRequest{Brief: "fan out"},
		`[{"shells":{"p1":"make watch"},"say":"it runs","rest":[{"when":"go","own":{"message":"[proc_9 completed]","say":"the tests passed"}}]},
		{"say":"after the note"}]`,
		func(mark func(string), _ int, r heldReportBody) {
			if r.Working { // the beat of the note's client
				mark("go")
			}
		}, sayNote, holdOn, endRun)
	first, own, note := strings.Index(res.Transcript, "it runs"), strings.Index(res.Transcript, "the tests passed"),
		strings.Index(res.Transcript, "after the note")
	if first < 0 || own < first || note < own || res.Text != "after the note" || res.HoldSaid != 1 {
		t.Errorf("the run collects %q (%q), note %d heard, its record:\n%s", res.Text, res.Error, res.HoldSaid, res.Transcript)
	}
}

// A TURN OF HERMES'S OWN THAT ENDS WITH NO ANSWER ENDS: Hermes says so of one cut
// short, and nothing at all of one it gives up (its request refused, its answers cut
// at the length limit), so the gateway is asked. The run's agent is at rest again,
// not at work for good, and the answer before that turn stands.
//
// Mutations, each red: hear the end from post_llm_call alone; ask the gateway
// nothing; let a state that could not be written once end the looks.
func TestATurnOfHermessOwnWithNoAnswerEnds(t *testing.T) {
	t.Parallel()
	for name, own := range map[string]string{"cut": `"cut":true`, "unsaid": `"unsaid":true`,
		"unsaid, its state unwritten once": `"unsaid":true,"unwritten":true`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, res, reports := heldHermes(t, sandbox.RunRequest{Brief: "fan out"},
				`[{"shells":{"p1":"make watch"},"say":"it runs","rest":[{"when":"go","own":{"message":"[heartbeat]","until":"go2",`+own+`}}]}]`,
				func(mark func(string), n int, r heldReportBody) {
					if n == 1 {
						mark("go")
					}
					if r.Working {
						mark("go2")
					}
				}, holdOn, holdOn, endRun)
			if len(reports) != 3 || !reports[1].Working || reports[2].Working {
				t.Errorf("it reported %+v; want rest, the turn at work, rest", reports)
			}
			if !res.Success || res.Text != "it runs" || !strings.Contains(res.Transcript, "ended with no answer") {
				t.Errorf("the run collects success %v, %q (%q):\n%s", res.Success, res.Text, res.Error, res.Transcript)
			}
		})
	}
}

// A TURN OF HERMES'S OWN THAT IS SILENT AND AT WORK GOES ON, however often the
// gateway is asked meanwhile, as one running a long command is: its answer is the run's.
//
// Also where an earlier turn's outcome is unknown, for which the gateway calls the
// session not running, whatever its queue has started.
//
// Mutations, each red: end it on its silence alone; end it whatever the gateway
// says; go by its "running" alone.
func TestASilentTurnOfHermessOwnGoesOn(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]string{"alone": "", "after one of unknown outcome": "one-unknown"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, res, reports := heldHermes(t, sandbox.RunRequest{Brief: "fan out"},
				`[{"shells":{"p1":"make watch"},"say":"it runs","rest":[{"when":"go",
				"own":{"message":"[heartbeat]","until":"asked-thrice","say":"done at last"}}]}]`,
				func(mark func(string), n int, _ heldReportBody) {
					if n == 1 {
						if before != "" {
							mark(before)
						}
						mark("go")
					}
				}, holdOn, holdOn, endRun)
			if len(reports) != 3 || !reports[1].Working || reports[2].Working {
				t.Errorf("it reported %+v; want rest, the turn at work, rest", reports)
			}
			if !res.Success || res.Text != "done at last" || strings.Contains(res.Transcript, "ended with no answer") {
				t.Errorf("the run collects success %v, %q (%q):\n%s", res.Success, res.Text, res.Error, res.Transcript)
			}
		})
	}
}

// A TURN OF HERMES'S OWN THAT FAILED UNSAID IS OVER AS THE NEXT TURN OPENS,
// before the gateway was ever asked: its end stands ahead of the note's turn.
//
// Mutation: open the note's turn over it without its end.
func TestATurnOfHermessOwnThatFailedEndsAsTheNextOpens(t *testing.T) {
	t.Parallel()
	runner, box, route := heldHermesBox(t,
		`[{"shells":{"p1":"make watch"},"say":"it runs","rest":[{"when":"go","own":{"message":"[heartbeat]","unsaid":true}}]},
		{"say":"after the note"}]`,
		func(mark func(string), _ int, r heldReportBody) {
			if r.Working {
				mark("go")
			}
		}, sayNote, holdOn, endRun)
	plantFile(t, filepath.Join(box.Home(), "asked-late"), "")
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	silent, note := strings.Index(res.Transcript, "ended with no answer"), strings.Index(res.Transcript, "after the note")
	if silent < 0 || note < silent || res.Text != "after the note" || res.HoldSaid != 1 {
		t.Errorf("the run collects %q (%q), note %d heard, its record:\n%s", res.Text, res.Error, res.HoldSaid, res.Transcript)
	}
}

// A NOTE'S TURN IS OVER AS ITS CLIENT EXITS, though a process the client left
// holds its output open: the run has the turn's answer and ends without it.
//
// Mutation: wait for that output to close.
func TestWhatANotesClientLeavesHoldsNoHermesRun(t *testing.T) {
	t.Parallel()
	runner, box, route := heldHermesBox(t, `[{"shells":{"p1":"make watch"},"say":"it runs"},{"say":"after the note"}]`, nil,
		sayNote, endRun)
	plantFile(t, filepath.Join(box.Home(), "leaves-one"), "")
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	outwaited := boxHolds(t, box, "outwaited")
	plantFile(t, filepath.Join(box.Home(), "run-over"), "")
	if outwaited || !res.Success || res.Text != "after the note" || res.HoldSaid != 1 {
		t.Errorf("the run ended %v with %q (%q), note %d heard, having waited the process out: %v",
			res.Success, res.Text, res.Error, res.HoldSaid, outwaited)
	}
}

// A HELD HERMES RUN ENDED ON REQUEST LOST NO WORK: its script stops the gateway
// itself, so the ask that then finds it gone fails nothing, and the run keeps
// its newest answer, a turn of Hermes's own having come meanwhile, which the
// stream had while the run was held. The gateway's lock goes before the gateway
// here, so that the ask is over before the script itself is told to end.
//
// Mutations, each red: stop the gateway without the mark that says so; add such
// a turn only as the hold ends.
func TestAHeldHermesRunEndedOnRequestSaysNoWorkWasLost(t *testing.T) {
	t.Parallel()
	runner, box, route := heldHermesBox(t, `[{"shells":{"p1":"make watch"},"say":"it runs","rest":[{"when":"go",
		"own":{"message":"[heartbeat]","say":"still running"}}]}]`, func(mark func(string), _ int, _ heldReportBody) { mark("go") }, holdOn)
	plantFile(t, filepath.Join(box.Home(), "goes-slowly"), "")
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, executor.PathsFor(box).HermesOwnAdded(), "the turn to be in the stream while the run is held")
	askEnd(t, runner, box, handle)
	awaitOver(t, runner, box, handle, time.Minute, "the end was asked")
	res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if strings.Contains(res.Error+res.Transcript, "work was lost") || res.Text != "still running" {
		t.Errorf("the ended run collects %q (%q):\n%s", res.Text, res.Error, res.Transcript)
	}
}

// A HERMES THAT KEEPS NO REGISTRY, NO MARK OR ITS OWN WAIT ELSEWHERE SAYS WHAT THE
// RUN GOES WITHOUT: with no registry nothing is known to be left, so it asks of
// nothing; without either of the others it asks as ever, its agent perhaps told
// twice, or the ask late.
//
// Mutation: leave any unsaid.
func TestAHermesWithoutItsRegistrySaysWhatTheRunGoesWithout(t *testing.T) {
	t.Parallel()
	for lacks, c := range map[string]struct {
		said string
		left int
	}{
		"no-registry": {"this Hermes Agent has no registry of background commands", 0},
		"no-mark":     {"tells its agent of a command's end itself", 1},
		"no-wait":     {"may wait for its background commands itself", 1},
	} {
		t.Run(lacks, func(t *testing.T) {
			t.Parallel()
			runner, box, route := heldHermesBox(t, `[{"shells":{"p1":"make watch"},"say":"it runs"}]`, nil, endRun)
			plantFile(t, filepath.Join(box.Home(), lacks), "")
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Hold: route.url})
			errs := boxFile(t, box, executor.PathsFor(box).Err())
			asks := route.all()
			if !res.Success || len(asks) != 1 || len(asks[0].Work) != c.left || strings.Count(errs, c.said) != 1 {
				t.Errorf("the run ended %v (%q) with the asks %+v, want one of %d and its log to say once %q:\n%s",
					res.Success, res.Error, asks, c.left, c.said, errs)
			}
		})
	}
}

// AN END THAT MEETS A TURN OF HERMES'S OWN KEEPS THE ANSWER BEFORE IT, and what
// the turn had done by then: the engine's word and the turn's start can cross.
// The word waits until the turn's call is answered, or the gateway, which goes at
// once here, could go before it was made.
//
// Mutation: add its lines only before a note's turn.
func TestAnEndThatMeetsATurnOfHermessOwnKeepsTheAnswerBeforeIt(t *testing.T) {
	t.Parallel()
	runner, box, route := heldHermesBox(t,
		`[{"shells":{"p1":"make watch"},"say":"it runs","rest":[{"when":"go","own":{"message":"[heartbeat]",
		"calls":[`+hermesOwnCall("cat report", "")+`],"until":"never","say":"unsaid"}}]}]`, nil, holdOn, endRun)
	answered := make(chan bool, 1)
	route.seen = func(n int, _ heldReportBody) {
		if n == 1 {
			plantFile(t, filepath.Join(box.Home(), "go"), "")
			return
		}
		select {
		case answered <- ownCallAnswered(executor.PathsFor(box).HermesOwn()):
		default: // asked again, the first answer lost
		}
	}
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	if len(answered) == 0 || !<-answered {
		t.Fatalf("STAGING: the engine's word was not held until the turn's call was answered; the run's log:\n%s",
			boxFile(t, box, executor.PathsFor(box).Err()))
	}
	if shown := res.Transcript; !res.Success || res.Text != "it runs" ||
		!strings.Contains(shown, "cat report") || strings.Contains(shown, "unsaid") {
		t.Errorf("the run collects success %v, %q (%q), its record:\n%s", res.Success, res.Text, res.Error, shown)
	}
}

// hermesOwnCall is one call of a step's turn, answered once the file when is
// there ("" at once).
func hermesOwnCall(command, when string) string {
	call := fmt.Sprintf(`["terminal",{"command":%q},"{\"output\": \"\", \"exit_code\": 0}"`, command)
	if when != "" {
		call += fmt.Sprintf(",%q", when)
	}
	return call + "]"
}

// ownCallAnswered waits until own, what the plugin wrote of Hermes's own turns,
// holds a call's answer; false where that never came.
func ownCallAnswered(own string) bool {
	deadline := time.Now().Add(time.Minute)
	for !strings.Contains(boxFileIfAny(own), `"type":"tool_result"`) {
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline, which only ends a hang
			return false
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
	return true
}

// WHAT A TURN OF HERMES'S OWN DOES UNTIL THE GATEWAY IS GONE IS IN THE RUN'S
// RECORD, wherever in it the engine's end came: the gateway goes on with it, or cuts
// it and says what it cut, for seconds after the script tells it to go.
//
// Mutations: add its lines, or its waits, for the last time before the gateway is
// told, and every row, or the last, goes red.
func TestWhatHermessOwnTurnDoesAsTheRunEndsIsInItsRecord(t *testing.T) {
	t.Parallel()
	const told = "told-to-go"
	early, late := hermesOwnCall("cat early", ""), hermesOwnCall("cat late", told)
	for name, c := range map[string]struct {
		when, turn string
		answers    []string
		record     []string
		text       string
	}{
		"before its note": {told, `"calls":[` + late + `]`, []string{endRun},
			[]string{"[heartbeat]", "cat late", "[ok 1]", "ended with no answer"}, "it runs"},
		"before its call": {"go", `"calls":[` + late + `]`, []string{holdOn, endRun},
			[]string{"[heartbeat]", "cat late", "[ok 1]", "ended with no answer"}, "it runs"},
		"between two calls": {"go", `"calls":[` + early + `,` + late + `]`, []string{holdOn, endRun},
			[]string{"[heartbeat]", "cat early", "[ok 1]", "cat late", "[ok 2]", "ended with no answer"}, "it runs"},
		"after its call": {"go", `"calls":[` + early + `],"until":"` + told + `","say":"done at last"`, []string{holdOn, endRun},
			[]string{"[heartbeat]", "cat early", "[ok 1]", "done at last"}, "done at last"},
		"as it waits for its model": {told, `"offline":["api.example.com",443],"calls":[` + late + `]`, []string{endRun},
			[]string{"api.example.com:443 takes connections again", "[heartbeat]", "cat late", "[ok 1]"}, "it runs"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, route := heldHermesBox(t, `[{"shells":{"p1":"make watch"},"say":"it runs","rest":[{"when":"`+c.when+
				`","own":{"message":"[heartbeat]",`+c.turn+`}}]}]`,
				func(mark func(string), _ int, _ heldReportBody) { mark("go") }, c.answers...)
			plantFile(t, filepath.Join(box.Home(), "ends-its-turn"), "")
			plantFile(t, filepath.Join(box.Home(), "network"), "")
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
			rest, whole := res.Transcript, true
			for _, words := range c.record {
				_, after, found := strings.Cut(rest, words)
				rest, whole = after, whole && found
			}
			if !whole || !res.Success || res.Text != c.text {
				t.Errorf("the run collects success %v, %q (%q), want %q and in its record, in order, %q:\n%s",
					res.Success, res.Text, res.Error, c.text, c.record, res.Transcript)
			}
		})
	}
}

// WHAT A NOTE'S TURN THAT FAILED COSTS THE RUN is the note alone, its answer
// before it kept and marked, unless the gateway went with work the note was
// said over, which is that work lost; and a turn Hermes's own step limit stopped
// ends the run on its cap.
//
// Mutations, each red: fail the run on any failed turn; keep the answer where
// the gateway went with a shell; take the loss where nothing ran; read a capped
// turn as a failed one.
func TestWhatAFailedNoteTurnCostsAHermesRun(t *testing.T) {
	t.Parallel()
	const left, none = `{"shells":{"p1":"make watch"},"say":"it runs"}`,
		`{"shells":{"p1":"make watch"},"say":"it runs","rest":[{"when":"go","ends":["p1"]}]}`
	capped := `{"rounds":[[],[],[]],"code":1,"say":"I stopped: the maximum tool-iteration limit was reached before a final answer"}`
	for name, c := range map[string]struct {
		steps, text, err string
		capped           bool
	}{
		"the turn failed":             {left + `,{"code":1,"say":""}`, "it runs", "", false},
		"the gateway went with work":  {left + `,{"dies":true}`, "", "that work was lost", false},
		"the gateway went with none":  {none + `,{"dies":true}`, "it runs", "", false},
		"the turn met its step limit": {left + `,` + capped, "", "round cap", true},
		"the gateway went at rest":    {`{"shells":{"p1":"make watch"},"say":"it runs","rest":[{"when":"go","dies":true}]}`, "", "that work was lost", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first := sayNote
			if strings.Contains(name, "at rest") {
				first = holdOn
			}
			answers := []string{first, endRun}
			if strings.Contains(name, "with none") {
				answers = []string{holdOn, `{"do":"say","say":"HOLDNOTE 1: it ended","said":1}`, finished}
			}
			req := sandbox.RunRequest{Brief: "fan out"}
			if c.capped {
				req.Limits.MaxTurns = 3
			}
			_, res, _ := heldHermes(t, req, "["+c.steps+"]", func(mark func(string), n int, _ heldReportBody) {
				if n == 1 {
					mark("go")
				}
			}, answers...)
			if res.Success != (c.err == "") || !strings.Contains(res.Error, c.err) || res.StoppedAtCap != c.capped ||
				c.text != "" && (!strings.HasPrefix(res.Text, c.text) || !strings.Contains(res.Text, "engine's note failed")) {
				t.Errorf("the run collects success %v, %q, error %q, at its cap %v", res.Success, res.Text, res.Error, res.StoppedAtCap)
			}
		})
	}
}

// A CAPPED HELD HERMES RUN REPORTS WHAT ITS CAP LEAVES, over all its turns, and
// whatever Hermes tells nobody of a request ([TestATurnHermesToldNobodyOfIsStillTheRuns]
// says when): counted by the answers heard, the run would be told of a step it has
// not, and its last answer taken by a turn it had no room for. One refused is none
// of them, as in the run's own count.
//
// Mutations, each red: say no steps; count the newest turn's alone, the answers
// heard, or none of a turn's last request once the agent rests; count one refused.
func TestACappedHeldHermesRunReportsWhatItsCapLeaves(t *testing.T) {
	t.Parallel()
	for name, rounds := range map[string]string{
		"all heard":                       `[],[],[]`,
		"an answer unheard":               `[],["post_api_request"],[]`,
		"a request unheard whole":         `[],["pre_api_request","post_api_request"],[]`,
		"the last answer before it rests": `[],[],["post_api_request"]`,
		"one refused as well":             `[],[],[],["refused"]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := sandbox.RunRequest{Brief: "fan out"}
			req.Limits.MaxTurns = 9
			_, _, reports := heldHermes(t, req, `[{"rounds":[`+rounds+`],"shells":{"p1":"make watch"},"say":"it runs"},`+
				`{"rounds":[[],[]],"say":"noted"}]`, nil, sayNote, endRun)
			var left []int
			for _, r := range atRest(reports) {
				if r.StepsLeft != nil {
					left = append(left, *r.StepsLeft)
				}
			}
			if !slices.Equal(left, []int{6, 4}) {
				t.Errorf("it said %v steps left, want 6 and then 4", left)
			}
		})
	}
}

// HERMES'S WORK IS OF THE TURN THAT STARTED IT: what the brief's turn left is told as
// older than what a later one started, in one report, a turn of Hermes's own among
// them, and two commands of one turn as old as each other. The turn's opening dates
// them, before each began, and not the look that found them, as its turn ended.
//
// Mutations: date by the newest turn; date each command by when it is first seen.
func TestAHeldHermesRunSaysWhichTurnStartedItsWork(t *testing.T) {
	t.Parallel()
	steps := `[{"shells":{"p1":"make watch","p2":"make test"},"say":"both run",
		"rest":[{"when":"go","own":{"message":"something of its own","shells":{"p3":"make soak"},"say":"noted"}}]},
		{"shells":{"p4":"make bench"},"say":"after the note"}]`
	runner, box, route := heldHermesBox(t, steps, func(mark func(string), n int, _ heldReportBody) {
		if n == 1 {
			mark("go")
		}
	}, holdOn, sayNote, endRun)
	answered := 0
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	route.mu.Lock()
	defer route.mu.Unlock()
	for _, ages := range route.ages {
		if len(ages) != 4 {
			continue
		}
		answered++
		if ages["p1"] != ages["p2"] || ages["p1"] <= ages["p3"] || ages["p3"] <= ages["p4"] {
			t.Errorf("a report's turns are %v ms old, want p1's and p2's one, p3's younger and p4's younger still", ages)
		}
	}
	if answered == 0 {
		t.Errorf("no report dates all four commands (%v; success %v):\n%s", route.ages, res.Success, boxFile(t, box, executor.PathsFor(box).Err()))
	}
	var began map[string]int64
	var state struct {
		Work []struct {
			ID     string `json:"id"`
			Opened int64  `json:"turn_opened_ms"`
		} `json:"work"`
	}
	for path, into := range map[string]any{box.Home() + "/began": &began, executor.PathsFor(box).HermesHeld(): &state} {
		if err := json.Unmarshal([]byte(boxFile(t, box, path)), into); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	if len(state.Work) != 4 {
		t.Errorf("the plugin says %+v runs, want all four", state.Work)
	}
	for _, w := range state.Work {
		if w.Opened == 0 || w.Opened >= began[w.ID] {
			t.Errorf("%s is of a turn opened at %d, want before it began at %d", w.ID, w.Opened, began[w.ID])
		}
	}
}
