package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// EVERY REMOVED-THING SWEEP RUNS ON APPLY: each *Engine method named
// clearRemoved* is called from followCompany, the apply that publishes a
// company, and followCompany calls no clearRemoved* the engine does not
// declare. A sweep's own test calls it directly, so a sweep the apply never
// runs stays green there while what it promises to delete stays for good.
//
// Mutation: drop a clearRemoved* call from followCompany, or declare one it
// never calls, and this names it.
func TestEveryRemovedThingSweepRunsOnApply(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	declared, called := map[string]bool{}, map[string]bool{}
	followed := false
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || engineReceiver(fn) == "" {
				continue
			}
			if strings.HasPrefix(fn.Name.Name, "clearRemoved") {
				declared[fn.Name.Name] = true
			}
			if fn.Name.Name == "followCompany" && fn.Body != nil {
				followed = true
				sweepsCalled(fn, called)
			}
		}
	}
	if !followed || len(declared) == 0 {
		t.Fatalf("found followCompany %v and %d clearRemoved* methods: the apply this guards moved", followed,
			len(declared))
	}
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		if !called[name] {
			t.Errorf("(*Engine).%s is never called from followCompany: what it sweeps stays after the apply "+
				"that removes it", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(called)) {
		if !declared[name] {
			t.Errorf("followCompany calls %s, which is no *Engine method", name)
		}
	}
}

// engineReceiver is the receiver's name of a method on *Engine, or "".
func engineReceiver(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
		return ""
	}
	star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
	if !ok {
		return ""
	}
	if id, ok := star.X.(*ast.Ident); !ok || id.Name != "Engine" {
		return ""
	}
	return fn.Recv.List[0].Names[0].Name
}

// sweepsCalled adds to called each clearRemoved* fn's body calls on its own
// receiver.
func sweepsCalled(fn *ast.FuncDecl, called map[string]bool) {
	receiver := engineReceiver(fn)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !strings.HasPrefix(sel.Sel.Name, "clearRemoved") {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == receiver {
			called[sel.Sel.Name] = true
		}
		return true
	})
}
