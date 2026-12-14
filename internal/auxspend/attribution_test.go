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

// EVERY AUXILIARY ATTRIBUTION STATES WHAT IT IS FOR, IN THE SOURCE.
//
// The seam refuses an attribution with no valid purpose at run time, turning a
// forgotten purpose into a call that never happens, on a path a test may never
// drive. So the source holds the rule: every [auxspend.Use] the code that runs
// builds names a PURPOSE constant written where it is built (`types.Aux…`),
// as the literal's `Purpose` or through `.For(…)` on the literal itself.
//
// Two builders name none, each for a reason held here: the turn's base
// attribution, which its caller completes with `.For`, and the Dashboard
// Assistant's turn, which picks its purpose between two constants a line above.
// An entry that no longer builds one is retired.
func TestEveryAuxiliaryAttributionStatesItsPurpose(t *testing.T) {
	t.Parallel()
	allowed := map[string]string{
		"internal/agent/turnctx/turnctx.go:Aux": "the turn's base, completed by its caller's For",
		"internal/assistant/service.go:start":   "a turn or a briefing, picked between two constants",
	}
	stated, unstated := attributions(seamFiles(t))
	found := map[string]bool{}
	for _, where := range unstated {
		if _, ok := allowed[where.site]; ok {
			found[where.site] = true
			continue
		}
		t.Errorf("%s builds an auxiliary attribution without stating a purpose constant — "+
			"write types.Aux… where it is built, so the spend is filed under the line of "+
			"code that made it", where.pos)
	}
	for site, why := range allowed {
		if !found[site] {
			t.Errorf("%s (%s) no longer builds an attribution without a purpose: retire the entry",
				site, why)
		}
	}
	if stated < 8 {
		// THE GATE COUNTS WHAT IT READ: a walk that found no attributions
		// would pass having checked nothing. Eight is what the tree states
		// (the Dashboard Assistant's four, the Advisor's pass, the provider
		// park's two probes and the wake triage); a change that removes one
		// lowers this with it.
		t.Fatalf("found %d attributions stating a purpose, want the eight the tree makes", stated)
	}
}

// unattributed is an attribution built without a purpose: where, and the
// file:function it is in.
type unattributed struct{ pos, site string }

// attributions is how many auxspend.Use literals files build with a purpose
// stated, and each built without one.
func attributions(files []parsed) (int, []unattributed) {
	stated := 0
	var unstated []unattributed
	for _, f := range files {
		for _, fn := range funcs(f.file) {
			completed := map[*ast.CompositeLit]bool{}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "For" || !isPurpose(call.Args[0]) {
					return true
				}
				if lit, ok := sel.X.(*ast.CompositeLit); ok {
					completed[lit] = true
				}
				return true
			})
			ast.Inspect(fn, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok || !isSelector(lit.Type, "auxspend", "Use") {
					return true
				}
				if completed[lit] || namesPurpose(lit) {
					stated++
					return true
				}
				unstated = append(unstated, unattributed{
					pos: f.fset.Position(lit.Pos()).String(), site: f.rel + ":" + fn.Name.Name})
				return true
			})
		}
	}
	return stated, unstated
}

// namesPurpose reports whether a Use literal's Purpose is a purpose constant.
func namesPurpose(lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Purpose" {
			return isPurpose(kv.Value)
		}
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

// seamFiles is what the gate reads: the module's files that spell the name its
// matcher compares, parsed ONCE per test binary. The source is the build's, so
// the gate cannot see it change, and only reads the trees.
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

// spellsAuxspend is what a file must spell to build an attribution the gate
// reads: the package name `auxspend`, which has no escapes in the source
// (sourcetree.Identifiers).
func spellsAuxspend() sourcetree.Identifiers {
	return sourcetree.MustIdentifiers("auxspend")
}

// parseTree is every non-test Go file of root's internal/ and cmd/ trees —
// the code that runs, which is the code that spends — that spells the name the
// gate reads. Parsing every file to find the few that do would be most of what
// the gate costs.
func parseTree(root string) ([]parsed, error) {
	needs := spellsAuxspend()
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

// THE WALK AND THE MATCHER, ON A TREE WHOSE VERDICT IS KNOWN: an attribution
// that states no purpose, one completed by For, one in cmd/ naming its purpose,
// and a file naming no attribution that is not even Go — which the walk must
// never parse.
func TestTheAttributionWalkParsesWhatCanBuildOne(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for path, body := range map[string]string{
		"internal/a/a.go": "package a\n\nfunc f(e *E) {\n" +
			"\te.call(ctx, auxspend.Use{Stage: types.AuxStageTurn})\n" +
			"\te.call(ctx, auxspend.Use{}.For(types.AuxSummary))\n}\n",
		"cmd/c/c.go": "package main\n\nfunc g(e *E) {\n" +
			"\te.call(ctx, auxspend.Use{Purpose: types.AuxSummary})\n}\n",
		"internal/b/b.go": "package b\n\nthis is not Go and names no attribution\n",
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
		t.Fatalf("the walk parsed a file that names no attribution: %v", err)
	}
	var rels []string
	for _, f := range files {
		rels = append(rels, f.rel)
	}
	slices.Sort(rels)
	if want := []string{"cmd/c/c.go", "internal/a/a.go"}; !slices.Equal(rels, want) {
		t.Errorf("parsed %q, want %q", rels, want)
	}
	stated, unstated := attributions(files)
	if stated != 2 || len(unstated) != 1 || !strings.Contains(unstated[0].pos, "a.go:4") ||
		unstated[0].site != "internal/a/a.go:f" {
		t.Errorf("%d stated, unstated %+v; want 2, and the one at a.go:4 in f", stated, unstated)
	}
}
