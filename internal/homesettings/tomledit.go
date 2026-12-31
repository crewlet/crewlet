package homesettings

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/tomltext"
)

func tomlValues(text []byte) (map[string]any, error) {
	values := map[string]any{}
	if err := tomltext.Decode(string(text), &values); err != nil {
		return nil, err
	}
	return values, nil
}

func encodeTOML(values map[string]any) ([]byte, error) { return tomltext.Encode(values) }

// tomlStatement is one header or one key of a TOML text and where it lies in it:
// from the start of its line to the end of its last.
type tomlStatement struct {
	start, end int
	// path is the table a header opens, or the key's whole path; under the
	// table its header opened; parts how many names the key itself has.
	path, under []string
	parts       int
	header      bool
	// array is a `[[header]]`, and whatever stands below one.
	array  bool
	indent string
	value  tomlValue
}

// tomlValue is where a key's value lies, and what it holds that an edit does not
// place: a string over several lines, a comment.
type tomlValue struct {
	start, end       int
	lines, commented bool
}

// tomlScan is a TOML text's statements, in order, and its comments.
type tomlScan struct {
	text       string
	at         int
	statements []tomlStatement
	comments   []string
}

var errTOMLScan = fmt.Errorf("a form this scanner does not read")

// scanTOML finds the statements of text, which the TOML reader has read already:
// what it can't follow is an error, never a guess.
func scanTOML(text []byte) (*tomlScan, error) {
	s := &tomlScan{text: string(text)}
	var under []string
	array := false
	var arrays [][]string
	for {
		line := s.at
		s.space()
		indent := s.text[line:s.at]
		switch {
		case s.at == len(s.text):
			return s, nil
		case s.lineOver():
			continue
		case s.text[s.at] == '[':
			open := 1
			if strings.HasPrefix(s.text[s.at:], "[[") {
				open = 2
			}
			s.at += open
			path, err := s.key()
			if err != nil || !strings.HasPrefix(s.text[s.at:], strings.Repeat("]", open)) {
				return nil, errTOMLScan
			}
			s.at += open
			if open == 2 {
				arrays = append(arrays, path)
			}
			array = slices.ContainsFunc(arrays, func(a []string) bool { return hasPrefix(path, a) })
			under = path
			s.statements = append(s.statements, tomlStatement{start: line, path: path, under: path, header: true, array: array, indent: indent})
		default:
			key, err := s.key()
			if err != nil || !strings.HasPrefix(s.text[s.at:], "=") {
				return nil, errTOMLScan
			}
			s.at++
			s.space()
			value, err := s.value()
			if err != nil {
				return nil, err
			}
			s.statements = append(s.statements, tomlStatement{start: line, path: slices.Concat(under, key), under: under,
				parts: len(key), array: array, indent: indent, value: value})
		}
		s.space()
		if s.at < len(s.text) && !s.lineOver() {
			return nil, errTOMLScan
		}
		s.statements[len(s.statements)-1].end = s.at
	}
}

func (s *tomlScan) space() {
	for s.at < len(s.text) && (s.text[s.at] == ' ' || s.text[s.at] == '\t') {
		s.at++
	}
}

// lineOver goes past the line's comment and its end, false where something else
// stands there.
func (s *tomlScan) lineOver() bool {
	rest := s.text[s.at:]
	if strings.HasPrefix(rest, "#") {
		line, _, ended := strings.Cut(rest, "\n")
		s.comments = append(s.comments, strings.TrimSpace(line))
		if s.at += len(line); ended {
			s.at++
		}
		return true
	}
	for _, end := range []string{"\n", "\r\n"} {
		if strings.HasPrefix(rest, end) {
			s.at += len(end)
			return true
		}
	}
	return false
}

var bareKey = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z0-9_-]+`)
})

// key is the names of a key, dotted ones apart, up to what follows it.
func (s *tomlScan) key() ([]string, error) {
	var names []string
	for {
		s.space()
		rest := s.text[s.at:]
		if rest == "" {
			return nil, errTOMLScan
		}
		if name := bareKey().FindString(rest); name != "" {
			names = append(names, name)
			s.at += len(name)
		} else {
			start := s.at
			if (rest[0] != '"' && rest[0] != '\'') || !s.quoted() {
				return nil, errTOMLScan
			}
			quoted, err := tomlValues([]byte("name = " + s.text[start:s.at]))
			name, ok := quoted["name"].(string)
			if err != nil || !ok {
				return nil, errTOMLScan
			}
			names = append(names, name)
		}
		s.space()
		if !strings.HasPrefix(s.text[s.at:], ".") {
			return names, nil
		}
		s.at++
	}
}

// quoted goes past a string of one line, false where it is none.
func (s *tomlScan) quoted() bool {
	quote := s.text[s.at]
	for i := s.at + 1; i < len(s.text) && s.text[i] != '\n'; i++ {
		switch {
		case s.text[i] == '\\' && quote == '"':
			i++
		case s.text[i] == quote:
			s.at = i + 1
			return true
		}
	}
	return false
}

// string goes past a string at the scan's place, telling whether it is one
// written over several lines, or false where it does not end.
func (s *tomlScan) string() (lines, ok bool) {
	rest := s.text[s.at:]
	for _, quotes := range []string{`"""`, `'''`} {
		if !strings.HasPrefix(rest, quotes) {
			continue
		}
		for i := 3; i < len(rest); i++ {
			if rest[i] == '\\' && quotes[0] == '"' {
				i++
				continue
			}
			if strings.HasPrefix(rest[i:], quotes) {
				// UP TO TWO QUOTES may stand before the three that end it.
				for end := i + 3; ; end++ {
					if end == len(rest) || rest[end] != quotes[0] || end == i+5 {
						s.at += end
						return true, true
					}
				}
			}
		}
		return true, false
	}
	return false, s.quoted()
}

// value goes past a key's value.
func (s *tomlScan) value() (tomlValue, error) {
	v := tomlValue{start: s.at}
	depth := 0
	for s.at < len(s.text) {
		switch c := s.text[s.at]; {
		case c == '"' || c == '\'':
			lines, ok := s.string()
			if !ok {
				return v, errTOMLScan
			}
			v.lines = v.lines || lines
		case c == '[' || c == '{':
			depth++
			s.at++
		case c == ']' || c == '}':
			depth--
			s.at++
		case depth > 0 && c == '#':
			v.commented = true
			s.lineOver()
		case depth == 0 && (c == '#' || c == '\n' || c == '\r'):
			return v, errTOMLScan
		case depth == 0:
			// A number, a date or a word, which may hold a space.
			rest := s.text[s.at:]
			if i := strings.IndexAny(rest, "#\r\n"); i >= 0 {
				rest = rest[:i]
			}
			s.at += len(strings.TrimRight(rest, " \t"))
		default:
			s.at++
		}
		if depth == 0 {
			v.end = s.at
			return v, nil
		}
	}
	return v, errTOMLScan
}

func tomlComments(text []byte) []string {
	s, err := scanTOML(text)
	if err == nil {
		return s.comments
	}
	var all []string
	for line := range strings.Lines(string(text)) {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			all = append(all, strings.TrimSpace(line[i:]))
		}
	}
	return all
}

// tomlEdit is a TOML text being changed.
type tomlEdit struct {
	*tomlScan
	have    map[string]any
	newline string
	cuts    []cut
	// tables are the new tables' headers and keys, put at the text's end past
	// every key added to the table that stands there last.
	tables []cut
	gone   map[int]bool
}

// cut is a change of a text: what lies between two places, and what comes there.
type cut struct {
	from, to int
	text     string
}

// spliced is text with cuts made.
func spliced(text string, cuts []cut) []byte {
	slices.SortStableFunc(cuts, func(a, b cut) int { return cmp.Or(a.from-b.from, a.to-b.to) })
	var b strings.Builder
	at := 0
	for _, c := range cuts {
		b.WriteString(text[at:c.from])
		b.WriteString(c.text)
		at = c.to
	}
	b.WriteString(text[at:])
	return []byte(b.String())
}

// editTOML is text holding want, every other byte as it stands, false where a
// change falls on what it does not place: a string over several lines, a key of several
// names, a table with no header. A change within an inline table or an array of tables is not in
// the text answered, which so reads otherwise ([Form.written]).
func editTOML(text []byte, want map[string]any) ([]byte, bool) {
	scan, err := scanTOML(text)
	if err != nil {
		return nil, false
	}
	have, err := tomlValues(text)
	if err != nil {
		return nil, false
	}
	e := &tomlEdit{tomlScan: scan, have: have, newline: "\n", gone: map[int]bool{}}
	if i := strings.IndexByte(scan.text, '\n'); i > 0 && scan.text[i-1] == '\r' {
		e.newline = "\r\n"
	}
	if !e.change(want) || !e.add(nil, have, want) {
		return nil, false
	}
	return e.ends(spliced(e.text, append(e.cuts, e.tables...))), true
}

// ends is text without the blank lines at either end that a cut left there and
// the text it was made from had none of.
func (e *tomlEdit) ends(text []byte) []byte {
	if len(e.gone) == 0 {
		return text
	}
	blank := []byte(e.newline)
	if !strings.HasPrefix(e.text, e.newline) {
		for bytes.HasPrefix(text, blank) {
			text = text[len(blank):]
		}
	}
	if twice := e.newline + e.newline; !strings.HasSuffix(e.text, twice) {
		for bytes.HasSuffix(text, []byte(twice)) {
			text = text[:len(text)-len(blank)]
		}
	}
	return text
}

// change goes over what stands there, taking out what want has not and writing
// each changed value in its place.
func (e *tomlEdit) change(want map[string]any) bool {
	seen := map[string]bool{}
	for i, s := range e.statements {
		if s.array {
			continue // left as it stands: one that changed reads otherwise
		}
		name := strings.Join(s.path, "\x00") + map[bool]string{true: "\x00["}[s.header]
		if seen[name] {
			return false
		}
		seen[name] = true
		had, wants := find(e.have, s.path), find(want, s.path)
		_, table := wants.value.(map[string]any)
		switch {
		case s.header && table, !s.header && had.equal(wants):
			continue
		case s.header:
		case s.parts > 1 || s.value.lines:
			return false
		case wants.set && !table:
			value, ok := tomlInline(wants.value)
			if !ok || s.value.commented {
				return false
			}
			e.cuts = append(e.cuts, cut{s.value.start, s.value.end, value})
			continue
		}
		e.gone[i] = true
		e.cuts = append(e.cuts, cut{from: s.start, to: s.end})
	}
	return true
}

// add writes what want has under path that have does not.
func (e *tomlEdit) add(path []string, have, want map[string]any) bool {
	var lines []string
	for _, key := range slices.Sorted(maps.Keys(want)) {
		_, table := want[key].(map[string]any)
		_, stood := have[key].(map[string]any)
		if table || at(have, key).set && !stood {
			continue // a table is entered below, and a changed value stands already
		}
		value, ok := tomlInline(want[key])
		if !ok {
			return false
		}
		lines = append(lines, tomlKey(key)+" = "+value)
	}
	// EMPTIED, a table that only the headers of what it held named needs one of its own.
	emptied := len(path) > 0 && len(have) > 0 && len(want) == 0 && !e.headed(path)
	if (len(lines) > 0 || len(want) == 0 && have == nil || emptied) && !e.insert(path, lines) {
		return false
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if inner, table := want[key].(map[string]any); table {
			had, _ := have[key].(map[string]any)
			if !e.add(append(slices.Clone(path), key), had, inner) {
				return false
			}
		}
	}
	return true
}

// headed reports whether a header of the table path's own stands in the text.
func (e *tomlEdit) headed(path []string) bool {
	return slices.ContainsFunc(e.statements, func(s tomlStatement) bool { return s.header && slices.Equal(s.path, path) })
}

// insert puts lines at the end of the table path's own keys, or a table of
// that name with them at the text's end.
func (e *tomlEdit) insert(path, lines []string) bool {
	last, below := -1, false
	for i, s := range e.statements {
		if s.array {
			continue
		}
		below = below || s.header && hasPrefix(s.path, path)
		if !e.gone[i] && slices.Equal(s.under, path) {
			last = i
		}
	}
	if last < 0 && len(path) > 0 {
		// A TABLE THAT STOOD WITH NO HEADER AT OR BELOW IT is an inline one, or
		// made by a key of several names: neither takes a header.
		if _, stands := find(e.have, path).value.(map[string]any); stands && !below {
			return false
		}
		header := make([]string, len(path))
		for i, name := range path {
			header[i] = tomlKey(name)
		}
		block := strings.Join(append([]string{"[" + strings.Join(header, ".") + "]"}, lines...), e.newline) + e.newline
		if e.text != "" {
			block = e.newline + block
			if !strings.HasSuffix(e.text, "\n") {
				block = e.newline + block
			}
		}
		e.tables = append(e.tables, cut{len(e.text), len(e.text), block})
		return true
	}
	if last < 0 {
		block := strings.Join(lines, e.newline) + e.newline
		if e.text != "" {
			block += e.newline
		}
		e.cuts = append(e.cuts, cut{text: block})
		return true
	}
	s := e.statements[last]
	block := ""
	for _, line := range lines {
		if s.header {
			block += line + e.newline
		} else {
			block += s.indent + line + e.newline
		}
	}
	if !strings.HasSuffix(e.text[:s.end], "\n") {
		block = e.newline + block
	}
	e.cuts = append(e.cuts, cut{s.end, s.end, block})
	return true
}

// find is what stands at path in values.
func find(values map[string]any, path []string) entry {
	if len(path) == 0 {
		return entry{values, true}
	}
	return at(inside(values, path[:len(path)-1]), path[len(path)-1])
}

func hasPrefix(path, prefix []string) bool {
	return len(path) >= len(prefix) && slices.Equal(path[:len(prefix)], prefix)
}

// tomlInline is value as a key's, on one line, false where it holds a table.
func tomlInline(value any) (string, bool) {
	if holdsTable(value) {
		return "", false
	}
	b, err := encodeTOML(map[string]any{"v": value})
	text, ok := strings.CutPrefix(strings.TrimRight(string(b), "\n"), "v = ")
	return text, err == nil && ok && !strings.Contains(text, "\n")
}

func holdsTable(value any) bool {
	switch v := plain(value).(type) {
	case map[string]any:
		return true
	case []any:
		return slices.ContainsFunc(v, holdsTable)
	}
	return false
}

// tomlKey is name as a key is written.
func tomlKey(name string) string {
	if bareKey().FindString(name) == name && name != "" {
		return name
	}
	b, _ := encodeTOML(map[string]any{name: false})
	return strings.TrimSuffix(strings.TrimRight(string(b), "\n"), " = false")
}
