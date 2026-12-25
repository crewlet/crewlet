package harnessprofile

import (
	"bytes"
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// envSet is one assignment of a `.env` file: a STATEMENT as python-dotenv 1.2.4 takes it,
// which every release of Hermes loads the file by. A value in quotes may span lines, and a
// statement it can't parse sets nothing.
type envSet struct {
	name string

	// raw is the value with its references as they stand, and values what it may come to
	// ([readings.resolve]).
	raw    string
	values []string

	// bare is a name with no "=": one release takes back what an earlier line set, another
	// doesn't.
	bare bool

	// alone is what Hermes 0.23.3 has of a line that is no statement of its own, since it
	// also reads the file LINE BY LINE: one within a value of several lines, that value's
	// first, or one that doesn't parse. passed is a statement that reading takes for none of
	// the name's ([lineName]).
	alone, passed bool

	// from and to are its lines, to the one after its last.
	from, to int
}

// setTo is what a file leaves a variable set to at its end: sure that every release has it
// set there, and values whatever one of them may read. empty is one that the loader leaves
// with no value.
type setTo struct {
	values      []string
	sure, empty bool
}

// readings is a `.env` file by its lines and by its assignments, in the file's order.
type readings struct {
	lines []envLine
	sets  []envSet

	// past is that its values come to more than a file's may ([readings.resolve]), which are
	// then those of the first assignments alone.
	past error
}

// asWritten refuses lines, all of a `.env` file's, that a release of Hermes doesn't read as
// they are written: ONE THAT IS NOT UTF-8 it takes for Latin-1, where a byte that is part of
// a name here may be a blank. AND 0.23.3 ENDS A LINE AT EACH CHARACTER PYTHON'S SPLITLINES
// DOES, so what stands behind one may be an assignment of its own there, on a line commented
// out too.
func asWritten(lines []envLine) error {
	for i, line := range lines {
		if !utf8.Valid(line.text) {
			return fmt.Errorf("line %d holds a byte that is not UTF-8: write the file as UTF-8", i+1)
		}
		_, rest, more := cutLine(string(line.text))
		for more {
			var piece string
			if piece, rest, more = cutLine(rest); variableName().MatchString(lineName([]byte(piece))) {
				return fmt.Errorf("line %d sets a variable behind a character that ends a line for one release of the harness and "+
					"not for another: write that variable on a line of its own", i+1)
			}
		}
	}
	return nil
}

// cutLine is text before and behind the first of the characters that end a line for Python's
// str.splitlines beside "\n" and "\r", all of them.
func cutLine(text string) (before, behind string, found bool) {
	at := strings.IndexAny(text, "\v\f\x1c\x1d\x1e\u0085\u2028\u2029")
	if at < 0 {
		return text, "", false
	}
	_, size := utf8.DecodeRuneInString(text[at:])
	return text[:at], text[at+size:], true
}

// readEnv reads content, a copy of a `.env` file. ONE IN ANOTHER ENCODING IS REFUSED
// ([linesOf]).
func readEnv(content []byte) (readings, error) {
	lines, err := linesOf(content)
	if err != nil {
		return readings{}, err
	}
	read := readings{lines: lines}
	starts := make([]int, len(lines))
	for i, at := 0, 0; i < len(lines); i++ {
		starts[i], at = at, at+len(lines[i].text)
	}
	lineOf := func(at int) int {
		i, exact := slices.BinarySearch(starts, at)
		if !exact {
			i--
		}
		return i
	}
	ends := map[int]int{} // of each statement, by its first line
	scan := envScan{text: string(content)}
	for range 2 { // The loader's decoding takes one mark off, and the parser another.
		if strings.HasPrefix(scan.text[scan.at:], "\ufeff") {
			scan.at += len("\ufeff")
		}
	}
	for {
		set, begin, more := scan.next()
		if !more {
			break
		}
		if set.name != "" {
			set.from, set.to = lineOf(begin), lineOf(scan.at-1)+1
			set.passed = !set.bare && lineName(lines[set.from].text) != set.name
			ends[set.from] = set.to
			read.sets = append(read.sets, set)
		}
	}
	for i, line := range lines {
		to, taken := ends[i]
		if line.name == "" || lineName(line.text) != line.name || taken && to == i+1 {
			continue
		}
		_, value, _ := bytes.Cut(line.text, []byte("="))
		read.sets = append(read.sets, envSet{name: line.name, alone: true, from: i, to: max(to, i+1),
			raw: cmp.Or(line.valueText(), strings.TrimSpace(string(value)))})
	}
	slices.SortStableFunc(read.sets, func(a, b envSet) int { return a.from - b.from })
	return read, nil
}

// lineName is the variable that a reading line by line has line assign: a name in quotes, or
// behind a tab, is another's.
func lineName(line []byte) string {
	text, _ := strings.CutPrefix(strings.TrimFunc(strings.TrimPrefix(string(line), "\ufeff"), unicodeSpace), "export ")
	name, _, assigns := strings.Cut(text, "=")
	if !assigns {
		return ""
	}
	return strings.TrimFunc(name, unicodeSpace)
}

// resolve gives each assignment what its value may come to: each reference followed to what
// the file has set SO FAR, else to env's, which goes first where over is false, for a file
// that only fills in; any other is left as it stands. A name the file sets FURTHER DOWN is
// also left so in a second reading, since a program Hermes starts reads the file again over
// what it was handed. gone picks an assignment that is to go: it sets nothing. PAST
// [maxValueBytes] FOR ONE, or [maxValuesBytes] for all, none is made.
func (f readings) resolve(env func(name string) (string, bool), over bool, gone func(envSet) bool) readings {
	f.sets = slices.Clone(f.sets)
	names := map[string]bool{}
	for i := range f.sets {
		f.sets[i].values = nil
		names[f.sets[i].name] = names[f.sets[i].name] || !f.sets[i].alone
	}
	passes := []struct {
		env func(string) (string, bool)
		set map[string]string
	}{
		{env, map[string]string{}},
		{func(name string) (string, bool) {
			if names[name] {
				return "", false
			}
			return env(name)
		}, map[string]string{}},
	}
	left := maxValuesBytes
	for i := range f.sets {
		set := &f.sets[i]
		if set.bare {
			continue
		}
		made := make([]string, len(passes))
		for n, pass := range passes {
			if made[n], f.past = followed(set.raw, left, func(name string) (string, bool) {
				value, known := pass.set[name]
				if at, given := pass.env(name); given && (!known || !over) {
					return at, true
				}
				return value, known
			}); f.past != nil {
				return f
			}
			if n == 0 || made[n] != made[0] {
				left -= len(made[n])
			}
		}
		set.values = slices.Compact(slices.Clone(made))
		if set.alone || gone(*set) {
			continue
		}
		for n, pass := range passes {
			pass.set[set.name] = made[n]
		}
	}
	return f
}

// ends is what each variable is set to at the file's end, by those of its assignments that
// gone doesn't pick.
func (f readings) ends(gone func(envSet) bool) map[string]setTo {
	so := map[string]ending{}
	for _, set := range f.sets {
		if !gone(set) {
			so[set.name] = so[set.name].after(set)
		}
	}
	ends := make(map[string]setTo, len(so))
	for name, end := range so {
		ends[name] = end.setTo()
	}
	return ends
}

// ending is what a variable is set to so far, down a file: as the loader has it, and by the
// last line of the line-by-line reading.
type ending struct {
	stated setTo
	lined  []string
}

func (e ending) after(set envSet) ending {
	switch {
	case set.bare:
		e.stated = setTo{values: e.stated.values}
	case !set.alone:
		e.stated = setTo{values: set.values, sure: true,
			empty: every(set.values, func(value string) bool { return strings.TrimSpace(value) == "" })}
	}
	if !set.bare && !set.passed {
		e.lined = set.values
	}
	return e
}

func (e ending) setTo() setTo {
	end := e.stated
	for _, value := range e.lined {
		if !slices.Contains(end.values, value) {
			end.values = append(slices.Clone(end.values), value)
		}
	}
	return end
}

// ReadsAnew reports whether after, which is before with lines commented out, has an
// assignment that before has not: a line whose quote was closed on the next one hid that.
// What was decided by before isn't by after then.
func ReadsAnew(before, after []byte) bool {
	was, wasErr := readEnv(before)
	is, isErr := readEnv(after)
	if wasErr != nil || isErr != nil {
		return false
	}
	type kind struct {
		name, raw           string
		bare, alone, passed bool
	}
	kindOf := func(set envSet) kind {
		of := kind{name: set.name, bare: set.bare, alone: set.alone, passed: set.passed}
		if set.to == set.from+1 { // One of several lines may hold a line that went.
			of.raw = set.raw
		}
		return of
	}
	left := map[kind]int{}
	for _, set := range was.sets {
		left[kindOf(set)]++
	}
	for _, set := range is.sets {
		of := kindOf(set)
		if left[of]--; left[of] < 0 {
			return true
		}
	}
	return false
}

func noEnv(string) (string, bool) { return "", false }
func noneGone(envSet) bool        { return false }

// lastSets is what content, a file of variables, sets each variable to at its end, with
// nothing known of the environment; none for a file that isn't read.
func lastSets(content []byte) map[string]setTo {
	read, err := readEnv(content)
	if err != nil {
		return nil
	}
	return read.resolve(noEnv, true, noneGone).ends(noneGone)
}

// braced is a reference as python-dotenv follows it: ${NAME} or ${NAME:-default}.
var braced = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\$\{([^}:]*)(?::-([^}]*))?\}`) })

// followed is text with each of its references that value answers for replaced by that,
// refused before it is made where it comes to more than left bytes or [maxValueBytes].
func followed(text string, left int, value func(name string) (string, bool)) (string, error) {
	var parts []string
	from, size := 0, len(text)
	if strings.Contains(text, "${") {
		for _, ref := range braced().FindAllStringSubmatchIndex(text, -1) {
			if to, known := value(text[ref[2]:ref[3]]); known {
				parts, from = append(parts, text[from:ref[0]], to), ref[1]
				if size += len(to) - (ref[1] - ref[0]); size > max(maxValueBytes, len(text)) {
					return "", errValueBytes
				}
			}
		}
	}
	if size > left {
		return "", errValuesBytes
	}
	if parts == nil {
		return text, nil
	}
	return strings.Join(append(parts, text[from:]), ""), nil
}

// envScan reads the statements of a `.env` file one after another.
type envScan struct {
	text string
	at   int
}

// next is the statement at the scan's place, no name for a comment or one that doesn't
// parse, and where it begins; false at the text's end.
func (s *envScan) next() (set envSet, begin int, more bool) {
	s.skip(unicodeSpace)
	if s.at == len(s.text) {
		return envSet{}, 0, false
	}
	begin = s.at
	set, parsed := s.statement()
	if !parsed {
		s.skip(func(c rune) bool { return c != '\r' && c != '\n' })
		s.at = min(len(s.text), s.at+1)
		return envSet{}, begin, true
	}
	return set, begin, true
}

func (s *envScan) statement() (set envSet, parsed bool) {
	if rest, exported := strings.CutPrefix(s.text[s.at:], "export"); exported {
		if first, _ := utf8.DecodeRuneInString(rest); lineSpace(first) {
			s.at += len("export")
			s.skip(lineSpace)
		}
	}
	switch s.peek() {
	case '#':
	case '\'':
		end := strings.IndexByte(s.text[s.at+1:], '\'')
		if end < 1 {
			return envSet{}, false
		}
		set.name, s.at = s.text[s.at+1:s.at+1+end], s.at+end+2
	default:
		if set.name = s.skip(func(c rune) bool { return c != '=' && c != '#' && !unicodeSpace(c) }); set.name == "" {
			return envSet{}, false
		}
	}
	s.skip(lineSpace)
	if set.bare = s.peek() != '='; !set.bare {
		s.at++
		if spaced := s.skip(lineSpace); spaced == "" || s.peek() != '#' {
			if set.raw, parsed = s.value(); !parsed {
				return envSet{}, false
			}
		}
	}
	before := s.at
	if s.skip(lineSpace); s.peek() == '#' {
		s.skip(func(c rune) bool { return c != '\r' && c != '\n' })
	} else {
		s.at = before
	}
	before = s.at
	s.skip(lineSpace)
	switch {
	case s.at == len(s.text):
	case strings.HasPrefix(s.text[s.at:], "\r\n"):
		s.at += 2
	case s.peek() == '\n' || s.peek() == '\r':
		s.at++
	default:
		s.at = before
		return envSet{}, false
	}
	return set, true
}

// value is the value at the scan's place, false for a quote nothing closes.
func (s *envScan) value() (string, bool) {
	quote := s.peek()
	if quote != '\'' && quote != '"' {
		line := s.skip(func(c rune) bool { return c != '\r' && c != '\n' })
		if at := commentAfter().FindStringIndex(line); at != nil {
			line = line[:at[0]]
		}
		return strings.TrimRightFunc(line, unicodeSpace), true
	}
	var value strings.Builder
	for i := s.at + 1; i < len(s.text); i++ {
		switch c := s.text[i]; {
		case c == quote:
			s.at = i + 1
			return value.String(), true
		case c == '\\' && i+1 < len(s.text):
			i++
			value.WriteString(unescaped(quote, s.text[i]))
		case c != '\\':
			value.WriteByte(c)
		}
	}
	return "", false
}

// unescaped is what a backslash before c is in a value quoted by quote.
func unescaped(quote, c byte) string {
	if c == '\\' || c == '\'' {
		return string(rune(c))
	}
	if to := strings.IndexByte(`"abfnrtv`, c); quote == '"' && to >= 0 {
		return "\"\a\b\f\n\r\t\v"[to : to+1]
	}
	return `\` + string([]byte{c})
}

// commentAfter finds the comment behind a value without quotes.
var commentAfter = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`[\s\v\x1c-\x1f\x{85}\p{Z}]+#`)
})

// peek is the byte at the scan's place, 0 at the end: a file with a NUL is never scanned.
func (s *envScan) peek() byte {
	if s.at == len(s.text) {
		return 0
	}
	return s.text[s.at]
}

// skip moves past each character while answers for, and is what they were.
func (s *envScan) skip(while func(rune) bool) string {
	from := s.at
	rest := strings.TrimLeftFunc(s.text[from:], while)
	s.at = len(s.text) - len(rest)
	return s.text[from:s.at]
}

// unicodeSpace is what Python takes for a space: unicode's own, and four separators.
func unicodeSpace(c rune) bool { return unicode.IsSpace(c) || c >= 0x1c && c <= 0x1f }

// lineSpace is a space within a line.
func lineSpace(c rune) bool { return c != '\r' && c != '\n' && unicodeSpace(c) }
