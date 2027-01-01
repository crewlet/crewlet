package executorkeep

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// settingsCut is how a harness's settings file, one JSON object, is cut into entries, each a file of its
// own that holds one setting where it stands: whether an entry each holds the members of the file's
// object name, and the items of its list member. A list of hooks is one of groups, and an entry each
// holds its hooks.
type settingsCut struct {
	members func(name string) bool
	items   func(name, member string) bool
}

// settingsHooks is the object a settings file holds its hooks in, and a group of them its list.
const settingsHooks = "hooks"

// settingsDigestLen is the length of the digest in the key of what has no name an entry's key takes.
const settingsDigestLen = 16

// settingsNameMax is the most of a key an object's name has: what [EntryKeyMaxBytes] leaves of it beside
// a member and an item that are a digest each.
const settingsNameMax = EntryKeyMaxBytes - len(".~/") - 2*settingsDigestLen

// split is file's entries, keyed by where each stands: `<object>.<member>`, `<object>.<list>/<digest>` for
// an item of a list, a hook's with what its group says of it, and by its name what is kept whole.
func (c settingsCut) split(file *settingsValue) []Entry {
	var out []Entry
	said := map[string]bool{}
	c.each(file, func(s settingAt) {
		if !said[s.key] {
			said[s.key] = true
			out = append(out, Entry{Key: s.key, Text: strings.TrimSuffix(s.file.print(), "\n")})
		}
	})
	return out
}

// settingAt is one setting of a file: the key of its entry, the file it is by itself, and where it stands
// in its own, by the names and positions on the way down with a dot between two, and for a hook its
// group too.
type settingAt struct {
	key          string
	file         *settingsValue
	place, group string
}

// each hands yield each setting of file, in its order.
func (c settingsCut) each(file *settingsValue, yield func(settingAt)) {
	for i, name := range file.names {
		held := file.values[i]
		if held.kind != '{' || !c.members(name) {
			yield(settingAt{key: settingsTopKey(name, EntryKeyMaxBytes), file: objectOf(name, held), place: name})
			continue
		}
		in := settingsTopKey(name, settingsNameMax) + "."
		for j, member := range held.names {
			value, place := held.values[j], name+"."+member
			if value.kind != '[' || !c.items(name, member) {
				yield(settingAt{key: in + settingsKey(member, "-_.@", EntryKeyMaxBytes-len(in)),
					file: objectOf(name, objectOf(member, value)), place: place})
				continue
			}
			list := in + settingsKey(member, "-_.", EntryKeyMaxBytes-len(in+"/")-settingsDigestLen)
			for _, item := range value.items(name == settingsHooks) {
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
}

// settingsItem is an item of a list that is an entry of its own: a rule, or a hook in a group of its
// own that says what the hook's does. at is its place in the list, or its group's, and hook its place
// there, -1 for what is no hook of a group.
type settingsItem struct {
	value    *settingsValue
	at, hook int
}

// items is what an entry each holds of v, a list, one of groups of hooks where grouped says so.
func (v *settingsValue) items(grouped bool) []settingsItem {
	var out []settingsItem
	for i, held := range v.values {
		hooks, group := held.hooks()
		if !grouped || !group {
			out = append(out, settingsItem{value: held, at: i, hook: -1})
			continue
		}
		for j, hook := range hooks.values {
			out = append(out, settingsItem{value: held.withHooks(listOf(hook)), at: i, hook: j})
		}
	}
	return out
}

// join is the entries' settings in one file. Of two that say one setting the later holds.
func (c settingsCut) join(entries []Entry) string {
	file := &settingsValue{kind: '{'}
	for _, e := range entries {
		if setting, err := readSettings(e.Text); err == nil { // else no text split gave
			file = c.joined(file, setting)
		}
	}
	return file.print()
}

// joined is v with more put into it, both the setting at: an object by its members and a list after
// what stands there as far down as split cuts, a hook into the group of its event that says the same
// of it, and more in v's place elsewhere.
func (c settingsCut) joined(v, more *settingsValue, at ...string) *settingsValue {
	switch {
	case v == nil || v.kind != more.kind || len(at) > 0 && !c.members(at[0]):
		return more
	case v.kind == '{' && len(at) < 2:
		for i, name := range more.names {
			v.set(name, c.joined(v.member(name), more.values[i], append(at, name)...))
		}
		return v
	case v.kind == '[' && len(at) == 2 && c.items(at[0], at[1]) && at[0] != settingsHooks:
		v.values = append(v.values, more.values...)
		return v
	case v.kind == '[' && len(at) == 2 && c.items(at[0], at[1]):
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

// settingsTopKey is name, a member of the file's own, in an entry's key ([settingsKey]): one of the names a
// JSON file has for itself, `$schema`, as `~schema`, which no digest is as short as.
func settingsTopKey(name string, room int) string {
	if own, is := strings.CutPrefix(name, "$"); is && len(own) < settingsDigestLen && settingsKey(own, "-_", room) == own {
		return "~" + own
	}
	return settingsKey(name, "-_", room)
}

// settingsEntryName is the setting of key as a person knows it: without the digest that tells it from the
// others of its list, and a name of a JSON file's own as the file has it.
func settingsEntryName(key string) string {
	name, _, _ := strings.Cut(key, "/")
	top, below, nested := strings.Cut(name, ".")
	if own, is := strings.CutPrefix(top, "~"); is && len(own) < settingsDigestLen {
		top = "$" + own
	}
	if nested {
		return top + "." + below
	}
	return top
}

// settingsObject is content, one JSON object, as a harness reads a settings file.
func settingsObject(content string) (*settingsValue, error) {
	file, err := readSettings(content)
	if err != nil {
		return nil, err
	}
	if file.kind != '{' {
		return nil, errors.New("not one JSON object")
	}
	return file, nil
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
// depth: a harness's own go some seven deep, so four times that is no setting's.
const settingsDepthMax = 32

// readSettings is content as a harness reads a settings file, a byte order mark before it included.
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

// print is v as Claude Code writes a settings file, and Qwen Code one of its own but for the newline at
// the end.
func (v *settingsValue) print() string {
	text := jsontext.Value(v.compact(nil))
	_ = text.Indent(jsontext.WithIndent("  ")) // JSON, being what compact wrote
	return string(text) + "\n"
}

// settingsSorted is text, an entry's, with every object's members in one order ([AnyOrder]).
func settingsSorted(text string) string {
	v, err := readSettings(text)
	if err != nil {
		return text // none split gave
	}
	return v.sorted()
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
