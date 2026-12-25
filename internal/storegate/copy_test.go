package storegate

import (
	"go/ast"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// copyStatement is the one statement that copies a database file.
var copyStatement = regexp.MustCompile(`(?is)\bVACUUM\b.*\bINTO\s+(?:['"?:$@%` + unresolved + `]|$)`)

// copySteps are the functions of a copy that end no start: only the step before may call one.
var copySteps = []string{"copyVerified", "vacuumInto"}

// ONE FUNCTION COPIES A DATABASE, [store.DB.Backup], which ends the start a node's file was
// copied in: a copy made any other way would pass for the file itself, and what a node
// brought up from it does would vanish in usage days the fleet has more of already.
func TestOneFunctionCopiesADatabase(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]bool{
		`"VACUUM INTO " + quote(path)`:             true,
		`fmt.Sprintf("vacuum main into %q", path)`: true,
		`"VACUUM INTO 'copy.db'"`:                  true,
		`"VACUUM"`:                                 false,
		`"its VACUUM INTO mishandles the path"`:    false,
	} {
		text, ok := composedString(mustParse(t, src), map[string]string{})
		if got := ok && copyStatement.MatchString(text); got != want {
			t.Errorf("control: %s is taken for a copy: %v, want %v (rendered %q)", src, got, want, text)
		}
	}
	var by []string
	for _, f := range moduleTree(t) {
		if strings.HasPrefix(f.rel, "internal/store/storetest/") {
			continue // holds a copy back by its statement, and makes none
		}
		for _, decl := range f.file.Decls {
			in := f.rel
			if fn, ok := decl.(*ast.FuncDecl); ok {
				in += " " + fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && slices.Contains(copySteps, sel.Sel.Name) {
					by = append(by, in+" calls "+sel.Sel.Name)
				}
				text, ok := composedString(n, f.consts)
				if !ok {
					return true
				}
				if copyStatement.MatchString(text) {
					by = append(by, in+" makes a copy")
				}
				_, isLit := n.(*ast.BasicLit)
				return isLit
			})
		}
	}
	slices.Sort(by)
	const in = "internal/store/backup.go "
	want := []string{in + "Backup calls copyVerified", in + "copyVerified calls vacuumInto", in + "vacuumInto makes a copy"}
	if !slices.Equal(by, want) {
		t.Errorf("a database is copied by %q, want %q: copy it with store.DB.Backup", by, want)
	}
}
