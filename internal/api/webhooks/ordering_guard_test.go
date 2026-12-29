package webhooks

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// The ordering this package rests on — verify BEFORE anything is persisted,
// broadcast or republished — is held by the type system: accept takes a
// [verified], and only a guard mints one. That is a compile error rather than
// a convention, which is the whole point.
//
// What the compiler CANNOT hold is a new handler minting its own verified{}
// out of nothing to get past the signature, or taking a proof and changing what
// it proves: it would build, and pass every behavioural test that did not think
// to send a forgery at that particular route. So both are asserted against the
// source, the way this repository asserts every other rule no runtime
// observation can carry.

// mintSites are the functions allowed to construct a verified, and the one
// that puts it to its delivery.
//
// ONE EACH: prove is the gate for every connection, each of whose module's file
// says which of three checks its deliveries pass, and accept is what it guards.
var mintSites = map[string]string{"verified": "prove", "filed": "accept"}

func TestOnlyTheGuardsMintAVerifiedDelivery(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	parsed := parseEveryGoFile(t, fset, ".")

	mints := map[string]int{}
	for _, file := range parsed {
		for _, decl := range file.Decls {
			fn, isFunc := decl.(*ast.FuncDecl)
			if !isFunc || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				lit, isLit := n.(*ast.CompositeLit)
				if !isLit {
					return true
				}
				ident, isIdent := lit.Type.(*ast.Ident)
				if !isIdent || mintSites[ident.Name] == "" {
					return true
				}
				// A REFUSAL RETURNS AN EMPTY ONE beside its false, which proves
				// nothing: only a filled one is a mint, and outside the gate
				// neither may be written.
				if len(lit.Elts) > 0 {
					mints[ident.Name]++
				}
				if fn.Name.Name != mintSites[ident.Name] {
					t.Errorf("%s: %s mints a %s{} outside the guards, "+
						"which lets a delivery reach the queue and the event "+
						"store without a credential being checked",
						fset.Position(lit.Pos()), fn.Name.Name, ident.Name)
				}
				return true
			})
		}
	}

	// The control. Without it this test passes for a package that renamed
	// the type, deleted the gate, or never had one — the false-green every
	// source-level assertion is one refactor away from.
	for name, site := range mintSites {
		if mints[name] != 1 {
			t.Errorf("%s mints %d filled %s{}, want one: with none this guard is "+
				"watching a gate that no longer exists", site, mints[name], name)
		}
	}
}

// WHAT A PROOF NAMES IS NEVER REWRITTEN, by whoever holds it: a delivery proven
// for one connection would be filed under another.
func TestNothingRewritesWhatADeliveryWasProvenFor(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	names := map[string]bool{}
	for _, file := range parseEveryGoFile(t, fset, ".") {
		ast.Inspect(file, func(n ast.Node) bool {
			if spec, isType := n.(*ast.TypeSpec); isType && spec.Name.Name == "verified" {
				for _, field := range spec.Type.(*ast.StructType).Fields.List {
					for _, name := range field.Names {
						names[name.Name] = true
					}
				}
			}
			return true
		})
	}
	if len(names) == 0 {
		t.Fatal("a verified names nothing, so this guard is asserting about nothing")
	}
	for _, file := range parseEveryGoFile(t, fset, ".") {
		ast.Inspect(file, func(n ast.Node) bool {
			assign, isAssign := n.(*ast.AssignStmt)
			if !isAssign {
				return true
			}
			for _, to := range assign.Lhs {
				if sel, isSel := to.(*ast.SelectorExpr); isSel && names[sel.Sel.Name] {
					t.Errorf("%s: %s is assigned, and what a delivery was proven for is only read",
						fset.Position(to.Pos()), sel.Sel.Name)
				}
			}
			return true
		})
	}
}

func TestAcceptCannotBeReachedWithoutOne(t *testing.T) {
	t.Parallel()
	// The other half: the gate is worth nothing if the thing it guards
	// stops requiring it. accept's signature IS the requirement.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "webhooks.go", nil, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for _, decl := range file.Decls {
		fn, isFunc := decl.(*ast.FuncDecl)
		if !isFunc || fn.Name.Name != "accept" || fn.Recv == nil {
			continue
		}
		for _, param := range fn.Type.Params.List {
			if ident, isIdent := param.Type.(*ast.Ident); isIdent && ident.Name == "verified" {
				return
			}
		}
		t.Fatal("Receiver.accept no longer takes a verified, so a handler can " +
			"publish and persist a delivery it never authenticated")
	}
	t.Fatal("Receiver.accept not found — this guard is asserting about nothing")
}

// parseEveryGoFile parses every .go file in dir but the tests, which no
// delivery goes through.
//
// Not parser.ParseDir, which Go 1.25 deprecated because it associates files
// with packages without consulting build tags. A guard wants EVERY file
// regardless of tags — a rule that stopped applying to the //go:build unix
// half of a package would be a rule that quietly stopped applying — so the
// walk is explicit rather than inherited from a helper whose behaviour here
// was a happy accident.
func parseEveryGoFile(t *testing.T, fset *token.FileSet, dir string) []*ast.File {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatalf("listing %s: %v", dir, err)
	}
	files := make([]*ast.File, 0, len(paths))
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", path, err)
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		t.Fatalf("no Go files under %s — the guard would pass by scanning nothing", dir)
	}
	return files
}
