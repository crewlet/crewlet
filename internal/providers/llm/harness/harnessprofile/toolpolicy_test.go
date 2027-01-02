package harnessprofile

import (
	"slices"
	"strings"
	"testing"
)

// helpersOpenCode is OpenCode's profile as a helper runs it, with what a case changes.
func helpersOpenCode(t *testing.T, change func(*Profile)) Profile {
	t.Helper()
	p, err := Load("opencode", map[string]any{"web_tools": "denied"})
	if err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(&p)
	}
	return p
}

// A HELPER'S RUN OF OPENCODE HAS NO TOOL OF ITS OWN, and a seat's has: no argument of
// OpenCode's says so, so the files that the engine writes for a call are what is judged,
// as a call without tools and a run with the engine's get them.
//
// Mutation: put the seats' policy in the denial.
func TestAHelpersRunOfOpenCodeHasNoToolOfItsOwn(t *testing.T) {
	t.Parallel()
	helper := helpersOpenCode(t, nil)
	if problem := helper.ToolsOffProblem(nil); problem != "" {
		t.Errorf("the built-in denied run is not off: %s", problem)
	}
	seat, err := Load("opencode", nil)
	if err != nil {
		t.Fatal(err)
	}
	if problem := seat.ToolsOffProblem(nil); !strings.Contains(problem, `"websearch"`) {
		t.Errorf("a seat's run, which searches the web, is judged %q", problem)
	}
}

// WHATEVER GIVES OPENCODE A TOOL AGAIN IS REFUSED, wherever it is written. Each case but
// the last few was measured to offer one on 2.3.2 or 2.7.0 (profiles.yaml, tools_off);
// the rest are what the gate cannot read, and so cannot vouch for.
//
// Mutation: drop any one check of toolpolicy.go and its case passes.
func TestAPolicyThatGivesAToolBackIsRefused(t *testing.T) {
	t.Parallel()
	const denyAll = `{"action":"*","resource":"*","effect":"deny"}`
	const off = `"plugins":["-opencode.tools","-opencode.tool.skill"]`
	text := func(content string) func(*Profile) {
		return func(p *Profile) { p.SeedFiles[0].Content = content }
	}
	run := func(content string) func(*Profile) {
		return func(p *Profile) { p.MCP.Seed[0].Content = content }
	}
	beside := func(path string, in SeedScope) func(*Profile) {
		return func(p *Profile) { p.SeedFiles = append(p.SeedFiles, SeedFile{Path: path, In: in, Content: "x"}) }
	}
	agent := func(template string) func(*Profile) {
		return func(p *Profile) {
			file := *p.SystemPrompt.File
			file.Template = template
			p.SystemPrompt.File = &file
		}
	}
	for name, tc := range map[string]struct {
		change func(*Profile)
		env    map[string]string
		want   string // "" where the run still has no tool of its own
	}{
		"nothing denied": {change: text(`{` + off + `}`), want: "no permission denies every action"},
		"a deny of some resources": {change: text(`{` + off + `,"permissions":[{"action":"*","resource":"*.pem","effect":"deny"}]}`),
			want: "no permission denies every action"},
		"an allow after the deny": {change: text(`{` + off + `,"permissions":[` + denyAll + `,{"action":"read","resource":"*","effect":"allow"}]}`),
			want: `in a call without tools, the permissions say "allow" for the action "read"`},
		"an allow before the deny": {change: text(`{` + off + `,"permissions":[{"action":"read","resource":"*","effect":"allow"},` + denyAll + `]}`)},
		"an ask after the deny": {change: run(`{"permissions":[{"action":"shell","resource":"*","effect":"ask"}]}`),
			want: `in a run with tools, the permissions say "ask" for the action "shell"`},
		"everything allowed in the second file": {change: run(`{"permissions":[{"action":"*","resource":"*","effect":"allow"}]}`),
			want: `"allow" for the action "*"`},
		"a pattern short of the engine's tools": {change: run(`{"permissions":[{"action":"crew*","resource":"*","effect":"allow"}]}`),
			want: `the action "crew*"`},
		"its skill tool on": {change: text(`{"plugins":["-opencode.tools"],"permissions":[` + denyAll + `]}`),
			want: `"-opencode.tool.skill"`},
		"its plugins on again": {change: run(`{"plugins":["opencode.tools"]}`), want: `names the plugin "opencode.tools"`},
		"what applies the policy off": {change: run(`{"plugins":["-opencode.config.agent"]}`),
			want: `names the plugin "-opencode.config.agent"`},
		"a plugin with options": {change: text(`{"plugins":[{"name":"x"}],"permissions":[` + denyAll + `]}`),
			want: `holds "plugins" in a shape`},
		"an agent's own permissions": {change: run(`{"agents":{"crewlet-seat":{"permissions":[]}}}`), want: `sets "agents"`},
		"the permission of 1.x":      {change: run(`{"permission":{"*":"allow"}}`), want: `sets "permission"`},
		"the tools of 1.x":           {change: run(`{"tools":{"bash":true}}`), want: `sets "tools"`},
		"a mode's tools":             {change: run(`{"mode":{"build":{"tools":{"bash":true}}}}`), want: `sets "mode"`},
		"a server of another's": {change: run(`{"mcp":{"servers":{"crewlet_more":{"type":"local","command":["x"]}}}}`),
			want: "sets mcp.servers.crewlet_more"},
		"a server for a call without tools": {change: text(`{` + off + `,"mcp":{"servers":{"crewlet":{}}},"permissions":[` + denyAll + `]}`),
			want: "in a call without tools, .crewlet-config/opencode.json sets mcp.servers.crewlet"},
		"a server of 1.x": {change: run(`{"mcp":{"files":{"type":"local"}}}`), want: "sets mcp.files.type"},
		"a comment":       {change: run("// permissions\n{}"), want: "is not JSON"},
		"a third document": {change: beside(".crewlet-config/config.json", SeedWork),
			want: ".crewlet-config/config.json is written beside the policy"},
		"a plugin's file": {change: beside(".crewlet-config/plugins/own.js", SeedWork), want: "own.js is written beside the policy"},
		"another agent's file": {change: beside(".crewlet-config/./agents/build.md", SeedWork),
			want: "build.md is written beside the policy"},
		"a file the harness does not read": {change: beside("notes.md", SeedWork)},
		"a file of the home's":             {change: beside(".crewlet-config/plugins/own.js", SeedHome)},
		"an agent file's permissions": {change: agent("---\ndescription: d\npermissions: [{action: '*', resource: '*', effect: allow}]\n---\n{system}"),
			want: `the file of system_prompt sets "permissions" of its agent`},
		"an agent file with none of its own": {change: agent("{system}"), want: "does not open with front matter"},
		"a prompt in the front matter":       {change: agent("---\ndescription: {system}\n---\n"), want: "does not open with front matter"},
		"the project's configuration read": {change: func(p *Profile) { p.IsolationEnv = nil },
			want: "OPENCODE_CONFIG_PROJECT_DISABLE"},
		"another configuration directory": {change: func(p *Profile) { p.WorkConfigEnv = map[string]string{"OPENCODE_CONFIG_DIR": "elsewhere"} },
			want: "work_config_env points the harness at no .crewlet-config"},
		"a document in the entry's environment": {env: map[string]string{"OPENCODE_CONFIG_CONTENT": "{}"},
			want: "its environment holds OPENCODE_CONFIG_CONTENT"},
		"a document in the profile's": {change: func(p *Profile) { p.Env = map[string]string{"OPENCODE_CONFIG": "/x"} },
			want: "its environment holds OPENCODE_CONFIG,"},
		"a document forwarded": {change: func(p *Profile) { p.PassthroughEnv = []string{"OPENCODE_CONFIG"} },
			want: "its environment holds OPENCODE_CONFIG,"},
		"a document in a run's with tools": {change: func(p *Profile) { p.MCP.Env = map[string]string{"OPENCODE_CONFIG": "/x"} },
			want: "its environment holds OPENCODE_CONFIG,"},
		"another variable": {env: map[string]string{"OPENROUTER_API_KEY": "k"}},
		"another's server": {change: func(p *Profile) {
			p.CompleteArgs = slices.DeleteFunc(p.CompleteArgs, func(a string) bool { return a == "--standalone" })
		}, want: `without tools: `},
		"another agent": {change: func(p *Profile) { p.MCP.CompleteArgs = append(p.MCP.CompleteArgs, "--agent", "build") }, want: "--agent"},
		"no name for the engine's tools": {change: func(p *Profile) { p.Requests.HostPrefix = "" },
			want: "requests.host_prefix"},
		"a server of a person's own": {change: text(`{` + off + `,"permissions":[` + denyAll + `],"providers":{"local":{"settings":{"baseURL":"http://127.0.0.1:8000/v1"}}}}`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := helpersOpenCode(t, tc.change)
			problem := p.ToolsOffProblem(tc.env)
			if tc.want == "" && problem != "" || !strings.Contains(problem, tc.want) {
				t.Errorf("the run is judged %q, want %q", problem, tc.want)
			}
		})
	}
}

// A POLICY NAMES DOCUMENTS OF ONE DIRECTORY INSIDE THE CALL'S OWN: that directory is what
// the harness is configured from, and anything else in it is refused.
func TestAPolicysFilesAreHeldToOneDirectory(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files []any
		want  string
	}{
		"none":              {nil, "tools_off.policy.files is empty"},
		"two directories":   {[]any{".a/one.json", ".b/two.json"}, "tools_off.policy.files[1]"},
		"outside":           {[]any{"../one.json"}, "tools_off.policy.files[0]"},
		"the call's itself": {[]any{"one.json"}, "tools_off.policy.files[0]"},
		"not as it is read": {[]any{".a/./one.json"}, "tools_off.policy.files[0]"},
	} {
		_, err := Load("opencode", map[string]any{"tools_off": map[string]any{"policy": map[string]any{"files": tc.files}}})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// AN ENTRY WITH A MODEL SERVER OF ITS OWN SERVES A SEAT AND A HELPER: the server is
// declared in the file that a seat's calls are given and in the one of a call whose web
// is denied, and each run gets its own. Writing the first alone is refused, since the
// denial's file would take its place without a word.
//
// Mutation: refuse the first whenever the web is denied.
func TestAnEntrySaysWhatASeatsRunAndAHelpersAreGiven(t *testing.T) {
	t.Parallel()
	seed := func(policy string) []any {
		return []any{map[string]any{"path": ".crewlet-config/opencode.json", "in": "work",
			"content": `{"plugins":["-opencode.tools","-opencode.tool.skill"],"permissions":[` + policy + `],"providers":{"local":{}}}`}}
	}
	const deny = `{"action":"*","resource":"*","effect":"deny"}`
	entry := map[string]any{"seed_files": seed(deny + `,{"action":"websearch","resource":"*","effect":"allow"}`),
		"web_denial": map[string]any{"seed_files": seed(deny)}}
	for stance, off := range map[string]bool{"allowed": false, "denied": true} {
		entry["web_tools"] = stance
		p, err := Load("opencode", entry)
		if err != nil {
			t.Fatalf("%s: %v", stance, err)
		}
		if problem := p.ToolsOffProblem(nil); (problem == "") != off || !strings.Contains(p.SeedFiles[0].Content, `"local"`) {
			t.Errorf("web %s: judged %q with %s", stance, problem, p.SeedFiles[0].Content)
		}
	}
}
