package prefixgate

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// tableFile is where the table is written, and tableName what it is called.
const (
	tableFile = "internal/api/httpjson/packages.go"
	tableName = "goPackages"
)

// THE PACKAGE PREFIXES ARE THE MODULE'S PACKAGES, every one and nothing else.
// So every package clause in the tree is read, and the table and the tree are
// compared both ways. Mutation: drop a name from the table, or add one no
// package has.
func TestThePackagePrefixesAreTheModulesPackages(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	found := map[string]bool{}
	err := sourcetree.Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "testdata", "node_modules", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.PackageClauseOnly)
		if err != nil {
			return err
		}
		if name := file.Name.Name; name != "main" {
			found[name] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatal("the walk read no package clause, so it compared nothing")
	}
	table := prefixes(t, filepath.Join(root, filepath.FromSlash(tableFile)))
	for name := range found {
		if !table[name] {
			t.Errorf("package %s is missing from %s (%s); add it", name, tableName, tableFile)
		}
	}
	for name := range table {
		if !found[name] {
			t.Errorf("%s (%s) names %s, which no package in the tree is; remove it", tableName, tableFile, name)
		}
	}
}

// prefixes is the names the table's map literal holds, read from its source.
func prefixes(t *testing.T, path string) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || len(spec.Names) != 1 || spec.Names[0].Name != tableName {
			return true
		}
		ast.Inspect(spec, func(n ast.Node) bool {
			entry, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			key, isText := entry.Key.(*ast.BasicLit)
			value, isName := entry.Value.(*ast.Ident)
			if !isText || !isName || value.Name != "true" {
				t.Fatalf("%s holds an entry that is not `\"name\": true`, which this gate cannot read", tableName)
			}
			name, err := strconv.Unquote(key.Value)
			if err != nil {
				t.Fatal(err)
			}
			names[name] = true
			return true
		})
		return false
	})
	if len(names) == 0 {
		t.Fatalf("%s holds no %s entries, so there is nothing to compare", tableFile, tableName)
	}
	return names
}
