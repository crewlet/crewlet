package harnessprofile

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// EVERY PROFILE'S STATEMENT IS WHAT ITS OWN CONSTRUCTION ALLOWS: the web tools
// host_tools names are those the vendor's allowlist in the call's argv, settings
// or agent file names, on every route of a call, and none once the web is
// denied. A hook is never the construction: what one alone refuses is a
// leftover. The daily check holds the vendor's binary to the same statement.
//
// Mutation: add a tool to any profile's allowlist, or a name to its host_tools.web,
// or drop codex's `web_search="disabled"`, and its case goes red.
func TestHostToolsStateWhatTheProfileAllows(t *testing.T) {
	t.Parallel()
	for name, allowed := range map[string]func(*testing.T, Profile) [][]string{
		"claude-code": argvAllows("--tools"),
		"copilot":     argvAllows("--available-tools"),
		"grok":        argvAllows("--tools"),
		// The vendor's `web` toolset is its two web tools (measured on 1.1.1).
		"hermes": func(t *testing.T, p Profile) [][]string {
			routes := argvAllows("--toolsets")(t, p)
			for i, route := range routes {
				if at := slices.Index(route, "web"); at >= 0 {
					routes[i] = slices.Replace(route, at, at+1, "web_extract", "web_search")
				}
			}
			return routes
		},
		"pi": func(t *testing.T, p Profile) [][]string {
			if !slices.Contains(p.CompleteArgs, "--no-tools") {
				t.Errorf("complete_args = %v, want --no-tools", p.CompleteArgs)
			}
			return [][]string{nil}
		},
		"qwen-code": func(t *testing.T, p Profile) [][]string {
			var settings struct {
				Tools struct{ Core []string }
			}
			seeded(t, p.SeedFiles, ".qwen/settings.json", &settings)
			return [][]string{settings.Tools.Core}
		},
		"opencode": func(t *testing.T, p Profile) [][]string {
			var routes [][]string
			for _, files := range [][]SeedFile{p.SeedFiles, p.MCP.Seed} {
				var policy struct {
					Permissions []struct{ Action, Effect string }
				}
				seeded(t, files, "/opencode.json", &policy)
				if len(policy.Permissions) == 0 || policy.Permissions[0].Action != "*" || policy.Permissions[0].Effect != "deny" {
					t.Fatalf("permissions = %v, want every action denied first", policy.Permissions)
				}
				route := []string{}
				for _, rule := range policy.Permissions[1:] {
					route = append(route, rule.Action)
				}
				routes = append(routes, route)
			}
			return routes
		},
		"muse-code": func(t *testing.T, p Profile) [][]string {
			var settings struct{ Run struct{ Toolset []string } }
			seeded(t, p.SeedFiles, "settings.json", &settings)
			routes := [][]string{settings.Run.Toolset}
			for _, arg := range slices.Concat(p.MCP.CompleteArgs, p.MCP.Args) {
				if list, ok := strings.CutPrefix(arg, "run.toolset="); ok {
					var route []string
					if err := json.Unmarshal([]byte(list), &route); err != nil {
						t.Fatal(err)
					}
					routes = append(routes, route)
				}
			}
			if len(routes) != 2 {
				t.Errorf("a run with tools names no run.toolset: %v", p.MCP)
			}
			return routes
		},
		"kimi-code": func(t *testing.T, p Profile) [][]string {
			return [][]string{agentTools(t, p.SystemPrompt.File.Template), agentTools(t, p.AppendSystemPrompt.File.Template)}
		},
		"antigravity-cli": func(t *testing.T, p Profile) [][]string {
			for _, seed := range p.SeedFiles {
				if strings.HasSuffix(seed.Path, "agents/crewlet.md") {
					return [][]string{agentTools(t, seed.Content)}
				}
			}
			t.Fatal("no agent file is seeded")
			return nil
		},
		// No allowlist: one switch per tool (TestTheCodexProfileKeepsTheHarnessToItsCall),
		// and the search's own mode, whichever name the model calls it by.
		"codex": func(_ *testing.T, p Profile) [][]string {
			var routes [][]string
			for _, args := range [][]string{p.CompleteArgs, p.MCP.CompleteArgs} {
				route := []string{}
				if !slices.Contains(args, `web_search="disabled"`) {
					route = []string{"web_search", "web__run"}
				}
				routes = append(routes, route)
			}
			return routes
		},
	} {
		for _, web := range []WebTools{WebToolsAllowed, WebToolsDenied} {
			built, _ := Builtin(name)
			if web == WebToolsDenied && !built.CanDenyWeb() {
				continue
			}
			p, err := Load(name, map[string]any{"web_tools": string(web)})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if p.HostTools == nil {
				t.Errorf("%s states no host_tools", name)
				continue
			}
			want := []string{}
			if web == WebToolsAllowed {
				want = append(want, p.HostTools.Web...)
			}
			slices.Sort(want)
			for i, route := range allowed(t, p) {
				got := slices.DeleteFunc(slices.Clone(route), func(tool string) bool {
					return tool == "" || strings.Contains(tool, "crewlet") // the engine's own server's
				})
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("%s, web %s, route %d: the call allows %q, and host_tools states %q", name, web, i, got, want)
				}
			}
		}
	}
	for _, name := range BuiltinNames() {
		if p, _ := Builtin(name); name != "custom" && p.HostTools == nil {
			t.Errorf("%s states no host_tools", name)
		}
	}
}

// argvAllows reads the lists every argv a call runs hands flag.
func argvAllows(flag string) func(*testing.T, Profile) [][]string {
	return func(t *testing.T, p Profile) [][]string {
		var routes [][]string
		for _, args := range [][]string{p.CompleteArgs, p.MCP.CompleteArgs} {
			if args == nil {
				continue // the run with tools is complete_args and mcp.args
			}
			route, found := []string{}, false
			for i, arg := range args[:len(args)-1] {
				if arg == flag {
					route, found = append(route, strings.Split(args[i+1], ",")...), true
				}
			}
			if !found {
				t.Errorf("%v names no %s", args, flag)
			}
			routes = append(routes, route)
		}
		return routes
	}
}

// placeholder is a value a run fills, unquoted in a seed's JSON.
var placeholder = regexp.MustCompile(`([:,\[])\{[a-z_]+\}`)

// seeded decodes the seed file whose path holds name.
func seeded(t *testing.T, files []SeedFile, name string, into any) {
	t.Helper()
	i := slices.IndexFunc(files, func(f SeedFile) bool { return strings.Contains(f.Path, name) })
	if i < 0 {
		t.Fatalf("no %s is seeded", name)
	}
	if err := json.Unmarshal([]byte(placeholder.ReplaceAllString(files[i].Content, "${1}0")), into); err != nil {
		t.Fatalf("%s: %v", files[i].Path, err)
	}
}

// agentTools is the tools an agent file's frontmatter lists.
func agentTools(t *testing.T, file string) []string {
	t.Helper()
	parts := strings.SplitN(file, "---\n", 3)
	if len(parts) != 3 {
		t.Fatalf("no frontmatter in %q", file)
	}
	var front struct {
		Tools *[]string `yaml:"tools"`
	}
	if err := yaml.Unmarshal([]byte(parts[1]), &front); err != nil || front.Tools == nil {
		t.Fatalf("the agent file lists no tools, which offers every one: %v", err)
	}
	return *front.Tools
}

// WHAT A CALL MAY BE OFFERED FOLLOWS ITS WEB STANCE, and a leftover stays in each.
//
// Mutation: return the web tools whatever the stance, or drop the leftovers.
func TestHostToolNamesFollowTheWebStance(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		web  WebTools
		want []string
	}{
		{"claude-code", WebToolsAllowed, []string{"WebFetch", "WebSearch"}},
		{"claude-code", WebToolsDenied, nil},
		{"claude-code", WebToolsSearch, []string{"WebSearch"}},
		{"kimi-code", WebToolsAllowed, []string{"FetchURL", "WebSearch", "select_tools"}},
		{"kimi-code", WebToolsDenied, []string{"select_tools"}},
		{"pi", WebToolsAllowed, nil},
	} {
		p, err := Load(c.name, map[string]any{"web_tools": string(c.web)})
		if err != nil {
			t.Fatal(err)
		}
		if got, said := p.HostToolNames(); !said || !slices.Equal(got, c.want) {
			t.Errorf("%s, web %s: %q, said %t, want %q", c.name, c.web, got, said, c.want)
		}
	}
	if _, said := (&Profile{}).HostToolNames(); said {
		t.Error("a profile with no host_tools says what a call is offered")
	}
}

// A LEFTOVER WITHOUT ITS REASON IS REFUSED, as is a name stated twice or a web tool
// of a harness that has none.
func TestABrokenHostToolsStatementIsRefused(t *testing.T) {
	t.Parallel()
	left := func(names []any, why string) map[string]any {
		return map[string]any{"leftovers": []any{map[string]any{"names": names, "why": why}}}
	}
	for want, c := range map[string]struct {
		harness string
		stated  map[string]any
	}{
		"why is empty":    {"claude-code", left([]any{"x"}, " ")},
		"names no tool":   {"claude-code", left(nil, "it reaches nothing")},
		"an empty name":   {"claude-code", left([]any{""}, "it reaches nothing")},
		"names already":   {"claude-code", left([]any{"x", "x"}, "it reaches nothing")},
		"has no web tool": {"pi", map[string]any{"web": []any{"fetch"}}},
	} {
		if _, err := Load(c.harness, map[string]any{"host_tools": c.stated}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want it to say %q", c.harness, err, want)
		}
	}
}
