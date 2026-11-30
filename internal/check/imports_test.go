package check_test

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A CHECK READS AND NEVER WRITES: the package imports nothing that could
// write (a store, a state log, the coordination store, the API, a queue, an
// integration's client), and the one request it builds is a GET.
func TestACheckImportsNoWritePath(t *testing.T) {
	t.Parallel()
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	allowed := []string{"internal/config", "internal/httpx", "internal/outside", "internal/redact", "internal/words"}
	for _, imp := range pkg.Imports {
		if !strings.HasPrefix(imp, "github.com/crewlet/crewlet/") {
			continue
		}
		if !slices.ContainsFunc(allowed, func(a string) bool { return strings.HasSuffix(imp, a) }) {
			t.Errorf("internal/check imports %s: a check reads through the reader its caller hands it, "+
				"and imports no package that could write", imp)
		}
	}

	fset := token.NewFileSet()
	for _, name := range pkg.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkgName, ok := sel.X.(*ast.Ident); !ok || pkgName.Name != "http" {
				return true
			}
			switch sel.Sel.Name {
			case "NewRequest", "NewRequestWithContext":
				method := call.Args[0]
				if sel.Sel.Name == "NewRequestWithContext" {
					method = call.Args[1]
				}
				if m, ok := method.(*ast.SelectorExpr); !ok || m.Sel.Name != "MethodGet" {
					t.Errorf("%s builds a request that is not a GET", fset.Position(call.Pos()))
				}
			case "Post", "PostForm", "Head", "Get":
				t.Errorf("%s calls http.%s, which bypasses the guarded client", fset.Position(call.Pos()),
					sel.Sel.Name)
			}
			return true
		})
	}
}
