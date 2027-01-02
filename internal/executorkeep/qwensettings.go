package executorkeep

import (
	"encoding/json/jsontext"
	"slices"
	"strings"
)

// QwenSettings is the settings a home or a directory holds for Qwen Code (`.qwen/settings.json`), an entry
// a setting, so that two runs of a seat each land their own and a person deletes one alone: a member of
// one of the file's objects, `ui.theme` or a server of `mcpServers`, whatever that member holds, an item
// of a list Qwen Code unites over its files ([qwenUnited]), a hook, and every other key whole.
//
// AN ENTRY'S TEXT IS A SETTINGS FILE OF ITS OWN, and Join lays them out, as [ClaudeSettings] has it: one
// Qwen Code wrote joins back in its layout, and another comes back in that one, less its comments and what
// says nothing. `$version` IS AN ENTRY LIKE ANY OTHER: by it a later release moves a setting it has
// renamed to its new name, as it does on a person's machine, and passes over one in a file without it.
var QwenSettings Format = qwenSettings{}

type qwenSettings struct{}

func (qwenSettings) Name() string { return "qwen_settings" }

// AnyOrder is [ClaudeSettings]': a member's place in its object says nothing to Qwen Code either.
func (qwenSettings) AnyOrder(text string) string { return settingsSorted(text) }

// qwenUnited is every list of its settings that Qwen Code puts together from all its files (0.28.4's and
// 0.35.1's schema, read), so an item says the same in whichever it stands. NOT `mcp.allowed`: what it leaves
// out is what it says, so it is one setting.
var qwenUnited = []string{"advanced.excludedEnvVars", "context.includeDirectories", "mcp.excluded",
	"permissions.allow", "permissions.ask", "permissions.deny", "skills.defaultDisabled", "skills.directories",
	"skills.disabled", "skills.disabledLevels", "skills.enabled", "slashCommands.disabled", "tools.disabled",
	"tools.exclude", "tools.visible"}

var qwenCut = settingsCut{apart: func(kind jsontext.Kind, at ...string) bool {
	return kind == '{' && len(at) == 1 || kind == '[' && len(at) == 2 && ListsQwenSettings(at[0], at[1])
}}

// qwenObjects is every member of the file that is an object to Qwen Code (the same two, read).
var qwenObjects = []string{"advanced", "agents", "artifact", "autofixPr", "batch", "channels", "context", "dualOutput",
	"env", "experimental", "general", "goals", "hooks", "ide", "managed", "mcp", "mcpServers", "memory", "model",
	"modelPricing", "modelProviders", "omni", "outboundCorrelation", "output", "permissions", "pluginConfigs", "policy",
	"privacy", "providerProtocol", "review", "security", "serve", "skills", "slashCommands", "telemetry", "tools", "ui",
	"verifyPr", "worktree"}

// HoldsQwenSettings reports whether a settings file's member name holds settings, and so is an object in
// every file Qwen Code reads.
func HoldsQwenSettings(name string) bool { return slices.Contains(qwenObjects, name) }

// ListsQwenSettings reports whether an item of member, of the file's object name, is a setting of its own, and
// so member a list in every file Qwen Code reads.
func ListsQwenSettings(name, member string) bool {
	return name == settingsHooks || slices.Contains(qwenUnited, name+"."+member)
}

// Split keys a setting by where it stands: `<object>.<member>`, `<object>.<list>/<digest>` for an item of a
// united list, `hooks.<Event>/<digest>` for a hook with what its group says of it, and `~version`.
func (qwenSettings) Split(content string) ([]Entry, error) {
	file, err := settingsObject(uncommented(content))
	if err != nil {
		return nil, err
	}
	return qwenCut.split(file), nil
}

// EntryName is the setting of key as a person knows it ([settingsEntryName]).
func (qwenSettings) EntryName(key string) string { return settingsEntryName(key) }

// Join is the entries' settings in one file. Of two that say one setting the later holds.
func (qwenSettings) Join(entries []Entry) string { return qwenCut.join(entries) }

// uncommented is content less its `//` and `/* */` comments, which Qwen Code reads its settings past
// (measured, 0.28.4 and 0.35.1), each a space. One that never ends stays, as text no reader takes.
func uncommented(content string) string {
	var out strings.Builder
	for i := 0; i < len(content); {
		n := 1
		switch rest := content[i:]; {
		case rest[0] == '"':
			n = quotedLen(rest)
			out.WriteString(rest[:n])
		case strings.HasPrefix(rest, "//"):
			if n = strings.IndexAny(rest, "\r\n"); n < 0 {
				n = len(rest)
			}
			out.WriteByte(' ')
		case strings.HasPrefix(rest, "/*"):
			if n = strings.Index(rest[2:], "*/"); n < 0 {
				return out.String() + rest
			}
			n += len("/**/")
			out.WriteByte(' ')
		default:
			out.WriteByte(rest[0])
		}
		i += n
	}
	return out.String()
}

// quotedLen is how much of rest, which begins with a quote, is that text, all of it where the text never ends.
func quotedLen(rest string) int {
	n := 1
	for n < len(rest) && rest[n] != '"' {
		if rest[n] == '\\' {
			n++
		}
		n++
	}
	return min(n+1, len(rest))
}
