// Package wordstest holds names to docs/reference/words.md: what a test hands
// every name of one kind that people write or press, and is told which use a
// word the page has replaced.
//
// # One list, and the page is it
//
// The page's table says which word is used, and its "Held" column which older
// ones a machine can judge. Nothing here repeats either: a row added to the
// page is held from that commit on, by this package and by the dashboard's
// copy test, which reads the same table for its sentences.
//
// # The names are read where they are declared
//
// A kind of name is read by whoever can read it whole. internal/wordsgate reads
// the settings out of schema/, and the flags, commands, questions and
// parameters out of the source with its types. Routes, tools and their
// arguments exist only once a server or a catalogue is built, so the tests of
// internal/api, internal/api/operator, internal/agent/builtin and
// internal/assistant/catalog read those. They meet here, in a package of its
// own, because a gate that another package imports is no gate any more
// (internal/solo's roster).
//
// # What there was is an exception, and the list only shrinks
//
// names.txt holds every name that had an older word when the gate arrived. It
// is not a place to add to: no test can tell a name that was always there from
// one just written, so a reviewer refuses the second. A name that is gone has
// to be taken out, and one whose place is renamed takes its line along. [kept]
// is the other list, of names that are right as they are, each with its reason.
package wordstest

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/words"
)

// Page is the page that lists the words, and the names' file the exceptions.
const (
	Page      = "docs/reference/words.md"
	namesFile = "internal/words/wordstest/names.txt"
)

// Kind is a kind of name that people write or press.
type Kind string

// The kinds, each read whole by one test.
const (
	Key         Kind = "key"          // a setting, in either configuration file
	Value       Kind = "value"        // one of a setting's fixed values
	Flag        Kind = "flag"         // a flag of the crewlet binary
	Command     Kind = "command"      // a command or subcommand of it
	Question    Kind = "question"     // a question the API answers
	Parameter   Kind = "parameter"    // a parameter of one
	Route       Kind = "route"        // a route of the API
	Tool        Kind = "tool"         // an agent's tool
	Argument    Kind = "argument"     // an argument of one
	AskTool     Kind = "ask-tool"     // a tool of Ask Crewlet
	AskArgument Kind = "ask-argument" // an argument of one
	OwnTool     Kind = "own-tool"     // a tool of a person's own assistant
	OwnArgument Kind = "own-argument" // an argument of one
)

var kinds = []Kind{Key, Value, Flag, Command, Question, Parameter, Route, Tool, Argument,
	AskTool, AskArgument, OwnTool, OwnArgument}

// Name is one name as its reader found it.
type Name struct {
	Kind Kind
	// At is the place it has among the names of its kind, with no space in it:
	// the block a key is in, an argument's tool, a route's method. An older word
	// is an exception in one place and a mistake in the next.
	At string
	// Text is the name.
	Text string
	// In says where that is, for the person who has to change it.
	In string
}

// entry is the name as names.txt writes it.
func (n Name) entry() string { return string(n.Kind) + " " + n.At + " " + n.Text }

// keptName is names that are right as they are, by how they begin.
type keptName struct {
	kind  Kind
	start string
	why   string
}

var kept = []keptName{
	{Route, "/box/", "only a sandbox calls them, and what is inside one keeps its names"},
}

// Hold fails t for every name that uses a word the page has replaced and is no
// exception, and for every exception of the kinds in least that names no longer
// has.
//
// LEAST IS HOW MANY NAMES OF EACH KIND A READER FINDS AT LEAST, each counted
// once, and it says which kinds this call answers for: a reader that stopped
// reading finds no fault, and would report each exception as gone. It stands
// about a twentieth below what there is, room for names that go, and too little
// for a reader that lost one of its ways to read.
func Hold(t testing.TB, names []Name, least map[Kind]int) {
	t.Helper()
	held := Held(t)
	read, seen := map[Kind]int{}, map[string]bool{}
	for _, n := range names {
		if !seen[n.entry()] {
			seen[n.entry()] = true
			read[n.Kind]++
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(least)) {
		if read[kind] < least[kind] {
			t.Fatalf("read %d names of the kind %q, want at least %d: their reader no longer reads them, or so many "+
				"were removed that the number here has to go down",
				read[kind], kind, least[kind])
		}
	}
	for kind := range read {
		if least[kind] == 0 {
			t.Fatalf("names of the kind %q are held and none of them has to be there", kind)
		}
	}
	for _, fault := range judge(held, names, exceptions(t), slices.Sorted(maps.Keys(least))) {
		t.Error(fault)
	}
}

// judge is what [Hold] reports of names, sorted.
func judge(held []Word, names []Name, except []string, answered []Kind) []string {
	var faults []string
	there, used := map[string]bool{}, make([]bool, len(kept))
	for _, n := range names {
		bad := oldIn(held, n.Text)
		if len(bad) == 0 || there[n.entry()] {
			continue
		}
		there[n.entry()] = true
		if i := slices.IndexFunc(kept, func(k keptName) bool {
			return k.kind == n.Kind && strings.HasPrefix(n.Text, k.start)
		}); i >= 0 {
			used[i] = true
			continue
		}
		if slices.Contains(except, n.entry()) {
			continue
		}
		for _, w := range bad {
			faults = append(faults, fmt.Sprintf("`%s` in %s: say %s, not %s (%s)", n.Text, n.In, w.say(), w.Old, Page))
		}
	}
	for _, entry := range except {
		kind, _, _ := strings.Cut(entry, " ")
		if slices.Contains(answered, Kind(kind)) && !there[entry] {
			faults = append(faults, fmt.Sprintf("%s still lists %q, which is gone or uses no older word: take its line out",
				namesFile, entry))
		}
	}
	for i, k := range kept {
		if slices.Contains(answered, k.kind) && !used[i] {
			faults = append(faults, fmt.Sprintf("no name of the kind %q begins with %q any more: take it out of kept", k.kind, k.start))
		}
	}
	slices.Sort(faults)
	return faults
}

// Word is an older word a machine judges, and the words that replaced it.
type Word struct {
	Old string
	New []string
}

func (w Word) say() string {
	said := make([]words.Said, len(w.New))
	for i, s := range w.New {
		said[i] = words.Said(s)
	}
	return words.Or(said)
}

// Held are the older words of the page's "Held" column, in its order.
func Held(t testing.TB) []Word {
	t.Helper()
	page, err := os.ReadFile(filepath.Join(sourcetree.Root(t), filepath.FromSlash(Page)))
	if err != nil {
		t.Fatal(err)
	}
	held, err := heldOf(string(page))
	if err != nil {
		t.Fatalf("%s: %v", Page, err)
	}
	return held
}

// heldHeader opens the page's table of words.
const heldHeader = "| Word | What it is | Not | Held |"

// heldOf reads the table of a page. A held word is one the row's "Not" has too:
// otherwise the page refuses a word that it never tells a reader to leave.
func heldOf(page string) ([]Word, error) {
	_, table, found := strings.Cut(page, "\n"+heldHeader+"\n")
	if !found {
		return nil, fmt.Errorf("found no table %q", heldHeader)
	}
	var held []Word
	for i, line := range strings.Split(table, "\n") {
		if !strings.HasPrefix(line, "|") {
			break
		}
		if i == 0 {
			continue // the line under the header
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 4 {
			return nil, fmt.Errorf("the row %q has %d cells, want 4", line, len(cells))
		}
		word, not := strings.TrimSpace(cells[0]), list(cells[2])
		for _, old := range list(cells[3]) {
			if !slices.Contains(not, old) {
				return nil, fmt.Errorf("the row of %q holds %q and doesn't have it under Not", word, old)
			}
			if at := slices.IndexFunc(held, func(w Word) bool { return w.Old == old }); at >= 0 {
				held[at].New = append(held[at].New, word)
				continue
			}
			held = append(held, Word{Old: old, New: []string{word}})
		}
	}
	if len(held) == 0 {
		return nil, fmt.Errorf("its table holds no word")
	}
	return held, nil
}

// list is the words of a cell.
func list(cell string) []string {
	var out []string
	for part := range strings.SplitSeq(cell, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// oldIn is the held words that name uses, each once. A WORD COUNTS WHERE IT IS A
// WHOLE PART OF THE NAME, in the singular or the plural: `seat_budget`,
// `maxSeats` and `/config/units/{id}`, never `inbox` or `community`.
func oldIn(held []Word, name string) []Word {
	parts := partsOf(name)
	return slices.DeleteFunc(slices.Clone(held), func(w Word) bool {
		return !slices.Contains(parts, w.Old) && !slices.Contains(parts, plural(w.Old))
	})
}

// capital is where a name in camel case has its next word.
var capital = regexp.MustCompile(`([a-z0-9])([A-Z])`)

// partsOf is the words a name is made of, in lower case.
func partsOf(name string) []string {
	return strings.FieldsFunc(strings.ToLower(capital.ReplaceAllString(name, "${1}_${2}")),
		func(r rune) bool { return !unicode.IsLetter(r) })
}

// plural is a word's plural. The dashboard's copy test makes it the same way.
func plural(word string) string {
	switch {
	case strings.HasSuffix(word, "y"):
		return strings.TrimSuffix(word, "y") + "ies"
	case strings.HasSuffix(word, "x"), strings.HasSuffix(word, "s"):
		return word + "es"
	}
	return word + "s"
}

// exceptions are the lines of names.txt.
func exceptions(t testing.TB) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), filepath.FromSlash(namesFile)))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimRight(line, "\n"); line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

// Arguments are the names a tool's JSON Schema gives its arguments, those within
// an argument too, each once and sorted.
func Arguments(schema map[string]any) []string {
	found := map[string]bool{}
	var read func(any)
	read = func(node any) {
		switch node := node.(type) {
		case map[string]any:
			if properties, ok := node["properties"].(map[string]any); ok {
				for name := range properties {
					found[name] = true
				}
			}
			for key, child := range node {
				if properties, ok := child.(map[string]any); ok && key == "properties" {
					// Its keys are names, never a schema's own words.
					for _, property := range properties {
						read(property)
					}
					continue
				}
				read(child)
			}
		case []any:
			for _, child := range node {
				read(child)
			}
		case []map[string]any:
			for _, child := range node {
				read(child)
			}
		}
	}
	read(schema)
	return slices.Sorted(maps.Keys(found))
}
