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

// listFile is where the list is written, and listName what it is called.
const (
	listFile = "internal/api/httpjson/packages.go"
	listName = "goPackages"
)

// THE PACKAGE PREFIXES ARE THE MODULE'S PACKAGES, every one and nothing else.
// So every package clause in the tree is read, and the list and the tree are
// compared both ways. Mutation: drop a name from the list, or add one no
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
	listed := map[string]bool{}
	for _, entry := range prefixes(t, filepath.Join(root, filepath.FromSlash(listFile))) {
		listed[entry.name] = true
	}
	for name := range found {
		if !listed[name] {
			t.Errorf("package %s is missing from %s (%s); add it", name, listName, listFile)
		}
	}
	for name := range listed {
		if !found[name] {
			t.Errorf("%s (%s) names %s, which no package in the tree is; remove it", listName, listFile, name)
		}
	}
}

// THE LIST IS IN BYTE ORDER, ONE NAME A LINE, so two branches that each add a
// package change different lines of it. Mutation: swap two entries, or put two
// on one line.
func TestThePackagePrefixesStandInOrderOneALine(t *testing.T) {
	t.Parallel()
	entries := prefixes(t, filepath.Join(sourcetree.Root(t), filepath.FromSlash(listFile)))
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.name
		if i > 0 && entry.line == entries[i-1].line {
			t.Errorf("%s:%d: %q stands on the line of %q: give each name of %s a line of its own",
				listFile, entry.line, entry.name, entries[i-1].name, listName)
		}
	}
	for _, wrong := range sourcetree.Misplaced(names) {
		t.Errorf("%s (%s): %s", listName, listFile, wrong)
	}
}

// prefix is one name of the list, and the line it stands on.
type prefix struct {
	name string
	line int
}

// prefixes is the list's names as its source has them, in its order.
func prefixes(t *testing.T, path string) []prefix {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var names []prefix
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || len(spec.Names) != 1 || spec.Names[0].Name != listName {
			return true
		}
		if len(spec.Values) != 1 {
			t.Fatalf("%s is not one list of names, which is all this gate can read", listName)
		}
		list, ok := spec.Values[0].(*ast.CompositeLit)
		if !ok {
			t.Fatalf("%s is not a literal list of names, which is all this gate can read", listName)
		}
		for _, entry := range list.Elts {
			text, ok := entry.(*ast.BasicLit)
			if !ok {
				t.Fatalf("%s:%d: %s holds an entry that is not a quoted name, which this gate cannot read",
					listFile, fset.Position(entry.Pos()).Line, listName)
			}
			name, err := strconv.Unquote(text.Value)
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, prefix{name: name, line: fset.Position(text.Pos()).Line})
		}
		return false
	})
	if len(names) == 0 {
		t.Fatalf("%s holds no %s entries, so there is nothing to compare", listFile, listName)
	}
	return names
}
