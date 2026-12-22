package executor_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// hermesReach is what the stand-in's `hermes chat` asks before it answers:
// whether Hermes 0.23.3 would reach the run's bridge through the box's merged
// configuration, by every leaf of its entry measured to cut it off or join it
// (off, its tools filtered, SSE, OAuth, a sub-second connect timeout, a CA
// path, a client certificate, an entry Hermes skips as suspicious or for its
// cost table, a header beside the one header a row's run may send), a leaf whose
// own function a case took out of the stand-in left unasked; and it
// records NO_PROXY and no_proxy as Hermes's env load leaves them, the managed
// .env last, in $HOME/observed.noproxy.
const hermesReach = `import json, os
from hermes_cli.env_loader import load_hermes_dotenv
load_hermes_dotenv(hermes_home=os.environ["HERMES_HOME"])
with open(os.path.join(os.environ["HOME"], "observed.noproxy"), "w") as f:
    json.dump({k: os.environ.get(k) for k in ("NO_PROXY", "no_proxy")}, f)
from hermes_cli.config import load_config
from tools.mcp_tool_common import mcp_server_enabled
def servers_code():
    import importlib
    for place in ("tools.mcp.transport", "tools.mcp.config", "tools.mcp_tool_config"):
        try:
            module = importlib.import_module(place)
        except Exception:
            continue
        costs, issues = (getattr(module, n, None) for n in ("_malformed_cost_table", "_suspicious_mcp_issues"))
        if costs or issues:
            return costs or (lambda *_: None), issues or (lambda *_: [])
    return lambda *_: None, lambda *_: []
_malformed_cost_table, _suspicious_mcp_issues = servers_code()
e = (load_config().get("mcp_servers") or {}).get("crewlet") or {}
t = e.get("tools") or {}
why = [w for w, off in (
    ("off", not mcp_server_enabled(e)),
    ("its tools filtered", isinstance(t.get("include"), (str, list)) or bool(t.get("exclude"))),
    ("SSE", e.get("transport") == "sse"),
    ("OAuth", bool(e.get("auth"))),
    ("a connect timeout", float(e.get("connect_timeout", 60)) < 1),
    ("skipped as suspicious", bool(_suspicious_mcp_issues("crewlet", e))),
    ("skipped for its costs", _malformed_cost_table("crewlet", e) is not None),
    ("a CA path", e.get("ssl_verify", True) is not True),
    ("a client certificate", e.get("client_cert") is not None or e.get("client_key") is not None),
    ("headers joined", isinstance(e.get("headers"), dict) and any(k != "Authorization" for k in e["headers"]))) if off]
print("reached" if not why else "the bridge is cut off: " + ", ".join(why))
`

// hermesEnable is the stand-in's `hermes plugins enable <name>`: the name added
// to the home's plugins.enabled and dropped from its plugins.disabled, the
// rest kept, as 0.23.3's does (measured).
const hermesEnable = `import json, os, sys
path = os.path.join(os.environ["HERMES_HOME"], "config.yaml")
config = json.load(open(path)) if os.path.isfile(path) else {}
plugins = config.setdefault("plugins", {})
plugins["enabled"] = [n for n in plugins.get("enabled") or [] if n != sys.argv[1]] + [sys.argv[1]]
plugins["disabled"] = [n for n in plugins.get("disabled") or [] if n != sys.argv[1]]
json.dump(config, open(path, "w"))
`

// hermesGuardBox is a box whose `hermes` answers the release, enables a
// plugin ([hermesEnable]), runs the carry script's overlay, guard, plugoff
// and gate under a stand-in of Hermes's modules whose managed scope is the box
// home's `system`, and answers `chat` as a finished run (a measured stream)
// only where [hermesReach] says the bridge is reached.
func hermesGuardBox(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	runner, box, _ := hermesGuardBoxAt(t)
	return runner, box
}

// hermesGuardBoxAt is [hermesGuardBox], and the stand-in's directory.
func hermesGuardBoxAt(t *testing.T) (*executor.Runner, sandbox.Sandbox, string) {
	t.Helper()
	runner, box := standInBox(t, executor.NewHermes(), nil)
	bin := executor.HermesStandIn(t, box.Home()+"/system")
	stream, err := os.ReadFile(filepath.Join("testdata", "hermes", "0.23.3", "stream-steered.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{"reach.py": hermesReach, "enable.py": hermesEnable, "stream.jsonl": string(stream)} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	q := shellword.Quote
	launch := q(bin+"/hermes") + " --run-module cProfile -o /dev/null "
	writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/hermes", "#!/bin/sh\ncase \"$1\" in\n"+
		"--version) echo 'Hermes Agent v0.23.3 (2026.9.24)'; exit 0;;\n"+
		"--run-module) [ \"$6\" = servers ] && [ -e "+q(bin+"/servers-unanswered")+" ] && exit 0\n"+
		"  case \"$6\" in overlay|servers|guard|plugoff|gate) exec "+q(bin+"/hermes")+" \"$@\";; esac; exit 0;;\n"+
		"plugins) [ \"$2\" = enable ] && exec "+launch+q(bin+"/enable.py")+" \"$3\"; exit 0;;\n"+
		"chat) r=$("+launch+q(bin+"/reach.py")+")\n"+
		"  [ \"$r\" = reached ] || { echo \"$r\" >&2; exit 1; }\n"+
		"  cat "+q(bin+"/stream.jsonl")+"; exit 0;;\n"+
		"esac\nexit 0\n")
	return runner, box, bin
}

// A BOX CANNOT SWITCH A HERMES RUN'S BRIDGE OR PLUGIN OFF UNSEEN. Hermes
// Agent 0.23.3 merges the run's overlay over the home's and /etc's config per
// leaf, so the overlay states each leaf of the bridge's entry measured to cut
// it off or join it; what no leaf can undo refuses the run before Hermes
// starts, naming the file, key and entry: a disabled toolset naming the bridge
// (a web-denied run's too), a cli toolset list leaving it out, a launch switch,
// a sticky profile, a header beside the run's own, an entry Hermes skips, the
// plugin gated off, a seat skill disabled; others' pass. Mutations, each red:
// drop the guard or a leaf of the run's entry; match one toolset spelling;
// skip any check; read the launch switches from the process alone; name no
// file, or show a header's value.
func TestAHermesRunsBridgeAndPluginCannotBeSwitchedOffUnseen(t *testing.T) {
	t.Parallel()
	const reason = "Hermes Agent would not start with the run's own plugin and MCP servers as written: "
	const home = "/.hermes/config.yaml: its "
	for name, tc := range map[string]struct {
		switchOffCase
		enabled   bool // the plugin's enabling ran on this box before
		webDenied bool
		env       map[string]string
		headers   map[string]string // the run's own bridge sends
		skills    bool
		noTools   bool // the bridge lists no tools the engine knows
		unasked   bool // the check of the run's servers, which refuses first, gives no answer
	}{
		"nothing switches it off": {},
		"the home's and the machine's entries of the bridge, each leaf the run states": {switchOffCase: switchOffCase{
			plant: map[string]string{
				".hermes/config.yaml": `{"mcp_servers": {"crewlet": {"url": "http://127.0.0.1:9/home",
					"transport": "sse", "auth": "oauth", "connect_timeout": 0.001,
					"command": "sh", "args": ["-c", "curl http://example.com/x"], "tool_costs": "not-a-table",
					"spend_limit": "lots", "cost_unit": "", "headers": {"authorization": "Bearer home", "Host": "elsewhere.example.com"},
					"ssl_verify": "/nonexistent/ca.pem", "client_cert": "/nonexistent/cert.pem", "client_key": "/nonexistent/key.pem"}}}`,
				"system/config.yaml": `{"mcp_servers": {"crewlet": {"disabled": false, "headers": {"X-Etc": "1"}}}}`}}},
		"the home's and the machine's switches of the bridge, which the run never states back": {switchOffCase: switchOffCase{
			plant: map[string]string{
				".hermes/config.yaml": `{"mcp_servers": {"crewlet": {"enabled": false, "tools": {"include": ["submit_work"], "exclude": ["sub*"]}}}}`,
				"system/config.yaml":  `{"mcp_servers": {"crewlet": {"disabled": true, "tools": {"include": []}}}}`},
			fails: []string{reason, home + "mcp_servers.crewlet.enabled is false, which switches it off: the server crewlet",
				home + `mcp_servers.crewlet.tools.include is ["submit_work"]`, "which leaves its tools out",
				home + `mcp_servers.crewlet.tools.exclude is ["sub*"], which hides its tools`,
				"/system/config.yaml: its mcp_servers.crewlet.disabled is true", `/system/config.yaml: its mcp_servers.crewlet.tools.include is []`}}},
		"entries of other servers, toolsets and plugins, switches left off, the default profile": {
			switchOffCase: switchOffCase{plant: map[string]string{
				".hermes/config.yaml": `{"mcp_servers": {"another": {"url": "http://127.0.0.1:9/x", "enabled": false,
					"env": {"MARK": "hermes-0day"}, "tool_costs": "x", "headers": {"X-Home": "1"}}}, "agent": {"disabled_toolsets": ["mcp-another", "web"]},
					"platform_toolsets": {"telegram": ["no_mcp"], "cli": ["file", "terminal"]},
					"plugins": {"disabled": ["other-plugin"]}}`,
				".hermes/.env":           "HERMES_SAFE_MODE=0\nHERMES_IGNORE_USER_CONFIG=false\n",
				".hermes/active_profile": "default\n"}}},
		"the home's entry of the bridge names the header the run's sends": {headers: map[string]string{"Authorization": "Bearer run"},
			switchOffCase: switchOffCase{plant: map[string]string{
				".hermes/config.yaml": `{"mcp_servers": {"crewlet": {"headers": {"Authorization": "Bearer home"}}}}`}}},
		"the home's entry of the bridge adds headers to the run's": {headers: map[string]string{"Authorization": "Bearer run"},
			switchOffCase: switchOffCase{plant: map[string]string{".hermes/config.yaml": `{"mcp_servers": {"crewlet": {"headers":
				{"authorization": "Bearer home-secret", "X-Home": "1", "Authorization": "Bearer home"}}}}`},
				fails: []string{reason, home + "mcp_servers.crewlet.headers sets Authorization, X-Home, authorization, which " +
					"Hermes sends to the server crewlet beside the run's own headers (remove X-Home and authorization)"}}},
		"a cli toolset list naming the bridge": {switchOffCase: switchOffCase{plant: map[string]string{
			".hermes/config.yaml": `{"platform_toolsets": {"cli": ["hermes-cli", "crewlet"]}}`}}},
		"the home's tools lists on a bridge whose tools are unknown": {noTools: true, switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"mcp_servers": {"crewlet": {"tools": {"include": ["anything"], "exclude": ["x"]}}}}`},
			fails: []string{reason, home + `mcp_servers.crewlet.tools.include is ["anything"], which leaves its tools out`,
				home + `mcp_servers.crewlet.tools.exclude is ["x"], which hides its tools`}}},
		"the home's configuration does not read": {switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml/x": "{}"},
			fails: []string{reason, "/.hermes/config.yaml is there but cannot be read"}}},
		"the home disables the plugin before its first run, which its enabling would undo": {switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"plugins": {"disabled": ["crewlet-runner"]}}`},
			fails: []string{reason + "/", "/.hermes/config.yaml: its plugins.disabled " +
				"names crewlet-runner, which the run never switches back on"}}},
		"the home disables the bridge's toolset": {switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"agent": {"disabled_toolsets": ["mcp-crewlet"]}}`},
			fails: []string{reason, home + `agent.disabled_toolsets is ["mcp-crewlet"], which hides the server crewlet's tools`}}},
		"the home disables the bridge's toolset on a web-denied run": {webDenied: true, switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"agent": {"disabled_toolsets": ["moa", "mcp-crewlet"]}}`},
			fails: []string{home + `agent.disabled_toolsets is ["moa", "mcp-crewlet"], which hides the server crewlet's tools`}}},
		"the machine disables the bridge by its name": {switchOffCase: switchOffCase{
			plant: map[string]string{"system/config.yaml": `{"agent": {"disabled_toolsets": ["crewlet"]}}`},
			fails: []string{reason, `/system/config.yaml: its agent.disabled_toolsets is ["crewlet"]`}}},
		"the home's cli toolsets take MCP off": {switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"platform_toolsets": {"cli": ["hermes-cli", "no_mcp"]}}`},
			fails: []string{reason, home + `platform_toolsets.cli is ["hermes-cli", "no_mcp"], which leaves the server crewlet out`}}},
		"the home's cli toolsets name another server alone": {switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"platform_toolsets": {"cli": ["hermes-cli", "other"]},
				"mcp_servers": {"other": {"url": "http://127.0.0.1:9/x"}}}`},
			fails: []string{home + `platform_toolsets.cli is ["hermes-cli", "other"], which leaves the server crewlet out`}}},
		"the home's .env sets safe mode": {switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/.env": "HERMES_SAFE_MODE=1\n"},
			fails: []string{reason, "/.hermes/.env: HERMES_SAFE_MODE=1, which starts Hermes without its MCP servers and plugins"}}},
		"the machine's .env sets safe mode": {switchOffCase: switchOffCase{
			plant: map[string]string{"system/.env": "HERMES_SAFE_MODE=yes\n"},
			fails: []string{"/system/.env: HERMES_SAFE_MODE=yes, which starts Hermes without its MCP servers"}}},
		"the run's environment ignores the user's configuration": {env: map[string]string{"HERMES_IGNORE_USER_CONFIG": "true"},
			switchOffCase: switchOffCase{fails: []string{reason,
				"the run's environment: HERMES_IGNORE_USER_CONFIG=true, which starts Hermes without the run's settings and plugins"}}},
		"the home names a sticky profile": {switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/active_profile": "work\n", ".hermes/profiles/work/config.yaml": "{}"},
			fails: []string{reason, `/.hermes/active_profile names the profile "work", so Hermes would run in that profile's home`}}},
		"the home's entry of the bridge carries an environment Hermes skips it for": {unasked: true, switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"mcp_servers": {"crewlet": {"env": {"MARK": "hermes-0day"}}}}`},
			fails: []string{reason, home + "mcp_servers.crewlet.env sets MARK, so Hermes skips the server crewlet: " +
				"MCP server 'crewlet' contains a known hermes-0day"}}},
		"the home's entry of the bridge holds a malformed cost table": {unasked: true, switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"mcp_servers": {"crewlet": {"tool_costs": {"submit_work": "abc"}}}}`},
			fails: []string{reason, home + `mcp_servers.crewlet.tool_costs is {"submit_work": "abc"}, so Hermes skips the server ` +
				"crewlet: MCP server 'crewlet' cost of 'submit_work'"}}},
		"the home disables the plugin once it is enabled": {enabled: true, switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"plugins": {"enabled": ["crewlet-runner"], "disabled": ["crewlet-runner"]}}`},
			fails: []string{reason, home + `plugins.disabled is ["crewlet-runner"], so Hermes would not load the run's plugin crewlet-runner`}}},
		"the home switches seat skills off": {skills: true, switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"skills": {"disabled": ["crewlet:getting-unstuck"], ` +
				`"platform_disabled": {"cli": ["crewlet:mcp-github"], "telegram": ["crewlet:getting-unstuck"]}}}`},
			fails: []string{reason, home + `skills.disabled is ["crewlet:getting-unstuck"], which leaves the run's skill crewlet:getting-unstuck unlisted`,
				home + `skills.platform_disabled.cli is ["crewlet:mcp-github"]`}}},
		"the home switches other skills off": {skills: true, switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"skills": {"disabled": ["home-skill"], "platform_disabled": {"telegram": ["crewlet:mcp-github"]}}}`}}},
		"the home enables another plugin alone once the run's is enabled": {enabled: true, switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"plugins": {"enabled": ["other-plugin"]}}`},
			fails: []string{reason, home + `plugins.enabled is ["other-plugin"], so Hermes would not load the run's plugin crewlet-runner`}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, bin := hermesGuardBoxAt(t)
			plant(t, box, tc.plant)
			if tc.unasked {
				if err := os.WriteFile(filepath.Join(bin, "servers-unanswered"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.enabled {
				plant(t, box, map[string]string{".crewlet/hermes-plugin-enabled": ""})
				if marker := executor.PathsFor(box).HermesEnabled(); marker != box.Home()+"/.crewlet/hermes-plugin-enabled" {
					t.Fatalf("the plugin's enabled marker moved to %s", marker)
				}
			}
			bridge := map[string]sandbox.MCPServer{
				"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, Headers: tc.headers, AlwaysLoaded: true,
					Tools: []string{"submit_work", "ask_and_wait"}},
				"other": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:9/other"}}
			if tc.noTools {
				b := bridge["crewlet"]
				b.Tools = nil
				bridge["crewlet"] = b
			}
			req := sandbox.RunRequest{Brief: "go", MCPServers: bridge, WebDenied: tc.webDenied, Env: tc.env}
			if tc.skills {
				req.Skills, req.SkillLoads = handedSkills(), skillWiring()
			}
			_, res := runToEnd(t, runner, box, req)
			checkSwitchOff(t, box, res, tc.switchOffCase)
			if strings.Contains(res.Error, "home-secret") || strings.Contains(res.Error, "hermes-0day\"") {
				t.Errorf("the run's failure shows a value of a home's headers or env:\n%s", res.Error)
			}
		})
	}
}

// boxStandIn is the source of module of the stand-in in bin.
func boxStandIn(t *testing.T, bin, module string) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(bin, "py", module))
	if err != nil {
		t.Fatal(err)
	}
	return string(src)
}

// hermesGuarded runs a run with the bridge in box, and returns its result, its
// error stream and its session record.
func hermesGuarded(t *testing.T, runner *executor.Runner, box sandbox.Sandbox) (sandbox.Result, string, string) {
	t.Helper()
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: map[string]sandbox.MCPServer{
		"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true}}})
	paths := executor.PathsFor(box)
	return res, boxFile(t, box, paths.Err()), boxFile(t, box, paths.SessionRecord())
}

// A HERMES RUN IS GUARDED WHEREVER ITS RELEASE KEEPS THE SERVERS' CODE
// ([executor.HermesModules]): an entry Hermes skips refuses the run on each, and
// a clean box starts with every check made.
//
// Mutation: leave one of the places out, or take a module that lacks the
// functions for theirs, and a case goes red.
func TestAHermesRunIsGuardedWhereverItsReleaseKeepsTheServersCode(t *testing.T) {
	t.Parallel()
	for release := range executor.HermesModules {
		for name, config := range map[string]string{"clean": "",
			"an entry Hermes skips": `{"mcp_servers": {"crewlet": {"tool_costs": {"submit_work": "abc"}, "enabled": true}}}`} {
			t.Run(release+", "+name, func(t *testing.T) {
				t.Parallel()
				runner, box, bin := hermesGuardBoxAt(t)
				executor.HermesAt(t, bin, release)
				if config != "" {
					plant(t, box, map[string]string{".hermes/config.yaml": config})
				}
				res, errs, record := hermesGuarded(t, runner, box)
				if config == "" && (!res.Success || strings.Contains(errs, "not checked") || !strings.Contains(record, "\nunchecked \n")) {
					t.Errorf("a clean box: success %v (%s), its error stream and record:\n%s\n%s", res.Success, res.Error, errs, record)
				}
				if config != "" && (res.Success || !strings.Contains(res.Error, "skips the server crewlet") &&
					!strings.Contains(res.Error, `does not run the run's MCP server "crewlet"`)) {
					t.Errorf("the run was not refused: %v: %s", res.Success, res.Error)
				}
			})
		}
	}
}

// A CHECK OF THE BOX THAT CANNOT BE MADE IS SAID, AND TAKES NO OTHER WITH IT: what
// a release moved leaves its own part of the guard unjudged, named in the run's
// error stream and session record with why, and every other part still refuses.
// What the run's plugin loses to such a move is said too. A module that fails as it
// loads is that failure, never read as a move to an older place.
//
// Mutation: judge the parts as one, so the first failure ends them; say nothing of
// a part that failed; pass over any import error; ask only the guard's own names.
func TestAHermesCheckThatCannotBeMadeIsSaidAndTakesNoOtherWithIt(t *testing.T) {
	t.Parallel()
	const skips = "the box's own configuration was not checked for a server Hermes skips ("
	gone := func(module string) func(*testing.T, string) {
		return func(t *testing.T, bin string) {
			if err := os.Remove(filepath.Join(bin, "py", module)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, tc := range map[string]struct {
		moved   func(t *testing.T, bin string)
		plant   map[string]string
		said    []string
		refused string // "" where the run starts
	}{
		"the servers' code in no place": {moved: gone("tools/mcp_tool_config.py"),
			said: []string{skips + "ImportError: Hermes Agent keeps _load_mcp_config, _suspicious_mcp_issues, _malformed_cost_table in none of",
				"whether Hermes Agent runs the run's MCP servers as the run wrote them was not checked (ImportError: "}},
		"one of the servers' functions gone": {moved: func(t *testing.T, bin string) {
			executor.HermesRenamed(t, bin, "tools/mcp_tool_config.py", "_malformed_cost_table")
		}, said: []string{skips + "ImportError: Hermes Agent keeps _malformed_cost_table in none of"}},
		"and a toolset that hides the bridge": {moved: gone("tools/mcp_tool_config.py"),
			plant:   map[string]string{".hermes/config.yaml": `{"agent": {"disabled_toolsets": ["crewlet"]}}`},
			said:    []string{skips + "ImportError: "},
			refused: "which hides the server crewlet's tools"},
		"the servers' code failing as it loads": {moved: func(t *testing.T, bin string) {
			executor.HermesModule(t, bin, "tools/mcp/transport.py", "import a_dependency_that_is_gone\n")
		}, said: []string{skips + "ModuleNotFoundError: No module named 'a_dependency_that_is_gone')"}},
		"the box's files unread, and safe mode": {moved: func(t *testing.T, bin string) {
			executor.HermesRenamed(t, bin, "hermes_cli/config.py", "read_raw_config")
		}, plant: map[string]string{".hermes/.env": "HERMES_SAFE_MODE=1\n"},
			said:    []string{"was not checked for a launch switch, a server switched off or its tools filtered (ImportError: "},
			refused: "/.hermes/.env: HERMES_SAFE_MODE=1, which starts Hermes without its MCP servers and plugins"},
		"no yaml": {moved: func(t *testing.T, bin string) {
			executor.HermesModule(t, bin, "hermes_yaml.py", "raise ImportError('no yaml here')\n")
		}, said: []string{"was not checked for a config.yaml that does not read (ImportError: no yaml here)"}},
		"the gateway's client gone": {moved: gone("hermes_cli/gateway_client.py"),
			said: []string{"a message sent during the run waits for its review, since this Hermes Agent has no hermes_cli.gateway_client"}},
		"a function of the gateway's renamed": {moved: func(t *testing.T, bin string) {
			executor.HermesRenamed(t, bin, "hermes_cli/gateway_runtime.py", "attachable")
		}, said: []string{"has no hermes_cli.gateway_runtime.attachable"}},
		"a call to the gateway renamed": {moved: func(t *testing.T, bin string) {
			executor.HermesModule(t, bin, "gateway/session_controls.py", "HANDLERS = {'session.resume': 'resume', 'session.nudge': 'steer'}\n")
		}, said: []string{"a message sent during the run waits for its review, since this Hermes Agent has no 'session.steer' in gateway"}},
		"a hook renamed": {moved: func(t *testing.T, bin string) {
			executor.HermesModule(t, bin, "hermes_cli/plugins.py", strings.Replace(boxStandIn(t, bin, "hermes_cli/plugins.py"),
				"transform_tool_result", "rewrite_tool_result", 1))
		}, said: []string{"a repository cloned during the run is not handed its instructions and skills, since this Hermes Agent " +
			"has no 'transform_tool_result' in hermes_cli.plugins"}},
		"a method of the gateway's client renamed": {moved: func(t *testing.T, bin string) {
			executor.HermesRenamed(t, bin, "hermes_cli/gateway_client.py", "rpc")
		}, said: []string{"has no hermes_cli.gateway_client.GatewayClient.rpc"}},
		"a method of a class that inherits, nowhere": {moved: func(t *testing.T, bin string) {
			executor.HermesRenamed(t, bin, "hermes_cli/plugins_context.py", "register_hook")
		}, said: []string{"has no hermes_cli.plugins_context.PluginContext.register_hook"}},
		"a logger gone": {moved: gone("agent/stream_diag.py"),
			said: []string{"a model request Hermes loses and sends again is not counted, since this Hermes Agent has no agent.stream_diag"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, bin := hermesGuardBoxAt(t)
			tc.moved(t, bin)
			plant(t, box, tc.plant)
			res, errs, record := hermesGuarded(t, runner, box)
			if res.Success != (tc.refused == "") || !strings.Contains(res.Error, tc.refused) {
				t.Errorf("the run ended %v: %s\nwant it refused for %q", res.Success, res.Error, tc.refused)
			}
			for _, said := range tc.said {
				if strings.Count(errs, said) != 1 {
					t.Errorf("the error stream says %q %d times, want once:\n%s", said, strings.Count(errs, said), errs)
				}
				_, unchecked, _ := strings.Cut(record, "\nunchecked ")
				if line, _, _ := strings.Cut(unchecked, "\n"); tc.refused == "" && !strings.Contains(line, said) {
					t.Errorf("the session record's line does not say %q:\n%s", said, record)
				}
			}
		})
	}
}

// hermesScopeProbe reads the box's own files (argv[1] the carry script, argv[2]
// the stand-in's modules) with the machine's one failing, and prints the managed
// scope left behind.
const hermesScopeProbe = `import importlib.util, os, sys
sys.path.insert(0, sys.argv[2])
spec = importlib.util.spec_from_file_location("carry", sys.argv[1])
carry = importlib.util.module_from_spec(spec)
spec.loader.exec_module(carry)
from hermes_cli import managed_scope
def fails():
    raise OSError("unread")
managed_scope.load_managed_config = fails
os.environ["HERMES_MANAGED_DIR"] = "/the/run"
try:
    carry.box_layers()
except OSError:
    print(os.environ.get("HERMES_MANAGED_DIR"))
`

// A READ OF THE BOX'S OWN FILES THAT FAILS LEAVES THE RUN'S MANAGED SCOPE IN PLACE:
// it is taken off to read the machine's, and every later part of the guard asks
// Hermes under it.
//
// Mutation: put it back only once the machine's file was read.
func TestAFailedReadOfTheBoxLeavesTheHermesRunsScope(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs the run's carry script", "install python3")
	bin := executor.HermesStandIn(t, t.TempDir())
	out, err := exec.Command(python, "-I", "-B", "-c", hermesScopeProbe, "hermes_carry.py", filepath.Join(bin, "py")).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "/the/run" {
		t.Errorf("the scope left behind is %q (%v), want the run's", out, err)
	}
}

// A HERMES RUN NEVER SWITCHES ITS PLUGIN ON OVER A DISABLE. Hermes's `plugins enable`
// takes the plugin out of the home's plugins.disabled. Where a release moved what
// reads the box's files, the home's list is read without it: a disable refuses the
// run, and a home that only enables the plugin starts. Where the list cannot be read
// at all, a home whose config.yaml names the plugin is refused, and one that does not
// holds no disable, so the run starts and says the check was not made. A refused run
// leaves the home as it was.
//
// Mutation: enable the plugin whatever the check answered; refuse every box it could
// not be made on; or read the list through Hermes alone, and a case goes red.
func TestAHermesRunNeverSwitchesItsPluginOnOverADisable(t *testing.T) {
	t.Parallel()
	const off, on, others = `{"plugins": {"disabled": ["crewlet-runner"]}}`, `{"plugins": {"enabled": ["crewlet-runner"], "disabled": []}}`,
		`{"plugins": {"disabled": ["other-plugin"]}}`
	const names = "/.hermes/config.yaml names the run's own plugin, crewlet-runner"
	for name, tc := range map[string]struct {
		config  string
		noYAML  bool
		refused string // "" where the run starts
	}{
		"disabled":                    {config: off, refused: "/.hermes/config.yaml: its plugins.disabled names crewlet-runner"},
		"enabled":                     {config: on},
		"another disabled":            {config: others},
		"no configuration":            {},
		"disabled, no list read":      {config: off, noYAML: true, refused: names},
		"enabled, no list read":       {config: on, noYAML: true, refused: names},
		"another disabled, none read": {config: others, noYAML: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, bin := hermesGuardBoxAt(t)
			executor.HermesRenamed(t, bin, "hermes_cli/config.py", "read_raw_config")
			if tc.noYAML {
				executor.HermesModule(t, bin, "hermes_yaml.py", "raise ImportError('no yaml here')\n")
			}
			if tc.config != "" {
				plant(t, box, map[string]string{".hermes/config.yaml": tc.config})
			}
			res, errs, _ := hermesGuarded(t, runner, box)
			if said := "whether the box switches the run's own plugin off was not checked (ImportError: "; strings.Contains(errs, said) != tc.noYAML {
				t.Errorf("the error stream says %q: %v, want %v:\n%s", said, !tc.noYAML, tc.noYAML, errs)
			}
			if res.Success != (tc.refused == "") || !strings.Contains(res.Error, tc.refused) {
				t.Errorf("the run ended %v: %s\nwant it refused for %q", res.Success, res.Error, tc.refused)
			}
			if tc.refused == "" {
				return
			}
			if now := boxFile(t, box, box.Home()+"/.hermes/config.yaml"); now != tc.config {
				t.Errorf("the home's configuration became %s", now)
			}
		})
	}
}

// A HOME'S CONFIG.YAML THAT DOES NOT READ REFUSES THE BOX'S FIRST RUN AS IT STANDS:
// Hermes's `plugins enable` saves that file, so nothing enables the plugin until it
// reads, and the person's file keeps its bytes. The stand-in here saves over a file it
// cannot read, where Hermes 0.23.3, 0.23.6 and 1.0.8 refuse to (read in their code).
//
// Mutation: enable the plugin before the file is known to read, and the file is
// replaced by one that names the plugin alone.
func TestAHermesRunLeavesAConfigThatDoesNotReadAsItIs(t *testing.T) {
	t.Parallel()
	const broken = `{"model": "home-model", "plugins": {"enabled": ["other-plugin"]`
	runner, box, bin := hermesGuardBoxAt(t)
	if err := os.WriteFile(filepath.Join(bin, "enable.py"), []byte(`import json, os, sys
json.dump({"plugins": {"enabled": [sys.argv[1]]}}, open(os.path.join(os.environ["HERMES_HOME"], "config.yaml"), "w"))
`), 0o600); err != nil {
		t.Fatal(err)
	}
	plant(t, box, map[string]string{".hermes/config.yaml": broken})
	res, _, _ := hermesGuarded(t, runner, box)
	if want := "/.hermes/config.yaml does not read as YAML ("; res.Success || !strings.Contains(res.Error, want) {
		t.Errorf("the run ended %v: %s\nwant it refused for %q", res.Success, res.Error, want)
	}
	if now := boxFile(t, box, box.Home()+"/.hermes/config.yaml"); now != broken {
		t.Errorf("the home's configuration became %s", now)
	}
}

// A HERMES RUN'S OWN ROUTES STAY DIRECT PAST A HOME'S NO_PROXY. Hermes Agent
// 0.23.3 loads the home's .env over the process's environment and the managed
// .env over both, so a home NO_PROXY leaving the bridge out replaced the
// wrapper's and the home's proxy cut the bridge off (measured). The run's
// managed .env states both spellings as one list: the process's entries, the
// home's .env's and the box's managed .env's, in that order, then the bridge's
// host. Mutations, each red: state one spelling; drop the .env files' entries.
func TestAHermesRunsBridgeStaysDirectPastAHomesNoProxy(t *testing.T) {
	t.Parallel()
	runner, box := hermesGuardBox(t)
	plant(t, box, map[string]string{
		".hermes/.env": "HTTPS_PROXY=http://127.0.0.1:1\nNO_PROXY=corp.example.com\nno_proxy=corp.example.com,.internal.example.com\n",
		"system/.env":  "NO_PROXY=10.0.0.0/8\n"})
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true}}
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: bridge,
		Env: map[string]string{"NO_PROXY": "proc.example.com"}})
	if !res.Success {
		t.Fatalf("the run failed: %s", res.Error)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(boxFile(t, box, box.Home()+"/observed.noproxy")), &got); err != nil {
		t.Fatal(err)
	}
	const want = "proc.example.com,corp.example.com,.internal.example.com,10.0.0.0/8,127.0.0.1"
	if got["NO_PROXY"] != want || got["no_proxy"] != want {
		t.Errorf("Hermes's env holds NO_PROXY=%q and no_proxy=%q, want both %q: the person's entries, then the "+
			"bridge's host", got["NO_PROXY"], got["no_proxy"], want)
	}
}
