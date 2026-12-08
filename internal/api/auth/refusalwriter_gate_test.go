package auth_test

import (
	"go/ast"
	"go/types"
	"io/fs"
	"os"
	"path"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/sourcetree/decltype"
)

// TestOnlyTheGuardWritesItsRefusal fails the build when a non-test file of the
// module outside internal/api/auth hands a member of an auth.Refusal (its
// status, code, sentence or fields) to one of internal/api/httpjson's writers:
// a refusal the guard resolved is answered by its one writer, Refusal.Write,
// so a socket's handshake reads as a guarded route does, its machine-readable
// fields included, and a second writer is a second rule (ADR-0008). A refusal
// member whose receiver the walk cannot type is reported. It must find the
// writer's own call, or it has stopped seeing any.
func TestOnlyTheGuardWritesItsRefusal(t *testing.T) {
	t.Parallel()
	found := refusalWrites(t, sourcetree.Root(t))
	if found.own == 0 {
		t.Fatalf("judged %d httpjson writer call(s), none of them the guard's own writer of a refusal: the "+
			"walk has gone inert, or the writer moved and this gate needs another anchor", found.calls)
	}
	for _, s := range found.hits {
		t.Errorf("%s:%d hands %s to an httpjson writer: a refusal the guard resolved is answered by its "+
			"one writer.\n\tCall the refusal's Write, which writes its status, code, sentence and fields",
			s.file, s.line, s.expr)
	}
	for _, s := range found.untyped {
		t.Errorf("%s:%d hands %s to an httpjson writer, on a value whose type this walk cannot establish, so "+
			"it cannot say whether that writes a guard's refusal.\n\tSpell the value's type where it is "+
			"declared", s.file, s.line, s.expr)
	}
	t.Logf("judged %d httpjson writer call(s), the guard's own %d; read %d package(s)", found.calls, found.own,
		found.packages)
}

// refusalWriterModule is this module's import path, which the walk reads the
// tree's packages under.
const refusalWriterModule = "github.com/crewlet/crewlet"

// The guard's refusal, the package of the writers it must not be handed to
// field by field, and the guard's own package, which holds the one writer.
var (
	refusalType = decltype.TypeName{Package: refusalWriterModule + "/internal/api/auth", Name: "Refusal"}
	httpjsonPkg = refusalWriterModule + "/internal/api/httpjson"
	guardDir    = "internal/api/auth"
)

// refusalMembers are the members of an auth.Refusal that carry what it is
// answered with.
var refusalMembers = map[string]bool{"Status": true, "Code": true, "Detail": true, "Fields": true}

// refusalWalk is what one walk of a tree found: the httpjson writer calls it
// judged, the guard's own, and those it reports.
type refusalWalk struct {
	calls, own, packages int
	hits, untyped        []refusalSelection
}

// refusalSelection is one reported member of a refusal: where, and what.
type refusalSelection struct {
	file string
	line int
	expr string
}

// refusalWrites walks every non-test .go file under root, outside testdata,
// and judges each call to an httpjson function in a file that spells the
// package.
func refusalWrites(t *testing.T, root string) refusalWalk {
	t.Helper()
	w := decltype.New(root, refusalWriterModule, nil)
	out := refusalWalk{}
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
		if strings.Contains(string(src), "internal/api/httpjson\"") {
			judgeRefusalWrites(w, p, &out)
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

// judgeRefusalWrites judges the arguments of every httpjson call in the file at
// p: a member of a refusal among them is the guard's own in its package, and
// reported anywhere else.
func judgeRefusalWrites(w *decltype.World, p string, out *refusalWalk) {
	f := w.FileAt(p)
	if f == nil {
		return // why is among w.Errors(), which the walk reports
	}
	own := path.Dir(f.Rel) == guardDir
	ast.Inspect(f.AST, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fun, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if pkg, isPkg := w.PackageNamed(fun.X, f); !isPkg || pkg != httpjsonPkg {
			return true
		}
		out.calls++
		for _, arg := range call.Args {
			ast.Inspect(arg, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || !refusalMembers[sel.Sel.Name] {
					return true
				}
				if _, isPkg := w.PackageNamed(sel.X, f); isPkg {
					return true
				}
				at := refusalSelection{file: f.Rel, line: w.FileSet().Position(sel.Pos()).Line,
					expr: types.ExprString(sel)}
				member := w.Select(w.TypeOf(sel.X, f), sel.Sel.Name)
				switch {
				case member.Kind == decltype.Undetermined || member.Kind == decltype.Absent:
					out.untyped = append(out.untyped, at)
				case member.Owner != refusalType:
				case own:
					out.own++
				default:
					out.hits = append(out.hits, at)
				}
				return true
			})
		}
		return true
	})
}
