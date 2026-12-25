package harnessprofile

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// writtenMark is the comment beside an address the launch wrote into a harness's settings,
// by which a later launch knows it for its own.
const writtenMark = "# Written by Crewlet: the address this key's sign-in was configured with."

// usualMark is that comment beside a provider's own usual address.
const usualMark = "# Written by Crewlet: this provider's own address, for the key named here."

// Settled is an [AddressFile]'s content as a launch leaves it.
type Settled struct {
	Content []byte

	// TakenOut is each setting commented out ([AddressRule.LessAddress]).
	TakenOut AllTakenOut

	// Written is each address written in, `setting: "${VARIABLE}"`, or a provider's usual
	// one as it is.
	Written []string
}

// Settle is content held to the address of each sign-in by brings: what names another is
// commented out, and an entry of [AddressPart.WriteAddress] that has none is given the
// launch's.
//
// Beside a key of a person's own that needs an address it is the provider's usual one
// ([AddressPart.KeyNeedsAddress]).
//
// The launch's is written as a REFERENCE to the launch's variable, which follows the entry's address
// when that changes. A line an earlier launch wrote is taken back first where this one
// would not write it ([AddressRule.LessWritten]).
func (r AddressRule) Settle(content []byte, by Launched, between *AddressNames) (Settled, error) {
	content, err := r.LessWritten(content, by, between)
	if err != nil {
		return Settled{}, err
	}
	out := Settled{}
	if out.Content, out.TakenOut, err = r.LessAddress(content, by, between); err != nil || r.dotenv() {
		return out, err
	}
	doc, err := decodeYAML(out.Content)
	if err != nil {
		//nolint:nilerr // It names no address and no key, or LessAddress had refused it.
		return out, nil
	}
	adds := r.unaddressed(doc, r.Knowing(by, between), between)
	if len(adds) == 0 {
		return out, nil
	}
	var unset []goneSetting
	for _, add := range adds {
		for name, variable := range add.less {
			unset = append(unset, goneSetting{path: append(slices.Clone(add.in), name), why: whyUnset(variable)})
		}
	}
	var unknown []string
	for _, add := range adds {
		value := add.value
		if value == "" {
			value, unknown = "<the address of "+add.usual+">", append(unknown, add.usual)
		}
		out.Written = append(out.Written, pathText(append(slices.Clone(add.in), add.name))+`: "`+value+`"`)
	}
	if len(unknown) > 0 {
		return out, fmt.Errorf("the harness in the box does not say where it calls %s", strings.Join(unknown, ", "))
	}
	if len(unset) > 0 {
		for _, one := range unset {
			out.TakenOut = append(out.TakenOut, TakenOut{Setting: pathText(one.path), Why: one.why})
		}
		out.TakenOut = out.TakenOut.sorted()
		if out.Content, err = settingsOut(out.Content, unset); err != nil {
			return out, fmt.Errorf("%s: %w", strings.Join(out.TakenOut.Settings(), ", "), err)
		}
	}
	if out.Content, err = settingsAdded(out.Content, r.Provider, adds); err != nil {
		return out, fmt.Errorf("%s: %w", strings.Join(out.Written, ", "), err)
	}
	return out, nil
}

// addedSetting is a setting to write into the mapping at in, which may be empty or not
// there yet.
type addedSetting struct {
	in          []any
	name, value string

	// usual is the provider whose usual address it is, empty for the launch's own. Its
	// value is empty where the harness did not say it.
	usual string

	// less is each setting beside it that names a key nothing sets, to be commented out,
	// with the key's variable.
	less map[string]string
}

func (s addedSetting) mark() string {
	if s.usual != "" {
		return usualMark
	}
	return writtenMark
}

// stands reports whether was, as an earlier launch wrote it, is what this one would write.
// A usual address the harness did not say this time stands.
func (s addedSetting) stands(was addedSetting) bool {
	return slices.Equal(s.in, was.in) && s.name == was.name && s.mark() == was.mark() && (s.value == was.value || s.value == "")
}

// unaddressed is the address each entry of [AddressPart.WriteAddress] in doc lacks, where
// the launch brings its key and says one.
func (r AddressRule) unaddressed(doc map[string]any, by Launched, between *AddressNames) []addedSetting {
	var adds []addedSetting
	r.addressable(doc, by, between, func(entry map[string]any, at []any, part AddressPart, keys []string, id string) {
		adds = append(adds, r.lacks(entry, at, part, keys, id, by, between)...)
	})
	return adds
}

// addressable visits each entry of doc the launch may write an address into, at its place,
// with the keys that may sign its calls and its route's id, empty for a vendor's.
func (r AddressRule) addressable(doc map[string]any, by Launched, between *AddressNames,
	visit func(entry map[string]any, at []any, part AddressPart, keys []string, id string)) {

	for _, part := range r.Parts {
		if len(part.WriteAddress) == 0 {
			continue
		}
		var value any = doc
		var at []any
		for _, step := range strings.Split(part.Part, ".") {
			in, _ := value.(map[string]any)
			value, at = in[step], append(at, step)
		}
		if part.Entries == EntriesVendor {
			section, _ := value.(map[string]any)
			for _, vendor := range part.WriteAddress {
				entry, isEntry := section[vendor].(map[string]any)
				if !isEntry && (section[vendor] != nil || !strings.EqualFold(textOf(section[r.Provider]), vendor)) {
					continue
				}
				signed := slices.DeleteFunc(slices.Clone(by.Keys), func(key string) bool {
					return vendorOf(key) != strings.ToUpper(strings.ReplaceAll(vendor, "-", "_"))
				})
				visit(entry, append(slices.Clone(at), vendor), part, signed, "")
			}
			continue
		}
		walk := addressWalk{file: r.AddressFile, depth: len(at)}
		var under func(value any, at []any)
		under = func(value any, at []any) {
			switch value := value.(type) {
			case []any:
				for i, item := range value {
					under(item, append(slices.Clone(at), i))
				}
			case map[string]any:
				name := strings.ToLower(textOf(value[r.Provider]))
				id := name
				if known, ok := between.id(name); ok {
					id = known
				}
				// AN ENDPOINT OF A PERSON'S OWN BY THAT NAME says its address itself.
				if slices.Contains(slices.Concat(part.WriteAddress, part.KeyNeedsAddress), id) && !between.declares(name) {
					visit(value, at, part, by.Keys, id)
				}
				for _, name := range slices.Sorted(maps.Keys(value)) {
					if to := append(slices.Clone(at), name); !walk.isPart(to) {
						under(value[name], to)
					}
				}
			}
		}
		under(value, at)
	}
}

// writesFor is each provider or vendor the launch would write its address beside, wherever
// in the file one stands with none ([AddressRule.unaddressed]).
func (r AddressRule) writesFor(by Launched) []string {
	var names []string
	for _, part := range r.Parts {
		for _, name := range slices.Concat(part.WriteAddress, part.KeyNeedsAddress) {
			for _, route := range r.Routes {
				signs := route.ID == name && route.takes(by.Keys) || part.Entries == EntriesVendor && slices.ContainsFunc(route.Signs, func(key string) bool {
					return slices.Contains(by.Keys, key) && vendorOf(key) == strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
				})
				if signs && slices.ContainsFunc(route.Address, by.says) {
					names = append(names, name)
				}
			}
		}
	}
	return names
}

// lacks is the address entry, the mapping at in, lacks where one of keys signs its calls in:
// the launch's for the route id, or, for "", for the first of the key's own. ONE WITH A KEY
// OF A PERSON'S OWN LACKS NONE of the launch's: that key is its provider's. So is a variable
// of theirs named under any setting. A setting that names a variable nothing sets is no key,
// and is to go ([AddressRule.AsksOwn]).
func (r AddressRule) lacks(entry map[string]any, in []any, part AddressPart, keys []string, id string,
	by Launched, between *AddressNames) []addedSetting {

	if slices.ContainsFunc(part.Address, func(name string) bool { return textOf(entry[name]) != "" }) {
		return nil
	}
	unset := map[string]string{}
	var own, held bool
	for _, name := range slices.Sorted(maps.Keys(entry)) {
		text := strings.TrimSpace(textOf(entry[name]))
		isKey := slices.Contains(r.keyNames(), name)
		if text == "" || name == r.Provider || !isKey && (!r.namesVariables(name) || !between.isSet(text, by)) {
			continue
		}
		variable := r.variable(name, text)
		switch {
		case len(by.keysNamed(text, r.namesVariables(name))) > 0:
			held = true
		case id != "" && isKey && variable != "" && !between.isSet(variable, by):
			unset[name] = variable // It names no key.
		default:
			own = true
		}
	}
	if own && !held && len(unset) == 0 {
		return r.lacksUsual(entry, in, part, id, by, between)
	} else if own {
		return nil
	}
	if id != "" && !slices.Contains(part.WriteAddress, id) {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(r.Routes)) {
		route := r.Routes[name]
		if id != "" && name != id || !route.takes(keys) || between.theirs(route, by) || id == "" && !slices.ContainsFunc(route.Signs, func(key string) bool { return slices.Contains(keys, key) }) {
			continue
		}
		for _, variable := range route.Address {
			if by.says(variable) {
				return []addedSetting{{in: in, name: part.Address[0], value: "${" + variable + "}", less: unset}}
			}
		}
	}
	return nil
}

// lacksUsual is the usual address of the provider id, which entry, a mapping with a key of a
// person's own, needs ([AddressPart.KeyNeedsAddress]). None where the launch signs in there
// itself, or brings no key of the provider's.
func (r AddressRule) lacksUsual(entry map[string]any, in []any, part AddressPart, id string,
	by Launched, between *AddressNames) []addedSetting {

	route := r.Routes[id]
	read := slices.ContainsFunc(part.Key, func(name string) bool { return textOf(entry[name]) != "" })
	if !slices.Contains(part.KeyNeedsAddress, id) || pathText(in) != part.Part || !read || !route.takes(by.Keys) ||
		between.theirs(route, by) || !by.places(route) {
		return nil
	}
	home := between.Homes[id]
	if home != "" && by.names(home, route) {
		return nil
	}
	return []addedSetting{{in: in, name: part.Address[0], value: home, usual: id}}
}

// AsksOwn is each variable that a key setting of content names, in an entry the launch may
// write an address into, and that neither the run's environment nor a file sets, or that one
// sets to a reference to, sorted: the box's login shell may ([AddressNames.Own]). One of no
// variable's name is none.
func (r AddressRule) AsksOwn(content []byte, by Launched, between *AddressNames) []string {
	if r.dotenv() {
		return nil
	}
	doc, err := decodeYAML(content)
	if err != nil {
		return nil // Settle answers for it.
	}
	known, writes := r.Knowing(by, between), r.writesFor(by)
	var names []string
	r.addressable(doc, known, between, func(entry map[string]any, _ []any, _ AddressPart, _ []string, id string) {
		if !slices.Contains(writes, id) {
			return
		}
		for _, name := range r.keyNames() {
			variable := r.variable(name, textOf(entry[name]))
			if len(known.carries(variable)) == 0 {
				names = append(names, between.unsaid(variable, known)...)
			}
		}
	})
	slices.Sort(names)
	return slices.Compact(names)
}

// AsksKeys is each variable the box's login shell is asked for whose key signs the calls of
// a route by brings a key for, sorted: that key itself, by the run's environment, WHICH A
// SHELL PROFILE MAY SET ANEW, and what the harness may sign that route in by instead. None
// that the login's file sets, which is read over the shell.
func (r AddressRule) AsksKeys(by Launched, between *AddressNames) []string {
	var names []string
	for _, key := range by.Keys {
		if by.Env[key] != "" {
			names = append(names, key)
		}
		for _, route := range r.routesOf(key) {
			for _, other := range route.Signs {
				if !slices.Contains(by.Keys, other) {
					names = append(names, other)
				}
			}
		}
	}
	slices.Sort(names)
	return slices.DeleteFunc(slices.Compact(names), func(name string) bool {
		return between.over[name].sure || !variableName().MatchString(name)
	})
}

// BringsAddress reports whether by brings a route's key and says where its calls go.
func (r AddressRule) BringsAddress(by Launched) bool {
	for _, route := range r.Routes {
		if route.takes(by.Keys) && by.places(route) {
			return true
		}
	}
	return false
}

// unsaid is each variable that the box's login shell would have to say for variable, which
// is not set, to have a value: itself, or those that what a file sets it to refers to.
func (n *AddressNames) unsaid(variable string, by Launched) []string {
	if n.isSet(variable, by) {
		return nil
	}
	end, names := n.over[variable], []string{variable}
	if end.sure {
		names = nil // Read over whatever the shell sets.
	}
	for _, value := range slices.Concat(end.values, n.fills[variable]) {
		for _, ref := range braced().FindAllStringSubmatch(value, -1) {
			names = append(names, ref[1])
		}
	}
	return slices.DeleteFunc(names, func(name string) bool { return !variableName().MatchString(name) })
}

// variableName finds a text that is a variable's name.
var variableName = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`) })

// AsksUsual is each provider whose usual address Settle needs for content, by its route's
// id, sorted.
func (r AddressRule) AsksUsual(content []byte, by Launched, between *AddressNames) []string {
	if r.dotenv() {
		return nil
	}
	doc, err := decodeYAML(content)
	var root yaml.Node
	if err != nil || yaml.Unmarshal(content, &root) != nil {
		return nil // Settle answers for a file that does not read.
	}
	for _, was := range writtenIn(&root, nil) {
		dropValue(doc, append(slices.Clone(was.in), was.name))
	}
	var ids []string
	for _, add := range r.unaddressed(doc, r.Knowing(by, between), between) {
		if add.usual != "" {
			ids = append(ids, add.usual)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// says reports whether the launch itself sets variable.
func (l Launched) says(variable string) bool { return l.Env[variable] != "" || l.Login[variable] != "" }

// LessWritten is content without each address an earlier launch wrote that by would not
// write today: it brings no such address, which leaves a reference nothing sets, or the
// entry has another provider since, or a key of a person's own.
func (r AddressRule) LessWritten(content []byte, by Launched, between *AddressNames) ([]byte, error) {
	if r.dotenv() || !bytes.Contains(content, []byte(writtenMark)) && !bytes.Contains(content, []byte(usualMark)) {
		return content, nil
	}
	doc, err := decodeYAML(content)
	if err != nil {
		return nil, fmt.Errorf("reading it as YAML: %w", err)
	}
	var root yaml.Node
	if err = yaml.Unmarshal(content, &root); err != nil {
		return nil, err
	}
	written := writtenIn(&root, nil)
	bare, err := decodeYAML(content)
	if err != nil {
		return nil, err
	}
	for _, was := range written {
		dropValue(bare, append(slices.Clone(was.in), was.name))
	}
	adds := r.unaddressed(bare, r.Knowing(by, between), between)
	var stale [][]any
	for _, was := range written {
		if !slices.ContainsFunc(adds, func(add addedSetting) bool { return add.stands(was) }) {
			stale = append(stale, append(slices.Clone(was.in), was.name))
		}
	}
	if len(stale) == 0 {
		return content, nil
	}
	lines := bytes.SplitAfter(content, []byte("\n"))
	for _, path := range stale {
		if key := keyAt(&root, path); key != nil && key.Line <= len(lines) {
			lines[key.Line-1] = nil
		}
		dropValue(doc, path)
	}
	rest := bytes.Join(lines, nil)
	if now, err := decodeYAML(rest); err == nil && reflect.DeepEqual(emptyAsNone(now), emptyAsNone(doc)) {
		return rest, nil
	}
	whole := writtenOut(&root)
	for _, path := range stale {
		in := whole
		for _, step := range path[:len(path)-1] {
			in = under(in, step)
		}
		if at := keyIndex(in, path[len(path)-1].(string)); at >= 0 {
			in = bodyOf(in)
			in.Content = slices.Delete(in.Content, at, at+2)
		}
	}
	return encodedAs(whole, doc)
}

// writtenIn is each address in node an earlier launch wrote.
func writtenIn(node *yaml.Node, at []any) []addedSetting {
	var found []addedSetting
	switch node = bodyOf(node); {
	case node == nil:
	case node.Kind == yaml.SequenceNode:
		for i, item := range node.Content {
			found = append(found, writtenIn(item, append(slices.Clone(at), i))...)
		}
	case node.Kind == yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			switch {
			case value.LineComment == writtenMark && refs().MatchString(value.Value):
				found = append(found, addedSetting{in: at, name: keyName(key), value: value.Value})
			case value.LineComment == usualMark && plain().MatchString(value.Value):
				found = append(found, addedSetting{in: at, name: keyName(key), value: value.Value, usual: "one"})
			}
			found = append(found, writtenIn(value, append(slices.Clone(at), keyName(key)))...)
		}
	}
	return found
}

// settingsAdded is content with adds, held to mean what it did beside them: a line for
// each, or the file written anew where one has no place for a line.
func settingsAdded(content []byte, provider string, adds []addedSetting) ([]byte, error) {
	doc, err := decodeYAML(content)
	if err != nil {
		return nil, err
	}
	var root yaml.Node
	if err = yaml.Unmarshal(content, &root); err != nil {
		return nil, err
	}
	for _, add := range adds {
		setValue(doc, add)
	}
	if rest, ok := linesAdded(content, &root, provider, adds); ok {
		if now, err := decodeYAML(rest); err == nil && reflect.DeepEqual(now, doc) {
			return rest, nil
		}
	}
	whole := writtenOut(&root)
	for _, add := range adds {
		in := bodyOf(whole)
		for _, step := range add.in {
			unflowed(in)
			next := under(in, step)
			if name, isName := step.(string); isName && next == nil && in.Kind == yaml.MappingNode {
				next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				in.Content = append(in.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, next)
			}
			if next == nil {
				return nil, fmt.Errorf("%s is set in a way that cannot be put right", pathText(add.in))
			}
			if next.ShortTag() == "!!null" {
				*next = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", HeadComment: next.HeadComment, FootComment: next.FootComment}
			}
			in = next
		}
		unflowed(in)
		value := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: add.value, LineComment: add.mark()}
		if at := keyIndex(in, add.name); at >= 0 { // Empty, a note of what it was above it.
			in.Content[at].HeadComment = commentsOf(in.Content[at].HeadComment, in.Content[at+1].LineComment)
			in.Content[at+1] = value
			continue
		}
		in.Content = append(in.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: add.name}, value)
	}
	return encodedAs(whole, doc)
}

// linesAdded is content with a line for each of adds: below the setting provider, which
// names the entry's, or above the entry's first.
func linesAdded(content []byte, root *yaml.Node, provider string, adds []addedSetting) ([]byte, bool) {
	setting := func(in *yaml.Node, name string) (*yaml.Node, bool) {
		if in = bodyOf(in); in == nil || in.Kind != yaml.MappingNode || in.Style&yaml.FlowStyle != 0 || len(in.Content) == 0 {
			return nil, false
		}
		for i := 0; i+1 < len(in.Content); i += 2 {
			if in.Content[i].Value == name {
				return in.Content[i], true
			}
		}
		return in.Content[0], false
	}
	lines := bytes.SplitAfter(content, []byte("\n"))
	above, below := map[int][]string{}, map[int][]string{}
	for _, add := range adds {
		line := func(column int) string {
			return strings.Repeat(" ", column-1) + add.name + `: "` + add.value + `" ` + add.mark()
		}
		in := root
		for _, step := range add.in {
			in = under(in, step)
		}
		if key, named := setting(in, provider); key != nil {
			if named {
				below[key.Line] = append(below[key.Line], line(key.Column))
			} else {
				above[key.Line] = append(above[key.Line], line(key.Column))
			}
			continue
		}
		own, isName := add.in[len(add.in)-1].(string)
		switch {
		case !isName || in != nil && in.ShortTag() != "!!null":
			return nil, false
		case in != nil:
			key := keyAt(root, add.in)
			below[key.Line] = append(below[key.Line], line(key.Column+2))
		default:
			section := root
			for _, step := range add.in[:len(add.in)-1] {
				section = under(section, step)
			}
			key, named := setting(section, provider)
			if !named {
				return nil, false
			}
			below[key.Line] = append(below[key.Line], strings.Repeat(" ", key.Column-1)+own+":", line(key.Column+2))
		}
	}
	var rest []byte
	for i, text := range lines {
		end := "\n"
		if bytes.HasSuffix(text, []byte("\r\n")) {
			end = "\r\n"
		}
		for _, line := range above[i+1] {
			rest = append(rest, line+end...)
		}
		rest = append(rest, text...)
		if len(below[i+1]) > 0 && !bytes.HasSuffix(text, []byte("\n")) {
			rest = append(rest, end...)
		}
		for _, line := range below[i+1] {
			rest = append(rest, line+end...)
		}
	}
	return rest, true
}

// encodedAs is node as text, which has to read as doc.
func encodedAs(node *yaml.Node, doc map[string]any) ([]byte, error) {
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(node); err != nil {
		return nil, err
	}
	now, err := decodeYAML(out.Bytes())
	if err != nil || !reflect.DeepEqual(emptyAsNone(now), emptyAsNone(doc)) {
		return nil, errors.Join(errors.New("it could not be changed there and all else left as it is"), err)
	}
	return out.Bytes(), nil
}

// emptyAsNone is value with nil for each mapping that holds nothing, as a harness reads one.
func emptyAsNone(value any) any {
	switch value := value.(type) {
	case map[string]any:
		if len(value) == 0 {
			return nil
		}
		out := make(map[string]any, len(value))
		for key, v := range value {
			out[key] = emptyAsNone(v)
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, v := range value {
			out[i] = emptyAsNone(v)
		}
		return out
	}
	return value
}

// setValue sets add in doc, its parent made where it is not there or empty.
func setValue(doc map[string]any, add addedSetting) {
	var in any = doc
	for _, step := range add.in {
		switch step := step.(type) {
		case string:
			held := in.(map[string]any)
			if held[step] == nil {
				held[step] = map[string]any{}
			}
			in = held[step]
		case int:
			in = in.([]any)[step]
		}
	}
	in.(map[string]any)[add.name] = add.value
}
