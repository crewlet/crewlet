package harnessprofile

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// writtenMark is the comment beside an address the launch wrote into a harness's settings,
// by which a later launch knows it for its own.
const writtenMark = "# Written by Crewlet: the address this key's sign-in was configured with."

// Settled is an [AddressFile]'s content as a launch leaves it.
type Settled struct {
	Content []byte

	// TakenOut is each setting commented out ([AddressRule.LessAddress]), and Written each
	// address written in, `setting: "${VARIABLE}"`.
	TakenOut, Written []string
}

// Settle is content held to the address of each sign-in by brings: what names another is
// commented out, and an entry of [AddressPart.WriteAddress] that has none is given the
// launch's.
//
// It is written as a REFERENCE to the launch's variable, which follows the entry's address
// when that changes. One that nothing sets would leave the entry no address at all, so a
// launch that brings none takes the line back first.
func (r AddressRule) Settle(content []byte, by Launched, between *AddressNames) (Settled, error) {
	content, err := r.LessWritten(content, by)
	if err != nil {
		return Settled{}, err
	}
	out := Settled{}
	if out.Content, out.TakenOut, err = r.LessAddress(content, by, between); err != nil || r.dotenv() {
		return out, err
	}
	doc, err := decodeYAML(out.Content)
	if err != nil {
		return out, nil // It names no address and no key, or LessAddress had refused it.
	}
	adds := r.unaddressed(doc, r.knowing(by, between), between)
	if len(adds) == 0 {
		return out, nil
	}
	for _, add := range adds {
		out.Written = append(out.Written, pathText(append(slices.Clone(add.in), add.name))+`: "`+add.value+`"`)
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
}

// unaddressed is the address each entry of [AddressPart.WriteAddress] in doc lacks, where
// the launch brings its key and says one.
func (r AddressRule) unaddressed(doc map[string]any, by Launched, between *AddressNames) []addedSetting {
	var adds []addedSetting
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
				adds = append(adds, r.lacks(entry, append(slices.Clone(at), vendor), part, signed, "", by)...)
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
				if slices.Contains(part.WriteAddress, id) && !between.declares(name) {
					adds = append(adds, r.lacks(value, at, part, by.Keys, id, by)...)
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
	return adds
}

// lacks is the address entry, the mapping at in, lacks where one of keys signs its calls in:
// the launch's for the route id, or, for "", for the first of the key's own. ONE WITH A KEY
// OF A PERSON'S OWN LACKS NONE: that key is its provider's.
func (r AddressRule) lacks(entry map[string]any, in []any, part AddressPart, keys []string, id string, by Launched) []addedSetting {
	if slices.ContainsFunc(part.Address, func(name string) bool { return textOf(entry[name]) != "" }) {
		return nil
	}
	for _, name := range r.keyNames() {
		text := textOf(entry[name])
		if slices.Contains(r.KeyVariable, name) && text != "" {
			text = "${" + text + "}"
		}
		if text != "" && len(by.keysIn(text)) == 0 {
			return nil
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.Routes)) {
		route := r.Routes[name]
		if id != "" && name != id || !route.takes(keys) || id == "" && !slices.ContainsFunc(route.Signs, func(key string) bool { return slices.Contains(keys, key) }) {
			continue
		}
		for _, variable := range route.Address {
			if by.says(variable) {
				return []addedSetting{{in: in, name: part.Address[0], value: "${" + variable + "}"}}
			}
		}
	}
	return nil
}

// says reports whether the launch itself sets variable.
func (l Launched) says(variable string) bool { return l.Env[variable] != "" || l.Login[variable] != "" }

// LessWritten is content without each address an earlier launch wrote whose variable by
// doesn't say.
func (r AddressRule) LessWritten(content []byte, by Launched) ([]byte, error) {
	if r.dotenv() || !bytes.Contains(content, []byte(writtenMark)) {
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
	stale := writtenIn(&root, nil, func(variable string) bool { return !by.says(variable) })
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

// writtenIn is the path of each address in node an earlier launch wrote, of those whose
// variable is.
func writtenIn(node *yaml.Node, at []any, is func(variable string) bool) [][]any {
	var found [][]any
	switch node = bodyOf(node); {
	case node == nil:
	case node.Kind == yaml.SequenceNode:
		for i, item := range node.Content {
			found = append(found, writtenIn(item, append(slices.Clone(at), i), is)...)
		}
	case node.Kind == yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			to := append(slices.Clone(at), keyName(key))
			if ref := refs().FindStringSubmatch(value.Value); ref != nil && value.LineComment == writtenMark && is(ref[1]) {
				found = append(found, to)
			}
			found = append(found, writtenIn(value, to, is)...)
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
		value := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: add.value, LineComment: writtenMark}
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
			return strings.Repeat(" ", column-1) + add.name + `: "` + add.value + `" ` + writtenMark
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
