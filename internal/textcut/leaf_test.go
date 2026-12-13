package textcut_test

import (
	"go/build"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// THIS PACKAGE IMPORTS ONLY THE STANDARD LIBRARY, and the prior-work ledger
// relies on it: the ledger admits it as a leaf (internal/agent/ledger's
// TestTheLedgerImportsNothingButALeaf), because the turn loop, the runner and
// the parked state all hold ledger values and drag in whatever it imports. An
// engine package added here still compiles, so only this notices.
//
// Mutation: add a blank import of github.com/google/uuid to textcut.go and this
// fails naming it.
func TestTextcutImportsOnlyTheStandardLibrary(t *testing.T) {
	t.Parallel()
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatalf("listing the package's files: %v", err)
	}
	fset := token.NewFileSet()
	checked := 0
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
			checked++
			// The first element of every module path holds a dot (it is a
			// domain) and no standard-library path's does.
			if first, _, _ := strings.Cut(path, "/"); strings.Contains(first, ".") {
				t.Errorf("%s imports %q, which is not the standard library", name, path)
			}
		}
	}
	// THE CONTROL: a walk that read no import protects nothing.
	if len(pkg.GoFiles) == 0 || checked < 3 {
		t.Fatalf("read %d files and %d imports; the walk is not reading the package",
			len(pkg.GoFiles), checked)
	}
}
