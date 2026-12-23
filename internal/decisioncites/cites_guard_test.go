// Package decisioncites_test fails the build when the tree cites a design
// decision by a bare number: a capital D and its number, as in "as D-one-one-
// three says".
//
// It has no non-test source for the reason internal/conflictmarkers gives: it
// certifies the tree's text, not code of its own.
//
// # Why a gate
//
// Such numbers come from working notes that were never committed, so no
// reader of this repository can look one up, and the sentence's reason is
// missing exactly where a comment should give it. A comment states the reason
// itself, or points at the ADR, the docs page or the test that holds it.
//
// # What a citation is
//
// A word `D` and three or four digits, the first not zero, outside a string
// literal: in a Go file's comments, in a TypeScript or JavaScript file's code
// and comments, and anywhere in a Markdown file. A string literal is left
// alone, so an identifier that only looks like one, such as a vendor's
// direct-message channel id (`"D0123"`), passes. Test data is nobody's prose
// and is not read.
package decisioncites_test

import (
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// number is a decision number's characters, wherever they stand.
const number = `D[1-9][0-9]{2,3}`

// citation is the shape of a decision number.
var citation = regexp.MustCompile(`\b` + number + `\b`)

// mayCite is whether a file can hold a citation at all. It opens with a letter
// the regexp package can jump to, where citation's `\b` leaves it none and is
// slow over every comment of the tree, most of all under the race detector.
// Sound because no reader below adds a character: each reads the file's own,
// or blanks some.
var mayCite = regexp.MustCompile(number)

// notProse are the directories whose text is fixtures or build output: test
// data, the dashboard source's builds and the release build's output.
var notProse = map[string]bool{"testdata": true, "static": true, "dist": true, "build": true}

// NO TRACKED TEXT CITES A DECISION BY NUMBER.
//
// Mutation: drop the Go, the script or the Markdown reader, and the walk's
// floor goes red; plant a citation in any comment or page, and it is named.
func TestNoTextCitesADecisionByNumber(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	var offences []string
	read := map[string]int{}
	err := sourcetree.Walk(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if notProse[entry.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		find := finder(entry.Name())
		if find == nil || !entry.Type().IsRegular() {
			return nil
		}
		body, err := os.ReadFile(path) //nolint:gosec // a path this walk produced
		if err != nil {
			return err
		}
		read[filepath.Ext(path)]++
		relative, _ := filepath.Rel(root, path)
		for _, found := range find(body) {
			offences = append(offences, relative+":"+found)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the tree: %v", err)
	}
	// A WALK THAT READ ALMOST NOTHING certified almost nothing; the tree holds
	// thousands of each.
	if read[".go"] < 2000 || read[".md"] < 200 || read[".ts"]+read[".tsx"] < 200 {
		t.Fatalf("read %d Go, %d Markdown and %d TypeScript files: the walk is not reading the tree",
			read[".go"], read[".md"], read[".ts"]+read[".tsx"])
	}
	for _, o := range offences {
		t.Errorf("%s: cites a decision by number, which no reader can look up: state its reason, or point "+
			"at the ADR, page or test that holds it", o)
	}
}

// finder is how a file named name is read for citations, nil for one that is
// not read.
func finder(name string) func([]byte) []string {
	var find func([]byte) []string
	switch filepath.Ext(name) {
	case ".go":
		find = goCitations
	case ".ts", ".tsx", ".js", ".mjs":
		find = scriptCitations
	case ".md":
		find = markdownCitations
	default:
		return nil
	}
	return func(src []byte) []string {
		if !mayCite.Match(src) {
			return nil
		}
		return find(src)
	}
}

// goCitations is every citation in a Go file's comments, as "line: text".
func goCitations(src []byte) []string {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, src, nil, scanner.ScanComments)
	var out []string
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok == token.COMMENT {
			for _, c := range citation.FindAllString(lit, -1) {
				out = append(out, strconv.Itoa(fset.Position(pos).Line)+": "+c)
			}
		}
	}
}

// markdownCitations is every citation in a Markdown file, as "line: text".
func markdownCitations(src []byte) []string {
	var out []string
	for i, line := range strings.Split(string(src), "\n") {
		for _, c := range citation.FindAllString(line, -1) {
			out = append(out, strconv.Itoa(i+1)+": "+c)
		}
	}
	return out
}

// scriptCitations is every citation in a TypeScript or JavaScript file
// outside its string, template and regular-expression literals, as
// "line: text". A literal is blanked to spaces, its newlines kept, so a line
// number is the file's.
func scriptCitations(src []byte) []string {
	return markdownCitations(blankScriptLiterals(src))
}

// blankScriptLiterals is src with every quoted, template and regular-
// expression literal's body blanked, comments kept. A `/` opens a regular
// expression where an operand is due: after an operator, an opening bracket,
// a comma, a semicolon or nothing, the rule a script's own tokenizer applies.
func blankScriptLiterals(src []byte) []byte {
	out := []byte(string(src))
	last := byte(0) // the last significant byte outside a literal or comment
	for i := 0; i < len(out); i++ {
		c := out[i]
		switch {
		case c == '/' && i+1 < len(out) && out[i+1] == '/':
			for i < len(out) && out[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(out) && out[i+1] == '*':
			for i += 2; i+1 < len(out) && (out[i] != '*' || out[i+1] != '/'); i++ {
			}
			i++
		case c == '"' || c == '\'' || c == '`' || (c == '/' && strings.IndexByte("(,=:[!&|?{};+-*%<>~^", last) >= 0):
			i = blankUntil(out, i, c)
			last = 'x'
		case c != ' ' && c != '\t' && c != '\n' && c != '\r':
			last = c
		}
	}
	return out
}

// blankUntil blanks the literal opened by quote at out[open], escapes
// included, and answers where it closes (the end of out where it never does).
// A quoted literal or a regular expression ends at a line's end too.
func blankUntil(out []byte, open int, quote byte) int {
	i := open + 1
	for ; i < len(out); i++ {
		switch {
		case out[i] == '\\' && i+1 < len(out):
			out[i] = ' '
			if out[i+1] != '\n' {
				out[i+1] = ' '
			}
			i++
		case out[i] == quote:
			return i
		case out[i] == '\n':
			if quote != '`' {
				return i
			}
		default:
			out[i] = ' '
		}
	}
	return i
}

// A CITATION IS FOUND WHERE A READER READS IT AND NOWHERE ELSE: in a Go
// comment and not a Go string; in script code and comments and not a quoted,
// template or regular-expression literal; anywhere in Markdown. A leading
// zero is no citation.
//
// Mutation: read Go string literals, stop blanking any literal kind, let the
// pattern take a leading zero, or have mayCite pass over a file that cites, and
// a case goes red.
func TestACitationIsFoundOnlyWhereAReaderReadsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		file string
		src  string
		want int
	}{
		{"a Go comment", "x.go", "package x\n// as D113 says\nvar a = 1 /* D9281 */\n", 2},
		{"no space around it", "x.go", "package x\n//(D113)\n", 1},
		{"a Go string", "x.go", "package x\nvar a, b = \"D123\", `D456`\n", 0},
		{"a channel id", "x.go", "package x\n// the channel D0123\n", 0},
		{"a word holding one", "x.go", "package x\n// BD123 and D123x\n", 0},
		{"script comments", "x.ts", "// D134\nconst a = 1; /* D135 */\n", 2},
		{"script code", "x.ts", "const a = D134;\n", 1},
		{"script strings", "x.ts", "const a = \"D134\" + 'D135' + `D136 ${x}`;\n", 0},
		{"a script regex", "x.ts", "const r = /D134/.test(x); // D135\n", 1},
		{"a division", "x.ts", "const r = a / b; // D135\nconst s = c / d;\n", 1},
		{"an escaped quote", "x.ts", "const a = \"\\\"D134\"; // D135\n", 1},
		{"markdown", "x.md", "Decided in D153.\n\n`D154` too\n", 2},
	} {
		if got := finder(c.file)([]byte(c.src)); len(got) != c.want {
			t.Errorf("%s: found %q, want %d", c.name, got, c.want)
		}
	}
}
