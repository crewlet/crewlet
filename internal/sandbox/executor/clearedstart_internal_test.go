package executor

import (
	"context"
	"errors"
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

// errConfigReached is what [configReached] ends a start by.
var errConfigReached = errors.New("the start reached the run's configuration")

// configReached is a harness whose start ends as it comes to write its configuration.
type configReached struct{ ClaudeCode }

func (configReached) WriteConfig(context.Context, sandbox.Sandbox, sandbox.RunRequest, Session, Paths) (string, error) {
	return "", errConfigReached
}

// A START WHOSE CLEAR CAN'T FINISH A KILLED RUN'S END HOLDS NOTHING: it ends there, so no hold is ever taken over one whose own end is
// still to come. Once that end is finished, the same start gets past it.
//
// Mutations, each red: write the configuration before the clear; go on past a put-back that failed.
func TestAStartHoldsNothingWhereAKilledRunsEndCannotBeFinished(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	r, p := New(configReached{}), PathsFor(box)
	putAt(t, p.CodexLiveConfig(), "own = 1\n")
	KilledHold(t, p, p.CodexLiveConfig(), p.CodexHomeConfig(), "run's = 1\n")
	if err := os.Remove(p.CodexLiveConfig()); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(p.CodexLiveConfig())
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := r.Start(t.Context(), box, sandbox.RunRequest{Brief: "go"}); err == nil || errors.Is(err, errConfigReached) {
		t.Errorf("the start answered %v, want it ended by its clear", err)
	}
	if got := readAt(p.CodexHomeConfig()); got != "own = 1\n" {
		t.Errorf("the held copy reads %q after a start that could not put it back", got)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Start(t.Context(), box, sandbox.RunRequest{Brief: "go"}); !errors.Is(err, errConfigReached) || readAt(p.CodexHomeConfig()) != "" {
		t.Errorf("with the directory open the start answered %v, the held copy reading %q, want it past a finished end", err, readAt(p.CodexHomeConfig()))
	}
}

// NOTHING HOLDS A HOME FILE BUT A START, AND ONLY BEHIND ITS CLEAR: every call that leads to a hold comes from a harness's WriteConfig, which
// [Runner.Start] alone calls, once it has cleared the box and gone by the answer.
//
// Mutations, each red: move the clear behind it; hold a file in another of the runner's steps.
func TestNothingHoldsAHomeFileButAClearedStart(t *testing.T) {
	t.Parallel()
	calls := map[string][]string{} // by a function's name, whom it calls, in order
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			by := "a variable of " + name
			if fn, ok := decl.(*ast.FuncDecl); ok {
				by = fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				// A name counts wherever it stands, a function handed on as a value included; a method where it is chosen.
				switch n := n.(type) {
				case *ast.SelectorExpr:
					calls[by] = append(calls[by], n.Sel.Name)
				case *ast.CallExpr:
					if fn, ok := n.Fun.(*ast.Ident); ok {
						calls[by] = append(calls[by], fn.Name)
					}
					for _, arg := range n.Args {
						if fn, ok := arg.(*ast.Ident); ok && strings.HasPrefix(fn.Name, "hold") {
							calls[by] = append(calls[by], fn.Name)
						}
					}
				}
				return true
			})
		}
	}
	leads := map[string]bool{"holdHomeWith": true}
	for grew := true; grew; {
		grew = false
		for by, to := range calls {
			if !leads[by] && by != "WriteConfig" && slices.ContainsFunc(to, func(name string) bool { return leads[name] }) {
				leads[by], grew = true, true
			}
		}
	}
	callers := func(of string) (by []string) {
		for _, name := range slices.Sorted(maps.Keys(calls)) {
			if name != of && slices.Contains(calls[name], of) {
				by = append(by, name)
			}
		}
		return by
	}
	for _, name := range slices.Sorted(maps.Keys(leads)) {
		if len(callers(name)) == 0 {
			t.Errorf("%s leads to a hold and is called by nothing here: a hold is a harness's WriteConfig's alone", name)
		}
	}
	if by := callers("WriteConfig"); !slices.Equal(by, []string{"Start"}) {
		t.Errorf("WriteConfig is called by %q, want Start alone", by)
	}
	if start := calls["Start"]; slices.Index(start, "clear") < 0 || slices.Index(start, "clear") > slices.Index(start, "WriteConfig") {
		t.Error("Start writes the run's configuration before it has cleared the box")
	}
}
