package main

import (
	"strings"
	"testing"
)

// A PLUGIN'S OWN AGENT KEEPS NO RUN OUT, since none counts in a run (claudelaunch.go). ONE OF A
// PLUGIN'S THAT THE CHECKOUT'S SETTINGS NAME DOES where it takes the run's tools: an agent with a
// list of tools has no other (measured on 2.1.358), and one with none has them all.
//
// Mutations, each red: judge what a plugin's own settings, its manifest or its marketplace name;
// judge nothing the checkout's name, or go by plugins that are switched off.
func TestOnlyTheCheckoutsOwnAgentIsJudged(t *testing.T) {
	t.Parallel()
	agent := func(tools string) string { return "---\nname: ops\n" + tools + "---\nx\n" }
	const limited, runs = "tools: Read\n", `{"agent":"ops"}`
	names := func(agent string) string {
		return strings.Replace(teamMarket("./tools"), "{", `{"agent":"`+agent+`",`, 1)
	}
	for name, tc := range map[string]struct {
		settings string // teamMarket's where ""
		files    map[string]string
		says     string // "" where the run starts inside
	}{
		"a plugin's settings": {files: map[string]string{"tools/lint/settings.json": runs, "tools/lint/agents/a.md": agent(limited)}},
		"a plugin's manifest": {files: map[string]string{"tools/lint/.claude-plugin/plugin.json": `{"name":"lint","settings":{"agent":"ops"}}`,
			"tools/lint/agents/a.md": agent(limited)}},
		"the marketplace's list": {files: map[string]string{"tools/lint/agents/a.md": agent(limited),
			"tools/.claude-plugin/marketplace.json": `{"name":"team","plugins":[{"name":"lint","source":"./lint","settings":{"agent":"ops"}}]}`}},
		"a skill that is a plugin": {files: map[string]string{".claude/skills/s/SKILL.md": "s", ".claude/skills/s/.claude-plugin/plugin.json": `{"name":"s"}`,
			".claude/skills/s/settings.json": runs, ".claude/skills/s/agents/a.md": agent(limited)}},
		"the checkout's settings, by a plugin's agent": {settings: names("lint:ops"), files: map[string]string{"tools/lint/agents/a.md": agent(limited)},
			says: ".claude/settings.json runs the main thread as the agent lint:ops, whose definition leaves out some of the run's own tools"},
		"by one with every tool": {settings: names("lint:ops"), files: map[string]string{"tools/lint/agents/a.md": agent("")}},
		"by a skill's": {settings: names("s:ops"), files: map[string]string{".claude/skills/s/SKILL.md": "s",
			".claude/skills/s/.claude-plugin/plugin.json": `{"name":"s"}`, ".claude/skills/s/agents/a.md": agent(limited)},
			says: "whose definition leaves out some of the run's own tools"},
		"by one of a plugin switched off": {settings: strings.Replace(names("lint:ops"), "true", "false", 1),
			files: map[string]string{"tools/lint/agents/a.md": agent("")}, says: "is not known"},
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
