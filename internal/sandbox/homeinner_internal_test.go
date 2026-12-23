package sandbox

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// A BOX'S TRAITS ARE ASKED OF THE BOX A WRAPPER WRAPS: a runner reaches its box
// through [HomeFiles], which holds the [Sandbox] methods alone, so the alias a
// container box dials the engine host by, or a pod's word on its network,
// asked of the wrapper would be answered as none, and a run in a container
// would dial its own loopback for the bridge.
//
// Mutation: ask [engineHostOf] or [podNetwork] of the box handed, and its row
// goes red.
func TestABoxsTraitsAreAnsweredThroughItsHomeFiles(t *testing.T) {
	t.Parallel()
	box := NewFakeSandbox("box-1")
	box.engineHost = "host.containers.internal"
	box.OnNodeNetwork = true
	h, err := NewHomeFiles(box, DefaultHome+"/.crewlet")
	if err != nil {
		t.Fatal(err)
	}
	if got := EngineAddress(h, "http://127.0.0.1:7000/mcp"); got != "http://host.containers.internal:7000/mcp" {
		t.Errorf("EngineAddress through the box's home files = %q, want the container's alias for the host", got)
	}
	if v := podNetwork(h); v.Cause != browser.CauseLoopback {
		t.Errorf("podNetwork through the box's home files = %+v, want the pod's own word that it shares its "+
			"node's network", v)
	}
	if Inner(h) != box || Inner(box) != box {
		t.Errorf("Inner of the wrapper is %v and of the box %v, want the box both times", Inner(h), Inner(box))
	}
}

// boxTraitsForwarded are the traits [NewHomeFiles] asks of the box it is
// handed, which a box wrapping another forwards (its staged writes, its reach
// beyond the home), so they are asked of the box as handed.
var boxTraitsForwarded = []string{"stagedWrites", "beyondHome"}

// EVERY TRAIT ASKED OF A BOX, IN THIS PACKAGE AND THE RUNNERS', IS ASKED OF THE
// BOX A WRAPPER WRAPS ([Inner]): a type assertion of a [Sandbox] to an
// interface takes Inner's answer, or is one of [boxTraitsForwarded]. The walk
// must find the assertions it holds, or it read nothing.
//
// Mutation: assert [inPod] of the box as handed in [podNetwork], and it is
// reported.
func TestEveryBoxTraitIsAskedOfTheBoxAWrapperWraps(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	var checked int
	err := sourcetree.TypeCheck{
		Fset:     fset,
		Patterns: []string{"./internal/sandbox", "./internal/sandbox/executor"},
	}.Run(sourcetree.Root(t), func(u *sourcetree.Unit) error {
		for _, f := range u.Files {
			ast.Inspect(f, func(n ast.Node) bool {
				a, ok := n.(*ast.TypeAssertExpr)
				if !ok || a.Type == nil {
					return true
				}
				x, target := u.Info.Types[a.X].Type, u.Info.Types[a.Type].Type
				if x == nil || target == nil || !types.IsInterface(x) || !types.IsInterface(target) ||
					!isBoxType(x) {
					return true
				}
				checked++
				if named, ok := types.Unalias(target).(*types.Named); ok &&
					slices.Contains(boxTraitsForwarded, named.Obj().Name()) {
					return true
				}
				if !innerCall(a.X) {
					t.Errorf("%s: a trait is asked of the box as handed, which a runner's HomeFiles answers as "+
						"none: ask it of Inner(box)", fset.Position(a.Pos()))
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 5 {
		t.Errorf("the walk held %d assertions of a box, want the engine host's, the pod's, the kernel's, the "+
			"platform's and HomeFiles' own at least", checked)
	}
}

// isBoxType reports whether typ is this package's [Sandbox].
func isBoxType(typ types.Type) bool {
	n, ok := types.Unalias(typ).(*types.Named)
	return ok && n.Obj().Name() == "Sandbox" && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == thisPackagePath
}

// innerCall reports whether x is a call of [Inner], in this package or
// through its name.
func innerCall(x ast.Expr) bool {
	call, ok := ast.Unparen(x).(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name == "Inner"
	case *ast.SelectorExpr:
		return fn.Sel.Name == "Inner"
	}
	return false
}
