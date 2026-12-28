package shellword_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// A LOGIN SHELL IS STARTED THROUGH [shellword.Login], so what its script says can be told
// from what the login profile prints: no other string of the engine's starts one but the
// job's own, whose output is the run's stream, read whole.
//
// Mutation: write one back.
func TestALoginShellIsStartedThroughLogin(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	started := map[string]int{}
	err := sourcetree.Walk(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if text, err := strconv.Unquote(lit.Value); err != nil {
					t.Errorf("%s: %s: %v", rel, lit.Value, err)
				} else if loginShell.MatchString(text) {
					started[filepath.ToSlash(rel)]++
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"internal/shellword/login.go": 1, "internal/sandbox/executor/detached.go": 1} {
		if started[name] != want {
			t.Errorf("%s starts %d login shells of its own, want %d", name, started[name], want)
		}
		delete(started, name)
	}
	for name := range started {
		t.Errorf("%s starts a login shell of its own: use shellword.Login, and read its output with shellword.LoginSaid", name)
	}
}

// loginShell is a shell started as a login shell, as a string of the engine's holds it:
// a command's words, or the flag as an argument of its own.
var loginShell = regexp.MustCompile(`(^|[ /])(ba|da|k|mk|z)?sh +-[a-z]*l|^-[a-z]*l[a-z]*c$|--login`)
