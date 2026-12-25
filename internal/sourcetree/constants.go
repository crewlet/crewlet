package sourcetree

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// StringConstants evaluates every top-level string constant the non-test files
// of one package's directory declare, by name.
//
// It folds concatenation and constant references itself rather than reaching
// for go/types, because a grammar defines its leaves from its prefixes
// (NotificationsInbound = NotificationsPrefix + "inbound") and reading only
// the literals would yield the fragment "inbound" instead of the whole.
func StringConstants(t testing.TB, dir string) map[string]string {
	t.Helper()

	// The directory is read and parsed file by file rather than through
	// go/parser's ParseDir: that helper cannot see build tags, so it
	// groups files into packages by name alone, and it is deprecated for
	// exactly that reason. Nothing here needs the grouping — every
	// non-test file of this ONE directory counts, and one that stopped being
	// parsed would silently shrink what a gate searches for, which is the
	// failure that reads as a pass.
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading the package at %s: %v", dir, err)
	}
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", filepath.Join(dir, name), err)
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		t.Fatalf("no non-test Go files under %s: it declares no constant to read", dir)
	}

	type binding struct {
		name string
		expr ast.Expr
	}
	var bindings []binding
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						bindings = append(bindings, binding{name.Name, vs.Values[i]})
					}
				}
			}
		}
	}

	env := map[string]string{}
	// Each round resolves at least one more binding or none at all, so the
	// number of bindings bounds the rounds.
	for range bindings {
		progress := false
		for _, b := range bindings {
			if _, done := env[b.name]; done {
				continue
			}
			if v, ok := evalString(b.expr, env); ok {
				env[b.name] = v
				progress = true
			}
		}
		if !progress {
			break
		}
	}
	return env
}

func evalString(e ast.Expr, env map[string]string) (string, bool) {
	switch n := e.(type) {
	case *ast.BasicLit:
		if n.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(n.Value)
		return v, err == nil
	case *ast.Ident:
		v, ok := env[n.Name]
		return v, ok
	case *ast.ParenExpr:
		return evalString(n.X, env)
	case *ast.BinaryExpr:
		if n.Op != token.ADD {
			return "", false
		}
		l, ok := evalString(n.X, env)
		if !ok {
			return "", false
		}
		r, ok := evalString(n.Y, env)
		if !ok {
			return "", false
		}
		return l + r, true
	}
	return "", false
}
