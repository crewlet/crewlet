package executorkeep

import (
	"encoding/json/jsontext"
	"errors"
	"strings"
)

// QwenExtensionState is what Qwen Code keeps about a person's extensions beside them, each file an object of
// objects and each member of those an entry: in `extension-enablement.json` the rules that switch one
// extension on or off in a directory (`acme.overrides`), and in `extension-preferences.json` one's scope and
// its servers that are off. A LIST IS ONE ENTRY, unlike in [QwenSettings]: the last rule that fits a
// directory decides, so their order is what they say.
var QwenExtensionState Format = qwenExtensionState{}

type qwenExtensionState struct{}

var qwenStateCut = settingsCut{apart: func(kind jsontext.Kind, at ...string) bool { return kind == '{' && len(at) == 1 }}

func (qwenExtensionState) Name() string { return "qwen_extension_state" }

// Split keys an entry `<extension>.overrides`, or `<object>.<extension>`.
func (qwenExtensionState) Split(content string) ([]Entry, error) {
	file, err := settingsObject(content)
	if err != nil {
		return nil, err
	}
	return qwenStateCut.split(file), nil
}

// Join is the entries' members in one file. Of two that say one member the later holds.
func (qwenExtensionState) Join(entries []Entry) string { return qwenStateCut.join(entries) }

// EntryName is the member of key as the file has it ([settingsEntryName]).
func (qwenExtensionState) EntryName(key string) string { return settingsEntryName(key) }

// AnyOrder is [ClaudeSettings]': a member's place in its object says nothing.
func (qwenExtensionState) AnyOrder(text string) string { return settingsSorted(text) }

// QwenWorkExtensions is the extensions a directory declares for Qwen Code (`.qwen/extensions.json`, as
// `qwen extensions install --scope project` writes it), an entry each. THE VERSION IS NO ENTRY, AND IN EVERY
// ONE'S TEXT: where the file says another, or none, or nothing but it, Qwen Code loads no extension at all,
// the home's among them (measured, 0.35.1). What else a file holds it doesn't read, and drops as it writes.
var QwenWorkExtensions Format = qwenWorkExtensions{}

type qwenWorkExtensions struct{}

// The members of the file, and the one version Qwen Code reads.
const (
	qwenDeclaredVersion = "version"
	qwenDeclaredIs      = "1"
	qwenDeclared        = "extensions"
)

var qwenDeclaredCut = settingsCut{apart: func(kind jsontext.Kind, at ...string) bool {
	return kind == '{' && len(at) == 1 && at[0] == qwenDeclared
}}

func (qwenWorkExtensions) Name() string { return "qwen_work_extensions" }

// Split keys a declaration `extensions.<name>`.
func (f qwenWorkExtensions) Split(content string) ([]Entry, error) {
	file, err := settingsObject(content)
	if err != nil {
		return nil, err
	}
	if version := file.member(qwenDeclaredVersion); version == nil || version.text != qwenDeclaredIs {
		return nil, errors.New("its " + qwenDeclaredVersion + " is not " + qwenDeclaredIs)
	}
	declared := file.member(qwenDeclared)
	if declared == nil || declared.kind != '{' {
		return nil, errors.New("its " + qwenDeclared + " are no object")
	}
	entries := qwenDeclaredCut.split(objectOf(qwenDeclared, declared))
	for i, e := range entries {
		entries[i].Text = strings.TrimSuffix(f.Join([]Entry{e}), "\n")
	}
	return entries, nil
}

// Join is the entries' declarations in one file, as Qwen Code lays it out.
func (qwenWorkExtensions) Join(entries []Entry) string {
	file := objectOf(qwenDeclaredVersion, &settingsValue{kind: '0', text: qwenDeclaredIs})
	file.set(qwenDeclared, &settingsValue{kind: '{'})
	for _, e := range entries {
		if declared, err := settingsObject(e.Text); err == nil { // else no text split gave
			file = qwenDeclaredCut.joined(file, declared)
		}
	}
	return file.print()
}

// EntryName is the declaration of key as the file has it ([settingsEntryName]).
func (qwenWorkExtensions) EntryName(key string) string { return settingsEntryName(key) }

// AnyOrder is [ClaudeSettings]': a member's place in its object says nothing.
func (qwenWorkExtensions) AnyOrder(text string) string { return settingsSorted(text) }
