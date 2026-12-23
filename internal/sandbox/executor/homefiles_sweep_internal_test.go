package executor

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// sandboxPackage is the import path of the box contract.
const sandboxPackage = "github.com/crewlet/crewlet/internal/sandbox"

// NO RUNNER REACHES A HOME FILE AROUND ITS LINKS. Every way into this package
// that is handed a box (an exported function or method with a parameter of
// type sandbox.Sandbox, a launch, a clear, a collection, a count, a take)
// takes [homeFiles] of it as its first statement, so every read, write and
// stream of a home file below it follows the links the person keeps
// ([sandbox.HomeFiles]); and nothing below reaches the box a wrapper wraps
// (its Sandbox field, or sandbox.Inner outside a trait's type assertion) nor
// makes a wrapper of its own. The walk must find the launch, the clear and
// the collection, or it read nothing.
//
// Mutation: drop Collect's first statement, or read Kimi's settings through
// the wrapper's Sandbox field, and it is reported.
func TestEveryRunnerEntryReachesItsBoxThroughHomeFiles(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	entered := map[string]bool{}
	err := sourcetree.TypeCheck{Fset: fset, Patterns: []string{"./internal/sandbox/executor"}}.Run(
		sourcetree.Root(t), func(u *sourcetree.Unit) error {
			for _, f := range u.Files {
				for _, decl := range f.Decls {
					if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
						if box := boxParam(u.Info, fn); box != "" {
							if !wrapsFirst(fn, box) {
								t.Errorf("%s: %s is handed a box and does not take homeFiles of it first "+
									"(%s = homeFiles(%s)), so a home file below it is reached around its links",
									fset.Position(fn.Pos()), fn.Name.Name, box, box)
							}
							entered[fn.Name.Name] = true
						}
					}
				}
				ast.Inspect(f, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.SelectorExpr:
						if n.Sel.Name == "Sandbox" && isHomeFiles(u.Info.Types[n.X].Type) {
							t.Errorf("%s: the box a HomeFiles wraps is reached around it", fset.Position(n.Pos()))
						}
					case *ast.CallExpr:
						name := sandboxCall(u.Info, n)
						if (name == "NewHomeFiles" || name == "ThroughHomeFiles") &&
							enclosing(f, n.Pos()) != "homeFiles" {
							t.Errorf("%s: a HomeFiles made outside homeFiles", fset.Position(n.Pos()))
						}
						if name == "Inner" && !assertedOf(f, n) {
							t.Errorf("%s: sandbox.Inner reaches the box a HomeFiles wraps for more than a "+
								"trait's type assertion", fset.Position(n.Pos()))
						}
					}
					return true
				})
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Start", "ClearArtifacts", "Collect", "WriteConfig", "TakeSession", "Read"} {
		if !entered[want] {
			t.Errorf("the walk found no %s handed a box, want every entry read", want)
		}
	}
}

// namesOnly is the entries handed a box that reach none of its files: each
// names paths from the box's home alone.
var namesOnly = []string{"PathsFor"}

// boxParam is the name of fn's parameter of type sandbox.Sandbox where fn is
// exported and reaches the box's files, "" where it has none or names it _.
func boxParam(info *types.Info, fn *ast.FuncDecl) string {
	if !fn.Name.IsExported() || fn.Recv == nil && slices.Contains(namesOnly, fn.Name.Name) {
		return ""
	}
	for _, field := range fn.Type.Params.List {
		named, ok := types.Unalias(info.Types[field.Type].Type).(*types.Named)
		if !ok || named.Obj().Name() != "Sandbox" || named.Obj().Pkg() == nil ||
			named.Obj().Pkg().Path() != sandboxPackage {
			continue
		}
		for _, name := range field.Names {
			if name.Name != "_" {
				return name.Name
			}
		}
	}
	return ""
}

// wrapsFirst reports whether fn's first statement is box = homeFiles(box).
func wrapsFirst(fn *ast.FuncDecl, box string) bool {
	if len(fn.Body.List) == 0 {
		return false
	}
	assign, ok := fn.Body.List[0].(*ast.AssignStmt)
	if !ok || assign.Tok != token.ASSIGN || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
		return false
	}
	lhs, ok := assign.Lhs[0].(*ast.Ident)
	call, isCall := assign.Rhs[0].(*ast.CallExpr)
	if !ok || !isCall || lhs.Name != box || len(call.Args) != 1 {
		return false
	}
	fun, ok := call.Fun.(*ast.Ident)
	arg, isIdent := call.Args[0].(*ast.Ident)
	return ok && isIdent && fun.Name == "homeFiles" && arg.Name == box
}

// isHomeFiles reports whether typ is *sandbox.HomeFiles.
func isHomeFiles(typ types.Type) bool {
	ptr, ok := types.Unalias(typ).(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	return ok && named.Obj().Name() == "HomeFiles" && named.Obj().Pkg() != nil &&
		named.Obj().Pkg().Path() == sandboxPackage
}

// sandboxCall is the name of the box contract's function call calls, "" for
// any other call.
func sandboxCall(info *types.Info, call *ast.CallExpr) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	obj, ok := info.Uses[sel.Sel].(*types.Func)
	if !ok || obj.Pkg() == nil || obj.Pkg().Path() != sandboxPackage {
		return ""
	}
	return obj.Name()
}

// enclosing is the name of the function declared in f around pos.
func enclosing(f *ast.File, pos token.Pos) string {
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Pos() <= pos && pos < fn.End() {
			return fn.Name.Name
		}
	}
	return ""
}

// assertedOf reports whether call is the operand of a type assertion in f.
func assertedOf(f *ast.File, call *ast.CallExpr) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if a, ok := n.(*ast.TypeAssertExpr); ok && ast.Unparen(a.X) == call {
			found = true
		}
		return !found
	})
	return found
}
