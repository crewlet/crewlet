package config_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// ONLY A TEST HAS THIS VERSION OF CREWLET RUN EMAIL. What says that it can is one variable:
// one function sets it, which first of all refuses a process that is no test's, and nothing
// but a test, or a package only tests import, calls that function. So no setting, flag or
// line of shipping code turns email on before this version can run it.
//
// Mutation: drop the refusal from RunEmailInTests, set the variable somewhere else, or
// call the function from the engine.
func TestOnlyATestRunsEmail(t *testing.T) {
	t.Parallel()
	const setter, variable = "RunEmailInTests", "emailRuns"
	root := sourcetree.Root(t)
	fset := token.NewFileSet()
	guarded, named := false, 0
	err := sourcetree.Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		inConfig := strings.HasPrefix(rel, "internal/config/")
		// A file that spells neither name holds nothing this looks for.
		if !strings.Contains(string(src), setter) && (!inConfig || !strings.Contains(string(src), variable)) {
			return nil
		}
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		var inside *ast.FuncDecl
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && inConfig && fn.Name.Name == setter {
				inside, guarded = fn, refusesFirst(fn)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				if n.Name == setter && (inside == nil || n != inside.Name) {
					named++
					if !strings.HasSuffix(rel, "_test.go") && !strings.HasSuffix(filepath.Dir(rel), "test") {
						t.Errorf("%s names %s, which only a test may", fset.Position(n.Pos()), setter)
					}
				}
			case *ast.SelectorExpr:
				if x, ok := n.X.(*ast.Ident); ok && inConfig && x.Name == variable && n.Sel.Name != "Load" &&
					(inside == nil || n.Pos() < inside.Pos() || n.End() > inside.End()) {
					t.Errorf("%s calls %s.%s outside %s, which alone sets it", fset.Position(n.Pos()), variable,
						n.Sel.Name, setter)
				}
			case *ast.UnaryExpr:
				if x, ok := n.X.(*ast.Ident); ok && inConfig && n.Op == token.AND && x.Name == variable {
					t.Errorf("%s hands %s on, so another can set it", fset.Position(n.Pos()), variable)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !guarded {
		t.Errorf("%s does not begin by refusing a process that is no test's (testbinary.Running)", setter)
	}
	if named == 0 {
		t.Errorf("no test calls %s, so nothing that runs with email on is tested", setter)
	}
}

// refusesFirst reports whether fn begins with `if !testbinary.Running() { panic(…) }`.
func refusesFirst(fn *ast.FuncDecl) bool {
	if fn.Body == nil || len(fn.Body.List) == 0 {
		return false
	}
	check, ok := fn.Body.List[0].(*ast.IfStmt)
	if !ok || check.Init != nil || len(check.Body.List) != 1 {
		return false
	}
	not, ok := check.Cond.(*ast.UnaryExpr)
	if !ok || not.Op != token.NOT || !calls(not.X, "testbinary", "Running") {
		return false
	}
	stop, ok := check.Body.List[0].(*ast.ExprStmt)
	return ok && calls(stop.X, "", "panic")
}

// calls reports whether e is a call of pkg.name, or of name itself where pkg is empty.
func calls(e ast.Expr, pkg, name string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	if id, ok := call.Fun.(*ast.Ident); ok {
		return pkg == "" && id.Name == name
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == pkg
}
