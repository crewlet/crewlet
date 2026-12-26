package executor

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// heldWriters is every home file a run holds, by the expression its hold names it by, with who
// writes it while the run lasts and how, and the launch's step that refuses it where its directory
// takes no new file. THE HOLD BESIDE A FILE IS WHAT TWO RUNS OF IT MEET BY, and there is none
// there, so what may still write such a file in place must be refused. Measured on Codex 0.180.0,
// Copilot 1.0.129, Grok Build 2.0.25, Muse Code 1.5.5 and Kimi Code 2.11.0.
var heldWriters = map[string]struct {
	writes string
	file   func(Paths) string
	refuse func(ctx context.Context, box sandbox.Sandbox, p Paths) error
}{
	"paths.CodexLiveConfig()": {"the launch and the run's script; Codex by a rename, which fails there", Paths.CodexLiveConfig,
		func(ctx context.Context, box sandbox.Sandbox, p Paths) error {
			_, err := codexHomeConfig(ctx, box, p)
			return err
		}},
	"paths.GrokConfig()": {"the launch; Grok Build by a rename, which fails there", Paths.GrokConfig,
		func(ctx context.Context, box sandbox.Sandbox, p Paths) error {
			_, err := holdHomeBytes(ctx, box, p.GrokConfig(), p.GrokConfigBox())
			return err
		}},
	"paths.KimiMCPConfig()": {"the launch; Kimi Code has no command that writes it", Paths.KimiMCPConfig,
		func(ctx context.Context, box sandbox.Sandbox, p Paths) error {
			_, err := holdHomeBytes(ctx, box, p.KimiMCPConfig(), p.KimiHomeMCPConfig())
			return err
		}},
	"paths.MuseSettings()": {"the launch and the run's script; Muse Code by a rename, which fails there", Paths.MuseSettings,
		func(ctx context.Context, box sandbox.Sandbox, p Paths) error {
			_, err := holdHomeBytes(ctx, box, p.MuseSettings(), p.MuseHeldSettings())
			return err
		}},
	"paths.CopilotSettings()": {"Copilot, in place where an earlier run's lock stands, else not at all", Paths.CopilotSettings,
		func(ctx context.Context, box sandbox.Sandbox, p Paths) error {
			dir, locked, err := copilotShut(ctx, box, p)
			if err == nil && locked {
				err = copilotShutRefused(p, dir)
			}
			return err
		}},
	// A SKILL OF THE RUN'S, whose hold fails there by itself ([skillUnheld]).
	"`\"$skl\"`": {writes: "the hold itself, by a rename"},
}

// EVERY HOME FILE A RUN HOLDS SAYS WHO WRITES IT, and one written while the run lasts is refused
// in a directory that takes no new file, naming the directory, the file as it was: a new hold
// answers both before it is taken.
//
// Mutations, each red: hold a file not listed; hold a listed one without asking whether its
// directory takes new files.
func TestEveryHeldHomeFileSaysWhoWritesIt(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	held := heldInSource(t)
	if want := slices.Sorted(maps.Keys(heldWriters)); !slices.Equal(held, want) {
		t.Errorf("the package holds %q, and the table names %q", held, want)
	}
	for name, w := range heldWriters {
		if w.writes == "" {
			t.Errorf("%s: nobody is named as writing it", name)
		}
		if w.refuse == nil {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const own = "the person's\n"
			box, p := directBoxHere(t)
			live := w.file(p)
			putAt(t, live, own)
			putAt(t, live+copilotLock, "")
			closed(t, filepath.Dir(live), 0o500, 0o700)
			if err := w.refuse(t.Context(), box, p); err == nil || !strings.Contains(err.Error(), filepath.Dir(live)) {
				t.Errorf("the launch's step answered %v, want it refused naming %s", err, filepath.Dir(live))
			}
			if got := readAt(live); got != own {
				t.Errorf("the file reads %q, want it as it was", got)
			}
		})
	}
}

// heldInSource is the home files the package's own source holds, each as the expression of the
// call that holds it, the hold's own functions left out.
func heldInSource(t *testing.T) []string {
	t.Helper()
	holds := []string{"holdHome", "holdHomeBytes", "holdHomeShell", "holdHomeAt", "holdHomeWith"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "homehold.go" {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if fn, ok := call.Fun.(*ast.Ident); ok && slices.Contains(holds, fn.Name) {
				at := 0
				if fn.Name == "holdHome" || fn.Name == "holdHomeBytes" {
					at = 2 // behind the context and the box
				}
				found[heldExpr(call.Args[at])] = true
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(found))
}

// heldExpr is the source of e, a call of a method of a name's or a literal; its kind for another.
func heldExpr(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.BasicLit:
		return e.Value
	case *ast.CallExpr:
		if s, ok := e.Fun.(*ast.SelectorExpr); ok && len(e.Args) == 0 {
			if x, ok := s.X.(*ast.Ident); ok {
				return x.Name + "." + s.Sel.Name + "()"
			}
		}
	}
	return "an expression this test cannot read"
}
