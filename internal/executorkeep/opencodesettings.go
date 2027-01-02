package executorkeep

import (
	"encoding/json/jsontext"
	"slices"
	"strings"
)

// OpenCodeSettings is the settings a home or a directory holds for OpenCode (`opencode.json`,
// `opencode.jsonc`), an entry a setting: a member of one of the file's objects, `agents.review`, or a server
// of `mcp.servers`, whatever that member holds, an item of a list that says the same beside any others
// ([openCodeListed]), and every other key whole. An entry's text is a settings file of its own, and Join lays
// them out, as [ClaudeSettings] has it, less their comments and what says nothing. EACH STAYS UNDER THE NAME
// ITS FILE HAS IT BY: OpenCode reads what an older release called `agent` beside today's `agents` (read,
// 2.3.2 and 2.7.0).
//
// OF ITS RULES THE LAST THAT FITS DECIDES, so what a list says twice stands where it is said last, and a
// `permission` or a `tools` in another order has changed. One setting that only moves among others has not:
// it stays where the kept copy has it.
var OpenCodeSettings Format = openCodeSettings{}

type openCodeSettings struct{}

func (openCodeSettings) Name() string { return "opencode_settings" }

// AnyOrder is text with every object's members sorted, as in [ClaudeSettings], but those of rules by name.
func (openCodeSettings) AnyOrder(text string) string {
	v, err := readSettings(text)
	if err != nil {
		return text // none split gave
	}
	return string(v.arranged(func(name string) bool { return name == "permission" || name == "tools" }).compact(nil))
}

// openCodeServers is the object in an object of the file's whose members are an entry each.
const openCodeServers = "mcp.servers"

// openCodeListed is every list an item of which says the same whatever stands beside it, or does by its
// place among them alone, as a rule. NOT `enabled_providers`: what it leaves out is what it says, so it is
// one setting.
var openCodeListed = []string{"disabled_providers", "experimental.policies", "instructions", "permissions", "plugin",
	"plugins", "policies", "skills", "skills.paths", "skills.urls", "watcher.ignore"}

var openCodeCut = settingsCut{ranked: true, apart: func(kind jsontext.Kind, at ...string) bool {
	place := strings.Join(at, ".")
	return kind == '{' && (len(at) == 1 || place == openCodeServers) || kind == '[' && ListsOpenCodeSettings(place)
}}

// openCodeObjects is every place of a file that is an object to OpenCode and nothing else (both, read).
// `permission` may be a word too, `skills` a list, and `formatter`, `lsp`, `warming` and `websearch` a switch.
var openCodeObjects = []string{"agent", "agents", "attachment", "command", "commands", "compaction", "enterprise",
	"experimental", "identities", "mcp", openCodeServers, "media", "mode", "provider", "providers", "reference",
	"references", "tool_output", "tools", "watcher", "worktree"}

// HoldsOpenCodeSettings reports whether place, a name of a settings file or `<name>.<member>`, holds
// settings, and so is an object in every file OpenCode reads.
func HoldsOpenCodeSettings(place string) bool { return slices.Contains(openCodeObjects, place) }

// ListsOpenCodeSettings reports whether an item of what stands at place, where that is a list, is a setting of
// its own.
func ListsOpenCodeSettings(place string) bool { return slices.Contains(openCodeListed, place) }

// Split keys a setting by where it stands: `<object>.<member>`, `mcp.servers.<name>`, `<list>/<digest>` or
// `<object>.<list>/<digest>` for an item, and `~schema`.
func (openCodeSettings) Split(content string) ([]Entry, error) {
	file, err := settingsObject(untrailed(uncommented(content)))
	if err != nil {
		return nil, err
	}
	return openCodeCut.split(file), nil
}

// EntryName is the setting of key as a person knows it ([settingsEntryName]).
func (openCodeSettings) EntryName(key string) string { return settingsEntryName(key) }

// Join is the entries' settings in one file. Of two that say one setting the later holds.
func (openCodeSettings) Join(entries []Entry) string { return openCodeCut.join(entries) }

// untrailed is content, which has no comment, less the comma after the last member of an object or item of a
// list, which OpenCode reads past (measured, 2.3.2 and 2.7.0), each a space. One with nothing before it stays,
// as text no reader takes.
func untrailed(content string) string {
	var out strings.Builder
	last := byte(',') // the last byte of out that is no blank
	for i := 0; i < len(content); {
		n, as := 1, content[i]
		switch rest := content[i:]; as {
		case '"':
			n = quotedLen(rest)
		case ' ', '\t', '\r', '\n':
			as = last
		case ',':
			next := strings.TrimLeft(rest[1:], " \t\r\n")
			if !strings.ContainsRune("{[", rune(last)) && next != "" && (next[0] == '}' || next[0] == ']') {
				out.WriteByte(' ')
				i++
				continue
			}
		}
		out.WriteString(content[i : i+n])
		last, i = as, i+n
	}
	return out.String()
}
