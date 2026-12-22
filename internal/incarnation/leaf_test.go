package incarnation_test

import (
	"go/build"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// THIS PACKAGE IMPORTS THE STANDARD LIBRARY AND THE UUID PACKAGE ALONE, as its doc
// states: a state log domain, which may not reach config's graph, and the
// prior-work ledger (internal/agent/ledger's TestTheLedgerImportsNothingButALeaf)
// admit it as a leaf, and their importers drag in whatever it imports. An engine
// package added here still compiles, so only this notices.
//
// Mutation: add a blank import of internal/logging to instant.go and this fails
// naming it.
func TestThePackageImportsNothingOfTheEngine(t *testing.T) {
	t.Parallel()
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatalf("listing the package's files: %v", err)
	}
	fset := token.NewFileSet()
	mintsWithUUID := false
	for _, name := range pkg.GoFiles {
		parsed, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		for _, spec := range parsed.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquoting import %s: %v", name, spec.Path.Value, err)
			}
			if path == "github.com/google/uuid" {
				mintsWithUUID = true
				continue
			}
			// The first element of every module path holds a dot (it is a
			// domain) and no standard-library path's does.
			if first, _, _ := strings.Cut(path, "/"); strings.Contains(first, ".") {
				t.Errorf("%s imports %q, which is neither the standard library nor the uuid package", name, path)
			}
		}
	}
	// THE CONTROL: a walk that read no import protects nothing, and an exception
	// nothing uses is stale.
	if !mintsWithUUID {
		t.Fatalf("read %d files and no import of the uuid package; the walk is not reading the package, "+
			"or the exception is stale", len(pkg.GoFiles))
	}
}
