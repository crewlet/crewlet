package homesettings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// maxJSONDepth bounds how deep a settings file's objects and lists stand in one
// another, as encoding/json bounds it.
const maxJSONDepth = 10000

// jsonNode is a value of a JSON text and where it lies in it; an object's
// members with it.
type jsonNode struct {
	value      any
	start, end int
	members    []jsonMember
	object     bool
	twice      bool // a key stands twice in it
}

// jsonMember is one key of an object: where its name starts, and its value.
type jsonMember struct {
	name  string
	start int
	node  *jsonNode
}

// jsonScan reads a JSON text, comments and last commas among it where loose.
type jsonScan struct {
	text     string
	at       int
	loose    bool
	comments []comment
	depth    int
}

// scanJSON is text's object, nil for a text that holds nothing.
func scanJSON(text []byte, loose bool) (*jsonNode, *jsonScan, error) {
	s := &jsonScan{text: string(text), loose: loose}
	if err := s.space(); err != nil {
		return nil, s, err
	}
	if s.at == len(s.text) {
		return nil, s, nil
	}
	root, err := s.value()
	if err == nil {
		err = s.space()
	}
	switch {
	case err != nil:
		return nil, s, err
	case s.at != len(s.text):
		return nil, s, s.fault("more than one value")
	case !root.object:
		return nil, s, errors.New("it holds no JSON object")
	}
	return root, s, nil
}

func jsonValues(text []byte, loose bool) (map[string]any, error) {
	root, _, err := scanJSON(text, loose)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return map[string]any{}, nil
	}
	return root.value.(map[string]any), nil
}

func jsonComments(text []byte) []comment {
	_, s, _ := scanJSON(text, true)
	return s.comments
}

// fault names the line and column alone: the file may hold a token.
func (s *jsonScan) fault(what string) error {
	before := s.text[:min(s.at, len(s.text))]
	return fmt.Errorf("%s at line %d, column %d", what, strings.Count(before, "\n")+1, len(before)-strings.LastIndex(before, "\n"))
}

// space goes past white space, and comments where the scan is loose.
func (s *jsonScan) space() error {
	for s.at < len(s.text) {
		rest := s.text[s.at:]
		switch {
		case strings.IndexByte(" \t\r\n", rest[0]) >= 0:
			s.at++
		case s.loose && strings.HasPrefix(rest, "//"):
			line, _, _ := strings.Cut(rest, "\n")
			s.comments = append(s.comments, comment{s.at, strings.TrimSpace(line)})
			s.at += len(line)
		case s.loose && strings.HasPrefix(rest, "/*"):
			i := strings.Index(rest[2:], "*/")
			if i < 0 {
				return s.fault("a comment that does not end")
			}
			s.comments = append(s.comments, comment{s.at, rest[:i+4]})
			s.at += i + 4
		default:
			return nil
		}
	}
	return nil
}

func (s *jsonScan) next(c byte) bool {
	if s.at < len(s.text) && s.text[s.at] == c {
		s.at++
		return true
	}
	return false
}

func (s *jsonScan) value() (*jsonNode, error) {
	n := &jsonNode{start: s.at}
	var err error
	switch {
	case s.next('{'):
		n.object = true
		values := map[string]any{}
		n.value = values
		err = s.entries('}', func() error {
			m := jsonMember{start: s.at}
			name, nerr := s.scalar()
			text, ok := name.(string)
			if nerr != nil || !ok {
				return s.fault("no key")
			}
			m.name = text
			if serr := s.space(); serr != nil {
				return serr
			}
			if !s.next(':') {
				return s.fault("a key with no value")
			}
			if serr := s.space(); serr != nil {
				return serr
			}
			if m.node, nerr = s.value(); nerr != nil {
				return nerr
			}
			if _, stands := values[m.name]; stands {
				n.twice = true
			}
			values[m.name] = m.node.value
			n.members = append(n.members, m)
			return nil
		})
	case s.next('['):
		values := []any{}
		err = s.entries(']', func() error {
			inner, ierr := s.value()
			if ierr == nil {
				values = append(values, inner.value)
			}
			return ierr
		})
		n.value = values
	default:
		n.value, err = s.scalar()
	}
	n.end = s.at
	return n, err
}

// entries reads what stands up to the closing end, one at a time by entry.
func (s *jsonScan) entries(end byte, entry func() error) error {
	if s.depth++; s.depth > maxJSONDepth {
		return s.fault("too deep")
	}
	defer func() { s.depth-- }()
	for first := true; ; first = false {
		if err := s.space(); err != nil {
			return err
		}
		if (first || s.loose) && s.next(end) {
			return nil
		}
		if err := entry(); err != nil {
			return err
		}
		if err := s.space(); err != nil {
			return err
		}
		if s.next(end) {
			return nil
		}
		if !s.next(',') {
			return s.fault("no comma")
		}
	}
}

// scalar reads a string, a number or a word.
func (s *jsonScan) scalar() (any, error) {
	start := s.at
	if s.next('"') {
		for !s.next('"') {
			if s.at >= len(s.text) || s.text[s.at] == '\n' {
				return nil, s.fault("a string that does not end")
			}
			if s.text[s.at] == '\\' {
				s.at++
			}
			s.at++
		}
	} else {
		for s.at < len(s.text) && strings.IndexByte(" \t\r\n,:[]{}\"/", s.text[s.at]) < 0 {
			s.at++
		}
	}
	dec := json.NewDecoder(strings.NewReader(s.text[start:min(s.at, len(s.text))]))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		s.at = start
		return nil, s.fault("no JSON value")
	}
	return v, nil
}

// encodeJSON is values indented by two, as the launches write them.
func encodeJSON(values map[string]any) ([]byte, error) {
	text, err := jsonText(values, "", "  ")
	return []byte(text + "\n"), err
}

// jsonText is v encoded, at an indentation where unit gives one.
func jsonText(v any, indent, unit string) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent(indent, unit)
	err := enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n"), err
}

// jsonEdit is a JSON text being changed: unit is one step of its indentation,
// "" for one written on a single line.
type jsonEdit struct {
	text, unit string
}

// editJSON is text holding want, every other byte as it stands, false where a
// change falls on an object with a key that stands twice, or on a list with a
// comment in it.
func editJSON(text []byte, want map[string]any) ([]byte, bool) {
	root, _, err := scanJSON(text, true)
	if err != nil || root == nil {
		return nil, false
	}
	e := &jsonEdit{text: string(text)}
	if len(root.members) > 0 {
		if lead := e.text[root.start+1 : root.members[0].start]; strings.Contains(lead, "\n") {
			e.unit = lead[strings.LastIndex(lead, "\n")+1:]
		}
	}
	object, ok := e.object(root, want, 1)
	if !ok {
		return nil, false
	}
	return []byte(e.text[:root.start] + object + e.text[root.end:]), true
}

// split is what stands between two members, less its comma: up to the line's
// end it belongs to the one before, and the rest to the one after.
func split(gap string) (after, lead string, comma bool) {
	var b strings.Builder
	line := -1
	for i := 0; i < len(gap); i++ {
		switch rest := gap[i:]; {
		case strings.HasPrefix(rest, "//"):
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				end = len(rest)
			}
			b.WriteString(rest[:end])
			i += end - 1
		case strings.HasPrefix(rest, "/*"):
			end := strings.Index(rest[2:], "*/") + 4
			b.WriteString(rest[:end])
			i += end - 1
		case rest[0] == ',' && !comma:
			comma = true
		default:
			if rest[0] == '\n' && line < 0 {
				line = b.Len()
			}
			b.WriteByte(rest[0])
		}
	}
	if line < 0 {
		return "", b.String(), comma
	}
	return b.String()[:line], b.String()[line:], comma
}

// remarks is the comments of a member that goes, which stay.
func remarks(after, lead string) string {
	kept := ""
	if strings.Contains(lead, "/") {
		kept = strings.TrimRight(lead, " \t\r\n")
	}
	if strings.Contains(after, "/") {
		kept += after
	}
	return kept
}

// object is the object n, whose members stand depth steps in, holding want.
func (e *jsonEdit) object(n *jsonNode, want map[string]any, depth int) (string, bool) {
	if same(n.value, want) {
		return e.text[n.start:n.end], true
	}
	if n.twice {
		return "", false
	}
	indent := strings.Repeat(e.unit, depth)
	lead := " "
	if e.unit != "" {
		lead = "\n" + indent
	}
	type piece struct{ lead, body, after string }
	var pieces []piece
	from := n.start + 1
	open, next, _ := split(e.text[from:e.first(n)])
	last := false
	for i, m := range n.members {
		to := n.end - 1
		if i+1 < len(n.members) {
			to = n.members[i+1].start
		}
		after, following, comma := split(e.text[m.node.end:to])
		last = comma
		p := piece{lead: next, body: e.text[m.start:m.node.end], after: after}
		next = following
		had, wants := m.node.value, at(want, m.name)
		table, isTable := wants.value.(map[string]any)
		switch {
		case !wants.set:
			p = piece{lead: remarks(p.after, p.lead)}
		case same(had, wants.value):
		default:
			value, ok := "", false
			if m.node.object && isTable {
				value, ok = e.object(m.node, table, depth+1)
			} else if len(jsonComments([]byte(`{"v":`+e.text[m.node.start:m.node.end]+`}`))) == 0 {
				var err error
				value, err = jsonText(wants.value, indent, e.unit)
				ok = err == nil
			}
			if !ok {
				return "", false
			}
			p.body = e.text[m.start:m.node.start] + value
		}
		pieces = append(pieces, p)
	}
	had := n.value.(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if at(had, name).set {
			continue
		}
		key, kerr := jsonText(name, "", "")
		value, verr := jsonText(want[name], indent, e.unit)
		if kerr != nil || verr != nil {
			return "", false
		}
		p := piece{lead: lead, body: key + ": " + value}
		if e.unit == "" && len(pieces) == 0 {
			p.lead = ""
		}
		pieces = append(pieces, p)
	}
	if len(n.members) == 0 && e.unit != "" {
		next = "\n" + strings.Repeat(e.unit, depth-1)
	}
	left := 0
	for _, p := range pieces {
		if p.body != "" {
			left++
		}
	}
	var b strings.Builder
	b.WriteString("{" + open)
	for _, p := range pieces {
		b.WriteString(p.lead + p.body)
		if p.body != "" {
			if left--; left > 0 || last {
				b.WriteByte(',')
			}
		}
		b.WriteString(p.after)
	}
	b.WriteString(next + "}")
	return b.String(), true
}

// first is where the first member of n starts, or n closes.
func (e *jsonEdit) first(n *jsonNode) int {
	if len(n.members) > 0 {
		return n.members[0].start
	}
	return n.end - 1
}
