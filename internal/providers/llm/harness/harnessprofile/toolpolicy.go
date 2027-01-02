package harnessprofile

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// ToolPolicy is how a run is left with no tool of its own by FILES that the engine writes
// for it, for a harness with no argument that says so: OpenCode's permissions, a list of
// {action, resource, effect} rules over all its documents, the last that matches deciding.
//
// WHAT IT ACCEPTS IS NAMED, never what it refuses: whatever a document, a plugin or an
// agent file says beyond this may bring a tool, and a release adds ways. Each name here
// was measured to bring none.
type ToolPolicy struct {
	// Files are the documents, each a seed of the call's own directory, in the order that
	// the harness lays them over each other. The directory of the first is the one it is
	// configured from, so nothing else may be written there but a prompt's file.
	Files []string `yaml:"files"`
	// Plugins are the `plugins` entries the documents hold between them: these, and no
	// other. Each switches one of the harness's own off.
	Plugins []string `yaml:"plugins,omitempty"`
	// Settings are what else a document may set.
	Settings []string `yaml:"settings,omitempty"`
	// AgentFields are what an agent file may say of its agent, whose own permissions stand
	// over every document's.
	AgentFields []string `yaml:"agent_fields,omitempty"`
	// Switches are the isolation_env values that keep every document but these away.
	Switches map[string]string `yaml:"switches,omitempty"`
}

// clone deep-copies t; nil stays nil.
func (t *ToolPolicy) clone() *ToolPolicy {
	if t == nil {
		return nil
	}
	return &ToolPolicy{
		Files: slices.Clone(t.Files), Plugins: slices.Clone(t.Plugins), Settings: slices.Clone(t.Settings),
		AgentFields: slices.Clone(t.AgentFields), Switches: maps.Clone(t.Switches),
	}
}

// toolPolicyProblem says why the files that p's calls are given do not leave the harness
// with no tool but the engine's, or "" where they do: those of a text function, and those
// of a run with tools, which has the mcp block's over them.
func (p *Profile) toolPolicyProblem(t *ToolPolicy) string {
	for _, name := range slices.Sorted(maps.Keys(t.Switches)) {
		if p.IsolationEnv[name] != t.Switches[name] {
			return fmt.Sprintf("isolation_env does not set %s to %q, without which the harness reads other "+
				"documents over these", name, t.Switches[name])
		}
	}
	dir := filepath.Dir(t.Files[0])
	if !slices.Contains(slices.Collect(maps.Values(p.WorkConfigEnv)), dir) {
		return fmt.Sprintf("work_config_env points the harness at no %s, where the policy is written", dir)
	}
	for _, ch := range []struct {
		field string
		file  *SystemPromptFile
	}{{"system_prompt", p.SystemPrompt.File}, {"append_system_prompt", p.AppendSystemPrompt.File}} {
		if ch.file == nil || !within(ch.file.FileName(), dir) {
			continue
		}
		if problem := t.agentFileProblem(ch.file); problem != "" {
			return fmt.Sprintf("the file of %s %s", ch.field, problem)
		}
	}
	prefix := ""
	if p.Requests != nil {
		prefix = p.Requests.HostPrefix
	}
	if prefix == "" {
		return "the profile names no requests.host_prefix to tell the engine's tools from another's"
	}
	tools := make([]SeedFile, 0, len(p.MCP.Seed))
	for _, f := range p.MCP.Seed {
		// AS A RUN WRITES IT: its placeholders are no JSON until they are filled.
		f.Content = p.MCP.Render(f.Content, MCPValues{RelayCommand: "crewlet"})
		tools = append(tools, f)
	}
	for _, run := range []struct {
		of, server string
		seeds      []SeedFile
	}{
		{"a call without tools", "", p.SeedFiles},
		{"a run with tools", strings.TrimSuffix(prefix, "_"), slices.Concat(p.SeedFiles, tools)},
	} {
		if problem := t.problemIn(run.seeds, dir, prefix, run.server); problem != "" {
			return fmt.Sprintf("in %s, %s", run.of, problem)
		}
	}
	return ""
}

// problemIn judges what one kind of call is given, where the harness is configured from
// dir, the engine's tools are those whose name starts with prefix, and server is the one
// that has them, "" for a call that has none.
func (t *ToolPolicy) problemIn(seeds []SeedFile, dir, prefix, server string) string {
	written := map[string]string{}
	for _, f := range seeds {
		at := filepath.Clean(f.Path)
		switch {
		case f.Scope() != SeedWork || !within(at, dir):
			// Nothing of the home configures a harness that is pointed at dir.
		case !slices.Contains(t.Files, at):
			return fmt.Sprintf("%s is written beside the policy, where the harness reads it", f.Path)
		default:
			written[at] = f.Content // a later one is written over an earlier one
		}
	}
	var rules []map[string]string
	var plugins []string
	for _, at := range t.Files {
		content, ok := written[at]
		if !ok {
			continue
		}
		if problem := t.read(content, server, &rules, &plugins); problem != "" {
			return fmt.Sprintf("%s %s", at, problem)
		}
	}
	for _, name := range t.Plugins {
		if !slices.Contains(plugins, name) {
			return fmt.Sprintf("no document's plugins hold %q, without which the harness offers a tool whatever "+
				"its permissions say", name)
		}
	}
	return rulesProblem(rules, prefix)
}

// read adds the permissions and plugins of one document, or says what it holds that may
// bring a tool: server is problemIn's.
func (t *ToolPolicy) read(content, server string, rules *[]map[string]string, plugins *[]string) string {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(content), &doc); err != nil {
		return fmt.Sprintf("is not JSON, so nothing says what it allows: %v", err)
	}
	var own struct {
		permissions []map[string]string
		plugins     []string
		mcp         map[string]map[string]json.RawMessage
	}
	for name, into := range map[string]any{"permissions": &own.permissions, "plugins": &own.plugins, "mcp": &own.mcp} {
		if raw, set := doc[name]; set {
			if err := json.Unmarshal(raw, into); err != nil {
				return fmt.Sprintf("holds %q in a shape that nothing here reads: %v", name, err)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(doc)) {
		switch {
		case name == "permissions":
			*rules = append(*rules, own.permissions...)
		case name == "plugins":
			for _, plugin := range own.plugins {
				if !slices.Contains(t.Plugins, plugin) {
					return fmt.Sprintf("names the plugin %q, and only %s is known to bring no tool", plugin,
						strings.Join(t.Plugins, ", "))
				}
			}
			*plugins = append(*plugins, own.plugins...)
		case name == "mcp":
			for _, part := range slices.Sorted(maps.Keys(own.mcp)) {
				for _, other := range slices.Sorted(maps.Keys(own.mcp[part])) {
					if part != "servers" || other != server {
						return fmt.Sprintf("sets mcp.%s.%s, and the only tool server of a run is the engine's, which the "+
							"mcp block's own document names", part, other)
					}
				}
			}
		case !slices.Contains(t.Settings, name):
			return fmt.Sprintf("sets %q, which is not known to bring no tool", name)
		}
	}
	return ""
}

// rulesProblem says why rules, of which the last that matches decides, leave a tool that
// is not the engine's.
func rulesProblem(rules []map[string]string, prefix string) string {
	all := slices.IndexFunc(rules, func(r map[string]string) bool {
		return maps.Equal(r, map[string]string{"action": "*", "resource": "*", "effect": "deny"})
	})
	if all < 0 {
		return "no permission denies every action on everything, and the harness allows what none denies"
	}
	for _, r := range rules[all+1:] {
		// ASKING IS OFFERING: a tool whose rule asks is on the model's list (measured).
		if r["effect"] != "deny" && !strings.HasPrefix(r["action"], prefix) {
			return fmt.Sprintf("the permissions say %q for the action %q after denying every one, and only the engine's "+
				"tools (%s*) may be had", r["effect"], r["action"], prefix)
		}
	}
	return ""
}

// agentFileProblem says what f says of an agent that may bring a tool, or "".
func (t *ToolPolicy) agentFileProblem(f *SystemPromptFile) string {
	front, body, ok := frontMatter(f.Template)
	switch {
	case !ok && f.Discovered != DiscoverySelected:
		return "" // no agent's file: instructions alone
	case !ok || !strings.Contains(body, "{system}") || strings.Contains(front, "{system}"):
		return "does not open with front matter of its own, so the prompt could say what its agent may do"
	}
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(front), &fields); err != nil {
		return fmt.Sprintf("has front matter that is not YAML: %v", err)
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains(t.AgentFields, name) {
			return fmt.Sprintf("sets %q of its agent, which is not known to bring no tool", name)
		}
	}
	return ""
}

// frontMatter splits an agent file at its front matter, false where it opens with none.
func frontMatter(template string) (front, body string, ok bool) {
	rest, ok := strings.CutPrefix(template, "---\n")
	if !ok {
		return "", "", false
	}
	return strings.Cut(rest, "\n---\n")
}

// validate holds a policy to its shape.
func (t *ToolPolicy) validate(add func(string, ...any)) {
	if len(t.Files) == 0 {
		add("tools_off.policy.files is empty: name the documents that hold the policy, in the order the harness lays them")
		return
	}
	dir := filepath.Dir(t.Files[0])
	for i, at := range t.Files {
		if at != filepath.Clean(at) || !staysInside(at) || dir == "." || filepath.Dir(at) != dir {
			add("tools_off.policy.files[%d] is %q: give each as a file of one directory inside the call's own, which "+
				"the harness is configured from", i, at)
		}
	}
}
