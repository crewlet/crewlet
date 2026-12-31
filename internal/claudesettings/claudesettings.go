// Package claudesettings is the one reading of what settings of Claude Code's take from a run
// Crewlet starts, or decide in place of how it is started. Two ask: the engine, of the settings a
// seat's runs leave in their home, which it keeps from one run to the next
// (internal/sandbox/executor), and the note helper, of a checkout's, before a run starts in it
// (internal/notehelper; ADR-0215). It imports nothing outside the standard library, so the helper's
// builds stay small (as internal/repoconfig).
//
// WHAT A LAUNCH GIVES ITS RUN NO SUCH SETTING TAKES OR OVERRULES, as in a cloud session of Claude
// Code's own, where a variable the launch sets wins over a settings file's. Everything else is the
// file's to set: its hooks, its other rules and variables, what a person's session would run with.
//
// Each rule here was measured on 2.1.358, as a run is started: in print mode, its own hooks and
// servers handed on the command line. Lists of rules and servers add up across Claude Code's
// settings files and a list of allowed ones narrows them, so nothing the launch hands it undoes one.
// What is off for a value that is not the one named (`disableAllHooks: "true"`) is Claude Code's to
// refuse with the file.
package claudesettings

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Own is what a run has of its own that settings can take away: the plugin its skills are in, by its
// name, and its own MCP servers. A seat's other servers are the file's to deny, as a person's are.
type Own struct {
	Plugin  string
	Servers []string
}

// Takes is what settings, by their top-level keys, take away of what a run works by, "" for nothing:
// every hook, the seat's memory, a plugin of the run's own, its skills, its servers or their tools.
// What an `agent` takes is its definition's to say ([Own.Agent]).
func (o Own) Takes(settings map[string]json.RawMessage) string {
	if string(settings["disableAllHooks"]) == "true" {
		return "sets disableAllHooks to true, which switches the run's own hooks off too"
	}
	if string(settings["autoMemoryEnabled"]) == "false" {
		return "sets autoMemoryEnabled to false, which switches the seat's memory off"
	}
	if raw, ok := settings["autoMemoryDirectory"]; ok && string(raw) != "null" {
		return "sets autoMemoryDirectory, which would keep the seat's memory elsewhere"
	}
	for name, on := range Members(settings["enabledPlugins"]) {
		if own := strings.TrimSuffix(name, "@inline"); own != name && string(on) == "false" &&
			(own == o.Plugin || strings.HasPrefix(own, o.Plugin+"-")) {
			return "switches " + name + " off, a plugin of the run's own"
		}
	}
	// NO RULE THAT ASKS TAKES ANYTHING AWAY: what it asks about reaches the engine, which lets the
	// run's own tools through and puts the rest to a person (internal/harnessprompt).
	var denied []string
	_ = json.Unmarshal(Members(settings["permissions"])["deny"], &denied)
	if at := slices.IndexFunc(denied, o.names); at >= 0 {
		return fmt.Sprintf("denies %s, which takes the run's own tools or skills away", denied[at])
	}
	return o.serversOff(settings)
}

// Overrules is what settings decide in the place of how a run was started, "" for nothing: the model
// it is answered by, its effort, who decides on its steps, whether it has workflows, or whether it
// starts at all. What a launch says on the command line outranks the rest a file may say of these:
// its `model`, its `effortLevel`, its `permissions.defaultMode`.
func Overrules(settings map[string]json.RawMessage) string {
	set := func(held map[string]json.RawMessage, key string) bool {
		raw, ok := held[key]
		return ok && string(raw) != "null"
	}
	for _, key := range []string{"availableModels", "enforceAvailableModels", "modelOverrides"} {
		if set(settings, key) {
			return "sets " + key + ", by which another model may answer than the one the run was started with"
		}
	}
	const effort = ", which holds the run below the effort it was started with"
	if set(settings, "maxEffortLevel") {
		return "sets maxEffortLevel" + effort
	}
	for model, own := range Members(settings["modelSettings"]) {
		if set(Members(own), "maxEffortLevel") {
			return "sets maxEffortLevel for " + model + effort
		}
	}
	permissions := Members(settings["permissions"])
	for _, key := range []string{"disableAutoMode", "disableBypassPermissionsMode"} {
		if Locks(settings[key]) || Locks(permissions[key]) {
			return "sets " + key + ", which takes away the permission mode the run was started in"
		}
	}
	if string(permissions["denyInsteadOfPrompting"]) == "true" {
		return "sets permissions.denyInsteadOfPrompting, by which a step that should ask is refused unasked"
	}
	if string(settings["disableWorkflows"]) == "true" || string(settings["enableWorkflows"]) == "false" {
		return "switches workflows off, which the run was started with"
	}
	if string(Members(settings["sandbox"])["failIfUnavailable"]) == "true" {
		return "sets sandbox.failIfUnavailable, which ends a run at its start in a box without Claude Code's sandbox"
	}
	return ""
}

// names reports whether the permissions rule d names a tool or a skill of the run's own: the skill
// tool, a skill of the run's plugin, or its server's tools, whole, one of them or by a wildcard,
// WHICH IS TAKEN FOR THE RUN'S wherever it could be.
func (o Own) names(d string) bool {
	upTo, _, wild := strings.Cut(d, "*")
	names := func(all string) bool {
		return strings.HasPrefix(d, all) || wild && strings.HasPrefix(all, upTo)
	}
	return d == "Skill" || names("Skill("+o.Plugin+":") || slices.ContainsFunc(o.Servers, func(name string) bool {
		return d == "mcp__"+name || names("mcp__"+name+"__")
	})
}

// serversOff is how settings keep Crewlet's own server from the run: a list of denied ones naming it
// or an address, which may be its own, or a list of allowed ones without it, or with an address,
// which each one reached by one has then to match.
func (o Own) serversOff(settings map[string]json.RawMessage) string {
	var denied, allowed []json.RawMessage
	named := func(e json.RawMessage) string { return Text(Members(e)["serverName"]) }
	addressed := func(e json.RawMessage) bool { return Members(e)["serverUrl"] != nil }
	_ = json.Unmarshal(settings["deniedMcpServers"], &denied)
	for _, e := range denied {
		if addressed(e) || slices.Contains(o.Servers, named(e)) {
			return "denies an MCP server by deniedMcpServers that is or may be the run's own"
		}
	}
	if raw, ok := settings["allowedMcpServers"]; !ok || string(raw) == "null" {
		return ""
	}
	_ = json.Unmarshal(settings["allowedMcpServers"], &allowed)
	byURL := slices.ContainsFunc(allowed, addressed)
	for _, name := range o.Servers {
		if byURL || !slices.ContainsFunc(allowed, func(e json.RawMessage) bool { return named(e) == name }) {
			return "allows only the MCP servers its allowedMcpServers lists, which the run's own is not known to be among"
		}
	}
	return ""
}

// Agent reports whether definition, a subagent's file, defines the agent name, and whether the main
// thread run as that one goes without some of the run's own tools: Claude Code then offers the model
// the agent's list alone. That is a `tools` which is not `*` alone and lacks the skill tool or one of
// the run's servers whole, as `mcp__<server>` or `mcp__<server>__*`, the forms that bring all of one's
// tools (a wider wildcard brings none); or a `disallowedTools` that names one.
func (o Own) Agent(definition []byte, name string) (defines, limits bool) {
	front, _ := Frontmatter(definition)
	if names, _ := frontList(front, "name"); !slices.Contains(names, name) {
		return false, false
	}
	if out, _ := frontList(front, "disallowedTools"); slices.ContainsFunc(out, o.names) {
		return true, true
	}
	tools, listed := frontList(front, "tools")
	if !listed || slices.Equal(tools, []string{"*"}) {
		return true, false
	}
	return true, !slices.Contains(tools, "Skill") || slices.ContainsFunc(o.Servers, func(name string) bool {
		return !slices.Contains(tools, "mcp__"+name) && !slices.Contains(tools, "mcp__"+name+"__*")
	})
}

// Frontmatter is a Markdown file's header lines, and whether it has one: line 1,
// after an optional BOM, is `---`, and a later `---` line closes it, either
// line LF or CRLF (Copilot 1.0.129, measured, rows F1 and i1; Claude Code
// 2.1.310 reads an unclosed one as none, measured).
func Frontmatter(raw []byte) ([]string, bool) {
	lines := strings.Split(strings.TrimPrefix(string(raw), "\uFEFF"), "\n")
	if strings.TrimSuffix(lines[0], "\r") != "---" {
		return nil, false
	}
	end := slices.IndexFunc(lines[1:], func(l string) bool { return strings.TrimSuffix(l, "\r") == "---" })
	if end < 0 {
		return nil, false
	}
	return lines[1 : 1+end], true
}

// frontList is the entries a frontmatter gives key, and whether it has the key: by commas,
// in brackets or a line each, up to the next line that is not indented or an entry's.
func frontList(front []string, key string) (entries []string, listed bool) {
	within := false
	for _, line := range front {
		if line = strings.TrimSuffix(line, "\r"); line != "" && !strings.ContainsAny(line[:1], " \t-]#") {
			name, value, _ := strings.Cut(line, ":")
			within, line = strings.TrimSpace(name) == key, value
			listed = listed || within
		}
		if !within {
			continue
		}
		line, _, _ = strings.Cut(" "+line, " #")
		for entry := range strings.SplitSeq(line, ",") {
			if entry = strings.Trim(strings.TrimPrefix(strings.TrimSpace(entry), "- "), "[]\"' \t"); entry != "" {
				entries = append(entries, entry)
			}
		}
	}
	return entries, listed
}

// Members is the object raw by its keys, SPELLED AS CLAUDE CODE READS THEM, where a
// struct's take any case, so that a second spelling could stand in the first one's place;
// nil for what is no object.
func Members(raw json.RawMessage) map[string]json.RawMessage {
	var object map[string]json.RawMessage
	_ = json.Unmarshal(raw, &object)
	return object
}

// The setting by which a file adds marketplaces of plugins, as Claude Code writes it, and the other name
// it reads it by in a file that holds none under the first (measured).
const (
	MarketplacesKey   = "extraKnownMarketplaces"
	MarketplacesAlias = "additionalMarketplaces"
)

// Marketplaces is each marketplace of plugins that settings add, by its name.
func Marketplaces(settings map[string]json.RawMessage) map[string]json.RawMessage {
	added, ok := settings[MarketplacesKey]
	if !ok {
		added = settings[MarketplacesAlias]
	}
	return Members(added)
}

// MainAgent is the agent settings run the main thread as, "" for Claude Code's own, and whether they
// say: a value that is no text has Claude Code drop the whole file. OF SEVERAL FILES THE LAST THAT SAYS
// COUNTS, by an empty name too (each measured on 2.1.358).
func MainAgent(settings map[string]json.RawMessage) (name string, says bool) {
	var agent *string
	if json.Unmarshal(settings["agent"], &agent) != nil || agent == nil {
		return "", false
	}
	return *agent, true
}

// Text is a setting's value as the variable or the word it is.
func Text(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw) // a number or a boolean, as written
}

// On reports whether a switch's value switches it on, as Claude Code reads one.
func On(value string) bool {
	return !slices.Contains([]string{"", "0", "false", "no", "off"}, strings.ToLower(value))
}

// Locks reports whether value turns one of Claude Code's permission modes off, whose
// settings take that one word alone.
func Locks(value json.RawMessage) bool { return Text(value) == "disable" }

// Named reports whether one of names is the variable name, or stands for it by a `*` that takes
// whatever stands in its place.
func Named(names []string, name string) bool {
	return slices.ContainsFunc(names, func(pattern string) bool {
		before, after, every := strings.Cut(pattern, "*")
		return name == pattern || every && len(name) >= len(before)+len(after) &&
			strings.HasPrefix(name, before) && strings.HasSuffix(name, after)
	})
}
