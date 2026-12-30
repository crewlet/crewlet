package hostbox

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// startsWithItsOwn is every function that starts a process with this process's own
// environment, and why that is meant.
var startsWithItsOwn = map[string]string{
	"internal/engineparent.engine":      "it is the engine, whose settings are resolved from it",
	"internal/engineparent.standIn":     "it answers for an engine that is down, by the same settings",
	"internal/engineparent.Check":       "it is asked whether the engine would start, by the same settings",
	"internal/jobsupervisor.lowerFiles": "it runs in a job's supervisor, whose environment is its box's",
}

// EVERY PROCESS THE ENGINE STARTS IS GIVEN ITS ENVIRONMENT. One that is given none gets
// this process's from os/exec, the engine's secrets in it, and nothing at the call says so.
// So in every package the binary links, whoever makes a command sets its Env, or is one of
// [startsWithItsOwn].
//
// Mutation: take that line from any of them, and this names it.
func TestEveryProcessTheEngineStartsIsGivenItsEnvironment(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	list := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f",
		"{{if not .Standard}}{{.Dir}}{{end}}", "./cmd/crewlet")
	list.Dir = root
	var said bytes.Buffer
	list.Stderr = &said
	dirs, err := list.Output()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/crewlet: %v: %s", err, said.String())
	}
	given, own := 0, map[string]bool{}
	for dir := range strings.Lines(string(dirs)) {
		pkg, err := filepath.Rel(root, strings.TrimSpace(dir))
		if err != nil || !filepath.IsLocal(pkg) {
			continue // a dependency's
		}
		for _, decl := range declsOver(t, filepath.Join(root, pkg)) {
			made, set := commandsOf(decl)
			name := filepath.ToSlash(pkg) + ".a variable"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				name = filepath.ToSlash(pkg) + "." + fn.Name.Name
			}
			given += set
			if startsWithItsOwn[name] != "" && made > 0 && set == 0 {
				own[name] = true
			} else if made > set {
				t.Errorf("%s makes a command and does not set its Env, so what it starts is handed the engine's whole "+
					"environment, its secrets included. Give it what it needs (hostbox.Environ over hostbox.Inherit, "+
					"or []string{} for nothing), or name it in startsWithItsOwn with the reason", name)
			}
		}
	}
	if len(own) != len(startsWithItsOwn) || given == 0 {
		t.Errorf("%d commands are given an environment, and of startsWithItsOwn only %v start with their own: the "+
			"list names one that does not, or this reads the wrong files", given, own)
	}
}

// declsOver is what the package in dir declares in the files that use os/exec, for
// whatever platform they are.
func declsOver(t *testing.T, dir string) (decls []ast.Decl) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(path, "_test.go") || !bytes.Contains(src, []byte(`"os/exec"`)) {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		decls = append(decls, file.Decls...)
	}
	return decls
}

// commandsOf is how many commands decl makes, and of how many it sets the Env, by the
// variable each is made into.
func commandsOf(decl ast.Decl) (made, set int) {
	makes := func(e ast.Expr) bool {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return false
		}
		fn := types.ExprString(call.Fun)
		return fn == "exec.Command" || fn == "exec.CommandContext"
	}
	var into []string
	given := map[string]bool{}
	ast.Inspect(decl, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok && makes(e) {
			made++
		}
		if to, ok := n.(*ast.AssignStmt); ok {
			for i, v := range to.Lhs {
				if name := types.ExprString(v); len(to.Rhs) == len(to.Lhs) && makes(to.Rhs[i]) {
					into = append(into, name)
				} else if of, ok := strings.CutSuffix(name, ".Env"); ok {
					given[of] = true
				}
			}
		}
		return true
	})
	for _, name := range into {
		if given[name] {
			set++
		}
	}
	return made, set
}
