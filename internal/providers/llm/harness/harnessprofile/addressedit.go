package harnessprofile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// decodeYAML is the mapping content holds, one document and no more, each key as text:
// a key that is no text beside them takes none of them out of sight.
func decodeYAML(content []byte) (map[string]any, error) {
	var root any
	dec := yaml.NewDecoder(bytes.NewReader(content))
	switch err := dec.Decode(&root); {
	case errors.Is(err, io.EOF):
		return map[string]any{}, nil
	case err != nil:
		return nil, err
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.Join(errors.New("it holds more than one document"), err)
	}
	if root == nil {
		return map[string]any{}, nil
	}
	doc, ok := textKeyed(root).(map[string]any)
	if !ok {
		return nil, errors.New("it holds no mapping")
	}
	return doc, nil
}

func textKeyed(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, v := range value {
			value[key] = textKeyed(v)
		}
	case map[any]any:
		out := make(map[string]any, len(value))
		for key, v := range value {
			out[keyText(key)] = textKeyed(v)
		}
		return out
	case []any:
		for i, v := range value {
			value[i] = textKeyed(v)
		}
	case float64:
		if math.IsNaN(value) {
			return "NaN" // equal to itself, as the two sides of an edit are compared
		}
	}
	return value
}

// keyText is key as text, one that is none with its kind before it.
func keyText(key any) string {
	if name, isText := key.(string); isText {
		return name
	}
	return fmt.Sprintf("%T %v", key, key)
}

// textOf is value as text, trimmed, "" for none and for one that holds others.
func textOf(value any) string {
	switch value.(type) {
	case nil, map[string]any, []any:
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

// settingsOut is content with the setting at each of paths taken out of it, held to mean
// what it did without them: every line of its own commented out, and the file written anew
// for what is none.
func settingsOut(content []byte, paths [][]any) ([]byte, error) {
	if rest, err := linesCommented(content, paths); err == nil {
		return rest, nil
	}
	var left [][]any
	for _, path := range paths {
		if rest, err := linesCommented(content, [][]any{path}); err == nil {
			content = rest
		} else {
			left = append(left, path)
		}
	}
	return settingsEmptied(content, left)
}

// errNoLine is a setting that is no line of its own.
var errNoLine = errors.New("the setting is not a line of its own")

// linesCommented is content with each line that sets one of paths commented out.
func linesCommented(content []byte, paths [][]any) ([]byte, error) {
	doc, err := decodeYAML(content)
	if err != nil {
		return nil, err
	}
	var root yaml.Node
	if err = yaml.Unmarshal(content, &root); err != nil {
		return nil, err
	}
	lines := bytes.SplitAfter(content, []byte("\n"))
	out := map[int]string{} // the note each line leaves
	for _, path := range paths {
		dropValue(doc, path)
		key := keyAt(&root, path)
		if key == nil || key.Line > len(lines) {
			return nil, errNoLine
		}
		out[key.Line-1] = commentMark + string(bytes.TrimSpace(lines[key.Line-1]))
	}
	var rest []byte
	for i, line := range lines {
		note, taken := out[i]
		if !taken {
			rest = append(rest, line...)
			continue
		}
		if slices.ContainsFunc(lines, func(other []byte) bool { return string(bytes.TrimSpace(other)) == note }) {
			continue // said already, by the launch before
		}
		text := bytes.TrimRight(line, "\r\n")
		rest = append(rest, text[:len(text)-len(bytes.TrimLeft(text, " "))]...)
		rest = append(append(rest, note...), line[len(text):]...)
	}
	now, err := decodeYAML(rest)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(now, doc) {
		return nil, errNoLine
	}
	return rest, nil
}

// settingsEmptied is content written anew with the setting at each of paths empty and what
// it was in a comment above it. WHAT IS SHARED IS WRITTEN OUT at each place that refers to
// it, since a setting of one may stay where another's goes.
func settingsEmptied(content []byte, paths [][]any) ([]byte, error) {
	doc, err := decodeYAML(content) // Which refuses a file whose shared parts grow without bound.
	if err != nil {
		return nil, err
	}
	var root yaml.Node
	if err = yaml.Unmarshal(content, &root); err != nil {
		return nil, err
	}
	whole := writtenOut(&root)
	for _, path := range paths {
		in, name := whole, path[len(path)-1].(string)
		for _, step := range path[:len(path)-1] {
			in = under(in, step)
		}
		at := keyIndex(in, name)
		if at < 0 {
			return nil, fmt.Errorf("%s is set in a way that cannot be put right", pathText(path))
		}
		in = bodyOf(in)
		in.Style &^= yaml.FlowStyle // Which holds no comment.
		in.Content[at].HeadComment = commentMark + name + ": " + strings.Join(strings.Fields(in.Content[at+1].Value), " ")
		in.Content[at+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle}
		dropValue(doc, path)
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err = enc.Encode(whole); err != nil {
		return nil, err
	}
	now, err := decodeYAML(out.Bytes())
	if err == nil {
		for _, path := range paths {
			dropValue(now, path)
		}
		if reflect.DeepEqual(now, doc) {
			return out.Bytes(), nil
		}
	}
	return nil, errors.Join(errors.New("it could not be taken out of the file and all else left as it is"), err)
}

// writtenOut is a copy of node with no reference in it: each alias and each merge is what
// it refers to.
func writtenOut(node *yaml.Node) *yaml.Node {
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	out := *node
	out.Anchor, out.Content = "", nil
	if node.Kind != yaml.MappingNode {
		for _, child := range node.Content {
			out.Content = append(out.Content, writtenOut(child))
		}
		return &out
	}
	var merged []*yaml.Node
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], writtenOut(node.Content[i+1])
		switch {
		case key.ShortTag() != "!!merge":
			out.Content = append(out.Content, writtenOut(key), value)
		case value.Kind == yaml.SequenceNode:
			merged = append(merged, value.Content...)
		default:
			merged = append(merged, value)
		}
	}
	for _, from := range merged {
		for i := 0; i+1 < len(from.Content); i += 2 {
			if keyIndex(&out, keyName(from.Content[i])) < 0 {
				out.Content = append(out.Content, from.Content[i], from.Content[i+1])
			}
		}
	}
	return &out
}

// keyAt is the key node that sets path in root, nil where a reference is on the way or
// none sets it.
func keyAt(root *yaml.Node, path []any) *yaml.Node {
	in := root
	for _, step := range path[:len(path)-1] {
		in = under(in, step)
	}
	if at := keyIndex(in, path[len(path)-1].(string)); at >= 0 {
		return bodyOf(in).Content[at]
	}
	return nil
}

// under is what step leads to in node, nil for nothing.
func under(node *yaml.Node, step any) *yaml.Node {
	in := bodyOf(node)
	switch step := step.(type) {
	case string:
		if at := keyIndex(in, step); at >= 0 {
			return in.Content[at+1]
		}
	case int:
		if in != nil && in.Kind == yaml.SequenceNode && step < len(in.Content) {
			return in.Content[step]
		}
	}
	return nil
}

// bodyOf is node, or what a document node holds.
func bodyOf(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.DocumentNode {
		node = node.Content[0]
	}
	return node
}

// keyIndex is where the key name is in node's content, -1 for none and for no mapping.
func keyIndex(node *yaml.Node, name string) int {
	if node = bodyOf(node); node == nil || node.Kind != yaml.MappingNode {
		return -1
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if keyName(node.Content[i]) == name {
			return i
		}
	}
	return -1
}

// keyName is a key as [textKeyed] names it.
func keyName(node *yaml.Node) string {
	var key any
	if err := node.Decode(&key); err != nil {
		return node.Value
	}
	return keyText(key)
}

// dropValue takes path out of doc, its parents staying, as a commented line leaves them.
func dropValue(doc map[string]any, path []any) {
	var in any = doc
	for _, step := range path[:len(path)-1] {
		switch step := step.(type) {
		case string:
			held, _ := in.(map[string]any)
			in = held[step]
		case int:
			items, _ := in.([]any)
			if step >= len(items) {
				return
			}
			in = items[step]
		}
	}
	if held, ok := in.(map[string]any); ok {
		delete(held, path[len(path)-1].(string))
	}
}
