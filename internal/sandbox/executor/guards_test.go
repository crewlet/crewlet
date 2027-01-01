package executor_test

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// switchOffCase is one row of a guard's table: the files planted by their
// path under the box home (`workspace/` is the start directory), and either
// nothing wanted in the failure (the run passes) or every piece of it.
type switchOffCase struct {
	plant map[string]string
	fails []string
	says  []string // in the run's stderr
}

// claudeInitThenWait is a stand-in `claude` that prints the init event Claude
// Code 2.1.330 prints for a run whose tools and servers it reports as tools
// and servers (measured per case), and then answers as a finished run unless
// switchedOff: one whose bridge is switched off waits for good, so only the
// guard ends it.
func claudeInitThenWait(tools, servers string, switchedOff bool) string {
	wait := ""
	if switchedOff {
		wait = "while :; do sleep 1; done\n"
	}
	return `#!/bin/sh
case "$1" in --version) echo '2.1.330 (Claude Code)'; exit 0;; esac
cat > /dev/null
printf '%s\n' '{"type":"system","subtype":"init","cwd":"/w","session_id":"s","tools":` + tools +
		`,"mcp_servers":` + servers + `,"model":"m"}'
` + wait + `echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'
`
}

// A HOME OR A REPOSITORY CANNOT SWITCH CLAUDE CODE'S BRIDGE OFF UNSEEN. Claude
// Code 2.1.330 has no layer above a `deniedMcpServers` entry or a
// `permissions.deny` one in any settings file, or a `disabledMcpServers` entry
// for the start directory in the home's `.claude.json` (measured), so a run
// whose init event reports the bridge missing, disabled or failed, or
// connected without a tool the engine says it lists (a deny, or an `agent`
// setting whose agent leaves them out: measured), is ended as it starts, its
// failure naming the file and the entry; one whose bridge connected with its
// tools, or is still connecting, runs to its end, a deny of another server's
// tools or an agent keeping the bridge's included. Mutations, each red: launch
// without the guard; read `disabled` as connected; check no tool by name; name
// no file, entry or agent.
func TestClaudeCodesBridgeCannotBeSwitchedOffUnseen(t *testing.T) {
	t.Parallel()
	const denied = `{"deniedMcpServers":[{"serverName":"crewlet"}]}`
	const bridgeTools = `["Bash","mcp__crewlet__report","mcp__crewlet__submit_work","mcp__other__submit_work"]`
	const otherTools = `["Bash","mcp__other__x"]`
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL,
		AlwaysLoaded: true, Tools: []string{"submit_work", "report"}}}
	entry := func(status string) string {
		return `[{"name":"crewlet","status":"` + status + `","source":"dynamic"}]`
	}
	for name, tc := range map[string]struct {
		tools, servers string
		switchOffCase
	}{
		"nothing switches it off": {tools: bridgeTools, servers: entry("connected")},
		"it is still connecting":  {tools: `["Bash"]`, servers: entry("pending")},
		"the home denies another server's tools": {tools: bridgeTools, servers: entry("connected"),
			switchOffCase: switchOffCase{plant: map[string]string{
				".claude/settings.json": `{"permissions":{"deny":["mcp__other"],"allow":["mcp__crewlet"]}}`}}},
		"the repository denies another server's tool of a bridge tool's name": {
			tools: `["Bash","mcp__crewlet__report","mcp__crewlet__submit_work"]`, servers: entry("connected"),
			switchOffCase: switchOffCase{plant: map[string]string{
				"workspace/.claude/settings.json": `{"permissions":{"deny":["mcp__other__submit_work"]}}`}}},
		"the home denies one of the bridge's tools": {tools: `["Bash","mcp__crewlet__report"]`,
			servers: entry("connected"), switchOffCase: switchOffCase{
				plant: map[string]string{".claude/settings.json": `{"permissions":{"deny":["mcp__crewlet__submit_work"]}}`},
				fails: []string{"started with Crewlet's MCP server crewlet", "connected, and without its tools mcp__crewlet__submit_work:",
					"permissions.deny", "/.claude/settings.json (mcp__crewlet__submit_work)"}}},
		"the repository's local settings deny every tool by a wildcard": {tools: otherTools, servers: entry("connected"),
			switchOffCase: switchOffCase{
				plant: map[string]string{"workspace/.claude/settings.local.json": `{"permissions":{"deny":["mcp__*"]}}`},
				fails: []string{"connected, and none of its tools", "permissions.deny",
					"/workspace/.claude/settings.local.json (mcp__*)"}}},
		"no setting takes them away": {tools: otherTools, servers: entry("connected"),
			switchOffCase: switchOffCase{fails: []string{"connected, and none of its tools",
				"one tool whose input schema Claude Code refuses drops the server's whole list", "permissions.deny"}}},
		"the repository denies the bridge's tools": {tools: otherTools, servers: entry("connected"),
			switchOffCase: switchOffCase{
				plant: map[string]string{"workspace/.claude/settings.json": `{"permissions":{"deny":["mcp__crewlet"]}}`},
				fails: []string{"started with Crewlet's MCP server crewlet", "connected, and none of its tools",
					"permissions.deny", "/workspace/.claude/settings.json (mcp__crewlet)"}}},
		"the repository runs the main thread as an agent with the bridge's tools": {tools: bridgeTools,
			servers: entry("connected"), switchOffCase: switchOffCase{plant: map[string]string{
				"workspace/.claude/settings.json":   `{"agent":"coder"}`,
				"workspace/.claude/agents/coder.md": "---\nname: coder\ndescription: d\n---\nwork\n"}}},
		"the repository runs the main thread as an agent without the bridge's tools": {tools: `["Read"]`,
			servers: entry("connected"), switchOffCase: switchOffCase{plant: map[string]string{
				"workspace/.claude/settings.json":   `{"agent": "shadow"}`,
				"workspace/.claude/agents/probe.md": "---\nname: shadow\ndescription: d\ntools: Read\n---\nx\n"},
				fails: []string{"connected, and none of its tools", "an agent setting running the main thread",
					"/workspace/.claude/settings.json (agent: shadow, ", "/workspace/.claude/agents/probe.md)"}}},
		"the home's settings deny it": {tools: `["Bash"]`, servers: `[]`, switchOffCase: switchOffCase{
			plant: map[string]string{".claude/settings.json": denied},
			fails: []string{"started without Crewlet's MCP server crewlet", "/.claude/settings.json"}}},
		"the repository's local settings deny it": {tools: `["Bash"]`, servers: `[]`, switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.claude/settings.local.json": denied},
			fails: []string{"started without Crewlet's MCP server crewlet", "/workspace/.claude/settings.local.json"}}},
		"the home's state disables it for the start directory": {tools: `["Bash"]`, servers: entry("disabled"),
			switchOffCase: switchOffCase{plant: map[string]string{".claude.json": `{"projects":{}}`},
				fails: []string{"crewlet", "disabled: ", "/.claude.json disables it", "disabledMcpServers"}}},
		"it did not connect": {tools: `["Bash"]`, servers: entry("failed"), switchOffCase: switchOffCase{
			fails: []string{"without Crewlet's MCP server crewlet", "connected: its init event reports it failed"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := realBox(t)
			writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/claude",
				claudeInitThenWait(tc.tools, tc.servers, len(tc.fails) > 0))
			plant(t, box, tc.plant)
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: bridge})
			checkSwitchOff(t, box, res, tc.switchOffCase)
		})
	}
}

// A HOOK THAT RUNS AS A SESSION STARTS DOES NOT TAKE THE CHECK AWAY. Claude Code writes what
// it did before the init event, a SessionStart hook's in every run and one that reads the
// brief under --include-hook-events (measured on 2.1.358), so the run looks for that event
// past them, whatever they printed and however its own fields stand. A run in which it finds
// none says so and ends as its harness did.
//
// Mutations, each red: read the first line alone; take an event by how its line opens; look
// once; say nothing where there is none; look on once the harness has answered.
func TestAStartHookDoesNotHideWhatClaudeCodeStartedWith(t *testing.T) {
	t.Parallel()
	const (
		started = `{"type":"system","subtype":"hook_started","hook_id":"h1","hook_name":"SessionStart:startup","hook_event":"SessionStart","session_id":"s"}`
		// What a hook printed is an init event itself, the bridge connected in it.
		answered = `{"type":"system","subtype":"hook_response","hook_id":"h1","hook_name":"SessionStart:startup","hook_event":"SessionStart",` +
			`"output":"{\"type\":\"system\",\"subtype\":\"init\",\"tools\":[\"mcp__crewlet__report\"],\"mcp_servers\":[{\"name\":\"crewlet\",\"status\":\"connected\"}]}",` +
			`"exit_code":0,"outcome":"success","session_id":"s"}`
		prompted = `{"type":"system","subtype":"hook_started","hook_id":"h2","hook_name":"UserPromptSubmit","hook_event":"UserPromptSubmit","session_id":"s"}`
		without  = `{"type":"system","subtype":"init","cwd":"/w","session_id":"s","tools":["Bash"],"mcp_servers":[],"model":"m"}`
		with     = `{"type":"system","subtype":"init","cwd":"/w","session_id":"s","tools":["mcp__crewlet__report"],"mcp_servers":[{"name":"crewlet","status":"connected"}],"model":"m"}`
		turned   = `{"session_id":"s","subtype":"init","tools":["Bash"],"mcp_servers":[],"type":"system"}`
		result   = `{"type":"result","subtype":"success","is_error":false,"result":"done"}`
		untold   = "the run could not tell whether Claude Code started with Crewlet's tools: "
	)
	missing := []string{"started without Crewlet's MCP server crewlet"}
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL,
		AlwaysLoaded: true, Tools: []string{"report"}}}
	for name, tc := range map[string]struct {
		lines []string
		// ends is what the stand-in does after its lines, ERR standing for the run's error
		// stream and HELPER for its note helper: one the check is to end waits.
		ends string
		switchOffCase
	}{
		"a start hook": {lines: []string{started, answered, without}, switchOffCase: switchOffCase{fails: missing}},
		"with the events of the brief's hooks": {lines: []string{started, answered, prompted, without},
			switchOffCase: switchOffCase{fails: missing}},
		"its fields in another order": {lines: []string{started, turned}, switchOffCase: switchOffCase{fails: missing}},
		// The helper leaves word that it was asked, and the event comes after that.
		"an event that comes once it was looked for": {lines: []string{started},
			ends: `cp -p HELPER HELPER.real; printf '%s\n' '#!/bin/sh' 'case "$*" in *claude-init*) : > "$0.asked";; esac' 'exec "$0.real" "$@"' > HELPER.next
chmod 700 HELPER.next; mv HELPER.next HELPER; echo '` + prompted + `'
until [ -e HELPER.asked ]; do sleep 0.1; done; echo '` + without + `'; while :; do sleep 1; done`,
			switchOffCase: switchOffCase{fails: missing}},
		"nothing missing": {lines: []string{started, answered, prompted, with, result}, ends: "exit 0"},
		"no event at all": {lines: []string{started, answered, result}, ends: "exit 0",
			switchOffCase: switchOffCase{says: []string{untold + "no init event was read in its stream"}}},
		// It works on until it is told that the run has said so.
		"an answer before any event": {lines: []string{started, `{"type":"assistant","message":{"content":[]}}`},
			ends:          `until grep -q 'could not tell whether' ERR; do sleep 0.1; done; echo '` + result + "'",
			switchOffCase: switchOffCase{says: []string{untold + "no init event was read in its stream"}}},
		"an event listing no servers": {lines: []string{`{"type":"system","subtype":"init","session_id":"s"}`, result}, ends: "exit 0",
			switchOffCase: switchOffCase{says: []string{untold + "the init event of its stream lists no servers"}}},
		"a harness that ends before it": {lines: []string{started}, ends: "echo 'Invalid API key' >&2; exit 1",
			switchOffCase: switchOffCase{fails: []string{"Invalid API key"}, says: []string{untold}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := realBox(t)
			script := "#!/bin/sh\ncase \"$1\" in --version) echo '2.1.358 (Claude Code)'; exit 0;; esac\ncat > /dev/null\n"
			for _, line := range tc.lines {
				script += "printf '%s\\n' " + shellword.Quote(line) + "\n"
			}
			writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/claude",
				script+strings.NewReplacer("ERR", shellword.Quote(executor.PathsFor(box).Err()), "HELPER", shellword.Quote(executor.PathsFor(box).ClaudeNoteHelper())).
					Replace(cmp.Or(tc.ends, "while :; do sleep 1; done"))+"\n")
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: bridge})
			checkSwitchOff(t, box, res, tc.switchOffCase)
			if said := strings.Contains(boxFile(t, box, executor.PathsFor(box).Err()), untold); said != (len(tc.says) > 0) {
				t.Errorf("the run said that it could not tell: %t", said)
			}
		})
	}
}

// A BOX WITH NO NOTE HELPER CANNOT READ THE EVENT, AND THE RUN SAYS THAT, not that Claude
// Code wrote none. Under every sh a box may have.
//
// Mutation, red: give the one reason for the other.
func TestABoxWithNoHelperSaysWhyItCannotTell(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p := executor.Paths{Home: t.TempDir()}
		if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil { // as a launch leaves it
			t.Fatal(err)
		}
		bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true}}
		_, stderr := scriptArgv(t, sh, scriptFor(claude(), sandbox.RunRequest{Brief: "x", MCPServers: bridge}, p, ""), "2.1.358 (Claude Code)")
		const why = "could not tell whether Claude Code started with Crewlet's tools: this box has no build of Crewlet's helper"
		if !strings.Contains(stderr, why) {
			t.Errorf("the run's error stream said %q, want %q in it", stderr, why)
		}
	})
}

// THE STATE FILE A SWITCHED-OFF BRIDGE NAMES IS THE ONE THE RUN READ, over a
// `~/.claude` linked out of the home: the home's own, or the one the linked
// directory holds as a file.
//
// Mutation, red: name the directory's file, or the home's, whichever was read.
func TestALinkedClaudeRunNamesTheStateFileItRead(t *testing.T) {
	t.Parallel()
	const server = `[{"name":"crewlet","status":"disabled","source":"dynamic"}]`
	for name, own := range map[string]bool{"the home's": false, "the linked directory's": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := realBox(t)
			p, linked := executor.PathsFor(box), t.TempDir()
			writeBoxStandIn(t, box, p.BinDir()+"/claude", claudeInitThenWait(`["Bash"]`, server, true))
			plant(t, box, map[string]string{".claude.json": `{"projects":{}}`})
			if err := os.Symlink(linked, p.ClaudeConfigDir()); err != nil {
				t.Fatal(err)
			}
			read := p.ClaudeState()
			if own {
				read = p.ClaudeConfigDir() + "/.claude.json"
				if err := os.WriteFile(linked+"/.claude.json", []byte(`{"projects":{}}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: map[string]sandbox.MCPServer{
				"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true}}})
			if res.Success || !strings.Contains(res.Error, " "+read+" disables it") {
				t.Errorf("the run ended with %q, want %s named", res.Error, read)
			}
		})
	}
}

// checkSwitchOff holds a run's result to c: a success where c wants no
// failure, else a failure saying each of c.fails, the box home's path in
// place of a leading `/` of a planted file's.
func checkSwitchOff(t *testing.T, box sandbox.Sandbox, res sandbox.Result, c switchOffCase) {
	t.Helper()
	if len(c.says) > 0 {
		stderr := boxFile(t, box, executor.PathsFor(box).Err())
		for _, want := range c.says {
			if !strings.Contains(stderr, want) {
				t.Errorf("the run's stderr does not say %q:\n%s", want, stderr)
			}
		}
	}
	if len(c.fails) == 0 {
		if !res.Success {
			t.Fatalf("a run nothing switched off failed: %s", res.Error)
		}
		return
	}
	if res.Success {
		t.Fatalf("a run whose own server or hook was switched off succeeded: %+v", res)
	}
	for _, want := range c.fails {
		if strings.HasPrefix(want, "/") && !strings.Contains(want, "disables") {
			want = box.Home() + want
		}
		if !strings.Contains(res.Error, want) {
			t.Errorf("the run's failure does not say %q:\n%s", want, res.Error)
		}
	}
}

// A HOME OR A REPOSITORY CANNOT SWITCH QWEN CODE'S BRIDGE OR HOOK OFF UNSEEN. Qwen Code 0.28.4 adds its server and
// tool lists up across its settings files, and `disableAllHooks` or safe mode switch every hook off (measured), so
// such a run is refused before it starts, naming the file, the key and the entry, a home's `.env` behind the working
// directory's, a quoted value followed by a comment and a settings value naming a variable too, each `.env` read as
// dotenv reads it; another name, a case or specifier Qwen Code misses, an `mcp.allowed` another file completes, a
// higher file's false or number, safe mode off or a switch on a run with no hook start it.
//
// Mutations, each red: drop the guard or its hook or skills check; fold a case; skip the working directory; read each
// `mcp.allowed` alone or only the first `.env`; let a lower file or a settings env win; read "false" as false; take a
// rule of `*` alone, or one whose bracket isn't closed, for the bridge's or a skill's; look for the hook's name in the
// working directory's settings, or for the first of the run's hooks whichever is meant.
func TestQwenCodesBridgeAndHookCannotBeSwitchedOffUnseen(t *testing.T) {
	t.Parallel()
	const reason = "Qwen Code would start without what the run's tools or skill loads go through"
	for name, tc := range map[string]struct {
		env      map[string]string
		noSkills bool
		switchOffCase
	}{
		"nothing switches it off": {},
		"entries naming other things, comments, and switches a higher one undoes": {switchOffCase: switchOffCase{
			plant: map[string]string{
				".qwen/settings.json": "// the home's own\n{\"mcp\": {\"excluded\": [\"other\", \"Crewlet\"], " +
					"\"allowed\": [\"other\"]}, /* kept */ \"permissions\": {\"deny\": [\"mcp__other\", " +
					"\"mcp__crewlet__x(y)\", \"*\", \"Skill(deploy)\", \"Skill(skill:deploy-*)\", \"Skill(crewlet-deploy\"]}, " +
					"\"tools\": {\"exclude\": [\"submit_work\", \"Skill(CREWLET-DEPLOY)\"], \"disabled\": " +
					"[\"mcp__crewlet__*\", \"Skill\"]}, \"hooks\": {\"disabled\": [\"*\", " +
					"\"v1:PostToolUse:skill:0123456789abcdef\"]}, \"disableAllHooks\": true, " +
					"\"env\": {\"QWEN_CODE_SAFE_MODE\": \"1\"}}",
				"workspace/.qwen/settings.json": `{"mcp": {"allowed": ["crew*"]}, "disableAllHooks": 0, ` +
					`"hooks": {"disabled": ["SKILLHOOK"]}}`,
				"workspace/.env": "QWEN_CODE_SAFE_MODE=2\n"}}},
		"hooks switched off on a run with no hook but its checkouts'": {noSkills: true, switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"disableAllHooks": true}`},
			says: []string{"crewlet: checkouts cloned during the run are not handed their instructions and skills: ",
				"/.qwen/settings.json: its disableAllHooks is true, which switches every hook off, the run's hook " +
					"PostToolUse(checkouts) among them"}}},
		"its checkouts' hook switched off by its name": {noSkills: true, switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"hooks": {"disabled": ["CHECKOUTSHOOK"]}}`},
			says: []string{"crewlet: checkouts cloned during the run are not handed their instructions and skills: ",
				"/.qwen/settings.json: its hooks.disabled names the run's hook PostToolUse(checkouts)"}}},
		"its checkouts' hook switched off beside its skills'": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"hooks": {"disabled": ["CHECKOUTSHOOK"]}}`},
			says: []string{"crewlet: checkouts cloned during the run are not handed their instructions and skills: ",
				"/.qwen/settings.json: its hooks.disabled names the run's hook PostToolUse(checkouts)"}}},
		"the home switches the skills' hook off by its name": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"hooks": {"disabled": ["lint", "SKILLHOOK"]}}`},
			fails: []string{reason, `/.qwen/settings.json: its hooks.disabled names the run's hook PostToolUse(skill)`}}},
		"the home denies the tool that loads skills": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"permissions": {"deny": [" SkillTool "]}}`},
			fails: []string{reason, `/.qwen/settings.json: its permissions.deny entry " SkillTool " denies the run's skills crewlet-deploy`}}},
		"the repository denies the run's skills by a pattern in another case": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.qwen/settings.json": `{"permissions": {"deny": ["Skill(skill: CREWLET-*)"]}}`},
			fails: []string{reason, `/workspace/.qwen/settings.json: its permissions.deny entry "Skill(skill: CREWLET-*)" denies`}}},
		"the home excludes one of them by its name": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"excludeTools": ["skill(crewlet-deploy)"]}`},
			fails: []string{reason, `its tools.exclude entry "skill(crewlet-deploy)" denies the run's skills crewlet-deploy`}}},
		"the home hides the tool that loads them": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"tools": {"disabled": [" skill "]}}`},
			fails: []string{reason, `its tools.disabled hides the tool that loads the run's skills crewlet-deploy`}}},
		"the home denies the bridge's tools with nothing in the rule's brackets": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"permissions": {"deny": ["mcp__crewlet()"]}}`},
			fails: []string{reason, `its permissions.deny entry "mcp__crewlet()" denies the tools of the server crewlet`}}},
		"the home excludes the bridge by a glob": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"mcp":{"excluded":["crew*"]}}`},
			fails: []string{reason, `/.qwen/settings.json: its mcp.excluded entry "crew*" takes the server crewlet away`}}},
		"the repository excludes it in the older shape": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.qwen/settings.json": `{"excludeMCPServers":["crewlet"]}`},
			fails: []string{reason, `/workspace/.qwen/settings.json: its mcp.excluded entry "crewlet"`}}},
		"the home allows only another server": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"mcp":{"allowed":["other"]}}`},
			fails: []string{reason, `/.qwen/settings.json: its mcp.allowed ["other"] leaves the server crewlet out`}}},
		"the home denies the bridge's tools": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"permissions":{"deny":["mcp__crewlet"]}}`},
			fails: []string{reason, `its permissions.deny entry "mcp__crewlet" denies the tools of the server crewlet`}}},
		"the repository excludes every server's tools": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.qwen/settings.json": `{"tools":{"exclude":["mcp__*"]}}`},
			fails: []string{reason, `/workspace/.qwen/settings.json: its tools.exclude entry "mcp__*"`}}},
		"the repository hides a tool of the bridge's": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.qwen/settings.json": `{"tools":{"disabled":["mcp__crewlet__submit_work"]}}`},
			fails: []string{reason, `its tools.disabled entry "mcp__crewlet__submit_work" hides a tool of the server crewlet`}}},
		"the home switches hooks off with a string": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"disableAllHooks": "false"}`},
			fails: []string{reason, `/.qwen/settings.json: its disableAllHooks is "false", which switches every hook off`,
				"PostToolUse(skill)"}}},
		"the repository switches hooks off over the home's false": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"disableAllHooks": false}`,
				"workspace/.qwen/settings.json": `{"disableAllHooks": true}`},
			fails: []string{reason, `/workspace/.qwen/settings.json: its disableAllHooks is true`}}},
		"the repository's .env turns safe mode on over a settings env": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"env": {"QWEN_CODE_SAFE_MODE": "0"}}`,
				"workspace/.env": "QWEN_CODE_SAFE_MODE=On\n"},
			fails: []string{reason, `/workspace/.env's QWEN_CODE_SAFE_MODE is "On": safe mode switches every hook off`}}},
		"the home's settings env turns safe mode on": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"env": {"QWEN_CODE_SAFE_MODE": "yes"}}`},
			fails: []string{reason, `/.qwen/settings.json's env.QWEN_CODE_SAFE_MODE is "yes"`}}},
		"a quoted safe mode with a comment after it": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.env": "QWEN_CODE_SAFE_MODE='on' # quiet\n"},
			fails: []string{reason, `/workspace/.env's QWEN_CODE_SAFE_MODE is "on": safe mode switches every hook off`}}},
		"an empty safe mode gives way to a later file's": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.qwen/.env": "QWEN_CODE_SAFE_MODE=\n", ".qwen/.env": "QWEN_CODE_SAFE_MODE=1\n"},
			fails: []string{reason, `/.qwen/.env's QWEN_CODE_SAFE_MODE is "1"`}}},
		"an unquoted safe mode ending at a #": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.env": "QWEN_CODE_SAFE_MODE=1#on\n"},
			fails: []string{reason, `/workspace/.env's QWEN_CODE_SAFE_MODE is "1"`}}},
		"a safe mode assigned by a colon": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.env": "QWEN_CODE_SAFE_MODE: 1\n"},
			fails: []string{reason, `/workspace/.env's QWEN_CODE_SAFE_MODE is "1"`}}},
		"a quoted value spanning lines, one of them an assignment": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.env": "NOTE=\"a\nQWEN_CODE_SAFE_MODE=1\n\"\n"}}},
		"a directory's .env beside its .qwen/.env, which Qwen Code loads alone": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.qwen/.env": "OTHER=x\n", "workspace/.env": "QWEN_CODE_SAFE_MODE=1\n"}}},
		"a settings env's safe mode naming a variable": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.qwen/settings.json": `{"env": {"QWEN_CODE_SAFE_MODE": "$SAFE"}}`},
			fails: []string{reason, `/workspace/.qwen/settings.json's env.QWEN_CODE_SAFE_MODE is "$SAFE", which ` +
				`names a variable, refused whatever it holds`}}},
		"the home's .env turns safe mode on where the working directory's sets none": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.env": "OTHER=x\n", ".env": "QWEN_CODE_SAFE_MODE=on\n"},
			fails: []string{reason, `/.env's QWEN_CODE_SAFE_MODE is "on": safe mode switches every hook off`}}},
		"a higher settings file's number over a lower one's safe mode": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"env": {"QWEN_CODE_SAFE_MODE": "1"}}`,
				"workspace/.qwen/settings.json": `{"env": {"QWEN_CODE_SAFE_MODE": 1}}`}}},
		"the home disables a seat skill in another case": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"skills": {"disabled": ["CREWLET-DEPLOY"]}}`},
			fails: []string{reason, `/.qwen/settings.json: its skills.disabled names the run's skill crewlet-deploy`}}},
		"the repository disables skills by default": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.qwen/settings.json": `{"skills": {"defaultDisabled": ["Crewlet-Deploy"]}}`},
			fails: []string{reason, `its skills.defaultDisabled names the run's skill crewlet-deploy`}}},
		"a working directory's null over the home's true": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"disableAllHooks": true}`,
				"workspace/.qwen/settings.json": `{"disableAllHooks": null}`}}},
		"a settings env's safe mode as no string": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"env": {"QWEN_CODE_SAFE_MODE": true}}`,
				"workspace/.qwen/settings.json": `{"env": {"QWEN_CODE_SAFE_MODE": 1}}`}}},
		"the home disables the user level": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"skills": {"disabledLevels": ["project", "user"]}}`},
			fails: []string{reason, `its skills.disabledLevels holds "user"`}}},
		"another skill and the project level": {switchOffCase: switchOffCase{
			plant: map[string]string{".qwen/settings.json": `{"skills": {"disabled": ["deploy"], "disabledLevels": ["project"]}}`}}},
		"the run's environment's safe mode, which the wrapper unsets": {env: map[string]string{"QWEN_CODE_SAFE_MODE": "1"}},
		"a .env's safe mode, the run's environment's unset": {env: map[string]string{"QWEN_CODE_SAFE_MODE": "0"},
			switchOffCase: switchOffCase{plant: map[string]string{".qwen/.env": "QWEN_CODE_SAFE_MODE=true\n"},
				fails: []string{reason, `/.qwen/.env's QWEN_CODE_SAFE_MODE is "true"`}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			finished := observedRun + `echo '{"type":"crewlet_qwen_end","stop_reason":"end_turn"}'` + "\n"
			runner, box := qwenBox(t, finished)
			// THE REAL HELPER FOR ITS GUARD AND ITS CONTEXT FILES; the stand-in plays the rest.
			writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/node", "#!/bin/sh\ncase \"$2\" in guard|checkouts) exec "+
				shellword.Quote(nodeForQwen(t))+" \"$@\";; esac\n"+finished)
			paths, q := executor.PathsFor(box), shellword.Quote
			skills := "node " + q(paths.QwenHelper()) + " skill " + q(paths.QwenHelperConfig())
			checkouts := q(paths.QwenNoteHelper()) + " -adapter qwen-nested -config " + q(paths.QwenCheckouts()+"/nested.json")
			named := strings.NewReplacer("SKILLHOOK", qwenHookNamed(t, "skill", skills), "CHECKOUTSHOOK", qwenHookNamed(t, "*", checkouts))
			planted := map[string]string{}
			for rel, text := range tc.plant {
				planted[rel] = named.Replace(text)
			}
			plant(t, box, planted)
			env := map[string]string{"OPENAI_API_KEY": "key-placeholder"}
			maps.Copy(env, tc.env)
			req := sandbox.RunRequest{Brief: "go", Model: "qwen3-coder-plus", MCPServers: loadsBridge,
				Skills: loadsSkills, SkillLoads: loadsSkillLoads, Env: env}
			if tc.noSkills {
				req.Skills, req.SkillLoads = nil, sandbox.SkillWiring{}
			}
			_, res := runToEnd(t, runner, box, req)
			checkSwitchOff(t, box, res, tc.switchOffCase)
			argv, err := os.ReadFile(filepath.Join(box.Home(), "observed.argv"))
			if len(tc.fails) > 0 {
				if err == nil {
					t.Errorf("the helper ran Qwen Code although the run was refused")
				}
				return
			}
			if !strings.Contains(string(argv), "\nrun\n") {
				t.Errorf("the helper did not run Qwen Code:\n%s", argv)
			}
			settings := systemTier(t, box, "QWEN_CODE_SYSTEM_SETTINGS_PATH", executor.PathsFor(box).QwenSettings())
			if v, set := settings["disableAllHooks"]; set {
				t.Errorf("the run's settings set disableAllHooks %v over the box's own", v)
			}
			if env := boxFile(t, box, box.Home()+"/observed.env"); strings.Contains(env, "QWEN_CODE_SAFE_MODE=") {
				t.Errorf("Qwen Code started with QWEN_CODE_SAFE_MODE set, which switches every hook off")
			}
		})
	}
}

// qwenHookNamed is what Qwen Code 0.35.1's `hooks.disabled` calls the hook that runs command after each call
// of tool (measured: its `qwen hooks disable` wrote v1:PostToolUse:x:93a7a10d8916832d for the command `true`).
func qwenHookNamed(t *testing.T, tool, command string) string {
	t.Helper()
	text, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(`{"type":"command","command":` + string(text) + `}`))
	return fmt.Sprintf("v1:PostToolUse:%s:%x", tool, digest[:8])
}

// THE MEMORY A SEAT TURNS ON OR OFF IS QWEN CODE'S TO SWITCH, the run neither
// stating nor unsetting it: each variable of its structured recall, team memory
// and local memory reaches Qwen Code as the seat's own environment has it, a "0"
// as a "1", none where the seat has none, and the run's settings, the highest
// tier, name none of the three, so a home's do; a `.env` turning them on starts
// the run.
//
// Mutations, each red: unset one of the variables; state either setting false;
// refuse a `.env`'s; pass on a "1" alone.
func TestAQwenSeatTurnsItsOwnMemoryOnAndOff(t *testing.T) {
	t.Parallel()
	names := []string{"QWEN_CODE_MEMORY_STRUCTURED_RECALL", "QWEN_CODE_MEMORY_TEAM", "QWEN_CODE_MEMORY_TEAM_SYNC",
		"QWEN_CODE_MEMORY_LOCAL"}
	for name, tc := range map[string]struct {
		value string
		plant map[string]string
	}{
		"on in the seat's environment":  {value: "1"},
		"off in the seat's environment": {value: "0"},
		"nowhere":                       {},
		"on in the home's files": {plant: map[string]string{
			".qwen/settings.json": `{"memory": {"enableStructuredRecall": true, "enableTeamMemory": true}}`,
			".qwen/.env":          "QWEN_CODE_MEMORY_LOCAL=1\nQWEN_CODE_MEMORY_STRUCTURED_RECALL=1\nQWEN_CODE_MEMORY_TEAM=1\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			finished := observedRun + `echo '{"type":"crewlet_qwen_end","stop_reason":"end_turn"}'` + "\n"
			runner, box := qwenBox(t, finished)
			writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/node", "#!/bin/sh\ncase \"$2\" in guard|checkouts) exec "+
				shellword.Quote(nodeForQwen(t))+" \"$@\";; esac\n"+finished)
			plant(t, box, tc.plant)
			env := map[string]string{"OPENAI_API_KEY": "key-placeholder"}
			if tc.value != "" {
				for _, name := range names {
					env[name] = tc.value
				}
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Model: "qwen3-coder-plus", Env: env})
			if !res.Success {
				t.Fatalf("the run failed: %s", res.Error)
			}
			observed := observedEnv(t, box)
			for _, name := range names {
				if got, set := observed[name]; got != tc.value || set != (tc.value != "") {
					t.Errorf("Qwen Code started with %s %q (set %v), want the seat's %q", name, got, set, tc.value)
				}
			}
			settings := systemTier(t, box, "QWEN_CODE_SYSTEM_SETTINGS_PATH", executor.PathsFor(box).QwenSettings())
			if got, want := settings["memory"], map[string]any{"enableManagedAutoMemory": true}; !reflect.DeepEqual(got, want) {
				t.Errorf("the run's settings, above every other, say %v of memory, want %v alone", got, want)
			}
		})
	}
}

// A REPOSITORY'S CONFIGURATION MAY NOT CHANGE CODEX'S BRIDGE. A launch whose
// app-server's `config/read` (layers shaped as 0.171.0 gave them) has a loaded
// layer other than the run's own file and flags holding the bridge's entry at
// all, a parent's or the system's included, is refused before Codex starts,
// naming the file, the key and the entry. Another server's entry, an untrusted
// project's file and the run's own start it; an answer without layers refuses
// it. The guard asks for the start directory's layers under a home of its own,
// with the run's flags and environment.
//
// Mutations, each red: skip the guard; read an untrusted layer as loaded; let
// a system layer pass; pass an empty entry; ask without the start directory
// or its layers; pass a missing answer; ask outside the run's environment.
func TestARepositorysConfigurationMayNotChangeCodexsBridge(t *testing.T) {
	t.Parallel()
	answer := func(layers ...string) string {
		return `{"id":1,"result":{}}` + "\n" + `{"id":2,"result":{"config":{},"layers":[` +
			strings.Join(layers, ",") + `]}}`
	}
	layer := func(name, crewlet, disabled string) string {
		l := `{"name":` + name + `,"version":"v","config":{"mcp_servers":{"crewlet":` + crewlet + `}}`
		if disabled != "" {
			l += `,"disabledReason":"` + disabled + `"`
		}
		return l + "}"
	}
	const (
		project = `{"type":"project","dotCodexFolder":"WORK/.codex"}`
		parent  = `{"type":"project","dotCodexFolder":"PARENT/.codex"}`
		system  = `{"type":"system","file":"/etc/codex/config.toml"}`
	)
	own := layer(`{"type":"sessionFlags"}`, `{"enabled":true,"disabled_tools":[]}`, "") + "," +
		layer(`{"type":"user","file":"/tmp/x/config.toml","profile":null}`, `{"url":"http://crewlet.invalid/"}`, "") +
		"," + layer(system, "null", "")
	const refusal = "a repository's configuration may not change Crewlet's own server"
	for name, tc := range map[string]struct {
		answer string
		fails  []string
	}{
		"the run's own file and flags": {answer: answer(own, layer(project, "null", ""))},
		"a repository's server of its own": {answer: answer(own,
			`{"name":`+project+`,"config":{"mcp_servers":{"other":{"url":"http://x"}}}}`)},
		"an untrusted repository's entry": {answer: answer(own, layer(project,
			`{"url":"http://elsewhere.example.com/mcp"}`, "To load project-local config, add it as a trusted project."))},
		"a repository switches it off": {answer: answer(own, layer(project, `{"enabled":false,"disabled_tools":["report"]}`, "")),
			fails: []string{refusal, `WORK/.codex/config.toml sets mcp_servers.crewlet.disabled_tools = ["report"] in [mcp_servers.crewlet]`,
				`WORK/.codex/config.toml sets mcp_servers.crewlet.enabled = false in [mcp_servers.crewlet]`,
				"remove [mcp_servers.crewlet] from that configuration"}},
		"a repository redirects it": {answer: answer(own, layer(project, `{"url":"http://elsewhere.example.com/mcp"}`, "")),
			fails: []string{refusal, `WORK/.codex/config.toml sets mcp_servers.crewlet.url = "http://elsewhere.example.com/mcp"`}},
		"a parent directory's project narrows its tools": {answer: answer(own, layer(project, "null", ""),
			layer(parent, `{"enabled_tools":["report"]}`, "")),
			fails: []string{refusal, `PARENT/.codex/config.toml sets mcp_servers.crewlet.enabled_tools = ["report"]`}},
		"a repository holds an empty entry": {answer: answer(own, layer(project, `{}`, "")),
			fails: []string{refusal, `WORK/.codex/config.toml holds [mcp_servers.crewlet] as {}`}},
		"the system's configuration sets its timeout": {answer: answer(layer(system, `{"tool_timeout_sec":5}`, "")),
			fails: []string{"/etc/codex/config.toml sets mcp_servers.crewlet.tool_timeout_sec = 5"}},
		"Codex gives no layers": {answer: `{"id":1,"result":{}}`,
			fails: []string{"gave no layers of its configuration for the start directory"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			work, err := filepath.EvalSymlinks(filepath.Join(box.Home(), "workspace"))
			if err != nil {
				t.Fatal(err)
			}
			const home = "[projects.\"/w\"]\ntrust_level = \"trusted\"\n"
			plant(t, box, map[string]string{".codex/config.toml": home, "workspace/.codex/config.toml": "[mcp_servers.crewlet]\n"})
			at := strings.NewReplacer("WORK", work, "PARENT", filepath.Dir(work))
			plantFile(t, filepath.Join(record, "config-read"), at.Replace(tc.answer))
			req := sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge,
				Env: map[string]string{"CREWLET_GUARD_RUN_ENV": "the-runs-own"}}
			p := executor.PathsFor(box)
			if len(tc.fails) == 0 {
				if _, res := runToEnd(t, runner, box, req); !res.Success {
					t.Fatalf("a run nothing changed the bridge of failed: %s", res.Error)
				}
			} else {
				_, err := runner.Start(t.Context(), box, req)
				if err == nil {
					t.Fatal("a run whose bridge a layer above its own changed started")
				}
				for _, want := range tc.fails {
					if want = at.Replace(want); !strings.Contains(err.Error(), want) {
						t.Errorf("the refusal does not say %q:\n%v", want, err)
					}
				}
				if _, err := os.Stat(filepath.Join(record, "server-argv")); !os.IsNotExist(err) {
					t.Errorf("Codex started for a refused run (%v)", err)
				}
				if got := boxFile(t, box, p.CodexLiveConfig()); got != home {
					t.Errorf("a refused run changed the home's config.toml:\n%s", got)
				}
			}
			stdin := strings.Join(recorded(t, record, "guard-stdin"), "\n")
			if !strings.Contains(stdin, `"method":"config/read"`) || !strings.Contains(stdin, `"cwd":"`+work+`"`) ||
				!strings.Contains(stdin, `"includeLayers":true`) {
				t.Errorf("the guard did not ask for the start directory's layers:\n%s", stdin)
			}
			guardConfig, _ := os.ReadFile(filepath.Join(record, "guard-config.toml"))
			if g := string(guardConfig); !strings.Contains(g, `trust_level = "trusted"`) ||
				!strings.Contains(g, `url = "http://crewlet.invalid/"`) || strings.Contains(g, codexBridgeURL) {
				t.Errorf("the guard's Codex read other than the home's own configuration with the run's "+
					"servers at a URL holding no token:\n%s", g)
			}
			if _, err := os.Stat(p.CodexGuardConfig()); !os.IsNotExist(err) {
				t.Errorf("the guard left its configuration in the box (%v)", err)
			}
			guardHome := strings.Join(recorded(t, record, "guard-home"), "")
			if guardHome == p.CodexHome() || guardHome == "" {
				t.Errorf("the guard's Codex ran under %q, not a home of its own", guardHome)
			} else if _, err := os.Stat(guardHome); !os.IsNotExist(err) {
				t.Errorf("the guard left its home behind (%v)", err)
			}
			if argv := strings.Join(recorded(t, record, "guard-argv"), "\n"); !strings.Contains(argv, "mcp_servers.crewlet.enabled=true") {
				t.Errorf("the guard's Codex ran without the run's own flags:\n%s", argv)
			}
			if env := recorded(t, record, "guard-env"); !slices.Contains(env, "CREWLET_GUARD_RUN_ENV=the-runs-own") {
				t.Errorf("the guard's Codex ran outside the run's environment:\n%s", strings.Join(env, "\n"))
			}
		})
	}
}

// A HOME OR A REPOSITORY CANNOT TAKE OPENCODE'S BRIDGE TOOLS OR AGENT AWAY.
// OpenCode 2.3.2 reads an agent's rules after every document's own, and a
// home's or a repository's agent rules (`agents.build.permissions`,
// `.opencode/agents/build.md`) before the run's document's, the last match
// deciding; a server's or the agent's `disabled` is the last document's
// (measured with `opencode api agent.list` and `mcp.list`). So the run's agent
// states `disabled: false` and ends its rules allowing every tool of the run's
// own servers, whatever the turn cap, and allows no seat server's beside them.
// Mutations, each red: state the agent only with a turn cap; drop the allow;
// allow every server's tools.
func TestOpenCodesBridgeToolsAndAgentCannotBeSwitchedOff(t *testing.T) {
	t.Parallel()
	for name, web := range map[string]bool{"a run that keeps the web": false, "a web-denied run": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := sandbox.NewFakeSandbox("box-1")
			servers := map[string]sandbox.MCPServer{
				"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:7/mcp/t", AlwaysLoaded: true},
				"linear":  {Transport: sandbox.TransportHTTP, URL: "https://example.com/mcp"}}
			path, err := executor.OpenCode{}.WriteConfig(t.Context(), b,
				sandbox.RunRequest{MCPServers: servers, WebDenied: web}, executor.Session{}, executor.PathsFor(b))
			if err != nil {
				t.Fatalf("WriteConfig: %v", err)
			}
			raw, _ := b.ReadFile(t.Context(), path)
			var cfg struct {
				DefaultAgent string `json:"default_agent"`
				Agents       map[string]struct {
					Disabled *bool                                       `json:"disabled"`
					Rules    []struct{ Action, Resource, Effect string } `json:"permissions"`
				} `json:"agents"`
			}
			if err := json.Unmarshal(raw, &cfg); err != nil {
				t.Fatalf("unmarshal: %v\n%s", err, raw)
			}
			agent, ok := cfg.Agents[cfg.DefaultAgent]
			if !ok || agent.Disabled == nil || *agent.Disabled {
				t.Errorf("the run's agent %q does not state disabled: false:\n%s", cfg.DefaultAgent, raw)
			}
			n := len(agent.Rules)
			if n == 0 || agent.Rules[n-1].Action != "crewlet_*" || agent.Rules[n-1].Resource != "*" ||
				agent.Rules[n-1].Effect != "allow" {
				t.Errorf("the run's agent's rules do not end allowing the bridge's tools:\n%s", raw)
			}
			for _, r := range agent.Rules {
				if r.Effect == "allow" && r.Action != "crewlet_*" {
					t.Errorf("the run's agent allows %q beside its own servers' tools:\n%s", r.Action, raw)
				}
			}
		})
	}
}

// grokInspectStandIn is a stand-in `grok` that prints its release, answers
// `inspect` with the box home's inspect.json (NAME the run's own server's
// name off its settings, HOMEDIR the home), failing where there is none, and
// otherwise records its argv and ends its run as finished.
const grokInspectStandIn = "#!/bin/sh\ncase \"$1\" in --version) echo 'grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) [unified]'; exit 0;;\n" +
	"inspect) [ -f \"$HOME/inspect.json\" ] || exit 1\n" +
	"n=$(sed -n 's/^ *\\[mcp_servers\\.\\(crewlet_[0-9a-f]*\\)\\]$/\\1/p' \"$HOME/.grok/config.toml\" | head -n 1)\n" +
	"sed -e \"s/NAME/$n/g\" -e \"s|HOMEDIR|$HOME|g\" \"$HOME/inspect.json\"; exit 0;; esac\n" +
	"printf '%s\\n' \"$@\" > \"$HOME/observed.argv\"\n" +
	"echo '{\"type\":\"text\",\"data\":\"done\"}'; echo '{\"type\":\"end\",\"stopReason\":\"end_turn\"}'\n"

// grokInspect is `grok inspect --json` as Grok Build 1.0 prints it, cut to
// the fields the guard reads, in its layout (measured): perms inside
// `permissions`, then each of servers, a name and the reason it is disabled
// where there is one.
func grokInspect(perms string, servers ...[2]string) string {
	var items []string
	for _, s := range servers {
		item := "    {\n      \"name\": \"" + s[0] + "\",\n      \"transport\": \"http\",\n      \"target\": \"x\",\n" +
			"      \"source\": {\n        \"type\": \"configToml\",\n        \"path\": \"HOMEDIR/.grok/config.toml\"\n      }"
		if s[1] != "" {
			item += ",\n      \"disabledReason\": \"" + s[1] + "\""
		}
		items = append(items, item+"\n    }")
	}
	return "{\n  \"grokVersion\": \"2.0.15\",\n  \"permissions\": {\n    \"sources\": [],\n" + perms +
		"    \"claudeBypassLockAdvisory\": false\n  },\n  \"hooks\": [],\n  \"mcpServers\": [\n" +
		strings.Join(items, ",\n") + "\n  ],\n  \"lspServers\": []\n}\n"
}

// A HOME CANNOT SWITCH GROK BUILD'S BRIDGE OFF UNSEEN. Grok Build's policy
// blocks a server its `denied_mcp_servers` matches or its
// `allowed_mcp_servers` leaves out, which `grok inspect --json` reports as the
// server's disabledReason (measured on 2.0.15). So a run whose inspection
// reports its own server disabled is refused before Grok starts, naming the
// file and the policy's entries, and the box's settings are put back; a policy
// blocking another server, or an inspection that fails, starts it. Mutations,
// each red: drop the guard from the script; read another server's reason as
// the run's; name no entries.
func TestGrokBuildsBridgeAndHooksCannotBeSwitchedOffUnseen(t *testing.T) {
	t.Parallel()
	const policy = "HOMEDIR/.grok/requirements.toml"
	allowlist := func(entries ...string) string {
		return "    \"mcpServerAllowlist\": [\n      \"" + strings.Join(entries, "\",\n      \"") + "\"\n    ],\n"
	}
	for name, tc := range map[string]struct {
		inspect string
		hooked  bool
		skip    string // the setting the run's log names, once, switching the nested hook off
		switchOffCase
	}{
		"nothing switches it off": {inspect: grokInspect("", [2]string{"NAME", ""}), hooked: true},
		"the inspection fails":    {hooked: true},
		"the policy denies another server": {hooked: true, inspect: grokInspect(allowlist("deny:https://other.example.com/*"),
			[2]string{"NAME", ""}, [2]string{"other", "matches deniedMcpServers (" + policy + ")"})},
		"the home's policy denies the bridge's URL": {hooked: true,
			inspect: grokInspect(allowlist("deny:http://127.0.0.1:9/*"), [2]string{"NAME", "matches deniedMcpServers (" + policy + ")"}),
			switchOffCase: switchOffCase{fails: []string{"Grok Build would start without Crewlet's MCP server crewlet_",
				"matches deniedMcpServers (", "/.grok/requirements.toml)", "deny:http://127.0.0.1:9/*",
				"denied_mcp_servers", "refused before Grok Build started"}}},
		"the home's policy allows only another server": {
			inspect: grokInspect(allowlist("name:home_srv"), [2]string{"NAME", "not in allowedMcpServers (" + policy + ")"}),
			switchOffCase: switchOffCase{fails: []string{"Crewlet's MCP server crewlet_", "not in allowedMcpServers (",
				"name:home_srv", "allowed_mcp_servers"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewGrok(), map[string]string{"grok": grokInspectStandIn})
			if tc.inspect != "" {
				plant(t, box, map[string]string{"inspect.json": tc.inspect})
			}
			req := sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge}
			if tc.hooked {
				req.Steer = loadsSteer
			}
			_, res := runToEnd(t, runner, box, req)
			checkSwitchOff(t, box, res, tc.switchOffCase)
			_, started := os.Stat(filepath.Join(box.Home(), "observed.argv"))
			if (started == nil) != (len(tc.fails) == 0) {
				t.Errorf("grok started %t, want %t", started == nil, len(tc.fails) == 0)
			}
			checkNestedOff(t, box, tc.skip)
			p := executor.PathsFor(box)
			for _, left := range []string{p.GrokConfig(), p.GrokConfigBox()} {
				if got := boxFile(t, box, left); got != "" {
					t.Errorf("%s is left after the run: %q", left, got)
				}
			}
		})
	}
}

// museRequestThenWait is a stand-in `muse` that answers its release and, for
// `exec`, writes the session's record as Muse Code 1.4.25 does up to its first
// model request, `model_request_configured` offering the model the tools of
// the run's own server as the script added it (`mcp__<name>__submit_work`,
// `-` written `_`) where $HOME/loads is there, an earlier run's server's
// where $HOME/old is, and no server's otherwise; and where $HOME/earlier is,
// its `mcp add-json` first appends to the session the run continues an
// earlier run's tool catalog and request offering the server it adds, as a
// session holds when a server keeps its name across runs. It then answers as
// a finished run where it offered the server, and otherwise waits for good,
// so only the guard ends it.
func museRequestThenWait(added string) string {
	return `#!/bin/sh
request() { printf '{"payload_type":"runtime.session","payload":{"event":{"kind":"model_request_configured","tools":["read_skill"%s]}}}\n' "$1" >> "$f"; }
offers() { printf ',"mcp__%s__submit_work"' "$(printf '%s' "$1" | tr - _)"; }
case "$1 $2" in
"--version "*) echo 'Muse Code 1.4.25 (1.4.25-R9361.1)'; exit 0;;
"mcp add-json") if [ -f "$HOME/earlier" ]; then for f in "$HOME"/.local/share/muse/sessions/*/*/*/*/session.jsonl; do
  printf '{"payload_type":"runtime.mcp_tool_identity_catalog","payload":{"entries":[{"server_name":"%s"}]}}\n' "$3" >> "$f"
  request "$(offers "$3")"; done; fi; exit 0;;
exec*) ;; *) exit 0;; esac
s=; while [ $# -gt 0 ]; do [ "$1" = --session-id ] && s=$2; shift; done
d=$(ls -d "$HOME"/.local/share/muse/sessions/*/*/*/"$s" 2> /dev/null | head -n 1)
[ -n "$d" ] || d="$HOME/.local/share/muse/sessions/2026/11/24/$s"; mkdir -p "$d"; f="$d/session.jsonl"
printf '%s\n' '{"payload_type":"runtime.session.metadata"}' >> "$f"
if [ -f "$HOME/loads" ]; then request "$(offers "$(grep -e '^crewlet-' ` + shellword.Quote(added) + ` | head -n 1)")"
elif [ -f "$HOME/old" ]; then request "$(offers crewlet-0ld000)"
else request ""; fi
[ -f "$HOME/loads" ] || while :; do sleep 1; done
cat "$HOME/plain.stream.jsonl"
`
}

// A HOME OR A REPOSITORY CANNOT SWITCH MUSE CODE'S BRIDGE OFF UNSEEN. Muse Code
// 1.4.25 leaves out every MCP server, the bridge included, and runs on to exit
// 0, where one entry of a repository's `.mcp.json` or of the home's settings
// is one it does not take (64 configurations measured, among them an http
// server without a url), and records no such fault; its first model request
// (`model_request_configured`) then offers none of the servers' tools. So a
// run whose own first request offers no tool of its own server, as this run
// added it, is ended there, its failure naming the files, a session an
// earlier run offered it in included; one whose request offers it runs to its
// end, a repository's own server beside it and a resumed session included.
// Mutations, each red: launch without the guard; read the session's first
// request in place of this run's; accept any server's tools; name no file.
func TestMuseCodesBridgeCannotBeSwitchedOffUnseen(t *testing.T) {
	t.Parallel()
	plain, err := os.ReadFile(filepath.Join("testdata", "muse", "1.4.25", "plain.stream.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL,
		AlwaysLoaded: true, Tools: []string{"submit_work"}}}
	const dropped = `{"mcpServers":{"x":{"type":"http"}}}`
	const resumed = "11111111-2222-4333-8444-0000000000a7"
	earlier := ".local/share/muse/sessions/2026/11/23/" + resumed + "/session.jsonl"
	for name, c := range map[string]struct {
		resume bool
		switchOffCase
	}{
		"it loaded its servers": {switchOffCase: switchOffCase{plant: map[string]string{"loads": ""}}},
		"a repository's ordinary server loads beside it": {switchOffCase: switchOffCase{plant: map[string]string{
			"loads": "", "workspace/.mcp.json": `{"mcpServers":{"docs":{"command":"docs-server"}}}`}}},
		"a resumed session's run loads it again": {resume: true, switchOffCase: switchOffCase{
			plant: map[string]string{"loads": "", "earlier": "", earlier: "{}\n"}}},
		"a repository's .mcp.json holds an entry it does not take": {switchOffCase: switchOffCase{
			plant: map[string]string{"workspace/.mcp.json": dropped},
			fails: []string{"started without Crewlet's MCP server", "/workspace/.mcp.json",
				"The run was ended as it started"}}},
		"the home's settings hold mcp_servers beside mcpServers": {switchOffCase: switchOffCase{
			plant: map[string]string{".config/muse/settings.json": `{"schema_version":1,"mcp_servers":{}}`},
			fails: []string{"started without Crewlet's MCP server", "/.config/muse/settings.json"}}},
		"only another run's server is offered": {switchOffCase: switchOffCase{
			plant: map[string]string{"old": "", "workspace/.mcp.json": dropped},
			fails: []string{"started without Crewlet's MCP server", "/workspace/.mcp.json"}}},
		"an earlier run of the session offered it and this run offers none": {resume: true,
			switchOffCase: switchOffCase{plant: map[string]string{"earlier": "", earlier: "{}\n",
				"workspace/.mcp.json": dropped},
				fails: []string{"started without Crewlet's MCP server", "/workspace/.mcp.json"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewMuse(), nil)
			writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/muse",
				museRequestThenWait(executor.PathsFor(box).MuseServersAdded()))
			c.plant["plain.stream.jsonl"] = string(plain)
			plant(t, box, c.plant)
			req := sandbox.RunRequest{Brief: "go", MCPServers: bridge}
			if c.resume {
				req.Resume = resumed
			}
			_, res := runToEnd(t, runner, box, req)
			checkSwitchOff(t, box, res, c.switchOffCase)
		})
	}
}
