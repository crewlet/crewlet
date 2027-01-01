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

// EVERY REMOVED-THING SWEEP RUNS ON APPLY: followCompany, the apply that
// publishes a company, calls clearRemoved, which names each *Engine method
// named clearRemoved* and none the engine does not declare. A sweep's own test
// calls it directly, so a sweep the apply never runs stays green there while
// what it promises to delete stays for good.
//
// Mutation: drop a sweep from clearRemoved's list, declare one it never names,
// or drop followCompany's call of clearRemoved, and this names it.
func TestEveryRemovedThingSweepRunsOnApply(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	declared, called := map[string]bool{}, map[string]bool{}
	followed, listed := false, false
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
			switch fn.Name.Name {
			case "followCompany":
				followed = true
				sweepsNamed(fn, called)
			case "clearRemoved":
				listed = true
				sweepsNamed(fn, called)
			}
		}
	}
	if !followed || !listed || len(declared) == 0 {
		t.Fatalf("found followCompany %v, clearRemoved %v and %d clearRemoved* methods: the apply this guards "+
			"moved", followed, listed, len(declared))
	}
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		if !called[name] {
			t.Errorf("neither followCompany nor clearRemoved names (*Engine).%s: what it sweeps stays after the "+
				"apply that removes it", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(called)) {
		if !declared[name] {
			t.Errorf("the apply names %s, which is no *Engine method", name)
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

// sweepsNamed adds to called each clearRemoved* of its own receiver that fn's
// body calls or hands on.
func sweepsNamed(fn *ast.FuncDecl, called map[string]bool) {
	receiver := engineReceiver(fn)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || !strings.HasPrefix(sel.Sel.Name, "clearRemoved") {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == receiver {
			called[sel.Sel.Name] = true
		}
		return true
	})
}
