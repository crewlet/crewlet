package store_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// THE DRIVER IS REACHED ONE WAY, tests included: internal/store alone links it,
// and there one function opens it by name. A second way hands it strings it may
// read off a moved stack, and asks no connection which file it is on
// (driverfile.go).
//
// Mutations, each red: import tursogo in another package; call sql.Open in
// another function of this one.
func TestTheDriverIsReachedOneWay(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	var opens []string
	files := 0
	for _, dir := range []string{"cmd", "internal"} {
		err := sourcetree.Walk(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(p, ".go") {
				return nil
			}
			files++
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			// Parsing the whole tree took ten seconds; few files say either.
			if !bytes.Contains(src, []byte("tursogo")) && !bytes.Contains(src, []byte("sql.Open")) {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), p, src, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			at := filepath.ToSlash(filepath.Dir(rel))
			for _, imported := range file.Imports {
				if imported.Path.Value == `"turso.tech/database/tursogo"` && at != "internal/store" {
					t.Errorf("%s links the driver: open the file through internal/store (OpenForeign, "+
						"CreateForeign), or its path may be read off a moved stack", rel)
				}
			}
			opens = append(opens, sqlOpens(file, rel)...)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	if want := []string{"internal/store/driverfile.go registeredDriver"}; !slices.Equal(opens, want) {
		t.Errorf("sql.Open is called in %v, want %v alone: the driver is taken from registeredDriver", opens, want)
	}
	if files == 0 {
		t.Error("read no Go file: this gate was certifying nothing")
	}
}

// sqlOpens is every function of file that calls sql.Open, as its file and name.
func sqlOpens(file *ast.File, rel string) (in []string) {
	for _, decl := range file.Decls {
		name := "at package level"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			name = fn.Name.Name
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Open" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "sql" {
				in = append(in, filepath.ToSlash(rel)+" "+name)
			}
			return true
		})
	}
	return in
}
