package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// EVERY HOLD ON A SEAT'S INBOX IS TAKEN THROUGH takeInboxHold. A hold is the one
// moment a node learns its seat stops taking mail (a pause, a park, the
// company's hold, the cap), so what a hold means beyond the queue's pause is
// decided there once; a hold taken around it would mean nothing more for its
// kind, and no test of that kind's own would notice. Held from the source,
// over every file of the package but its tests.
//
// Mutation: call PauseTopic directly from takePauseHoldLocked again, and this
// goes red.
func TestEveryInboxHoldIsTakenThroughTakeInboxHold(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	takers := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "PauseTopic" {
					return true
				}
				if fn.Name.Name != "takeInboxHold" {
					t.Errorf("%s: %s holds an inbox with PauseTopic itself: take it through takeInboxHold",
						fset.Position(call.Pos()), fn.Name.Name)
					return true
				}
				takers++
				return true
			})
		}
	}
	if takers != 1 {
		t.Errorf("takeInboxHold calls PauseTopic %d times, want once: the gate reads a seam that is not there",
			takers)
	}
}
