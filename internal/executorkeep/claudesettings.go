package executorkeep

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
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
func (claudeSettings) AnyOrder(text string) string {
	v, err := readSettings(text)
	if err != nil {
		return text // none Split gave
	}
	return v.sorted()
}

// The settings an entry holds one member of. Of a list in permissions and of an event's in hooks it
// holds one item.
const (
	settingsEnv          = "env"
	settingsPermissions  = "permissions"
	settingsHooks        = "hooks"
	settingsPlugins      = "enabledPlugins"
	settingsOptions      = "pluginConfigs"
	settingsMarketplaces = claudesettings.MarketplacesKey
)

var settingsApart = []string{settingsEnv, settingsPermissions, settingsHooks, settingsPlugins, settingsOptions,
	settingsMarketplaces}

// HoldsClaudeSettings reports whether a settings file's member name holds settings, an entry each, and
// so is an object in every file Claude Code reads.
func HoldsClaudeSettings(name string) bool { return slices.Contains(settingsApart, name) }

// settingsDigestLen is the length of the digest in the key of what has no name an entry's key takes.
const settingsDigestLen = 16

// Split keys a setting by where it stands: `env.<NAME>`, `permissions.<list>/<digest>` for a rule,
// `hooks.<Event>/<digest>` for a hook with what its group says of it, and a key kept whole by itself.
func (claudeSettings) Split(content string) ([]Entry, error) {
	var out []Entry
	said := map[string]bool{}
	err := eachSetting(content, func(s settingAt) {
		if !said[s.key] {
			said[s.key] = true
			out = append(out, Entry{Key: s.key, Text: strings.TrimSuffix(s.file.print(), "\n")})
		}
	})
	return out, err
}

// EntryName is the setting of key as a person knows it: without the digest that tells it from the
// others of its list.
func (claudeSettings) EntryName(key string) string {
	name, _, _ := strings.Cut(key, "/")
	return name
}

// settingAt is one setting of a file: the key of its entry, the file it is by itself, and where it stands
// in its own, by the names and positions on the way down with a dot between two, and for a hook its
// group too.
type settingAt struct {
	key          string
	file         *settingsValue
	place, group string
}

// eachSetting hands yield each setting of content, in the file's order.
func eachSetting(content string, yield func(settingAt)) error {
	file, err := readSettings(content)
	if err != nil {
		return err
	}
	if file.kind != '{' {
		return errors.New("not one JSON object")
	}
	for i, name := range file.names {
		held := file.values[i]
		// BY THE NAME CLAUDE CODE WRITES ITSELF, which it also names a fault by (measured): two runs' are
		// one file's then, of which it reads that name's alone.
		if name == claudesettings.MarketplacesAlias {
			if name = settingsMarketplaces; file.member(name) != nil {
				continue
			}
		}
		if held.kind != '{' || !slices.Contains(settingsApart, name) {
			yield(settingAt{key: settingsKey(name, "-_", EntryKeyMaxBytes), file: objectOf(name, held), place: name})
			continue
		}
		for j, member := range held.names {
			value, place := held.values[j], name+"."+member
			if name == settingsEnv {
				value = value.variable()
			}
			items, listed := settingsItems(name, value)
			if !listed {
				yield(settingAt{key: name + "." + settingsKey(member, "-_.@", EntryKeyMaxBytes-len(name+".")),
					file: objectOf(name, objectOf(member, value)), place: place})
				continue
			}
			list := name + "." + settingsKey(member, "-_.", EntryKeyMaxBytes-len(name+"./")-settingsDigestLen)
			for _, item := range items {
				at := settingAt{key: list + "/" + item.value.digest(), file: objectOf(name, objectOf(member, listOf(item.value))),
					place: place + "." + strconv.Itoa(item.at)}
				if item.hook >= 0 {
					at.group = at.place
					at.place += "." + settingsHooks + "." + strconv.Itoa(item.hook)
				}
				yield(at)
			}
		}
	}
	return nil
}

// ClaudeSettingsAt is the key of each setting of file that place is in, as Claude Code says where a
// fault is: the one that stands there or above it, and a group's every hook for what the group says of
// them. A place above several, an event or a list of rules, is none's: Claude Code passes over what it
// can't read there and keeps the rest (measured, 2.1.358).
func ClaudeSettingsAt(file, place string) []string {
	within := func(outer string) bool { return place == outer || strings.HasPrefix(place, outer+".") }
	var out []string
	_ = eachSetting(file, func(s settingAt) { // none of a file Split refuses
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

// settingsItem is an item of a list that is an entry of its own: a rule, or a hook in a group of its
// own that says what the hook's does. at is its place in the list, or its group's, and hook its place
// there, -1 for what is no hook of a group.
type settingsItem struct {
	value    *settingsValue
	at, hook int
}

// settingsItems is what an entry each holds of v, a member of the setting name; false for what is kept
// whole.
func settingsItems(name string, v *settingsValue) ([]settingsItem, bool) {
	if v.kind != '[' || name != settingsPermissions && name != settingsHooks {
		return nil, false
	}
	var out []settingsItem
	for i, held := range v.values {
		hooks, grouped := (*settingsValue)(nil), false
		if name == settingsHooks {
			hooks, grouped = held.hooks()
		}
		if !grouped {
			out = append(out, settingsItem{value: held, at: i, hook: -1})
			continue
		}
		for j, hook := range hooks.values {
			out = append(out, settingsItem{value: held.withHooks(listOf(hook)), at: i, hook: j})
		}
	}
	return out, true
}

// Join is the entries' settings in one file. Of two that say one setting the later holds.
func (claudeSettings) Join(entries []Entry) string {
	file := &settingsValue{kind: '{'}
	for _, e := range entries {
		if setting, err := readSettings(e.Text); err == nil { // else no text Split gave
			file = file.joined(setting)
		}
	}
	return file.print()
}

// joined is v with more put into it, both the setting at: an object by its members and a list after
// what stands there as far down as Split cuts, a hook into the group of its event that says the same
// of it, and more in v's place elsewhere.
func (v *settingsValue) joined(more *settingsValue, at ...string) *settingsValue {
	cut := len(at) == 0 || slices.Contains(settingsApart, at[0])
	switch {
	case v == nil || !cut || v.kind != more.kind:
		return more
	case v.kind == '{' && len(at) < 2:
		for i, name := range more.names {
			v.set(name, v.member(name).joined(more.values[i], append(at, name)...))
		}
		return v
	case v.kind == '[' && len(at) == 2 && at[0] == settingsPermissions:
		v.values = append(v.values, more.values...)
		return v
	case v.kind == '[' && len(at) == 2 && at[0] == settingsHooks:
		for _, group := range more.values {
			v.group(group)
		}
		return v
	}
	return more
}

// group puts an event's group into the list of them v is: its hooks after those of the one that says
// the same of its own, and the whole of it at the end where none does.
func (v *settingsValue) group(group *settingsValue) {
	if v.at == nil {
		groups := v.values
		v.at, v.values = map[string]int{}, nil
		for _, g := range groups {
			v.group(g)
		}
	}
	hooks, grouped := group.hooks()
	if !grouped {
		v.values = append(v.values, group)
		return
	}
	says := string(group.withHooks(&settingsValue{kind: '['}).compact(nil))
	if i, had := v.at[says]; had {
		same, _ := v.values[i].hooks()
		same.values = append(same.values, hooks.values...)
		return
	}
	v.at[says] = len(v.values)
	v.values = append(v.values, group)
}

// hooks is the list of hooks of an event's group, false for what is no group.
func (v *settingsValue) hooks() (*settingsValue, bool) {
	if v.kind != '{' {
		return nil, false
	}
	hooks := v.member(settingsHooks)
	return hooks, hooks != nil && hooks.kind == '['
}

// withHooks is an event's group with hooks in place of its own.
func (v *settingsValue) withHooks(hooks *settingsValue) *settingsValue {
	group := &settingsValue{kind: '{'}
	for i, name := range v.names {
		group.set(name, v.values[i])
	}
	group.set(settingsHooks, hooks)
	return group
}

// settingsKey is name in an entry's key: itself where it is letters, digits and more alone and fits
// room, a plugin's `@` as the `:` a key takes for it, else `~` and a digest, which no name begins with.
func settingsKey(name, more string, room int) string {
	if name == "" || len(name) > room || strings.ContainsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune(more, r)
	}) {
		return "~" + FileDigest(name)[:settingsDigestLen]
	}
	return strings.ReplaceAll(name, "@", ":")
}

// settingsValue is a JSON value whose members keep their order: an object's by names and values, a
// list's by values, a scalar as text. at is where an object's member stands by its name, and where a
// group does by what it says of its hooks, in a list [settingsValue.group] added to.
type settingsValue struct {
	kind   jsontext.Kind
	names  []string
	values []*settingsValue
	text   string
	at     map[string]int
}

func objectOf(name string, v *settingsValue) *settingsValue {
	o := &settingsValue{kind: '{'}
	o.set(name, v)
	return o
}

func listOf(v *settingsValue) *settingsValue {
	return &settingsValue{kind: '[', values: []*settingsValue{v}}
}

// set gives an object the member name. ONE GIVEN TWICE has the first one's place and the last one's
// value, as JavaScript reads it.
func (v *settingsValue) set(name string, to *settingsValue) {
	if i, had := v.at[name]; had {
		v.values[i] = to
		return
	}
	if v.at == nil {
		v.at = map[string]int{}
	}
	v.at[name] = len(v.names)
	v.names, v.values = append(v.names, name), append(v.values, to)
}

// member is an object's member name, nil for none.
func (v *settingsValue) member(name string) *settingsValue {
	if i, had := v.at[name]; had {
		return v.values[i]
	}
	return nil
}

// settingsDepthMax bounds how deep settings nest, a line of a text laid out being indented by its
// depth: Claude Code's own go some seven deep, so four times that is no setting's.
const settingsDepthMax = 32

// readSettings is content as Claude Code reads a settings file, a byte order mark before it included.
func readSettings(content string) (*settingsValue, error) {
	d := jsontext.NewDecoder(strings.NewReader(strings.TrimPrefix(content, "\uFEFF")),
		jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	v, err := readSettingsValue(d)
	if err != nil {
		return nil, err
	}
	if _, err = d.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, errors.New("text after the settings")
	}
	return v, nil
}

func readSettingsValue(d *jsontext.Decoder) (*settingsValue, error) {
	v := &settingsValue{kind: d.PeekKind()}
	if v.kind != '{' && v.kind != '[' {
		raw, err := d.ReadValue()
		if err != nil {
			return nil, err
		}
		raw = raw.Clone()
		err = raw.Format(jsontext.AllowInvalidUTF8(true), jsontext.CanonicalizeRawInts(true), jsontext.CanonicalizeRawFloats(true))
		v.text = string(raw)
		return v, err
	}
	if _, err := d.ReadToken(); err != nil {
		return nil, err
	}
	if d.StackDepth() > settingsDepthMax {
		return nil, fmt.Errorf("more than %d objects and lists in each other", settingsDepthMax)
	}
	for d.PeekKind() != v.end() {
		var name string
		if v.kind == '{' {
			token, err := d.ReadToken()
			if err != nil {
				return nil, err
			}
			name = token.String()
		}
		held, err := readSettingsValue(d)
		if err != nil {
			return nil, err
		}
		if v.kind == '{' {
			v.set(name, held)
		} else {
			v.values = append(v.values, held)
		}
	}
	_, err := d.ReadToken()
	return v, err
}

// end is what an object or a list ends in.
func (v *settingsValue) end() jsontext.Kind {
	if v.kind == '{' {
		return '}'
	}
	return ']'
}

// print is v as Claude Code writes a settings file.
func (v *settingsValue) print() string {
	text := jsontext.Value(v.compact(nil))
	_ = text.Indent(jsontext.WithIndent("  ")) // JSON, being what compact wrote
	return string(text) + "\n"
}

// digest is a digest of what v says, whatever the order of an object's members.
func (v *settingsValue) digest() string { return FileDigest(v.sorted())[:settingsDigestLen] }

// sorted is v with every object's members in one order.
func (v *settingsValue) sorted() string {
	text := jsontext.Value(v.compact(nil))
	_ = text.Canonicalize() // likewise
	return string(text)
}

// compact is b with v after it, in no more bytes than it takes.
func (v *settingsValue) compact(b []byte) []byte {
	if v.kind != '{' && v.kind != '[' {
		return append(b, v.text...)
	}
	b = append(b, byte(v.kind))
	for i, held := range v.values {
		if i > 0 {
			b = append(b, ',')
		}
		if v.kind == '{' {
			b, _ = jsontext.AppendQuote(b, v.names[i]) // UTF-8, being a decoder's string
			b = append(b, ':')
		}
		b = held.compact(b)
	}
	return append(b, byte(v.end()))
}
