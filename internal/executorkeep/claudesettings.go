package executorkeep

import (
	"encoding/json/jsontext"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/claudesettings"
)

// ClaudeSettings is the settings a home holds for Claude Code (`~/.claude/settings.json`), an entry
// a setting, so that two runs of a seat each land their own and a person deletes one alone: a
// variable, a permission rule, a hook, a plugin, its options, a marketplace, and every other key whole.
//
// AN ENTRY'S TEXT IS A SETTINGS FILE OF ITS OWN that holds the setting where it stands, so that it
// reads without the rest. Join puts them together LAID OUT AS CLAUDE CODE LAYS THE FILE OUT
// (2.1.358, measured: two spaces, a number as JavaScript prints it, a newline at the end), so one it
// wrote joins back byte for byte. Another comes back in that layout, less what says nothing: an
// object or a list of these that holds none, a rule or a hook said twice, a second group of hooks
// that says the same of them as an earlier one.
var ClaudeSettings Format = claudeSettings{}

type claudeSettings struct{}

func (claudeSettings) Name() string { return "claude_settings" }

// AnyOrder is text with every object's members sorted: Claude Code writes the ones it knows in an
// order of its own, whichever they stood in (2.1.358, measured).
func (claudeSettings) AnyOrder(text string) string { return settingsSorted(text) }

// The settings an entry holds one member of. Of a list in permissions and of an event's in hooks it
// holds one item.
const (
	settingsEnv          = "env"
	settingsPermissions  = "permissions"
	settingsPlugins      = "enabledPlugins"
	settingsOptions      = "pluginConfigs"
	settingsMarketplaces = claudesettings.MarketplacesKey
)

var settingsApart = []string{settingsEnv, settingsPermissions, settingsHooks, settingsPlugins, settingsOptions,
	settingsMarketplaces}

var claudeCut = settingsCut{apart: func(kind jsontext.Kind, at ...string) bool {
	return kind == '{' && len(at) == 1 && HoldsClaudeSettings(at[0]) ||
		kind == '[' && len(at) == 2 && (at[0] == settingsPermissions || at[0] == settingsHooks)
}}

// HoldsClaudeSettings reports whether a settings file's member name holds settings, an entry each, and
// so is an object in every file Claude Code reads.
func HoldsClaudeSettings(name string) bool { return slices.Contains(settingsApart, name) }

// Split keys a setting by where it stands: `env.<NAME>`, `permissions.<list>/<digest>` for a rule,
// `hooks.<Event>/<digest>` for a hook with what its group says of it, and a key kept whole by itself.
func (claudeSettings) Split(content string) ([]Entry, error) {
	file, err := readClaudeSettings(content)
	if err != nil {
		return nil, err
	}
	return claudeCut.split(file), nil
}

// EntryName is the setting of key as a person knows it ([settingsEntryName]).
func (claudeSettings) EntryName(key string) string { return settingsEntryName(key) }

// readClaudeSettings is content as Claude Code reads a settings file, each setting under one name and in
// one spelling. A MARKETPLACE BY THE NAME IT WRITES ITSELF, which it also names a fault by (measured): two
// runs' are one file's then, of which it reads that name's alone.
func readClaudeSettings(content string) (*settingsValue, error) {
	read, err := settingsObject(content)
	if err != nil {
		return nil, err
	}
	file := &settingsValue{kind: '{'}
	for i, name := range read.names {
		held := read.values[i]
		if name == claudesettings.MarketplacesAlias {
			if name = settingsMarketplaces; read.member(name) != nil {
				continue
			}
		}
		if name == settingsEnv && held.kind == '{' {
			for j, value := range held.values {
				held.values[j] = value.variable()
			}
		}
		file.set(name, held)
	}
	return file, nil
}

// ClaudeSettingsAt is the key of each setting of file that place is in, as Claude Code says where a
// fault is: the one that stands there or above it, and a group's every hook for what the group says of
// them. A place above several, an event or a list of rules, is none's: Claude Code passes over what it
// can't read there and keeps the rest (measured, 2.1.358).
func ClaudeSettingsAt(file, place string) []string {
	settings, err := readClaudeSettings(file)
	if err != nil {
		return nil // Split refuses it
	}
	within := func(outer string) bool { return place == outer || strings.HasPrefix(place, outer+".") }
	var out []string
	claudeCut.each(settings, func(s settingAt) {
		if within(s.place) || s.group != "" && within(s.group) && !within(s.group+"."+settingsHooks) {
			out = append(out, s.key)
		}
	})
	return out
}

// variable is v as the value of a variable, which is text: Claude Code reads a number or a word there
// as the text of it, and writes it so (measured).
func (v *settingsValue) variable() *settingsValue {
	if v.kind == '{' || v.kind == '[' || v.kind == '"' {
		return v
	}
	return &settingsValue{kind: '"', text: `"` + v.text + `"`}
}

// Join is the entries' settings in one file. Of two that say one setting the later holds.
func (claudeSettings) Join(entries []Entry) string { return claudeCut.join(entries) }
