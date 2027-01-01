package statelog

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// WHOEVER IS TOLD TO MOVE A DATABASE AWAY IS TOLD OF ITS `-wal`, in every alarm and every
// stop: one left behind belongs to the old file and corrupts the new one.
// The same sentence says what the move gives up, and where evicting the node does as well,
// what only that keeps.
//
// And that the node asks afterwards what the log lacks of those rows, or the question reads as a new fault. One that is kept while
// another is put back in its place ([keptAside]) gives nothing up.
//
// Mutations: say it in words of its own anywhere; offer the two as equal; leave out what is
// given up; leave out the question.
func TestEveryTextThatMovesADatabaseNamesItsWAL(t *testing.T) {
	t.Parallel()
	texts := map[string]string{"the undecided stops": keepPeers}
	if !strings.Contains(KeepsNoRows, MoveAside+" and keep both") {
		t.Errorf("the way over a backup gives the present database up: %q", KeepsNoRows)
	}
	for cause, said := range stopWords {
		texts["the stop "+string(cause)] = said[0] + " " + said[1]
	}
	for _, r := range table {
		texts["the alarm "+string(r.kind)] = r.remedy
	}
	for _, first := range []uint64{1, 5} {
		texts[fmt.Sprintf("the question about records left out, on a log from %d on", first)] = ReanchorInputs{FirstSeq: first}.orKeep("a backup")
	}
	named := 0
	kept := keptAside("that one", onlyMoved)
	for where, text := range texts {
		text = strings.ReplaceAll(text, kept, "")
		if strings.Contains(text, MoveAside) && !strings.Contains(text, AsksOnce) {
			t.Errorf("%s moves the database and not that the node then asks: %q", where, text)
		}
		named += strings.Count(text, MoveAside)
		if rest := strings.ReplaceAll(text, MoveAside, ""); strings.Contains(rest, "replicated database aside") {
			t.Errorf("%s moves the database and not its -wal: %q", where, text)
		}
		for sentence := range strings.SplitSeq(text, ". ") {
			if strings.Contains(sentence, MoveAside) && !strings.Contains(sentence, "give up") &&
				!strings.Contains(sentence, "gives") {
				t.Errorf("%s moves the database and not what that gives up: %q", where, sentence)
			}
		}
		if strings.Contains(strings.ReplaceAll(text, EvictOrMoveAside, ""), "readmit it") {
			t.Errorf("%s offers an eviction or a move without what the move gives up: %q", where, text)
		}
	}
	if named < 3 {
		t.Errorf("%d texts move a database aside, want log_truncated's two and the undecided stops'", named)
	}
}

// WHERE A DATABASE IS PUT BACK, ONE FUNCTION SAYS HOW, and that the present one is kept: it may be the only one that holds a record.
// The three others say "put it back" and to keep the present one, with no room for the whole of it: putBackKept ends a sentence
// about what is left once nobody can readmit a node, takenBack is the second way beside going on, and withReadElsewhere is about
// ANOTHER node, which says how once it is asked. AND NO ANSWER SAYS THAT ANYTHING LOSES NOTHING: a node's rows of every log are one
// database, and an answer speaks of one log.
//
// Mutations: say it in an answer's own words; say that it loses nothing, or that another's snapshot does; say "put it back" alone.
func TestOneFunctionSaysWhatPuttingADatabaseBackLoses(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("list the package directory: %v", err)
	}
	putsBack := regexp.MustCompile(`back and start it again|(one|database) back\b|put it back\b`) // no \b before: literals are joined as they stand
	var says []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), entry.Name(), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", entry.Name(), err)
		}
		for _, decl := range file.Decls {
			literals := strings.ReplaceAll(literalsOf(t, decl), "put it back in `secrets.keys`", "") // a key, not a database
			if strings.Contains(literals, "loses nothing") {
				t.Errorf("%s says that something loses nothing, which no answer about one log can know", entry.Name())
			}
			if strings.Contains(literals, "put it back") && !strings.Contains(literals, "keep the present one") {
				t.Errorf("%s says to put a database back, and not to keep the present one", entry.Name())
			}
			if putsBack.MatchString(literals) {
				says = append(says, declared(decl))
			}
		}
	}
	slices.Sort(says)
	if want := []string{"keptAside", "putBackKept", "takenBack", "withReadElsewhere"}; !slices.Equal(says, want) {
		t.Errorf("%q say to put a database back, want %q alone", says, want)
	}
}

// declared is the name of the function that decl is, or of its first constant, variable or type.
func declared(decl ast.Decl) string {
	switch decl := decl.(type) {
	case *ast.FuncDecl:
		return decl.Name.Name
	case *ast.GenDecl:
		for _, spec := range decl.Specs {
			switch spec := spec.(type) {
			case *ast.ValueSpec:
				return spec.Names[0].Name
			case *ast.TypeSpec:
				return spec.Name.Name
			}
		}
	}
	return "a declaration with no name"
}

// literalsOf is every string literal in decl, one after the other, as a sentence split over lines reads.
func literalsOf(t *testing.T, decl ast.Decl) string {
	t.Helper()
	var said strings.Builder
	ast.Inspect(decl, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("unquote %s: %v", lit.Value, err)
			}
			said.WriteString(text)
		}
		return true
	})
	return said.String()
}
