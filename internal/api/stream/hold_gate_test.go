package stream_test

import (
	"bytes"
	"go/ast"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/sourcetree/decltype"
)

// TestOnlyTheStreamDecidesAHeldConnectionAgain fails the build when a non-test
// file of the module outside internal/api/stream and internal/api/auth selects
// (*auth.Guard).ResolveOpen (a call, a method value, a method expression, a
// promoted method), or declares an interface listing a method of that name,
// through which a Guard could be handed over unnamed: a held connection's
// credential is decided again by this package's one loop (lifetime.go), and a
// second caller is a second rule (ADR-0008). A receiver it cannot type is
// reported. It must find lifetime.go's own call, or it has stopped seeing any.
func TestOnlyTheStreamDecidesAHeldConnectionAgain(t *testing.T) {
	t.Parallel()
	found := resolveOpenSelections(t, sourcetree.Root(t))
	if found.allowed["internal/api/stream"] == 0 {
		t.Fatalf("judged %d ResolveOpen selector(s), none of them internal/api/stream's own: the "+
			"walk has gone inert, or the stream's decision moved and this guard needs another "+
			"anchor", found.selectors)
	}
	for _, s := range found.hits {
		t.Errorf("%s:%d %s: a held connection's credential is decided again only by "+
			"internal/api/stream's one loop.\n\tHold the request with stream.Service.Hold, "+
			"which decides it as a socket is, rather than asking the guard again here",
			s.file, s.line, s.expr)
	}
	for _, s := range found.untyped {
		t.Errorf("%s:%d selects ResolveOpen on %s, whose type this walk cannot establish, so it "+
			"cannot say whether that decides a credential again.\n\tSpell the value's type "+
			"where it is declared", s.file, s.line, s.expr)
	}
	t.Logf("judged %d ResolveOpen selector(s): the allowed ones %v; read %d package(s)",
		found.selectors, found.allowed, found.packages)
}

// THE WALK, ON A TREE WHOSE VERDICT IS KNOWN: a call, a method value, a method
// expression and a promoted method of an auth.Guard are reported, and so is an
// interface listing ResolveOpen; the stream's and the guard's own are counted
// and left; another type's method, a call through the reported interface, a
// test file and testdata are not; a receiver it cannot type is reported.
func TestTheResolveOpenWalkJudgesAKnownTree(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for name, body := range resolveOpenFixture {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	found := resolveOpenSelections(t, root)
	for kind, reported := range map[string][]resolveOpenSelection{
		"selection of auth.Guard.ResolveOpen": found.hits,
		"untyped receiver":                    found.untyped,
	} {
		got, want := resolveOpenVerdicts(reported), resolveOpenFixtureVerdicts[kind]
		for _, v := range slices.Sorted(maps.Keys(mergedKeys(got, want))) {
			switch d := want[v] - got[v]; {
			case d > 0:
				t.Errorf("missed the %s %s (%d time(s))", kind, v, d)
			case d < 0:
				t.Errorf("reported the %s %s (%d time(s) too many)", kind, v, -d)
			}
		}
	}
	want := map[string]int{"internal/api/stream": 1, "internal/api/auth": 1}
	if !maps.Equal(found.allowed, want) {
		t.Errorf("counted %v where a credential may be decided again, want the stream's and the "+
			"guard's own, one each: %v", found.allowed, want)
	}
}

// resolveOpenModule is this module's import path, which the walk reads the
// tree's packages under.
const resolveOpenModule = "github.com/crewlet/crewlet"

// guardType is the type whose ResolveOpen the walk refuses outside the two
// packages that may select it.
var guardType = decltype.TypeName{Package: resolveOpenModule + "/internal/api/auth", Name: "Guard"}

// resolveOpenAllowed is the package a selection in the file at rel may be
// made in, or "" where none may: the guard's own, and the stream's loop.
func resolveOpenAllowed(rel string) string {
	switch dir := path.Dir(rel); dir {
	case "internal/api/stream", "internal/api/auth":
		return dir
	}
	return ""
}

// resolveOpenWalk is what one walk of a tree found: every ResolveOpen selector
// it judged, the allowed ones by package, and those it reports.
type resolveOpenWalk struct {
	selectors, packages int
	allowed             map[string]int
	hits, untyped       []resolveOpenSelection
}

// resolveOpenSelection is one reported selector or interface: where, and what.
type resolveOpenSelection struct {
	file string
	line int
	expr string
}

// resolveOpenSelections walks every non-test .go file under root, outside
// testdata, and judges each file that spells ResolveOpen.
func resolveOpenSelections(t *testing.T, root string) resolveOpenWalk {
	t.Helper()
	w := decltype.New(root, resolveOpenModule, nil)
	out := resolveOpenWalk{allowed: map[string]int{}}
	err := sourcetree.Walk(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && d.Name() == "testdata":
			return fs.SkipDir
		case d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go"):
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if spellsResolveOpen(src) {
			judgeResolveOpen(w, p, &out)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	for _, err := range w.Errors() {
		t.Error(err)
	}
	out.packages = w.Read()
	return out
}

// spellsResolveOpen reports whether src holds ResolveOpen as a whole
// identifier: the walk's prefilter, sound because a selector and an interface
// method spell the name and an identifier has no escapes.
func spellsResolveOpen(src []byte) bool {
	const name = "ResolveOpen"
	continues := func(b byte) bool {
		return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
	}
	for i := 0; ; {
		at := bytes.Index(src[i:], []byte(name))
		if at < 0 {
			return false
		}
		start, end := i+at, i+at+len(name)
		if (start == 0 || !continues(src[start-1])) && (end == len(src) || !continues(src[end])) {
			return true
		}
		i = end
	}
}

// judgeResolveOpen judges every ResolveOpen selector of the file at p, and
// every interface it declares listing a method of that name.
func judgeResolveOpen(w *decltype.World, p string, out *resolveOpenWalk) {
	f := w.FileAt(p)
	if f == nil {
		return // why is among w.Errors(), which the walk reports
	}
	allowed := resolveOpenAllowed(f.Rel)
	at := func(n ast.Node, e ast.Expr) resolveOpenSelection {
		return resolveOpenSelection{file: f.Rel, line: w.FileSet().Position(n.Pos()).Line,
			expr: types.ExprString(e)}
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.InterfaceType:
			for _, m := range n.Methods.List {
				for _, name := range m.Names {
					if name.Name == "ResolveOpen" && allowed == "" {
						out.hits = append(out.hits, at(m, ast.NewIdent("an interface listing it")))
					}
				}
			}
		case *ast.SelectorExpr:
			if n.Sel.Name == "ResolveOpen" {
				judgeResolveOpenSelector(w, f, n, allowed, at(n, n.X), out)
			}
		}
		return true
	})
}

// judgeResolveOpenSelector judges one ResolveOpen selector, in a file of the
// package allowed names, or "" where none may select it.
func judgeResolveOpenSelector(w *decltype.World, f *decltype.File, sel *ast.SelectorExpr,
	allowed string, at resolveOpenSelection, out *resolveOpenWalk) {

	if _, isPkg := w.PackageNamed(sel.X, f); isPkg {
		return // a package's own function of that name, never the method
	}
	out.selectors++
	owner, known := resolveOpenOwner(w, f, sel.X)
	switch {
	case !known:
		out.untyped = append(out.untyped, at)
	case owner != guardType:
	case allowed != "":
		out.allowed[allowed]++
	default:
		out.hits = append(out.hits, at)
	}
}

// resolveOpenOwner is the declared type whose ResolveOpen the selector on x
// selects: a value's, or a method expression's type. False where the walk
// cannot say; a member only a type it does not read may hold is no Guard's.
func resolveOpenOwner(w *decltype.World, f *decltype.File, x ast.Expr) (decltype.TypeName, bool) {
	member := w.Select(w.TypeOf(x, f), "ResolveOpen")
	switch member.Kind {
	case decltype.Method, decltype.Field:
		return member.Owner, true
	case decltype.Beyond:
		return decltype.TypeName{}, true
	}
	// A METHOD EXPRESSION, (*auth.Guard).ResolveOpen: x is a type.
	spelled := decltype.Spelled(ast.Unparen(x), f)
	if !spelled.Known() {
		return decltype.TypeName{}, false
	}
	if member := w.Select(spelled, "ResolveOpen"); member.Kind == decltype.Method {
		return member.Owner, true
	}
	return decltype.TypeName{}, false
}

// resolveOpenVerdicts counts reports by "file: what".
func resolveOpenVerdicts(found []resolveOpenSelection) map[string]int {
	out := map[string]int{}
	for _, s := range found {
		out[s.file+": "+s.expr]++
	}
	return out
}

// mergedKeys is every key of a and b.
func mergedKeys(a, b map[string]int) map[string]int {
	out := maps.Clone(a)
	for k := range b {
		out[k] += 0
	}
	return out
}

// resolveOpenFixture is a tree whose every selection of ResolveOpen has a known
// verdict: the guard's own and the stream's loop are allowed, and a surface
// beside them selects it in each shape the walk reports and in each it leaves.
var resolveOpenFixture = map[string]string{
	"internal/api/auth/open.go": `package auth

import "net/http"

type Guard struct{}

func (g *Guard) ResolveOpen(r *http.Request) *http.Request { return r }

func (g *Guard) again(r *http.Request) *http.Request { return g.ResolveOpen(r) }
`,
	"internal/api/stream/lifetime.go": `package stream

import (
	"net/http"

	"github.com/crewlet/crewlet/internal/api/auth"
)

func deciderFor(g *auth.Guard, r *http.Request) func() *http.Request {
	return func() *http.Request { return g.ResolveOpen(r) }
}
`,
	"internal/api/surface/frames.go": `package surface

import (
	"net/http"

	"github.com/crewlet/crewlet/internal/api/auth"
)

type wrapped struct{ *auth.Guard }

type opener interface {
	ResolveOpen(r *http.Request) *http.Request
}

type other struct{}

func (other) ResolveOpen(r *http.Request) *http.Request { return r }

func call(g *auth.Guard, r *http.Request) { _ = g.ResolveOpen(r) }

func value(g *auth.Guard) func(*http.Request) *http.Request { return g.ResolveOpen }

func expression() func(*auth.Guard, *http.Request) *http.Request {
	return (*auth.Guard).ResolveOpen
}

func promoted(v wrapped, r *http.Request) { _ = v.ResolveOpen(r) }

func through(o opener, r *http.Request) { _ = o.ResolveOpen(r) }

func notAGuard(o other, r *http.Request) { _ = o.ResolveOpen(r) }

func untyped(r *http.Request) { _ = mystery().ResolveOpen(r) }
`,
	"internal/api/surface/frames_test.go": `package surface

import (
	"net/http"

	"github.com/crewlet/crewlet/internal/api/auth"
)

func tested(g *auth.Guard, r *http.Request) { _ = g.ResolveOpen(r) }
`,
	"internal/api/testdata/fixture.go": `package fixture

import (
	"net/http"

	"github.com/crewlet/crewlet/internal/api/auth"
)

func fixture(g *auth.Guard, r *http.Request) { _ = g.ResolveOpen(r) }
`,
}

// resolveOpenFixtureVerdicts is what the walk must report of the fixture.
var resolveOpenFixtureVerdicts = map[string]map[string]int{
	"selection of auth.Guard.ResolveOpen": {
		"internal/api/surface/frames.go: g":                       2,
		"internal/api/surface/frames.go: (*auth.Guard)":           1,
		"internal/api/surface/frames.go: v":                       1,
		"internal/api/surface/frames.go: an interface listing it": 1,
	},
	"untyped receiver": {
		"internal/api/surface/frames.go: mystery()": 1,
	},
}
