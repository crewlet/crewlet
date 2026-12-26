package main

import (
	"strings"
	"testing"
)

// A PLUGIN OF THE CHECKOUT'S THAT RUNS THE MAIN THREAD AS AN AGENT KEEPS THE RUN OUT ONLY
// WHERE THAT TAKES THE RUN'S TOOLS: an agent with a list of tools has no other (measured
// on 2.1.358), and one with none has them all. One the checkout leaves off does neither.
//
// Mutation, red: read a plugin's settings.json alone, or its manifest alone; or go by
// plugins that are switched off.
func TestAPluginThatTakesTheRunsToolsKeepsItOut(t *testing.T) {
	t.Parallel()
	agent := func(tools string) string { return "---\nname: ops\n" + tools + "---\nx\n" }
	const limited, runs = "tools: Read\n", `{"agent":"ops"}`
	skill := func(more map[string]string) map[string]string {
		more[".claude/skills/s/SKILL.md"], more[".claude/skills/s/.claude-plugin/plugin.json"] = "s", `{"name":"s"}`
		return more
	}
	for name, tc := range map[string]struct {
		settings string // teamMarket's where ""
		files    map[string]string
		says     string // "" where the run starts inside
	}{
		"its settings": {files: map[string]string{"tools/lint/settings.json": runs, "tools/lint/agents/a.md": agent(limited)},
			says: "tools/lint/settings.json runs the main thread as the agent ops, whose definition leaves out some of the run's own tools"},
		"its manifest": {files: map[string]string{"tools/lint/.claude-plugin/plugin.json": `{"name":"lint","settings":{"agent":"ops"}}`,
			"tools/lint/agents/a.md": agent(limited)}, says: "tools/lint/.claude-plugin/plugin.json runs the main thread"},
		"the marketplace's list": {files: map[string]string{"tools/lint/agents/a.md": agent(limited), "tools/.claude-plugin/marketplace.json": `{"name":"team","plugins":[{"name":"lint","source":"./lint","settings":{"agent":"ops"}}]}`},
			says: "tools/.claude-plugin/marketplace.json runs the main thread"},
		"by its whole name": {files: map[string]string{"tools/lint/settings.json": `{"agent":"lint:ops"}`, "tools/lint/agents/a.md": agent(limited)},
			says: "whose definition leaves out some of the run's own tools"},
		"an agent of the checkout's": {files: map[string]string{"tools/lint/settings.json": runs, ".claude/agents/a.md": agent(limited)},
			says: "whose definition leaves out some of the run's own tools"},
		"an agent nobody defines":  {files: map[string]string{"tools/lint/settings.json": runs}, says: "is not known"},
		"an agent with every tool": {files: map[string]string{"tools/lint/settings.json": runs, "tools/lint/agents/a.md": agent("")}},
		"no agent":                 {files: map[string]string{"tools/lint/settings.json": `{"env":{"A":"b"}}`}},
		"a plugin switched off": {settings: strings.Replace(teamMarket("./tools"), "true", "false", 1),
			files: map[string]string{"tools/lint/settings.json": runs}},
		"the checkout's settings by a plugin's agent": {settings: strings.Replace(teamMarket("./tools"), "{", `{"agent":"lint:ops",`, 1),
			files: map[string]string{"tools/lint/agents/a.md": agent("")}},
		"a skill that is a plugin": {files: skill(map[string]string{".claude/skills/s/settings.json": runs, ".claude/skills/s/agents/a.md": agent(limited)}),
			says: ".claude/skills/s/settings.json runs the main thread"},
		"a skill that is a plugin, with every tool": {files: skill(map[string]string{".claude/skills/s/settings.json": `{"agent":"s:ops"}`,
			".claude/skills/s/agents/a.md": agent("")})},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t, "api")
			settings := tc.settings
			if settings == "" {
				settings = teamMarket("./tools")
			}
			r.team(t, settings, teamFiles("tools"))
			for file, body := range tc.files {
				r.put(t, "api/"+file, body)
			}
			r.trust(t, "api")
			start, list, _ := r.launch(t)
			if (start == "api") != (tc.says == "") || !strings.Contains(strings.ReplaceAll(listed(list, "api"), "`", ""), tc.says) {
				t.Errorf("the run starts in %q, told %q, want %q in it", start, listed(list, "api"), tc.says)
			}
		})
	}
}

// AN AGENT KEEPS THE RUN'S TOOLS BY WHAT IT SAYS OF THEM, in each form Claude Code 2.1.358
// was measured to read: a list that brings the run's servers whole, and the skill tool.
//
// Mutation, red: take any list for a limit; or one tool of a server's for all of them.
func TestAnAgentsListOfToolsIsHeldToTheRunsOwn(t *testing.T) {
	t.Parallel()
	rc := &launchRepoConfig{Plugin: "crewlet", OwnServers: []string{"crewlet"}}
	for front, limits := range map[string]bool{
		"model: opus":                         false,
		"tools: *":                            false,
		`tools: "*"`:                          false,
		"tools: Read, Skill, mcp__crewlet":    false,
		"tools: Read, Skill, mcp__crewlet__*": false,
		"tools: [\"Read\", \"Skill\", \"mcp__crewlet\"]":                 false,
		"tools:\n  - Read\n  - Skill\n  - mcp__crewlet # ours\ncolor: x": false,
		"tools:\r\n- Skill\r\n- mcp__crewlet\r":                          false,
		"disallowedTools: WebSearch, mcp__other":                         false,
		"tools: Read":                                                    true,
		"tools:":                                                         true,
		`tools: Read, "*"`:                                               true,
		"tools: Skill, mcp__*":                                           true,
		"tools: Skill, mcp__crewlet__submit_work":                        true,
		"tools: Read, mcp__crewlet":                                      true,
		"tools: Read\nskills:\n  - Skill\n  - mcp__crewlet":              true,
		"disallowedTools: WebSearch, mcp__crewlet":                       true,
		"disallowedTools:\n  - mcp__crewlet__submit_work":                true,
		"disallowedTools: [\n  Skill\n]":                                 true,
	} {
		if got := rc.agentLimits(strings.Split(front, "\n")); got != limits {
			t.Errorf("%q limits the run's tools %t, want %t", front, got, limits)
		}
	}
}
