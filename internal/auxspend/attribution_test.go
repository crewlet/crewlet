package auxspend_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// EVERY AUXILIARY CALL STATES WHAT IT IS FOR, IN THE SOURCE.
//
// The seam refuses an attribution with no valid purpose at run time, turning a
// forgotten purpose into a call that never happens, on a path a test may never
// drive. So the source holds the rule: every call of the seam's method hands it
// a PURPOSE constant written at the call (`types.Aux…`),
// through `.For(…)`, `.Reflecting(…)`, or the `Purpose` of a `Use` literal.
//
// One shape passes a purpose through, held one frame further out: a seam that
// FORWARDS the use it was handed (a method named Auxiliary).
func TestEveryAuxiliaryCallStatesItsPurpose(t *testing.T) {
	t.Parallel()
	files := seamFiles(t)
	calls, unstated := auxiliaryCalls(files)
	for _, where := range unstated {
		t.Errorf("%s resolves the auxiliary model without stating a "+
			"purpose constant — write types.Aux… at "+
			"the call, so the spend is filed under the line of code that made it", where)
	}
	if calls < 7 {
		// THE GATE COUNTS WHAT IT READ: a walk that found no calls would
		// pass having checked nothing. Seven is what the tree makes (the
		// reflection passes, the background curators and the provider
		// probe); a change that removes one lowers this with it.
		t.Fatalf("found %d calls of the auxiliary seam, want the seven the tree makes", calls)
	}
}

// NOTHING RESOLVES THE AUXILIARY CHAIN BESIDE THE SEAM.
//
// A completion made on a model resolved straight off the phase registry is
// spend that reaches neither the counter nor the record — the leak the seam
// was built to close, back in the most natural spelling there is. The seam
// itself resolves it, and one probe asks whether ANY seat has an auxiliary
// model without making a call on it; nothing else may. Head and Take are both
// the registry's head (Take also takes an LLM fleet's pick), and Walk the whole
// chain an LLM fleet's call walks.
func TestNothingResolvesTheAuxiliaryChainBesideTheSeam(t *testing.T) {
	t.Parallel()
	allowed := map[string]string{
		"internal/engine/auxiliary.go:Auxiliary":          "the seam",
		"internal/engine/learning.go:anySeatHasAuxiliary": "a probe that makes no call",
	}
	found := map[string]bool{}
	for _, f := range seamFiles(t) {
		for _, fn := range funcs(f.file) {
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				head := ok && (sel.Sel.Name == "Head" || sel.Sel.Name == "Take" || sel.Sel.Name == "Walk")
				if !head || len(call.Args) != 2 || !isSelector(call.Args[1], "phase", "Auxiliary") {
					return true
				}
				site := f.rel + ":" + fn.Name.Name
				if _, ok := allowed[site]; ok {
					found[site] = true
					return true
				}
				t.Errorf("%s: %s resolves the auxiliary chain off the phase registry — a "+
					"completion made on it reaches no counter and no record. Resolve it "+
					"through the auxiliary seam, stating the call's attribution",
					f.fset.Position(call.Pos()), fn.Name.Name)
				return true
			})
		}
	}
	for site, why := range allowed {
		if !found[site] {
			t.Errorf("%s (%s) no longer resolves the auxiliary chain: retire the entry", site, why)
		}
	}
}

// auxiliaryCalls is how many calls of the seam's method files make, and where
// each that states no purpose is, with the function it is in.
func auxiliaryCalls(files []parsed) (int, []string) {
	calls := 0
	var unstated []string
	for _, f := range files {
		for _, fn := range funcs(f.file) {
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Auxiliary" || len(call.Args) != 2 {
					return true
				}
				calls++
				if !statesPurpose(call.Args[1], fn) {
					unstated = append(unstated, f.fset.Position(call.Pos()).String()+": "+fn.Name.Name)
				}
				return true
			})
		}
	}
	return calls, unstated
}

// statesPurpose reports whether a use argument states its purpose at the call.
func statesPurpose(arg ast.Expr, fn *ast.FuncDecl) bool {
	switch a := arg.(type) {
	case *ast.CallExpr:
		sel, ok := a.Fun.(*ast.SelectorExpr)
		if !ok || len(a.Args) != 1 {
			return false
		}
		switch sel.Sel.Name {
		case "For", "Reflecting":
			return isPurpose(a.Args[0])
		}
		return false
	case *ast.CompositeLit:
		for _, elt := range a.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Purpose" {
				return isPurpose(kv.Value)
			}
		}
		return false
	case *ast.Ident:
		// A SEAM FORWARDING the use it was handed, whole: its own callers
		// are the calls this gate reads.
		return fn.Name.Name == "Auxiliary" && isParam(a.Name, fn)
	}
	return false
}

// isPurpose is a purpose constant: types.Aux… that is not a stage.
func isPurpose(e ast.Expr) bool {
	v, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := v.X.(*ast.Ident)
	return ok && pkg.Name == "types" && strings.HasPrefix(v.Sel.Name, "Aux") &&
		!strings.HasPrefix(v.Sel.Name, "AuxStage")
}

func isSelector(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

func isParam(name string, fn *ast.FuncDecl) bool {
	for _, field := range fn.Type.Params.List {
		for _, n := range field.Names {
			if n.Name == name {
				return true
			}
		}
	}
	return false
}

func funcs(f *ast.File) []*ast.FuncDecl {
	var out []*ast.FuncDecl
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			out = append(out, fn)
		}
	}
	return out
}

type parsed struct {
	rel  string
	fset *token.FileSet
	file *ast.File
}

// seamFiles is what both gates read: the module's files that spell a name
// either matcher compares, parsed ONCE per test binary. The source is the
// build's, so neither gate can see it change, and both only read the trees.
func seamFiles(t *testing.T) []parsed {
	t.Helper()
	files, err := parsedSeamFiles()
	if err != nil {
		t.Fatal(err)
	}
	return files
}

var parsedSeamFiles = sync.OnceValues(func() ([]parsed, error) {
	root, err := sourcetree.ModuleRoot()
	if err != nil {
		return nil, err
	}
	return parseTree(root)
})

// spellsAuxiliary is what a file must spell to hold anything either gate
// reads: a call of the seam's method or a registry lookup of
// `phase.Auxiliary`, both the identifier Auxiliary, which has no escapes in
// the source (sourcetree.Identifiers).
func spellsAuxiliary() sourcetree.Identifiers {
	return sourcetree.MustIdentifiers("Auxiliary")
}

// parseTree is every non-test Go file of root's internal/ and cmd/ trees —
// the code that runs, which is the code that spends — that spells a name
// either gate reads. Parsing all eleven hundred files to find the thirty that
// do was most of what the two gates cost, twice over.
func parseTree(root string) ([]parsed, error) {
	needs := spellsAuxiliary()
	var out []parsed
	for _, dir := range []string{"internal", "cmd"} {
		err := sourcetree.Walk(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !needs.In(src) {
				return nil
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			out = append(out, parsed{rel: filepath.ToSlash(rel), fset: fset, file: file})
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walk %s: %w", dir, err)
		}
	}
	return out, nil
}

// THE WALK AND THE MATCHER, ON A TREE WHOSE VERDICT IS KNOWN: a seam call
// that states no purpose, one that does, one in cmd/, and a file naming no
// seam that is not even Go — which the walk must never parse.
func TestTheAuxiliaryWalkParsesWhatCanCallTheSeam(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for path, body := range map[string]string{
		"internal/a/a.go": "package a\n\nfunc f(e *E, use auxspend.Use) {\n" +
			"\te.Auxiliary(ctx, use)\n" +
			"\te.Auxiliary(ctx, auxspend.Use{}.For(types.AuxSummary))\n}\n",
		"cmd/c/c.go": "package main\n\nfunc g(e *E) {\n" +
			"\te.Auxiliary(ctx, auxspend.Use{Purpose: types.AuxSummary})\n}\n",
		"internal/b/b.go": "package b\n\nthis is not Go and names no seam\n",
	} {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := parseTree(root)
	if err != nil {
		t.Fatalf("the walk parsed a file that names no seam: %v", err)
	}
	var rels []string
	for _, f := range files {
		rels = append(rels, f.rel)
	}
	slices.Sort(rels)
	if want := []string{"cmd/c/c.go", "internal/a/a.go"}; !slices.Equal(rels, want) {
		t.Errorf("parsed %q, want %q", rels, want)
	}
	calls, unstated := auxiliaryCalls(files)
	if calls != 3 || len(unstated) != 1 || !strings.Contains(unstated[0], "a.go:4") {
		t.Errorf("%d calls, unstated %q; want 3, and the one at a.go:4", calls, unstated)
	}
}
