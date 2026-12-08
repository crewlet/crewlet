package cachetest_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// Only test files import cachetest: a non-test import would put a suite's
// reach into a running cache within a shipped binary's call.
//
// Mutation: import cachetest from a non-test file (gitlettest's gitletnode.go),
// and this names it.
func TestOnlyTestsImportCachetest(t *testing.T) {
	t.Parallel()
	const pkg = "github.com/crewlet/crewlet/internal/gitlet/cache/cachetest"
	root := sourcetree.Root(t)
	files, tests := 0, 0
	err := sourcetree.Walk(root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && d.Name() == "testdata":
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, ".go"):
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		files++
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p != pkg {
				continue
			}
			if strings.HasSuffix(path, "_test.go") {
				tests++
				continue
			}
			rel, _ := filepath.Rel(root, path)
			t.Errorf("%s imports cachetest from a non-test file: move the call into a _test.go file", rel)
		}
		return nil
	})
	switch {
	case err != nil:
		t.Fatal(err)
	case files == 0:
		t.Fatal("read no Go file, so this gate would pass on nothing")
	case tests == 0:
		t.Error("no test file imports cachetest: drop the package rather than keep a seam nothing drives")
	}
}
