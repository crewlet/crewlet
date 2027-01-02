package executor_test

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// WHAT AN OPENCODE RUN WORKS BY CANNOT BE TAKEN AWAY UNSEEN. The launch asks the box's OpenCode what it
// brings, with automations off and nothing else of the run's, and refuses a run whose plugin, seat skill,
// bridge, call of either or model a document's policies deny, whose plugin's id one of the box's own takes,
// whose seat skill its agent's last matching `skill` permission denies, the run's own rules ranked as
// OpenCode ranks them, or where a document or an agent file switches the run's agent off, has a server of the
// bridge's name, or takes out a plugin of OpenCode's own that it works by, naming what does; a login
// profile's output is read past. NO SEAT IS GIVEN WHAT ITS LAUNCH WOULD REFUSE, nor denied what it would not.
//
// Mutations, each red: skip any of them, or only as the seat's; check the notes' plugin alone; keep the box's
// own content; ask with automations on, or its home memory; rank the run's top rules last, or an agent file's first; read the first
// match, or from the first byte; take an agent of the bridge's name for a server.
func TestWhatAnOpenCodeRunWorksByIsNotTakenAwayUnseen(t *testing.T) {
	t.Parallel()
	const standIn = `#!/bin/sh
case "${OPENCODE_CONFIG_CONTENT-}|${OPENCODE_FLAGS-}" in '{"automations":false,"permissions":['*'|-automations,-home_memory') ;; *) exit 9 ;; esac
docs=$(cat "$HOME/config-get.json"); [ ! -e "$HOME/brings" ] || . "$HOME/brings"
` + executor.AskedOpenCode
	for name, tc := range map[string]struct {
		answer, profile string // answer is the box's documents
		brings          string // what else it brings, as the stand-in's variables
		unskilled       bool   // the run is handed no skill
		tool            string // one the bridge lists
		fails           []string
	}{
		"no policy": {answer: `[{"type":"document","path":"/h/opencode.json","info":{}}]`},
		"a login profile printing to stdout": {answer: `[{"type":"document","path":"/h/opencode.json","info":{}}]`,
			profile: "echo hello from the profile\necho '[not json'\n"},
		"another plugin": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"plugin.use","resource":"/elsewhere","effect":"deny"}]}}]`},
		"every plugin denied": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"plugin.use","resource":"*","effect":"deny"}]}}]`,
			fails: []string{`/h/opencode.json's policies deny plugin.use "*"`, "opencode-steer", "opencode-tool-env", "opencode-skill-loads"}},
		"a seat skill denied": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"integration.use","resource":"skill:crewlet:mcp-*","effect":"deny"}]}}]`,
			fails: []string{`skill.use "crewlet:mcp-*"`, "the seat skill crewlet:mcp-github"}},
		"the bridge denied": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"mcp.use","resource":"crewlet","effect":"deny"}]}}]`,
			fails: []string{`mcp.use "crewlet"`, "Crewlet's MCP server crewlet"}},
		"another skill and server": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"skill.use","resource":"home-skill","effect":"deny"},{"action":"mcp.use","resource":"other","effect":"deny"}]}}]`},
		"a seat skill's permission denied to the run's agent": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"agents":{"build":{"permissions":[{"action":"skill","resource":"crewlet:mcp-*","effect":"deny"}]}}}}]`,
			fails: []string{`/h/opencode.json's agent.build.permission denies skill "crewlet:mcp-*"`, "the seat skill crewlet:mcp-github"}},
		"a seat skill's permission denied in a document's own rules": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"permissions":[{"action":"skill","resource":"crewlet:*","effect":"deny"}]}}]`,
			fails: []string{`/h/opencode.json's permission denies skill "crewlet:*"`, "the seat skill crewlet:mcp-github"}},
		"a seat skill only asked for": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"permissions":[{"action":"skill","resource":"crewlet:*","effect":"ask"}]}}]`},
		"an agent's deny a later document's allow follows": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"agents":{"build":{"permissions":[{"action":"skill","resource":"*","effect":"deny"}]}}}},` +
			`{"type":"document","path":"/w/opencode.json","info":{"agents":{"build":{"permissions":[{"action":"*","resource":"crewlet:*","effect":"allow"}]}}}}]`},
		"another agent's and another skill's deny": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"agents":{"plan":{"permissions":[{"action":"skill","resource":"*","effect":"deny"}]},` +
			`"build":{"permissions":[{"action":"skill","resource":"home-skill","effect":"deny"}]}}}}]`},
		"the run's agent switched off": {answer: `[{"type":"document","path":"/w/opencode.json","info":{"agents":{"build":{"disabled":true}}}}]`,
			fails: []string{"/w/opencode.json switches the agent build off"}},
		"the bridge switched off": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"mcp":{"servers":{"crewlet":{"type":"remote","disabled":true}}}}}]`,
			fails: []string{"/h/opencode.json has an MCP server crewlet of its own, the name of Crewlet's"}},
		"another server of the bridge's name": {answer: `[{"type":"document","path":"/w/opencode.json","info":{}},` +
			`{"type":"document","path":"/etc/opencode/opencode.json","info":{"mcp":{"servers":{"crewlet":{"type":"local","command":["node","x"]}}}}}]`,
			fails: []string{"/etc/opencode/opencode.json has an MCP server crewlet of its own", "remove that policy, permission rule, plugin or server"}},
		"an agent and a command of the bridge's name": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"agents":{"crewlet":{"system":"review"}},` +
			`"commands":{"crewlet":{"template":"ship"}}}}]`},
		"an agent file denies a seat skill and the bridge": {answer: `[{"type":"document","path":"/h/opencode.json","info":{}}]`,
			brings: `after=',{"action":"skill","resource":"crewlet:*","effect":"deny"},{"action":"crewlet_*","resource":"*","effect":"deny"}'`,
			fails: []string{`OpenCode's own rules for the agent build deny skill "crewlet:*"`, "the seat skill crewlet:mcp-github",
				`deny "crewlet_*", which takes Crewlet's MCP server crewlet's tools away`}},
		"rules the run's own stand above": {answer: `[{"type":"document","path":"/h/opencode.json","info":{}}]`,
			brings: `before='{"action":"skill","resource":"crewlet:*","effect":"deny"},{"action":"crewlet_*","resource":"*","effect":"deny"},'`},
		"an agent file's rules on other things": {answer: `[{"type":"document","path":"/h/opencode.json","info":{}}]`,
			brings: `after=',{"action":"shell","resource":"*","effect":"deny"}'`},
		"an agent file switches the run's agent off": {answer: `[{"type":"document","path":"/h/opencode.json","info":{}}]`, brings: `agentless=yes`,
			fails: []string{"OpenCode has no agent build there, the agent the run is: an agent file (agents/build.md, say) switches it off"}},
		"a plugin takes the id of the tool environment's": {answer: `[{"type":"document","path":"/h/opencode.json","info":{}}]`,
			brings: `plugins='{"id":"crewlet.toolenv","source":{"type":"local","path":"/h/plugins/mine.ts"},"state":{"status":"active"}},'`,
			fails:  []string{`the box's plugin /h/plugins/mine.ts has the id "crewlet.toolenv" of the run's plugin`, "opencode-tool-env, which then does not load"}},
		"a package takes the id of the notes'": {answer: `[{"type":"document","path":"/h/opencode.json","info":{}}]`,
			brings: `plugins='{"id":"crewlet.steer","source":{"type":"package","target":"notes@1.2.3"},"state":{"status":"active"}},'`,
			fails:  []string{`the box's plugin notes@1.2.3 has the id "crewlet.steer"`, "opencode-steer"}},
		"plugins of other ids, one that did not load, and one the run does not bring": {answer: `[{"type":"document","path":"/h/opencode.json","info":{}}]`,
			brings: `plugins='{"id":"mine","source":{"type":"local","path":"/h/plugins/mine.ts"},"state":{"status":"active"}},` +
				`{"source":{"type":"local","path":"/h/plugins/bad.ts"},"state":{"status":"failed","error":"no"}},` +
				`{"id":"crewlet.checkouts","source":{"type":"local","path":"/h/plugins/c.ts"},"state":{"status":"active"}},'`},
		"a document removes the notes plugin by its id": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"plugins":["-crewlet.steer","-other"]}}]`,
			fails: []string{`/h/opencode.json's plugins remove "-crewlet.steer", the run's plugin`, "opencode-steer"}},
		"a document removes the tool environment's plugin by a pattern": {answer: `[{"type":"document","path":"/w/opencode.json","info":{"plugins":["-crewlet.*"]}}]`,
			fails: []string{`/w/opencode.json's plugins remove "-crewlet.*", the run's plugin`, "opencode-tool-env, which the run never loads back"}},
		"a document removes every plugin": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"plugins":["-*"]}}]`,
			fails: []string{`/h/opencode.json's plugins entry "-*" takes out OpenCode's own "opencode.config.agent"`, "remove that entry"}},
		"a document takes out what reads the run's system text": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"plugins":["-opencode.config.instruction"]}},` +
			`{"type":"document","path":"/w/opencode.json","info":{}}]`,
			fails: []string{`would not read all of a run's own configuration: /h/opencode.json's plugins entry "-opencode.config.instruction" ` +
				`takes out OpenCode's own "opencode.config.instruction"; remove that entry`}},
		"two documents take out all that reads a run's configuration": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"plugins":["-opencode.config.mcp"]}},` +
			`{"type":"document","path":"/w/opencode.json","info":{"plugins":["-opencode.config.*",{"package":"-opencode.config.skill"},"-opencode.config.skill"]}}]`,
			fails: []string{`/w/opencode.json's plugins entry "-opencode.config.*" takes out OpenCode's own "opencode.config.agent", "opencode.config.compaction", ` +
				`"opencode.config.instruction" and "opencode.config.mcp"; /w/opencode.json's plugins entry "-opencode.config.skill" takes out OpenCode's own "opencode.config.skill"`}},
		"a later entry brings it back": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"plugins":["-opencode.config.mcp"]}},` +
			`{"type":"document","path":"/w/opencode.json","info":{"plugins":["opencode.config.mcp"]}}]`,
			brings: `plugins='{"id":"opencode.config.mcp","source":{"type":"builtin"},"state":{"status":"active"}},'`},
		"an entry that keeps what this release does not list": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"plugins":["opencode.config.*","opencode.tool.skill","*"]}}]`},
		"a document takes out what no run works by":           {answer: `[{"type":"document","path":"/h/opencode.json","info":{"plugins":["-opencode.config.snapshot","-opencode.plan","-opencode.tool.grep"]}}]`},
		"a document takes out what brings the run's agent": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"plugins":["-opencode.agent"]}}]`, brings: `agentless=yes`,
			fails: []string{`/h/opencode.json's plugins entry "-opencode.agent" takes out OpenCode's own opencode.agent, which brings the agent build`}},
		"a document takes out the tool that loads a skill": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"plugins":["-opencode.tool.skill"]}}]`,
			fails: []string{`/h/opencode.json's plugins entry "-opencode.tool.skill" takes out OpenCode's own opencode.tool.skill, which loads the seat's skills`}},
		"one of a run that is handed none": {unskilled: true,
			answer: `[{"type":"document","path":"/h/opencode.json","info":{"plugins":["-opencode.tool.skill"]}}]`},
		"the bridge's calls denied": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"tool.use","resource":"crewlet_*","effect":"deny"}]}}]`,
			fails: []string{`/h/opencode.json's policies deny tool.use "crewlet_*" (effect deny), which stops the calls of Crewlet's MCP server crewlet's tools; remove`}},
		"one of its tools' calls denied": {tool: "submit_work",
			answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"tool.use","resource":"crewlet_submit_work:*","effect":"deny"}]}}]`,
			fails:  []string{`/h/opencode.json's policies deny tool.use "crewlet_submit_work:*" (effect deny), which stops the calls of`}},
		"a policy on a tool's bare name, which hits no call": {tool: "submit_work",
			answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"tool.use","resource":"crewlet_submit_work","effect":"deny"}]}}]`},
		"every call left to ask": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"tool.use","resource":"*","effect":"allow"},` +
			`{"action":"experimental.tool.auto","resource":"*","effect":"deny"}]}}]`,
			fails: []string{`deny experimental.tool.auto "*" (effect deny), which stops the calls of Crewlet's`, "which stops the loading of the seat skill crewlet:mcp-github"}},
		"a seat skill's loading denied": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"tool.use","resource":"skill:crewlet:*","effect":"deny"}]}}]`,
			fails: []string{`tool.use "skill:crewlet:*" (effect deny), which stops the loading of the seat skill crewlet:mcp-github;`}},
		"calls denied but the run's own": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"tool.use","resource":"*","effect":"deny"},` +
			`{"action":"tool.use","resource":"crewlet_*","effect":"allow"},{"action":"tool.use","resource":"skill:*","effect":"allow"},` +
			`{"action":"experimental.tool.auto","resource":"shell:*","effect":"deny"}]}}]`},
		"the run's provider denied": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"provider.use","resource":"*","effect":"deny"},` +
			`{"action":"provider.use","resource":"anthropic","effect":"allow"}]}}]`,
			fails: []string{`/h/opencode.json's policies deny provider.use "*" (effect deny), which stops the run's model openai/gpt-5#high`}},
		"every other provider denied": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"provider.use","resource":"*","effect":"deny"},` +
			`{"action":"provider.use","resource":"openai","effect":"allow"},{"action":"integration.use","resource":"anthropic*","effect":"deny"}]}}]`},
		"every sign-in denied": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"integration.use","resource":"open*","effect":"deny"}]}}]`,
			fails: []string{`deny integration.use "open*" (effect deny), which stops the run's model openai/gpt-5#high`}},
		"a sign-in with a key denied, which the run's may not be": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"integration.use","resource":"openai","effect":"deny"}]}}]`},
		"an account's sign-in denied, which the run's may not be": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"integration.use","resource":"openai#*","effect":"deny"}]}}]`},
		"removals OpenCode does not match to the run's plugins": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"plugins":["-other",{"package":"/x"},"crewlet.steer",` +
			`"-HOME/.crewlet/opencode-tool-env","-file://HOME/.crewlet/opencode-tool-env","-crewlet*","-*.toolenv","-crewlet.toolenv.*","-CREWLET.TOOLENV",{"package":"-crewlet.toolenv"}]}}]`},
		"a later document switches the agent back on": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"agents":{"build":{"disabled":true}}}},` +
			`{"type":"document","path":"/w/opencode.json","info":{"agents":{"build":{"disabled":false}}}}]`},
		"another agent and server switched off": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"agents":{"plan":{"disabled":true}},"mcp":{"servers":{"other":{"disabled":true}}}}}]`},
		"the tool environment's plugin denied": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"policies":[{"action":"integration.use","resource":"plugin:*tool-env","effect":"deny"}]}}]`,
			fails: []string{`plugin.use "*tool-env"`, "opencode-tool-env"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, box := openCodeBox(t, t.TempDir())
			p := executor.PathsFor(box)
			writeBoxStandIn(t, box, p.BinDir()+"/opencode", standIn)
			if tc.answer != "" {
				plant(t, box, map[string]string{"config-get.json": strings.ReplaceAll(tc.answer, "HOME", box.Home())})
			}
			if tc.brings != "" {
				plant(t, box, map[string]string{"brings": tc.brings})
			}
			if tc.profile != "" {
				plant(t, box, map[string]string{".profile": tc.profile})
			}
			req := sandbox.RunRequest{Brief: "go", Model: "openai/gpt-5#high", Steer: steerWiring, MCPServers: loadsBridge,
				Env: map[string]string{"OPENCODE_CONFIG_CONTENT": "{}"}}
			if tc.tool != "" {
				bridge := loadsBridge["crewlet"]
				bridge.Tools = []string{tc.tool}
				req.MCPServers = map[string]sandbox.MCPServer{"crewlet": bridge}
			}
			if !tc.unskilled {
				req.Skills, req.SkillLoads = handedSkills(), skillWiring()
				answer := strings.ReplaceAll(tc.answer, "HOME", box.Home())
				if all, one := executor.LaysOpenCodeDocument(t, box, req, answer); one && all != (len(tc.fails) == 0) {
					t.Errorf("a seat with that document of its own is given all of it: %v, and a launch in a box that has it refuses: %v",
						all, len(tc.fails) > 0)
				}
			}
			_, err := (executor.OpenCode{}).WriteConfig(t.Context(), box, req, executor.Session{}, p)
			if len(tc.fails) == 0 {
				if err != nil {
					t.Fatalf("a run no policy stops was refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("a run a policy stops was not refused")
			}
			for _, want := range tc.fails {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not say %q:\n%v", want, err)
				}
			}
		})
	}
}

// A PERSON'S OPENCODE DENY STANDS IN THE RUN; THEIR ASK IS ALLOWED. The run's
// rules are its `*` allow, then every rule of each document's own top-level
// `permission` in config.get's order, an ask as allow, then its `question`
// deny: so with OpenCode's last match deciding, a person's deny still denies
// and what would ask a person a headless run cannot answer is allowed
// (measured on 2.3.2, in its agents' rules and a run: a home's,
// repository's and config dir's deny, a pattern's, a narrower ask after a
// deny). A deny of the bridge's tools, at the top or the run's agent, refuses
// the run instead, since the run's agent rule would override it; a person
// with no rules runs as before. Mutations, each red: copy denies alone; drop
// the copies; copy an ask as ask; skip the bridge check; rank the run's agent
// rule in it.
func TestAPersonsOpenCodeDenyStandsInTheRunAndTheirAskIsAllowed(t *testing.T) {
	t.Parallel()
	const standIn = "#!/bin/sh\ndocs=$(cat \"$HOME/config-get.json\")\n" + executor.AskedOpenCode
	allow, question := `{"action":"*","resource":"*","effect":"allow"}`, `{"action":"question","resource":"*","effect":"deny"}`
	for name, tc := range map[string]struct {
		answer string
		rules  string // the run's permissions, as written
		fails  []string
	}{
		"no rules": {answer: `[{"type":"document","path":"/h/opencode.json","info":{}}]`, rules: allow + "," + question},
		"a deny after an allow and a narrower ask": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"permissions":[` +
			`{"action":"shell","resource":"*","effect":"deny"},{"action":"shell","resource":"git *","effect":"ask"}]}},` +
			`{"type":"directory","path":"/h"},{"type":"document","path":"/w/opencode.json","info":{"permissions":[` +
			`{"action":"read","resource":"*.pem","effect":"deny"}]}}]`,
			rules: allow + `,{"action":"shell","resource":"*","effect":"deny"},{"action":"shell","resource":"git *","effect":"allow"},` +
				`{"action":"read","resource":"*.pem","effect":"deny"},` + question},
		"a repository's plural deny, as config.get lists it": {answer: `[{"type":"document","path":"/w/opencode.json","info":{"permissions":[` +
			`{"action":"shell","resource":"*","effect":"ask"},{"action":"shell","resource":"rm *","effect":"deny"}]}}]`,
			rules: allow + `,{"action":"shell","resource":"*","effect":"allow"},{"action":"shell","resource":"rm *","effect":"deny"},` + question},
		"an ask of the bridge's tools": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"permissions":[{"action":"crewlet_*","resource":"*","effect":"ask"}]}}]`,
			rules: allow + `,{"action":"crewlet_*","resource":"*","effect":"allow"},` + question},
		"a home deny of the bridge's tools": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"permissions":[{"action":"crewlet_*","resource":"*","effect":"deny"}]}}]`,
			fails: []string{`/h/opencode.json's permission denies "crewlet_*", which takes Crewlet's MCP server crewlet's tools away`}},
		"an agent's deny of every tool": {answer: `[{"type":"document","path":"/w/opencode.json","info":{"agents":{"build":{"permissions":[{"action":"*","resource":"*","effect":"deny"}]}}}}]`,
			fails: []string{`/w/opencode.json's agent.build.permission denies "*"`}},
		"a deny of the bridge a later rule allows": {answer: `[{"type":"document","path":"/h/opencode.json","info":{"permissions":[` +
			`{"action":"*","resource":"*","effect":"deny"},{"action":"crewlet_*","resource":"*","effect":"allow"}]}}]`,
			rules: allow + `,{"action":"*","resource":"*","effect":"deny"},{"action":"crewlet_*","resource":"*","effect":"allow"},` + question},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, box := openCodeBox(t, t.TempDir())
			p := executor.PathsFor(box)
			writeBoxStandIn(t, box, p.BinDir()+"/opencode", standIn)
			plant(t, box, map[string]string{"config-get.json": tc.answer})
			path, err := (executor.OpenCode{}).WriteConfig(t.Context(), box, sandbox.RunRequest{Brief: "go",
				MCPServers: loadsBridge}, executor.Session{}, p)
			if len(tc.fails) > 0 {
				if err == nil {
					t.Fatal("a run whose bridge a person denied was not refused")
				}
				for _, want := range tc.fails {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the refusal does not say %q:\n%v", want, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("WriteConfig: %v", err)
			}
			raw, err := os.ReadFile(path) //nolint:gosec // the run's configuration, under the test's box
			if err != nil {
				t.Fatal(err)
			}
			var cfg struct {
				Permissions json.RawMessage `json:"permissions"`
			}
			if err = json.Unmarshal(raw, &cfg); err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err = json.Unmarshal(cfg.Permissions, &got); err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal([]byte("["+tc.rules+"]"), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the run's permissions are\n%s\nwant\n[%s]", cfg.Permissions, tc.rules)
			}
		})
	}
}
