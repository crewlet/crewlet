package yamledit

import (
	"bytes"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/mergepatch"
	"github.com/crewlet/crewlet/internal/plainjson"
)

// NEW TEXT IS THE PARSER'S OWN ENCODER'S, which knows what needs quotes, and in a document written
// as JSON it is JSON.

// bare is what v, part of a patch, comes to where nothing was: itself without its removals.
func bare(v any) any { return mergepatch.Apply(nil, v) }

// entry is one entry of the mapping n as it stands there.
func (e *editor) entry(name string, v any, n *yaml.Node) (string, error) {
	if !flows(n) {
		return e.block(map[string]any{name: v}, n.Column-1)
	}
	key, err := e.inline(name, nil, true)
	if err != nil {
		return "", err
	}
	value, err := e.inline(v, nil, true)
	return key + ": " + value, err
}

// item is one item of the list n as it stands there, a string in the quotes the first one has.
func (e *editor) item(v any, n *yaml.Node) (string, error) {
	if flows(n) {
		return e.inline(v, n.Content[0], true)
	}
	item, err := nodeOf(v)
	if err != nil {
		return "", err
	}
	quoteLike(item, n.Content[0])
	return e.lines(&yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{item}}, n.Column-1)
}

// block is v as lines set in by indent.
func (e *editor) block(v any, indent int) (string, error) {
	n, err := nodeOf(v)
	if err != nil {
		return "", err
	}
	return e.lines(n, indent)
}

func (e *editor) lines(n *yaml.Node, indent int) (string, error) {
	said, err := e.encoded(n)
	var out strings.Builder
	for line := range strings.Lines(said) {
		if line = strings.TrimSuffix(line, "\n"); line != "" {
			out.WriteString(strings.Repeat(" ", indent))
		}
		out.WriteString(line + e.nl)
	}
	return out.String(), err
}

// inline is v on one line. was is what stood in its place, whose quotes a string keeps, and flowing
// a place within brackets, where a comma ends a value.
func (e *editor) inline(v any, was *yaml.Node, flowing bool) (string, error) {
	if e.json {
		said, err := plainjson.Marshal(v, "")
		return string(said), err
	}
	n, err := nodeOf(v)
	if err != nil {
		return "", err
	}
	quoteLike(n, was)
	onOneLine(n)
	if flowing {
		n = &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle, Content: []*yaml.Node{n}}
	}
	said, err := e.encoded(n)
	said = strings.TrimSuffix(said, "\n")
	if flowing {
		said = strings.TrimSuffix(strings.TrimPrefix(said, "["), "]")
	}
	return said, err
}

func (e *editor) encoded(n *yaml.Node) (string, error) {
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(e.step)
	if err := enc.Encode(n); err != nil {
		return "", fmt.Errorf("yamledit: write a value: %w", err)
	}
	if err := enc.Close(); err != nil {
		return "", fmt.Errorf("yamledit: write a value: %w", err)
	}
	return out.String(), nil
}

func nodeOf(v any) (*yaml.Node, error) {
	n := &yaml.Node{}
	if err := n.Encode(v); err != nil {
		return nil, fmt.Errorf("yamledit: write a value: %w", err)
	}
	return n, nil
}

// quoteLike has the string n stand in the quotes beside does, where it does in any.
func quoteLike(n, beside *yaml.Node) {
	if beside == nil || n.Kind != yaml.ScalarNode || n.Tag != strTag {
		return
	}
	if quotes := beside.Style & (yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle); quotes != 0 {
		n.Style = quotes
	}
}

// onOneLine has n, whatever it holds, take one line: in brackets, and a text of several in quotes
// that write a line's end as `\n`.
func onOneLine(n *yaml.Node) {
	switch {
	case n.Kind != yaml.ScalarNode:
		n.Style |= yaml.FlowStyle
	case strings.Contains(n.Value, "\n"):
		n.Style = yaml.DoubleQuotedStyle
	}
	for _, inner := range n.Content {
		onOneLine(inner)
	}
}
