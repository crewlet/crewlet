package executor_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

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
// .env last, in $HOME/observed.noproxy, and the chat platforms its gateway
// would connect in $HOME/observed.platforms.
const hermesReach = `import json, os
from hermes_cli.env_loader import load_hermes_dotenv
load_hermes_dotenv(hermes_home=os.environ["HERMES_HOME"])
with open(os.path.join(os.environ["HOME"], "observed.noproxy"), "w") as f:
    json.dump({k: os.environ.get(k) for k in ("NO_PROXY", "no_proxy")}, f)
from gateway.config import load_gateway_config
with open(os.path.join(os.environ["HOME"], "observed.platforms"), "w") as f:
    json.dump(sorted(p.value for p, c in load_gateway_config().platforms.items() if c.enabled), f)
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

// hermesGuardBox is a box whose `hermes` answers the release, runs the
// carry script's overlay, guard, plugon, connects and gate under a
// stand-in of Hermes's modules whose managed scope is the box home's `system`,
// keeps the arguments of any `hermes plugins` in observed.plugins, and answers `chat` as a finished run (a measured stream)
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
	for name, src := range map[string]string{"reach.py": hermesReach, "stream.jsonl": string(stream)} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	q := shellword.Quote
	launch := q(bin+"/hermes") + " --run-module cProfile -o /dev/null "
	writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/hermes", "#!/bin/sh\ncase \"$1\" in\n"+
		"--version) echo 'Hermes Agent v0.23.3 (2026.9.24)'; exit 0;;\n"+
		"--run-module) [ \"$6\" = servers ] && [ -e "+q(bin+"/servers-unanswered")+" ] && exit 0\n"+
		"  case \"$6\" in overlay|servers|guard|plugon|connects|gate) exec "+q(bin+"/hermes")+" \"$@\";; esac; exit 0;;\n"+
		"plugins) echo \"$*\" >> \"$HOME/observed.plugins\"; exit 0;;\n"+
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
			fails: []string{"Hermes Agent's configuration does not take the run's own plugin: ",
				"/.hermes/config.yaml is there but cannot be read"}}},
		"the home and the machine disable the plugin": {switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"plugins": {"disabled": ["crewlet-runner"]}}`,
				"system/config.yaml": `{"plugins": {"disabled": ["other-plugin", "crewlet-runner"]}}`},
			fails: []string{"Hermes Agent's configuration does not take the run's own plugin: /", "/.hermes/config.yaml: its " +
				"plugins.disabled names crewlet-runner and /", "/system/config.yaml: its plugins.disabled names crewlet-runner, " +
				"which the run never switches back on (remove it)"}}},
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
		"the home switches seat skills off": {skills: true, switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"skills": {"disabled": ["crewlet:getting-unstuck"], ` +
				`"platform_disabled": {"cli": ["crewlet:mcp-github"], "telegram": ["crewlet:getting-unstuck"]}}}`},
			fails: []string{reason, home + `skills.disabled is ["crewlet:getting-unstuck"], which leaves the run's skill crewlet:getting-unstuck unlisted`,
				home + `skills.platform_disabled.cli is ["crewlet:mcp-github"]`}}},
		"the home switches other skills off": {skills: true, switchOffCase: switchOffCase{
			plant: map[string]string{".hermes/config.yaml": `{"skills": {"disabled": ["home-skill"], "platform_disabled": {"telegram": ["crewlet:mcp-github"]}}}`}}},
		"the machine enables another plugin alone": {switchOffCase: switchOffCase{
			plant: map[string]string{"system/config.yaml": `{"plugins": {"enabled": ["other-plugin"]}}`},
			fails: []string{reason + "/", `/system/config.yaml: its plugins.enabled is ["other-plugin"], so Hermes would not load the run's plugin crewlet-runner`}}},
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
			if strings.Contains(res.Error, `plugins.enabled is ["crewlet-runner"]`) {
				t.Errorf("the run's failure names a file that enables the plugin:\n%s", res.Error)
			}
		})
	}
}

// A config.yaml THAT LINKS TO A FILE THAT IS NOT THERE IS NONE, as Hermes reads
// it, so a box home that keeps one runs; a home of the run's own is refused by
// the copy and the linked home's file, both named, where that file switches the
// run's plugin off.
//
// Mutations, each red: take such a link for a file that cannot be read; name the
// copy alone.
func TestAHermesConfigurationIsReadWhereItsLinkLeads(t *testing.T) {
	t.Parallel()
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true}}
	runner, box := hermesGuardBox(t)
	plant(t, box, map[string]string{".hermes/.env": ""})
	if err := os.Symlink("../dotfiles/hermes.yaml", box.Home()+"/.hermes/config.yaml"); err != nil {
		t.Fatal(err)
	}
	if _, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: bridge}); !res.Success {
		t.Errorf("a config.yaml that links to no file: the run failed: %s", res.Error)
	}

	runner, box = hermesGuardBox(t)
	out := filepath.Join(t.TempDir(), "hermes.yaml")
	if err := os.WriteFile(out, []byte(`{"plugins": {"disabled": ["crewlet-runner"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	plant(t, box, map[string]string{".hermes/.env": ""})
	at := box.Home() + "/.hermes/config.yaml"
	if err := os.Symlink(out, at); err != nil {
		t.Fatal(err)
	}
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: bridge})
	want := executor.PathsFor(box).HermesRunHome() + "/config.yaml (a copy of " + at + "): its plugins.disabled names crewlet-runner"
	if res.Success || !strings.Contains(res.Error, want) {
		t.Errorf("a linked config.yaml that disables the runner's plugin: the run answered %v, %q; want it refused with %q", res.Success, res.Error, want)
	}
}

// THE RUNNER'S PLUGIN IS ENABLED IN THE RUN'S OWN config.yaml, NEVER IN THE
// LINKED HOME'S, and again once that file changed and the copy was made anew, or
// the guard would refuse every run after it.
//
// Mutation: link the file in place of the copy.
func TestTheRunnersPluginIsEnabledInTheCopyOfALinkedHermesConfiguration(t *testing.T) {
	t.Parallel()
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true}}
	runner, box := hermesGuardBox(t)
	home := filepath.Join(t.TempDir(), "hermes")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, box.Home()+"/.hermes"); err != nil {
		t.Fatal(err)
	}
	for _, config := range []string{`{"plugins": {"enabled": ["one"]}}`, `{"plugins": {"enabled": ["two"]}}`} {
		if err := os.WriteFile(home+"/config.yaml", []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: bridge}); !res.Success {
			t.Fatalf("with the linked config.yaml %s the run failed: %s", config, res.Error)
		}
		if got := boxFileIfAny(home + "/config.yaml"); got != config {
			t.Errorf("the linked config.yaml reads %s after the run, want it as it was, %s", got, config)
		}
		var own struct{ Plugins struct{ Enabled []string } }
		if err := json.Unmarshal([]byte(boxFile(t, box, executor.PathsFor(box).HermesRunHome()+"/config.yaml")), &own); err != nil {
			t.Fatal(err)
		}
		if got := own.Plugins.Enabled; len(got) != 2 || !strings.Contains(config, got[1]) || got[0] != "crewlet-runner" {
			t.Errorf("the run's own config.yaml enables %v, want the runner's and then the linked one's", got)
		}
	}
}

// hermesSeededConfig is what Hermes 0.23.3's installer puts into a new Hermes
// home, its first settings and those of its lists, with comments of our own.
const hermesSeededConfig = `# What this home is set to.
_config_version: 54

# ---- storage ----
database:
  journal_mode: "wal"  # or "delete"
runtime:
  nofile_soft_limit: 4096
attachments:
  storage: "hermes-home"

# ---- plugins ----
plugins:
  # How long an install may take, in seconds.
  # Raise it on a slow line.
  clone_timeout_seconds: 300

# ---- the model ----
model:
  # What a session starts on.
  default: "anthropic/claude-opus-4.6"
  provider: "auto"
  base_url: "https://openrouter.ai/api/v1"
terminal:
  backend: "local"
  cwd: "."  # where hermes starts
  client_env_passthrough: []  # names
  container_cpu: 1              # cores
compression:
  threshold: 0.50
  codex_responses_compact_threshold: null
agent:
  max_turns: 500
  personalities: {}
gateway:
  # platforms:
platform_toolsets:
  cli: [hermes-cli]
  telegram: [hermes-telegram]
display:
  busy_input_mode: interrupt
# the end
`

// A LAUNCH ADDS THE RUNNER'S PLUGIN TO THE LIST OF THOSE HERMES LOADS AND CHANGES
// NOTHING ELSE of the home's config.yaml: read as YAML the file differs by that
// name alone, every other byte and its mode stay, through a link inside the box
// too, a later launch adds the name again where the file was put back without it,
// and a file that holds the name is not written. No launch runs `hermes
// plugins`, whose enabling settles the environment of the whole install. Where
// the name cannot go in alone the run is refused, the file as it was.
//
// Mutations, each red: run `hermes plugins enable`; write an edit that reads back
// otherwise; add the name again; replace the link; drop the line ends or the
// mode; write the list under the section's own comment; add it once per box.
func TestALaunchAddsTheRunnersPluginAloneToTheHermesConfiguration(t *testing.T) {
	t.Parallel()
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true}}
	const list = "  enabled:\n    - crewlet-runner\n"
	const byHand = "(add crewlet-runner to the list plugins.enabled there by hand)"
	const alone, noList = "/.hermes/config.yaml cannot take crewlet-runner in its plugins.enabled without another change " + byHand,
		"/.hermes/config.yaml is no list, so Hermes loads no plugin by it (write it as `enabled: [one, two]`)"
	for name, tc := range map[string]struct{ before, after, says string }{
		"as Hermes's installer writes it": {before: hermesSeededConfig, after: strings.Replace(hermesSeededConfig, "\nplugins:\n", "\nplugins:\n"+list, 1)},
		"no plugins":                      {before: "# mine\ndisplay: y  # plain\n\n# more\n", after: "# mine\ndisplay: y  # plain\n\n# more\nplugins:\n" + list},
		"comments alone":                  {before: "# mine", after: "# mine\nplugins:\n" + list},
		"an empty file":                   {after: "plugins:\n" + list},
		"plugins with nothing under it":   {before: "plugins:  # none\ndisplay: y\n", after: "plugins:  # none\n" + list + "display: y\n"},
		"plugins without the list": {before: "plugins:  # mine\n  # off\n  disabled:\n    - one\n  entries:\n    one: 1\ndisplay: y\n",
			after: "plugins:  # mine\n" + list + "  # off\n  disabled:\n    - one\n  entries:\n    one: 1\ndisplay: y\n"},
		"a list with nothing under it": {before: "plugins:\n  enabled:  # none\ndisplay: y\n", after: "plugins:\n  enabled:  # none\n    - crewlet-runner\ndisplay: y\n"},
		"a list and its comments": {before: "plugins:\n  enabled:  # mine\n    # first\n    - one  # why\n    # last\ndisplay: y\n",
			after: "plugins:\n  enabled:  # mine\n    - crewlet-runner\n    # first\n    - one  # why\n    # last\ndisplay: y\n"},
		"a list as far left as its key": {before: "plugins:\n  enabled:\n  - one\ndisplay: y\n", after: "plugins:\n  enabled:\n  - crewlet-runner\n  - one\ndisplay: y\n"},
		"a list on one line":            {before: "plugins:\n  enabled: [one, two]   # mine\n", after: "plugins:\n  enabled: [\"crewlet-runner\", one, two]   # mine\n"},
		"an empty list":                 {before: "plugins:\n  enabled: []\ndisplay: y\n", after: "plugins:\n  enabled: [\"crewlet-runner\"]\ndisplay: y\n"},
		"plugins on one line":           {before: "plugins: {disabled: [one]}\n", after: "plugins: {\"enabled\": [\"crewlet-runner\"], disabled: [one]}\n"},
		"JSON":                          {before: "{\n  \"display\": 1\n}\n", after: "{\"plugins\": {\"enabled\": [\"crewlet-runner\"]}, \n  \"display\": 1\n}\n"},
		"line ends of Windows":          {before: "plugins:\r\n  enabled:\r\n    - one\r\n", after: "plugins:\r\n  enabled:\r\n    - crewlet-runner\r\n    - one\r\n"},
		"the plugin there":              {before: "plugins:\n  enabled:\n    - one\n    - crewlet-runner\n", after: "plugins:\n  enabled:\n    - one\n    - crewlet-runner\n"},
		"null written out":              {before: "plugins: null\ndisplay: y\n", says: alone},
		"not YAML":                      {before: "plugins: {enabled: [one\n", says: "/.hermes/config.yaml does not read as YAML at line "},
		"no place for it":               {before: `{"plugins": {"enabled": null}}`, says: alone},
		"a list written as a string":    {before: "plugins:\n  enabled: \"['one']\"\n", says: noList},
		"a map for a list":              {before: "plugins:\n  enabled:\n    one: 1\n", says: noList},
		"a word for plugins":            {before: "plugins: all\n", says: noList},
	} {
		if tc.says != "" {
			tc.after = tc.before
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if tc.says == "" && !strings.Contains(tc.before, "crewlet-runner") {
				checkOneNameMore(t, tc.before, tc.after)
			}
			for _, linked := range []bool{false, true} {
				runner, box := hermesGuardBox(t)
				at, file := box.Home()+"/.hermes/config.yaml", box.Home()+"/.hermes/config.yaml"
				if linked {
					plant(t, box, map[string]string{".hermes/.env": "", "dotfiles/hermes.yaml": tc.before})
					file = box.Home() + "/dotfiles/hermes.yaml"
					if err := os.Symlink("../dotfiles/hermes.yaml", at); err != nil {
						t.Fatal(err)
					}
				} else {
					plant(t, box, map[string]string{".hermes/config.yaml": tc.before})
				}
				if err := os.Chmod(file, 0o640); err != nil { //nolint:gosec // a mode Hermes would not give it
					t.Fatal(err)
				}
				for launch := range 3 {
					if launch == 2 { // put back by a person, or by an installer
						if err := os.WriteFile(file, []byte(tc.before), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					was, err := os.Stat(file)
					if err != nil {
						t.Fatal(err)
					}
					_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: bridge})
					if res.Success != (tc.says == "") || !strings.Contains(res.Error, tc.says) {
						t.Fatalf("linked %v: the run answered %v, %q, want it refused with %q, or none", linked, res.Success, res.Error, tc.says)
					}
					if got := boxFile(t, box, file); got != tc.after {
						t.Errorf("linked %v: the config.yaml reads %q, want %q", linked, got, tc.after)
					}
					is, err := os.Stat(file)
					if err != nil || is.Mode().Perm() != 0o640 {
						t.Errorf("linked %v: the config.yaml is %v (%v), want its mode kept", linked, is.Mode(), err)
					}
					if (launch == 1 || tc.before == tc.after) && (!os.SameFile(was, is) || !was.ModTime().Equal(is.ModTime())) {
						t.Errorf("linked %v: a file with nothing to add was written", linked)
					}
				}
				if to, err := os.Readlink(at); linked && to != "../dotfiles/hermes.yaml" {
					t.Errorf("the config.yaml leads to %q (%v), want the link kept", to, err)
				}
				if got := boxFileIfAny(box.Home() + "/observed.plugins"); got != "" {
					t.Errorf("linked %v: the launch ran hermes %s, want no `hermes plugins`", linked, got)
				}
			}
		})
	}
}

// A HERMES RELEASE THAT MOVED ONE READER OF ITS config.yaml STARTS THE BOX'S RUNS,
// the file judged by the other: its YAML reader, which the editing needs too, or
// its reader of that file. A disable refuses the run by file and key; a name that
// is missing is written, or where the editor is gone the run is refused with what
// to add by hand; and where both are gone nothing can tell, so every run is
// refused. A refused run leaves the file as it was, and one that holds the name is
// never written.
//
// Mutations, each red: ask one reader alone, whichever; ask for the editor before
// whether the name is there; start the run where the name is missing or unread.
func TestAHermesConfigurationIsReadByTheReaderARunsHermesHas(t *testing.T) {
	t.Parallel()
	const there, missing, off = "plugins:\n  enabled:\n    - crewlet-runner  # by hand\n", "plugins:\n  enabled:\n    - one\n",
		"plugins:\n  enabled:\n    - crewlet-runner\n  disabled:\n    - crewlet-runner\n"
	const disabled, unread = "/.hermes/config.yaml: its plugins.disabled names crewlet-runner",
		"/.hermes/config.yaml cannot be read by this Hermes Agent's own code: "
	const written = "plugins:\n  enabled:\n    - crewlet-runner\n    - one\n"
	for name, tc := range map[string]struct {
		file, yaml    bool // the reader of the file, and the YAML reader, are gone
		names         bool // the YAML reader's module is there, its names gone
		before, after string
		says          string // "" where the run starts
	}{
		"the file's gone, the name there":     {file: true, before: there, after: there},
		"the file's gone, the name missing":   {file: true, before: missing, after: written},
		"the file's gone, the plugin off":     {file: true, before: off, after: off, says: disabled},
		"the YAML one gone, the name there":   {yaml: true, before: there, after: there},
		"the YAML one gone, the name missing": {yaml: true, before: missing, after: missing, says: "/.hermes/config.yaml cannot be edited by this Hermes Agent's own code: moved (add crewlet-runner to the list plugins.enabled there by hand)"},
		"the YAML one's names gone":           {yaml: true, names: true, before: there, after: there},
		"the YAML one gone, the plugin off":   {yaml: true, before: off, after: off, says: disabled},
		"both gone, the name there":           {file: true, yaml: true, before: there, after: there, says: unread},
		"both gone, the name missing":         {file: true, yaml: true, before: missing, after: missing, says: unread},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, bin := hermesGuardBoxAt(t)
			if tc.yaml {
				hermesEditorMoved(t, bin)
			}
			if tc.names {
				executor.HermesModule(t, bin, "hermes_yaml.py", "# its names moved\n")
			}
			if tc.file {
				executor.HermesRenamed(t, bin, "hermes_cli/config.py", "read_user_config_raw")
			}
			plant(t, box, map[string]string{".hermes/config.yaml": tc.before})
			for range 2 {
				res, errs, _ := hermesGuarded(t, runner, box)
				if res.Success != (tc.says == "") || !strings.Contains(res.Error, tc.says) {
					t.Errorf("the run answered %v, %q, want it refused with %q, or none", res.Success, res.Error, tc.says)
				}
				if !tc.file && strings.Contains(errs, "not checked") {
					t.Errorf("the run says that a check was not made, which the reader of the file answered:\n%s", errs)
				}
				if got := boxFile(t, box, box.Home()+"/.hermes/config.yaml"); got != tc.after {
					t.Errorf("the config.yaml reads %q, want %q", got, tc.after)
				}
			}
		})
	}
}

// hermesEditorMoved moves the YAML reader and editor of the stand-in in bin to a
// module its configuration alone knows, as a release that renamed it would.
func hermesEditorMoved(t *testing.T, bin string) {
	t.Helper()
	executor.HermesModule(t, bin, "moved_yaml.py", boxFileIfAny(bin+"/py/hermes_yaml.py"))
	executor.HermesModule(t, bin, "hermes_yaml.py", "raise ImportError('moved')\n")
	executor.HermesModule(t, bin, "hermes_cli/config.py", strings.Replace(boxFileIfAny(bin+"/py/hermes_cli/config.py"),
		"import hermes_yaml\n", "import moved_yaml as hermes_yaml\n", 1))
}

// A REFUSAL OVER A CONFIG.YAML THAT IS NO YAML NAMES THE PLACE, NOT THE TEXT,
// which can be a key of the person's: neither the line at fault, a repeated key's
// values nor a value that does not convert reach the run's error, its error stream
// or its session record, where Hermes's reader moved too.
//
// Mutation: say the reader's own error in either refusal; pass over an error that
// is not the reader's own.
func TestARefusalOverAHermesConfigurationThatIsNoYAMLNamesThePlaceAlone(t *testing.T) {
	t.Parallel()
	const kept = "not-for-the-log"
	for config, at := range map[string]string{
		"display: y\nkey: [" + kept + "\n":           " at line 2, column 22",
		"key: " + kept + "\nkey: " + kept + "-too\n": " at line 2, column 1",
		"key: !!int " + kept + "\n":                  "",
	} {
		for _, when := range []string{"as released", "reader moved"} {
			t.Run(when+at, func(t *testing.T) {
				t.Parallel()
				runner, box, bin := hermesGuardBoxAt(t)
				if when == "reader moved" {
					hermesEditorMoved(t, bin)
				}
				plant(t, box, map[string]string{".hermes/config.yaml": config})
				res, errs, _ := hermesGuarded(t, runner, box)
				if want := "/.hermes/config.yaml does not read as YAML" + at; res.Success || !strings.Contains(res.Error, want) {
					t.Errorf("the run answered %v, %q, want it refused with %q", res.Success, res.Error, want)
				}
				for where, said := range map[string]string{"error": res.Error, "error stream": errs,
					"session record": boxFileIfAny(executor.PathsFor(box).SessionRecord())} {
					if strings.Contains(said, kept) {
						t.Errorf("the run's %s quotes the file:\n%s", where, said)
					}
				}
			})
		}
	}
}

// checkOneNameMore fails where before and after, read as YAML, differ by anything
// but crewlet-runner first in plugins.enabled.
func checkOneNameMore(t *testing.T, before, after string) {
	t.Helper()
	want, got := map[string]any{}, map[string]any{}
	if err := errors.Join(yaml.Unmarshal([]byte(before), &want), yaml.Unmarshal([]byte(after), &got)); err != nil {
		t.Fatal(err)
	}
	if want == nil {
		want = map[string]any{}
	}
	plugins, _ := want["plugins"].(map[string]any)
	if plugins == nil {
		plugins = map[string]any{}
	}
	held, _ := plugins["enabled"].([]any)
	plugins["enabled"], want["plugins"] = append([]any{"crewlet-runner"}, held...), plugins
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the case's config.yaml reads %v once written, want %v", got, want)
	}
}

// A RUN'S OWN GATEWAY CONNECTS TO NO CHAT PLATFORM, whichever shape of block,
// `.env` or the environment configures it, a plugin's platform too. In a home in
// the box a person's platforms are as they configured them. Nothing of it is
// written to the linked home.
//
// Mutations, each red: state none off; state only `platforms.<name>`; only the
// platforms a file configures; leave a plugin's out; state them off in a home
// in the box.
func TestTheGatewayOfARunsOwnHermesHomeConnectsNoChatPlatform(t *testing.T) {
	t.Parallel()
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true}}
	for name, tc := range map[string]struct {
		files map[string]string
		env   map[string]string
		inBox string
	}{
		"a block under platforms":         {files: map[string]string{"config.yaml": `{"platforms": {"slack": {"enabled": true}}}`}, inBox: `["slack"]`},
		"a block under gateway.platforms": {files: map[string]string{"config.yaml": `{"gateway": {"platforms": {"slack": {"enabled": true}}}}`}, inBox: `["slack"]`},
		"a block under gateway":           {files: map[string]string{"config.yaml": `{"gateway": {"api_server": {"enabled": true}}}`}, inBox: `["api_server"]`},
		"a block of its own":              {files: map[string]string{"config.yaml": `{"telegram": {"enabled": true}}`}, inBox: `["telegram"]`},
		"a variable in .env":              {files: map[string]string{"config.yaml": `{}`, ".env": "TELEGRAM_BOT_TOKEN=t\n"}, inBox: `["telegram"]`},
		"a variable of the box": {files: map[string]string{"config.yaml": `{}`}, env: map[string]string{"SLACK_BOT_TOKEN": "t"},
			inBox: `["slack"]`},
		"a plugin's platform": {files: map[string]string{"config.yaml": `{"platforms": {"their-chat": {"enabled": true}}}`,
			"plugins/their-chat/plugin.yaml": ""}, inBox: `["their-chat"]`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, linked := range []bool{true, false} {
				runner, box := hermesGuardBox(t)
				home, want := box.Home()+"/.hermes", tc.inBox
				if linked {
					home, want = filepath.Join(t.TempDir(), "hermes"), `[]`
				}
				for rel, body := range tc.files {
					if err := os.MkdirAll(filepath.Dir(filepath.Join(home, rel)), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(home, rel), []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if linked {
					if err := os.Symlink(home, box.Home()+"/.hermes"); err != nil {
						t.Fatal(err)
					}
				}
				if _, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: bridge, Env: tc.env}); !res.Success {
					t.Fatalf("linked %v: the run failed: %s", linked, res.Error)
				}
				if got := boxFile(t, box, box.Home()+"/observed.platforms"); got != want {
					t.Errorf("linked %v: the run's gateway connects %s, want %s", linked, got, want)
				}
				if got := boxFileIfAny(home + "/config.yaml"); linked && got != tc.files["config.yaml"] {
					t.Errorf("the linked home's config.yaml reads %s after the run, want it as it was", got)
				}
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
	return hermesGuardedWith(t, runner, box, nil)
}

// hermesGuardedWith is [hermesGuarded] of a run whose box is meant to hold logins,
// and beside them files of settings alone.
func hermesGuardedWith(t *testing.T, runner *executor.Runner, box sandbox.Sandbox, logins []string, beside ...string) (sandbox.Result, string, string) {
	t.Helper()
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Logins: logins, LoginFiles: slices.Concat(logins, beside), MCPServers: map[string]sandbox.MCPServer{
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

// A HERMES WITHOUT THE PACKAGE IT SPEAKS MCP THROUGH STARTS NO RUN THAT HAS AN MCP
// SERVER: Hermes would skip every server, the bridge too, and end as a success. The
// refusal names the package and the command that brings it, whatever else the box has
// wrong. A run with no server starts, and so does one whose `hermes` is not the
// launcher Hermes writes, which may look in another environment: that is said.
//
// Mutation: drop the check, refuse a run with no server, look under another `hermes`
// too, or say nothing there, and a case goes red.
func TestAHermesWithoutTheMCPPackageStartsNoRunWithAServer(t *testing.T) {
	t.Parallel()
	const refusal = "crewlet: the box's Hermes Agent has no Python package mcp, without which it runs none of the run's MCP " +
		"servers; run `hermes pm install`, which brings it, so the run does not start"
	const unlooked = "whether the box's Hermes Agent has the Python package mcp was not checked (its hermes command is not " +
		"the launcher Hermes Agent writes)"
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true}}
	for name, tc := range map[string]struct {
		servers map[string]sandbox.MCPServer
		plant   map[string]string
		wrapper bool
		want    string // refusal, unlooked, or empty for a run that starts with nothing said
	}{
		"the bridge": {servers: bridge, want: refusal},
		"a server the box brings too": {servers: bridge, want: refusal,
			plant: map[string]string{".hermes/config.yaml": `{"mcp_servers": {"crewlet": {"lazy": true}}}`}},
		"no server":                            {},
		"another hermes command":               {servers: bridge, wrapper: true, want: unlooked},
		"another hermes command and no server": {wrapper: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, bin := hermesGuardBoxAt(t)
			if err := os.Remove(filepath.Join(bin, "py", "mcp.py")); err != nil {
				t.Fatal(err)
			}
			if tc.wrapper {
				launcher, err := os.ReadFile(filepath.Join(bin, "hermes"))
				if err != nil {
					t.Fatal(err)
				}
				bare := strings.Replace(string(launcher), "import hermes_bootstrap; ", "", 1)
				if bare == string(launcher) {
					t.Fatal("the stand-in's launcher loads no hermes_bootstrap")
				}
				executor.WriteHostProgram(t, filepath.Join(bin, "hermes"), bare)
			}
			plant(t, box, tc.plant)
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: tc.servers})
			errs := boxFile(t, box, executor.PathsFor(box).Err())
			refused := strings.Contains(errs, "so the run does not start")
			if refused != (tc.want == refusal) || refused && res.Success || !strings.Contains(errs, tc.want) ||
				tc.want == "" && strings.Contains(errs, "package mcp") {
				t.Errorf("the run ended %v (%s), its error stream:\n%s\nwant it to say %q", res.Success, res.Error, errs, tc.want)
			}
		})
	}
}

// A CHECK OF THE BOX THAT CANNOT BE MADE IS SAID, AND TAKES NO OTHER WITH IT: what
// a release moved leaves its own part of the guard unjudged, named in the run's
// error stream and session record with why, and every other part still refuses.
// What the run's plugin loses to such a move is said too. A module that fails as it
// loads is that failure, never read as a move to an older place.
//
// Mutation: judge the parts as one, so the first failure ends them; say nothing of
// a part that failed; pass over any import error; ask only the guard's own names;
// say the words of any error.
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
		"a read that fails over what a file holds, never quoted": {moved: func(t *testing.T, bin string) {
			executor.HermesRenamed(t, bin, "hermes_cli/config.py", "read_raw_config")
			executor.HermesModule(t, bin, "hermes_cli/config.py", boxFileIfAny(bin+"/py/hermes_cli/config.py")+
				"def read_raw_config():\n    raise ValueError('invalid: a value of the file')\n")
		}, said: []string{"was not checked for a launch switch, a server switched off or its tools filtered (ValueError)"}},
		"the gateway's client gone": {moved: gone("hermes_cli/gateway_client.py"),
			said: []string{"a message sent during the run waits for its review, and a turn Hermes opens itself and never says is " +
				"over holds the run open, since this Hermes Agent has no hermes_cli.gateway_client"}},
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
		"plugins looked for in another place": {moved: func(t *testing.T, bin string) {
			executor.HermesModule(t, bin, "hermes_cli/plugins_discovery.py", boxStandIn(t, bin, "hermes_cli/plugins_discovery.py")+
				"def collect_directory_manifests():\n    return []\n")
		}, said: []string{"Hermes Agent does not list the run's plugin crewlet-runner, so its responses are not recorded, no note reaches it " +
			"while it works and no skill it loads is reported"}},
		"the registry of commands gone": {moved: gone("tools/process_registry.py"),
			said: []string{"a command the run leaves running ends with it, since this Hermes Agent has no terminal_backends.process_registry",
				"the agent may be told twice of a command's end, since this Hermes Agent has no terminal_backends.process_registry"}},
		"the registry's word on an end renamed": {moved: func(t *testing.T, bin string) {
			executor.HermesRenamed(t, bin, "tools/process_registry.py", "is_completion_consumed")
		}, said: []string{"the agent may be told twice of a command's end, since this Hermes Agent has no " +
			"tools.process_registry.ProcessRegistry.is_completion_consumed"}},
		"a logger gone": {moved: gone("agent/stream_diag.py"),
			said: []string{"a model request Hermes loses and sends again is not counted, since this Hermes Agent has no agent.stream_diag"}},
		"a loss's warning renamed": {moved: func(t *testing.T, bin string) {
			executor.HermesRenamed(t, bin, "agent/turn_recovery.py", "log_api_error_attempt")
		}, said: []string{"is not counted, since this Hermes Agent has no agent.turn_recovery.log_api_error_attempt"}},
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

// A HERMES RUN NEVER SWITCHES ITS PLUGIN ON OVER A PERSON'S DISABLE, at a box's
// first launch or one added after it, whether or not Hermes's reader of the box's
// files can be asked: the run is refused by the file and the key, the file left as
// it was. Where it cannot be asked and nothing disables the plugin, every launch
// starts. In a home of the run's own the file is its copy, named with the one it
// was copied from; the machine's own the guard refuses where the reader is gone.
//
// Mutation: look at the first launch alone; look for no disable where the reader
// is gone, or refuse every box there; name one of the two files, and a case goes red.
func TestAHermesRunNeverSwitchesItsPluginOnOverADisable(t *testing.T) {
	t.Parallel()
	const free, off = `{"plugins": {"disabled": ["other-plugin"]}}`, `{"plugins": {"enabled": ["crewlet-runner"], "disabled": ["crewlet-runner"]}}`
	for _, unread := range []bool{false, true} {
		for _, linked := range []bool{false, true} {
			t.Run(fmt.Sprintf("reader gone %v, linked %v", unread, linked), func(t *testing.T) {
				t.Parallel()
				runner, box, bin := hermesGuardBoxAt(t)
				if unread {
					executor.HermesRenamed(t, bin, "hermes_cli/config.py", "read_raw_config")
				}
				file := hermesConfigIn(t, box, linked, free)
				for launch := range 2 {
					if res, _, _ := hermesGuarded(t, runner, box); !res.Success {
						t.Fatalf("with nothing that disables the plugin launch %d did not start: %s", launch, res.Error)
					}
				}
				plant(t, box, map[string]string{".hermes/config.yaml": off})
				res, _, _ := hermesGuarded(t, runner, box)
				if want := file + ": its plugins.disabled names crewlet-runner"; res.Success || !strings.Contains(res.Error, want) {
					t.Errorf("the run ended %v: %s\nwant it refused for %q", res.Success, res.Error, want)
				}
				if now := boxFileIfAny(box.Home() + "/.hermes/config.yaml"); now != off {
					t.Errorf("the home's configuration became %s", now)
				}
				plant(t, box, map[string]string{".hermes/config.yaml": free,
					"system/config.yaml": `{"plugins": {"disabled": ["crewlet-runner"]}}`})
				if res, _, _ := hermesGuarded(t, runner, box); res.Success || !strings.Contains(res.Error, "plugins.disabled") {
					t.Errorf("with the plugin disabled for the machine the run ended %v: %s\nwant it refused for that", res.Success, res.Error)
				}
			})
		}
	}
}

// hermesConfigIn gives box a Hermes home with config, the home linked out of the
// box where linked, and returns how a refusal names that file: the run's copy and
// what it is a copy of, or the file itself.
func hermesConfigIn(t *testing.T, box sandbox.Sandbox, linked bool, config string) string {
	t.Helper()
	at := box.Home() + "/.hermes/config.yaml"
	if linked {
		if err := os.Symlink(t.TempDir(), box.Home()+"/.hermes"); err != nil {
			t.Fatal(err)
		}
	}
	if config != "" {
		plant(t, box, map[string]string{".hermes/config.yaml": config})
	}
	if linked {
		return executor.PathsFor(box).HermesRunHome() + "/config.yaml (a copy of " + at + ")"
	}
	return at
}

// A RUN SAYS WHOSE SIGN-IN IT USES WHERE THAT IS NOT THE COMPANY'S: its Hermes home
// is a link out of the box, and the box was meant to hold the company's Hermes login.
// Its record says it once, and its error stream, naming neither home nor login; a run
// handed no Hermes login says nothing, nor does one whose Hermes home is the box's
// own, its session store alone a link out of it. Where a file of that login alone is
// a link, it names the files the run was not given and what is there, none that it
// was given, and never whose sign-in it uses.
//
// Mutations, each red: say it of every linked home; of every run with a login; of
// any login handed; where only a file of the home leads out; on the error stream
// alone; name no file, or not those the box lacks, or one the box has; look for a
// link among the files that hold a login alone.
func TestARunSaysWhoseSignInItUsesWhereItIsNotTheCompanys(t *testing.T) {
	t.Parallel()
	const says = "this box's Hermes home is a link out of it, so the run uses the sign-in kept there, not the login the company set for the seat"
	const notGiven = "not given to the run, of the login the company set for the seat: "
	const link = " (a link there leads elsewhere, and Hermes finds what stands where it leads)"
	login := []string{".hermes/.env", ".hermes/auth.json"}
	for name, tc := range map[string]struct {
		home   bool     // the Hermes home is a link out of the box
		store  bool     // its state.db alone is
		links  []string // files of the login that are
		holds  []string // files of the login the box has
		logins []string
		beside []string // files of the login's seed that hold none
		says   int
		names  string // the files not given, "" for nothing said
	}{
		"a linked home and a company login":   {home: true, logins: login, says: 1},
		"a linked home and no login":          {home: true},
		"a linked home, another's login":      {home: true, logins: []string{".codex/auth.json"}},
		"the box's own home":                  {logins: login},
		"the box's own home, its store out":   {store: true, logins: login},
		"the box's own home, the login there": {holds: login, logins: login},
		"its .env a link": {links: login[:1], logins: login,
			names: ".hermes/.env" + link + ", .hermes/auth.json (not in this box)"},
		"its auth.json a link": {links: login[1:], logins: login,
			names: ".hermes/auth.json" + link + ", .hermes/.env (not in this box)"},
		"its .env a link, the rest there": {links: login[:1], holds: login[1:], logins: login, names: ".hermes/.env" + link},
		"both links":                      {links: login, logins: login, names: ".hermes/.env" + link + ", .hermes/auth.json" + link},
		"its .env a link and no login":    {links: login[:1]},
		"its .env a link, settings alone": {links: login[:1], logins: login[1:], beside: login[:1],
			names: ".hermes/auth.json (not in this box), since .hermes/.env is a link that leads elsewhere and a login's files are given whole or not at all"},
		"its .env a link, settings alone, the login there": {links: login[:1], holds: login[1:], logins: login[1:], beside: login[:1]},
		"its .env a link, settings alone and no login":     {links: login[:1], beside: login[:1]},
		"both links, its .env settings alone":              {links: login, logins: login[1:], beside: login[:1], names: ".hermes/auth.json" + link},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := hermesGuardBox(t)
			hermesConfigIn(t, box, tc.home, `{"model": "home-model"}`)
			if tc.store {
				if err := os.Symlink(filepath.Join(t.TempDir(), "state.db"), box.Home()+"/.hermes/state.db"); err != nil {
					t.Fatal(err)
				}
			}
			person := t.TempDir()
			content := map[string]string{login[0]: "KEY=1\n", login[1]: "{}"}
			for _, rel := range tc.links {
				at := filepath.Join(person, filepath.Base(rel))
				if err := errors.Join(os.WriteFile(at, []byte(content[rel]), 0o600),
					os.Symlink(at, filepath.Join(box.Home(), rel))); err != nil {
					t.Fatal(err)
				}
			}
			for _, rel := range tc.holds {
				plant(t, box, map[string]string{rel: content[rel]})
			}
			res, errs, record := hermesGuardedWith(t, runner, box, tc.logins, tc.beside...)
			if !res.Success {
				t.Fatalf("the run failed: %s", res.Error)
			}
			if fi, err := os.Lstat(executor.PathsFor(box).HermesRunHome()); err != nil || fi.IsDir() != (tc.home || tc.store || slices.Contains(tc.links, login[0])) {
				t.Fatalf("the run's own Hermes home is %v (%v), so this case shows nothing", fi, err)
			}
			if got := strings.Count(record, says); got != tc.says {
				t.Errorf("the run's record says whose sign-in it uses %d times, want %d:\n%s", got, tc.says, record)
			}
			if got := strings.Count(errs, says); got != tc.says {
				t.Errorf("the run's error stream says it %d times, want %d:\n%s", got, tc.says, errs)
			}
			var want []string
			if tc.names != "" {
				want = []string{tc.names}
			}
			for where, said := range map[string]string{"record": record, "error stream": errs} {
				var got []string // each such message to its end, the record joining them by "; "
				for _, message := range strings.Split(strings.ReplaceAll(said, "; ", "\n"), "\n") {
					if _, names, ok := strings.Cut(message, notGiven); ok {
						got = append(got, names)
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("the run's %s names the files not given as %q, want %q:\n%s", where, got, want, said)
				}
			}
		})
	}
}

// A HOME'S CONFIG.YAML THAT DOES NOT READ REFUSES THE RUN AS IT STANDS:
// nothing adds the plugin's name to that file until it reads, and the person's file
// keeps its bytes; once it is mended the next run starts.
//
// Mutation: add the name before the file is known to read; name the copy without
// its source.
func TestAHermesRunLeavesAConfigThatDoesNotReadAsItIs(t *testing.T) {
	t.Parallel()
	const broken = `{"model": "home-model", "plugins": {"enabled": ["other-plugin"]`
	for _, linked := range []bool{false, true} {
		runner, box := hermesGuardBox(t)
		file := hermesConfigIn(t, box, linked, broken)
		res, _, _ := hermesGuarded(t, runner, box)
		if want := file + " does not read as YAML at line "; res.Success || !strings.Contains(res.Error, want) {
			t.Errorf("linked %v: the run ended %v: %s\nwant it refused for %q", linked, res.Success, res.Error, want)
		}
		if now := boxFileIfAny(box.Home() + "/.hermes/config.yaml"); now != broken {
			t.Errorf("linked %v: the home's configuration became %s", linked, now)
		}
		if linked {
			if now := boxFile(t, box, executor.PathsFor(box).HermesRunHome()+"/config.yaml"); now != broken {
				t.Errorf("the run's copy became %s", now)
			}
		}
		plant(t, box, map[string]string{".hermes/config.yaml": broken + "}}"})
		if res, _, _ := hermesGuarded(t, runner, box); !res.Success {
			t.Errorf("linked %v: with the file mended the run failed: %s", linked, res.Error)
		}
	}
}

// A COPY OF THE LINKED CONFIG.YAML A RUN LEFT UNREADABLE IS MADE ANEW, the run's
// record saying what went with it, so it costs the box no later run; the linked file
// is as it was. A toolset switched off in that copy goes with it, and no record says
// it stays off.
//
// Mutations, each red: refuse the run; make it anew unsaid; leave what was kept of
// the copy's words.
func TestAHermesConfigurationARunLeftUnreadableIsCopiedAnew(t *testing.T) {
	t.Parallel()
	runner, box := hermesGuardBox(t)
	const theirs = `{"model": "home-model"}`
	file := hermesConfigIn(t, box, true, theirs)
	if res, _, _ := hermesGuarded(t, runner, box); !res.Success {
		t.Fatalf("the first run failed: %s", res.Error)
	}
	copied := executor.PathsFor(box).HermesRunHome() + "/config.yaml"
	want := boxFile(t, box, copied)
	set := func(config string) {
		t.Helper()
		if err := os.WriteFile(copied, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	set(`{"model": "home-model", "agent": {"disabled_toolsets": ["moa"]}}`)
	if res, _, _ := hermesGuarded(t, runner, box); !res.Success {
		t.Fatalf("the run with a toolset off in the copy failed: %s", res.Error)
	}
	if kept := boxFile(t, box, executor.PathsFor(box).HermesLastWord()); !strings.Contains(kept, `"moa"`) {
		t.Fatalf("what is kept of the copy's words reads %s, want the toolset off in it", kept)
	}
	set(`{"model": "m"`)
	for _, said := range []bool{true, false} {
		res, _, record := hermesGuarded(t, runner, box)
		if anew := strings.Contains(record, file+" could not be read, so it was made anew from the linked one, without what was set in it"); !res.Success || anew != said {
			t.Errorf("the run ended %v (%s), its record saying the copy was made anew: %v, want %v:\n%s", res.Success, res.Error, anew, said, record)
		}
		if strings.Contains(record, "no longer holds") {
			t.Errorf("the record states a toolset of the copy that went:\n%s", record)
		}
		if got := boxFile(t, box, copied); got != want {
			t.Errorf("the copy reads %s, want %s", got, want)
		}
	}
	if got := boxFileIfAny(box.Home() + "/.hermes/config.yaml"); got != theirs {
		t.Errorf("the linked file became %s", got)
	}
}

// A CONFIG.YAML THE PLUGIN'S NAME CANNOT BE WRITTEN IN REFUSES THE RUN WITH THE WAY
// OUT, as on a mount to read alone: the file, why, and the name to add by hand.
//
// Mutation: leave the failed write unanswered.
func TestAHermesConfigurationThatCannotBeWrittenRefusesTheRunNamingWhatToAdd(t *testing.T) {
	t.Parallel()
	for _, linked := range []bool{false, true} {
		runner, box, bin := hermesGuardBoxAt(t)
		file := hermesConfigIn(t, box, linked, `{"model": "home-model"}`)
		executor.HermesModule(t, bin, "utils/__init__.py", boxStandIn(t, bin, "utils/__init__.py")+
			"def atomic_write_text(path, content, **more):\n    raise OSError(30, 'Read-only file system')\n")
		res, _, _ := hermesGuarded(t, runner, box)
		if want := file + " cannot be written (OSError: [Errno 30] Read-only file system) (add crewlet-runner to the list plugins.enabled there by hand)"; res.Success || !strings.Contains(res.Error, want) {
			t.Errorf("linked %v: the run ended %v: %s\nwant it refused for %q", linked, res.Success, res.Error, want)
		}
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
