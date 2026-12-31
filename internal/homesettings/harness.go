package homesettings

import (
	"regexp"
	"strings"
	"sync"
)

// harnesses is each harness whose settings file in the box's home a run's launch
// writes or its flags have it write, by the harness's name (the executor's), and
// where a launch puts something of its own into an entry of the home's.
var harnesses = map[string]Run{
	"codex": {Form: TOML, Servers: "mcp_servers", Appended: [][]string{{"developer_instructions"}},
		Added: [][]string{{"shell_environment_policy", "exclude"}}},
	"grok": {Form: TOML, Servers: "mcp_servers", Added: [][]string{{"paths", "extra_rule_dirs"}, {"hooks", "*"}},
		SameKey: GrokEvent},
	"copilot":   {Form: JSONC, Harness: copilotOwn},
	"kimi-code": {Form: JSON, Servers: "mcpServers"},
	"muse-code": {Form: JSON, Servers: "mcpServers", Appended: [][]string{{"run", "system_prompt_append"}}, Harness: museOwn},
}

// For is what [Back] knows of a run of harness whose directories are dirs; false
// where this package reads none of that harness's settings.
func For(harness string, dirs ...string) (Run, bool) {
	run, ok := harnesses[harness]
	run.Dirs, run.read = dirs, map[string]map[string]any{}
	return run, ok
}

// GrokEvent is a hook event's name as Grok Build matches it across spellings
// (`PostToolUse`, `post_tool_use`, `postToolUse`).
func GrokEvent(name string) string { return strings.ToLower(strings.ReplaceAll(name, "_", "")) }

// copilotOwn is the switch Copilot saves at every start of a run, for the flag the run gives it.
func copilotOwn(path []string, value any) bool {
	return len(path) == 1 && path[0] == "experimental" && value == true
}

// musePlugin is the run's plugin for Muse Code, by its name alone or with a box's id after it.
var musePlugin = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:plugin:)?crewlet-notes(-[0-9A-Za-z]+)?(?::|$)`)
})

// museOwn is what Muse Code saves as it takes the run's plugin: that it looked at old hooks, and
// each hook's approval. A plugin named for one box goes whole; a person's no to the other stays.
func museOwn(path []string, value any) bool {
	const looked = "legacy_hook_trust_amnesty_applied"
	last := path[len(path)-1]
	if len(path) == 1 {
		return last == looked && value == true
	}
	if len(path) == 2 && path[0] == "runtime_capabilities" && last == looked {
		return true
	}
	id := musePlugin().FindStringSubmatch(last)
	if id == nil || path[0] != "runtime_capabilities" && path[0] != "plugins" {
		return false
	}
	table, _ := value.(map[string]any)
	return id[1] != "" || table["enabled"] == true
}
