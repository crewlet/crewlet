package sourcetree

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// typedModule is a module of three packages, r importing q importing p, whose
// p has an in-package test, an export_test.go declaring a name only its test
// binary sees, and an external test package that uses that name and hands
// the result to q.
func typedModule(t *testing.T) string {
	t.Helper()
	return layout(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.25\n",
		"p/p.go": "package p\n\ntype T struct{}\n\nfunc New() T { return T{} }\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\n" +
			"func inTest() T { return New() }\n\nfunc TestP(t *testing.T) { _ = inTest() }\n",
		"p/export_test.go": "package p\n\nfunc Exported() T { return New() }\n",
		"p/p_ext_test.go": "package p_test\n\nimport (\n\t\"testing\"\n\n" +
			"\t\"example.com/m/p\"\n\t\"example.com/m/q\"\n)\n\n" +
			"func TestExt(t *testing.T) { _ = q.Use(p.Exported()) }\n",
		"q/q.go": "package q\n\nimport \"example.com/m/p\"\n\nfunc Use(t p.T) p.T { return t }\n",
		"r/r.go": "package r\n\nimport \"example.com/m/q\"\n\nvar V = q.Use\n",
	})
}

// checked is one unit as a test reads it: the package, the part and the
// files' base names, sorted.
type checked struct {
	path  string
	part  Part
	files string
}

func runCheck(t *testing.T, root string, c TypeCheck, each func(*Unit)) []checked {
	t.Helper()
	if c.Fset == nil {
		c.Fset = token.NewFileSet()
	}
	var out []checked
	err := c.Run(root, func(u *Unit) error {
		var names []string
		for _, f := range u.Files {
			names = append(names, filepath.Base(c.Fset.Position(f.Pos()).Filename))
		}
		slices.Sort(names)
		out = append(out, checked{u.Package.ImportPath, u.Part, strings.Join(names, " ")})
		if each != nil {
			each(u)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// usedFrom is the package path of the object the first identifier named name
// in u's files refers to, or "" when no such use is recorded.
func usedFrom(u *Unit, name string) string {
	for id, obj := range u.Info.Uses {
		if id.Name == name && obj.Pkg() != nil {
			return obj.Pkg().Path()
		}
	}
	return ""
}

// A PACKAGE IS CHECKED AFTER EVERYTHING OF THE MODULE IT IMPORTS, from its
// non-test files alone, and a name it imports is typed as the package that
// declares it: what a gate that carries what it learnt of one package into
// the next (words' joiners) depends on.
func TestATypeCheckReadsEachPackageAfterWhatItImports(t *testing.T) {
	t.Parallel()
	root := typedModule(t)
	var qUsesP string
	got := runCheck(t, root, TypeCheck{}, func(u *Unit) {
		if u.Package.ImportPath == "example.com/m/q" {
			qUsesP = usedFrom(u, "T")
		}
	})
	want := []checked{
		{"example.com/m/p", Package, "p.go"},
		{"example.com/m/q", Package, "q.go"},
		{"example.com/m/r", Package, "r.go"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("checked %v, want %v", got, want)
	}
	if qUsesP != "example.com/m/p" {
		t.Errorf("q's p.T is typed as %q's, want example.com/m/p's", qUsesP)
	}
}

// WITH TESTS, A PACKAGE IS CHECKED AS ITS TEST BINARY COMPILES IT: with its
// in-package test files, and its external test package against the package's
// test variant, which holds what export_test.go declares — a name the plain
// package's export data does not have, so an external test that uses it
// type-checks only against the variant.
func TestATypeCheckWithTestsReadsEachPackageAsItsTestBinaryCompilesIt(t *testing.T) {
	t.Parallel()
	root := typedModule(t)
	var inTest, exported string
	got := runCheck(t, root, TypeCheck{Tests: true, Patterns: []string{"./p"}}, func(u *Unit) {
		switch u.Part {
		case WithTests:
			for id, obj := range u.Info.Defs {
				if id.Name == "inTest" && obj != nil {
					inTest = obj.Pkg().Path()
				}
			}
		case External:
			exported = usedFrom(u, "Exported")
		}
	})
	want := []checked{
		{"example.com/m/p", WithTests, "export_test.go p.go p_test.go"},
		{"example.com/m/p", External, "p_ext_test.go"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("checked %v, want %v", got, want)
	}
	if inTest != "example.com/m/p" {
		t.Errorf("the in-package test's inTest is declared in %q, want example.com/m/p", inTest)
	}
	if exported != "example.com/m/p" {
		t.Errorf("the external test's p.Exported is typed as %q's, want example.com/m/p's", exported)
	}
}

// A CHECK READS ONLY WHAT IT IS ASKED FOR: what the patterns import is export
// data and never checked, Select leaves a listed package unchecked, and a
// gate's own parse of a file is the tree the unit holds.
func TestATypeCheckReadsOnlyWhatItIsAskedFor(t *testing.T) {
	t.Parallel()
	root := typedModule(t)
	if got, want := runCheck(t, root, TypeCheck{Patterns: []string{"./r"}}, nil),
		[]checked{{"example.com/m/r", Package, "r.go"}}; !slices.Equal(got, want) {
		t.Errorf("checking ./r checked %v, want %v", got, want)
	}
	notP := func(p *Listed) bool { return p.ImportPath != "example.com/m/p" }
	if got, want := runCheck(t, root, TypeCheck{Select: notP}, nil), []checked{
		{"example.com/m/q", Package, "q.go"},
		{"example.com/m/r", Package, "r.go"},
	}; !slices.Equal(got, want) {
		t.Errorf("checking all but p checked %v, want %v", got, want)
	}

	fset := token.NewFileSet()
	own := map[*ast.File]bool{}
	parse := func(filename string) (*ast.File, error) {
		f, err := parser.ParseFile(fset, filename, nil, parser.ParseComments)
		own[f] = true
		return f, err
	}
	var foreign int
	runCheck(t, root, TypeCheck{Fset: fset, Parse: parse, Patterns: []string{"./q"},
		Info: func() *types.Info { return &types.Info{Uses: map[*ast.Ident]types.Object{}} }},
		func(u *Unit) {
			for _, f := range u.Files {
				if !own[f] {
					foreign++
				}
			}
		})
	if foreign > 0 {
		t.Errorf("%d files of the unit are not the trees the gate's own parse returned", foreign)
	}
}

// A TEST BINARY THAT DOES NOT COMPILE ITS PACKAGE AGAIN LINKS THE PLAIN ONE:
// p with no in-package test files has no `p [p.test]`, so its external tests
// and every package they import name one p, the export data's — and q, which
// imports p and hands back a p.T, is plain export data too. Checking the
// external tests against p built from source would give them two p.T types,
// and the hand-over between them would not type-check.
func TestATypeCheckWithTestsReadsAPlainPackageWhereNoTestCompilesItAgain(t *testing.T) {
	t.Parallel()
	root := layout(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.25\n",
		"p/p.go": "package p\n\ntype T struct{}\n\nfunc Take(T) {}\n",
		"p/p_ext_test.go": "package p_test\n\nimport (\n\t\"testing\"\n\n" +
			"\t\"example.com/m/p\"\n\t\"example.com/m/q\"\n)\n\n" +
			"func TestExt(t *testing.T) { p.Take(q.Make()) }\n",
		"q/q.go": "package q\n\nimport \"example.com/m/p\"\n\nfunc Make() p.T { return p.T{} }\n",
	})
	got := runCheck(t, root, TypeCheck{Tests: true, Patterns: []string{"./p"}}, nil)
	want := []checked{
		{"example.com/m/p", WithTests, "p.go"},
		{"example.com/m/p", External, "p_ext_test.go"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("checked %v, want %v", got, want)
	}
}

// A GATE'S BODIES ARE THE ONES IT NAMES, AND THE REST OF THE UNIT STILL HOLDS
// TOGETHER: what a named file's bodies use is recorded, across the files left
// to their signatures, whose bodies are not read, and a file whose import only
// a body uses, whose init or whose generic function go/types will not read
// without a body is no error.
//
// Mutation: read every body, and the one that does not type-check fails the
// run; leave out a generic function's or an init's, or keep the check for
// unused imports, and go/types refuses other.go.
func TestATypeCheckReadsOnlyTheBodiesAskedFor(t *testing.T) {
	t.Parallel()
	root := layout(t, map[string]string{
		"go.mod":    "module example.com/m\n\ngo 1.25\n",
		"p/read.go": "package p\n\nfunc Read() int { return other() + first([]int{1}) }\n",
		"p/other.go": "package p\n\nimport \"strconv\"\n\n" +
			"func other() int { n, _ := strconv.Atoi(\"1\"); return n }\n\n" +
			"func first[T any](s []T) T { return s[0] }\n\nfunc init() { _ = other() }\n",
		"p/broken.go": "package p\n\nfunc broken() int { return \"not an int\" }\n",
	})
	read := func(filename string) bool { return filepath.Base(filename) == "read.go" }
	var other, atoi string
	got := runCheck(t, root, TypeCheck{Bodies: read}, func(u *Unit) {
		other, atoi = usedFrom(u, "other"), usedFrom(u, "Atoi")
	})
	if want := []checked{{"example.com/m/p", Package, "broken.go other.go read.go"}}; !slices.Equal(got, want) {
		t.Errorf("checked %v, want %v", got, want)
	}
	if other != "example.com/m/p" {
		t.Errorf("read.go's use of other is recorded as %q's, want example.com/m/p's", other)
	}
	if atoi != "" {
		t.Errorf("other.go's body was read: its Atoi is recorded as %q's", atoi)
	}
}

// A PACKAGE A TEST BINARY COMPILES AGAIN IS READ FOR ITS DECLARATIONS ALONE:
// it is checked for the external tests that import it and judged by nobody,
// so q's body, which does not type-check, is never read.
//
// Mutation: check it bodies and all, and the run fails on q.
func TestATypeCheckReadsAPackageCompiledAgainForItsDeclarations(t *testing.T) {
	t.Parallel()
	root := typedModule(t)
	if err := os.WriteFile(filepath.Join(root, "q", "q.go"), []byte("package q\n\nimport \"example.com/m/p\"\n\n"+
		"func Use(t p.T) p.T { return \"not a T\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := runCheck(t, root, TypeCheck{Tests: true, Patterns: []string{"./p"}}, nil)
	want := []checked{
		{"example.com/m/p", WithTests, "export_test.go p.go p_test.go"},
		{"example.com/m/p", External, "p_ext_test.go"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("checked %v, want %v", got, want)
	}
}

// EXPORT DATA IS ASKED FOR ONCE A RUN, however many units, a package's own
// tests included, import something no unit before them did: each call reads
// the whole graph below what it is asked for, so one per unit made a gate over
// most of the module take minutes.
//
// Not parallel: it names the run's go in CREWLET_GO, a script that counts.
//
// Mutation: ask for each unit's imports as it is checked, and go list is
// asked for export data once for each of the three; ask without a's test's,
// and it has none for testing.
func TestATypeCheckAsksForExportDataOnce(t *testing.T) {
	goCmd, err := toolchain()
	if err != nil {
		t.Fatal(err)
	}
	root := layout(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.25\n",
		"a/a.go": "package a\n\nimport \"errors\"\n\nvar A = errors.New(\"a\")\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\n" +
			"func TestA(t *testing.T) { t.Log(A) }\n",
		"b/b.go": "package b\n\nimport \"strconv\"\n\nvar B = strconv.Itoa(1)\n",
		"c/c.go": "package c\n\nimport \"unicode/utf8\"\n\nvar C = utf8.RuneError\n",
	})
	dir := t.TempDir()
	calls, counting := filepath.Join(dir, "calls"), filepath.Join(dir, "go")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >>'%s'\nexec '%s' \"$@\"\n", calls, goCmd)
	if err := os.WriteFile(counting, []byte(script), 0o700); err != nil { //nolint:gosec // run as the go command
		t.Fatal(err)
	}
	t.Setenv("CREWLET_GO", counting)

	if got := runCheck(t, root, TypeCheck{Tests: true}, nil); len(got) != 3 {
		t.Fatalf("checked %v, want one unit of each of a, b and c", got)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	var exports int
	for line := range strings.Lines(string(log)) {
		if strings.Contains(line, " -export ") {
			exports++
		}
	}
	if exports != 1 {
		t.Errorf("go list was asked for export data %d times, want once:\n%s", exports, log)
	}
}

// A CHECK BUILDS ONLY WHAT WHAT IT CHECKS IMPORTS: export data is asked for
// what the units checked import, never for the whole module, so a gate
// judging a few packages does not compile the rest, and a package nothing
// checked imports, here one that does not compile, costs it nothing.
//
// Mutation: ask go list for the whole module's export data up front, and the
// check of r fails on x.
func TestATypeCheckBuildsOnlyWhatItChecksImports(t *testing.T) {
	t.Parallel()
	root := typedModule(t)
	if err := os.MkdirAll(filepath.Join(root, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "x", "x.go"),
		[]byte("package x\n\nvar X int = \"not an int\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	onlyR := func(p *Listed) bool { return p.ImportPath == "example.com/m/r" }
	if got, want := runCheck(t, root, TypeCheck{Select: onlyR}, nil),
		[]checked{{"example.com/m/r", Package, "r.go"}}; !slices.Equal(got, want) {
		t.Errorf("checking r beside a package that does not compile checked %v, want %v", got, want)
	}
}
