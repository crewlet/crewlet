package claudesettings

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

// theRuns is what every run has of its own.
var theRuns = Own{Plugin: "crewlet", Servers: []string{"crewlet", "crewlet-ci"}}

// parsed is a settings file by its keys.
func parsed(t *testing.T, file string) map[string]json.RawMessage {
	t.Helper()
	settings := Members(json.RawMessage(file))
	if settings == nil {
		t.Fatalf("%s is no settings file", file)
	}
	return settings
}

// WHAT A RUN WORKS BY IS NO SETTINGS FILE'S TO TAKE: its hooks, its memory, its skills, its servers and
// their tools. The rest is the file's: its own plugins, other servers, other rules, and any rule that
// asks, since what it asks about reaches the engine.
//
// Mutations, each red: take a rule that asks for one that denies; read `mcp__crewletter` as the run's
// server; leave a wildcard out; hold one of its servers alone; read `crewlet-start@market` as its plugin.
func TestNoSettingTakesWhatARunWorksBy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ file, says string }{
		{`{"disableAllHooks":true}`, "disableAllHooks"},
		{`{"disableAllHooks":false}`, ""},
		{`{"autoMemoryEnabled":false}`, "autoMemoryEnabled"},
		{`{"autoMemoryEnabled":true,"autoMemoryDirectory":null}`, ""},
		{`{"autoMemoryDirectory":"/x"}`, "autoMemoryDirectory"},
		{`{"enabledPlugins":{"crewlet@inline":false}}`, "crewlet@inline"},
		{`{"enabledPlugins":{"crewlet-start@inline":false}}`, "crewlet-start@inline"},
		{`{"enabledPlugins":{"crewlet@inline":true}}`, ""},
		{`{"enabledPlugins":{"crewlet-start@market":false,"x@inline":false,"crewlet":false}}`, ""},
		{`{"permissions":{"deny":["Skill"]}}`, "denies Skill"},
		{`{"permissions":{"deny":["Skill(crewlet:deploy)"]}}`, "denies Skill(crewlet:deploy)"},
		{`{"permissions":{"deny":["Bash(ls)","mcp__crewlet"]}}`, "denies mcp__crewlet"},
		{`{"permissions":{"deny":["mcp__crewlet-ci__run"]}}`, "denies mcp__crewlet-ci__run"},
		{`{"permissions":{"deny":["mcp__*"]}}`, "denies mcp__*"},
		{`{"permissions":{"deny":["*"]}}`, "denies *"},
		{`{"permissions":{"deny":["mcp__*__submit_work"]}}`, "denies mcp__*__submit_work"},
		{`{"permissions":{"deny":["Bash","Skill(own)","mcp__crewletter","mcp__web__*"]}}`, ""},
		{`{"permissions":{"ask":["*","mcp__crewlet","Skill"],"allow":["Bash"]}}`, ""},
		{`{"deniedMcpServers":[{"serverName":"web"},{"serverName":"crewlet-ci"}]}`, "deniedMcpServers"},
		{`{"deniedMcpServers":[{"serverUrl":"http://127.0.0.1*"}]}`, "deniedMcpServers"},
		{`{"deniedMcpServers":[{"serverName":"web"}]}`, ""},
		{`{"allowedMcpServers":[]}`, "allowedMcpServers"},
		{`{"allowedMcpServers":[{"serverName":"crewlet"}]}`, "allowedMcpServers"},
		{`{"allowedMcpServers":[{"serverName":"crewlet"},{"serverName":"crewlet-ci"}]}`, ""},
		{`{"allowedMcpServers":[{"serverName":"crewlet"},{"serverName":"crewlet-ci"},{"serverUrl":"https://*"}]}`, "allowedMcpServers"},
		{`{"allowedMcpServers":null,"model":"opus","env":{"A":"1"}}`, ""},
	} {
		if got := theRuns.Takes(parsed(t, tc.file)); tc.says == "" && got != "" || !strings.Contains(got, tc.says) {
			t.Errorf("%s: takes %q, want %q in it", tc.file, got, tc.says)
		}
	}
}

// HOW A RUN WAS STARTED IS NO SETTINGS FILE'S TO CHANGE, by each setting measured to outrank the command
// line. What the command line outranks is the file's, as are its limits on others: a person who writes
// them has them wherever no launch says otherwise.
//
// Mutations, each red: leave any one key out; refuse `sandbox` whole; refuse a value that switches
// nothing (`disableWorkflows: false`).
func TestNoSettingOverrulesHowARunWasStarted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ file, says string }{
		{`{"availableModels":[]}`, "availableModels"},
		{`{"enforceAvailableModels":true}`, "enforceAvailableModels"},
		{`{"modelOverrides":{"claude-opus-5-5":"x"}}`, "modelOverrides"},
		{`{"maxEffortLevel":"low"}`, "maxEffortLevel"},
		{`{"modelSettings":{"opus":{"maxEffortLevel":"low"}}}`, "maxEffortLevel for opus"},
		{`{"disableAutoMode":"disable"}`, "disableAutoMode"},
		{`{"permissions":{"disableAutoMode":"disable"}}`, "disableAutoMode"},
		{`{"permissions":{"disableBypassPermissionsMode":"disable"}}`, "disableBypassPermissionsMode"},
		{`{"permissions":{"denyInsteadOfPrompting":true}}`, "denyInsteadOfPrompting"},
		{`{"disableWorkflows":true}`, "workflows"},
		{`{"enableWorkflows":false}`, "workflows"},
		{`{"sandbox":{"enabled":true,"failIfUnavailable":true}}`, "failIfUnavailable"},
		{`{"availableModels":null,"disableWorkflows":false,"enableWorkflows":true,"sandbox":{"enabled":true}}`, ""},
		{`{"model":"haiku","effortLevel":"low","modelSettings":{"opus":{"effortLevel":"low"}},"fallbackModel":["sonnet"]}`, ""},
		{`{"permissions":{"defaultMode":"plan","deny":["*"]},"disableAllHooks":true}`, ""},
	} {
		if got := Overrules(parsed(t, tc.file)); tc.says == "" && got != "" || !strings.Contains(got, tc.says) {
			t.Errorf("%s: overrules %q, want %q in it", tc.file, got, tc.says)
		}
	}
}

// AN AGENT KEEPS THE RUN'S TOOLS BY WHAT IT SAYS OF THEM, in each form Claude Code 2.1.358 was measured
// to read: a list that brings the run's servers whole, and the skill tool. IT IS THE ONE OF ITS HEADER'S
// NAME, never its file's.
//
// Mutations, each red: take any list for a limit; take one tool of a server's for all of them; hold one
// of the run's servers alone; go by a definition of another name.
func TestAnAgentsListOfToolsIsHeldToTheRunsOwn(t *testing.T) {
	t.Parallel()
	one := Own{Plugin: "crewlet", Servers: []string{"crewlet"}}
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
		definition := []byte("---\nname: ops\n" + front + "\n---\nWork.\n")
		if defines, got := one.Agent(definition, "ops"); !defines || got != limits {
			t.Errorf("%q defines ops %t and limits the run's tools %t, want %t", front, defines, got, limits)
		}
		if defines, got := one.Agent(definition, "Ops"); defines || got {
			t.Errorf("%q is read as the agent Ops", front)
		}
	}
	if _, limits := theRuns.Agent([]byte("---\nname: ops\ntools: Skill, mcp__crewlet\n---\n"), "ops"); !limits {
		t.Error("an agent without one of the run's two servers is taken for one with both")
	}
	if defines, _ := one.Agent([]byte("---\nname: ops\ntools: Read\n"), "ops"); defines {
		t.Error("a definition whose header nothing closes is read as one")
	}
}

// A NAME WITH A STAR STANDS FOR EVERY ONE WITH SOMETHING OR NOTHING IN ITS PLACE, and any other for
// itself.
//
// Mutations, each red: read each name as the beginning of others; let what stands before the star and
// after it share letters.
func TestAVariableIsHeldByItsNameOrAPattern(t *testing.T) {
	t.Parallel()
	held := []string{"HOME", "AWS_*", "ANTHROPIC_DEFAULT_*_MODEL"}
	for name, want := range map[string]bool{"HOME": true, "HOMEPAGE": false, "home": false, "AWS_REGION": true, "AWS_": true,
		"AWS": false, "ANTHROPIC_DEFAULT_OPUS_MODEL": true, "ANTHROPIC_DEFAULT_MODEL": false, "ANTHROPIC_DEFAULT_OPUS_MODEL_NAME": false} {
		if got := Named(held, name); got != want {
			t.Errorf("%s is held %t, want %t", name, got, want)
		}
	}
}

// A SETTING IS READ BY THE SPELLING CLAUDE CODE READS, which is one: a second one in other letters is
// another setting, which must not stand in the first one's place.
//
// Mutation, red: read a file into a struct, whose fields take any case.
func TestASettingIsReadByItsOneSpelling(t *testing.T) {
	t.Parallel()
	if got := theRuns.Takes(parsed(t, `{"disableAllHooks":true,"DisableAllHooks":false}`)); got == "" {
		t.Error("another spelling of disableAllHooks stands in its place")
	}
	if got := theRuns.Takes(parsed(t, `{"DISABLEALLHOOKS":true}`)); got != "" {
		t.Errorf("a setting Claude Code doesn't read %s", got)
	}
}

// THE MARKETPLACES A FILE ADDS ARE READ BY EITHER NAME CLAUDE CODE READS THEM BY, the one it writes
// itself alone in a file of both (measured on 2.1.358).
//
// Mutations, each red: read the first name alone; the second before it; both together.
func TestAFilesMarketplacesAreReadByEitherName(t *testing.T) {
	t.Parallel()
	for file, want := range map[string]string{
		`{"extraKnownMarketplaces":{"a":{}}}`:                                    "a",
		`{"additionalMarketplaces":{"b":{}}}`:                                    "b",
		`{"additionalMarketplaces":{"b":{}},"extraKnownMarketplaces":{"a":{}}}`:  "a",
		`{"extraKnownMarketplaces":{},"additionalMarketplaces":{"b":{},"c":{}}}`: "",
		`{"AdditionalMarketplaces":{"b":{}}}`:                                    "",
	} {
		if got := slices.Sorted(maps.Keys(Marketplaces(parsed(t, file)))); strings.Join(got, " ") != want {
			t.Errorf("%s adds %q, want %q", file, got, want)
		}
	}
}

// A FILE SAYS WHICH AGENT THE MAIN THREAD IS BY A TEXT ALONE, the empty one for Claude Code's own.
//
// Mutations, each red: take a number, or null, for a name; take the empty name for nothing said.
func TestAFileNamesItsAgentByATextAlone(t *testing.T) {
	t.Parallel()
	for file, want := range map[string]struct {
		name string
		says bool
	}{
		`{"agent":"lead"}`:   {"lead", true},
		`{"agent":""}`:       {"", true},
		`{"agent":5}`:        {},
		`{"agent":null}`:     {},
		`{"agent":["lead"]}`: {},
		`{"Agent":"lead"}`:   {},
		`{}`:                 {},
	} {
		if name, says := MainAgent(parsed(t, file)); name != want.name || says != want.says {
			t.Errorf("%s names %q (%t), want %q (%t)", file, name, says, want.name, want.says)
		}
	}
}
