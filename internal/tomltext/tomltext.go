// Package tomltext reads and writes TOML, and no other package links the library that does
// (github.com/BurntSushi/toml).
//
// # A text is measured before it is read
//
// Much of what is read is somebody else's: the settings file a run left in its box, a repository's
// Cargo.toml. The library (v1.6.0) has no limit of its own:
//
//   - IT CALLS ITSELF ONCE A LEVEL, and Go ends the whole process, past every recover, where one goroutine's
//     stack comes to 1 GB. 2 MB of `[` did.
//   - IT WRITES OUT THE WHOLE PATH of every key, list and table it meets, so each costs again what the names
//     above it did: 15 KB of tables in tables took 4.5 s, 60 KB over a minute.
//
// So [Decode] measures a text first ([measure]) and refuses one past the limits below. encoding/json and
// gopkg.in/yaml.v3 stop at 10,000 levels themselves.
//
// # Why measuring takes no grammar
//
// UP TO THE FIRST PLACE THE LIBRARY REFUSES, a text is what the library reads it as, so a string, a comment, a
// list or a key begins and ends there for the measure where it does for the library. Past that place the library
// reads nothing, and what the measure makes of the rest costs nobody anything. So the measure finds no fault: a
// text is refused here for its size alone, and every other fault is the library's to say.
package tomltext

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"
)

// Decode reads text into v, or says why it does not read: a [*TooLarge] of this package's, or the library's own
// error. Neither's words are for a person where the text may hold a secret: [Fault] says those.
func Decode(text string, v any) error {
	if _, err := measure(text); err != nil {
		return err
	}
	_, err := toml.Decode(text, v)
	return err
}

// Encode is v as TOML.
func Encode(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := toml.NewEncoder(&b).Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Fault is where err, a text [Decode] refused, says the fault is, for a sentence to end on:
// ` (line 3, at the key "model")`, empty where it does not say. NEVER THE LIBRARY'S OWN WORDS, which quote
// what it tripped on: a credential whose quotes were forgotten.
func Fault(err error) string {
	var large *TooLarge
	var at toml.ParseError
	switch {
	case errors.As(err, &large):
		return " (" + large.Error() + ")"
	case !errors.As(err, &at):
		return ""
	case at.LastKey == "":
		return fmt.Sprintf(" (line %d)", at.Position.Line)
	}
	return fmt.Sprintf(" (line %d, at the key %q)", at.Position.Line, at.LastKey)
}

// The most of a text that is read. No settings file and no manifest comes near one of them.
const (
	// maxText is its length: a seat's set and a box's setup can bring 1 MiB each to one settings file, and a
	// run's own entries come on top.
	maxText = 4 << 20
	// maxLevels is how many names and list places may lead to one value. Codex 0.180.0 reads 80 names of a
	// header, 80 more of a key and 80 lists in its value, so what is refused here for its depth, it refuses too.
	maxLevels = 240
	// maxCost is what the library may allocate for it beside the text, counted as below: some 50,000 keys, read
	// in half a second.
	maxCost = 64 << 20
)

// What the library allocates for a text, in bytes, each a little over the most measured
// (TestATextWithinTheLimitsCostsWhatItIsCountedAt).
const (
	// entryCost is one name of a key or a header, one list or one inline table,
	entryCost = 1024
	// levelCost comes on top for each level of the path to it,
	levelCost = 96
	// pathCost for each byte of that path,
	pathCost = 3
	// and itemCost is a place in a list.
	itemCost = 128
)

// TooLarge is a text [Decode] gave up on before it read it. Its words hold nothing of the text.
type TooLarge struct {
	// line is where the text goes past the limit, 0 where it is too long as a whole.
	line int
	is   string
}

func (e *TooLarge) Error() string {
	if e.line == 0 {
		return e.is
	}
	return fmt.Sprintf("line %d: %s", e.line, e.is)
}

// place is how the text comes to a key or a value: over how many names and list places, and how long the names
// are together.
type place struct{ levels, path int }

// within is a list or an inline table that is open.
type within struct {
	place
	table bool
}

// measured is a text gone over: the most levels that lead to one of its values, and what the library allocates
// for it.
type measured struct{ levels, cost int }

// measure goes over text as the library's lexer does and answers what reading it takes, or a [*TooLarge] where that
// is past a limit. It holds what is open and nothing more, which the limits bound as they do the library.
func measure(text string) (measured, error) {
	if len(text) > maxText {
		return measured{}, &TooLarge{is: fmt.Sprintf("longer than %d MiB", maxText>>20)}
	}
	m := walk{line: 1, naming: true}
	for i := 0; i < len(text); {
		end := i + 1
		switch c := text[i]; {
		case c == '\n':
			m.line++
			m.lineEnds()
		case c == '#':
			if end = i + strings.IndexByte(text[i:], '\n'); end < i {
				end = len(text)
			}
		case c == '"' || c == '\'':
			end = stringEnd(text, i)
			m.line += strings.Count(text[i:end], "\n")
			if m.naming {
				m.name(end - i)
			}
		case m.naming && bare(c):
			for end < len(text) && bare(text[end]) {
				end++
			}
			m.name(end - i)
		case c == '=':
			m.naming = false
		case c == '[' && m.at == m.table: // where nothing of a statement has been read
			m.header, m.at = true, place{}
			if end < len(text) && text[end] == '[' {
				end++
			}
		case c == '[' || c == '{':
			m.opens(c == '{')
		case c == ']' || c == '}':
			m.closes()
		case c == ',':
			m.next()
		}
		i = end
		switch {
		case m.levels > maxLevels:
			return m.measured, &TooLarge{m.line, fmt.Sprintf("nested more than %d levels deep", maxLevels)}
		case m.cost > maxCost:
			return m.measured, &TooLarge{m.line, "too many keys, tables and lists for one file"}
		}
	}
	return m.measured, nil
}
