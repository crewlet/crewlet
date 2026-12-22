package sourcetree

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
)

// Listed is one package of the module as `go list` answers it for this
// platform: where its files are, and which of them each part of it compiles.
type Listed struct {
	// ImportPath is the package's own path, never a test variant's
	// bracketed name.
	ImportPath string
	// Dir is the package's directory, absolute.
	Dir string
	// GoFiles are the package's non-test files, TestGoFiles its in-package
	// test files and XTestGoFiles its external test package's, each a name
	// in Dir and only what this platform builds.
	GoFiles, TestGoFiles, XTestGoFiles []string

	// imports, testImports and xtestImports are what each part's files
	// import, as go list answers them: what the check needs export data of.
	imports, testImports, xtestImports []string
}

// Part is which files of a package a [Unit] type-checked.
type Part int

const (
	// Package is the package's non-test files: what an importer compiles
	// against.
	Package Part = iota
	// WithTests is the package with its in-package test files, as its test
	// binary compiles it.
	WithTests
	// External is the package's external test package (package p_test),
	// against the package as its test binary compiles it.
	External
)

// TypeCheck says what a gate type-checks of the module's own source, with the
// standard library alone: [TypeCheck.Run] asks `go list -export -deps` for the
// export data of the plain packages what it checks imports, and nothing else,
// and type-checks each one from source against it.
type TypeCheck struct {
	// Fset positions every file the check parses. Required.
	Fset *token.FileSet
	// Patterns are the packages to check, as `go list` reads them from the
	// root: "./..." when empty. Everything they import is read from export
	// data and never checked.
	Patterns []string
	// Tests checks each package as its test binary compiles it: one [Unit]
	// of the package with its in-package test files ([WithTests]) and one of
	// its external test package ([External]), in place of the package
	// alone. Without it each package is one [Package] unit.
	Tests bool
	// Select, when set, says which listed packages are checked; the others
	// are read only as export data. A gate that judges part of the module
	// leaves the rest unparsed.
	Select func(*Listed) bool
	// Parse reads one file of a unit, by its absolute path; nil parses it
	// with [parser.SkipObjectResolution] into Fset. A gate that has parsed
	// the file already hands back its own tree, parsed into the same Fset.
	Parse func(filename string) (*ast.File, error)
	// Bodies says which files, by absolute path, a unit's function bodies
	// are checked in; nil checks every one. A body is most of what a check
	// costs and no other file sees into it, so a gate that judges some files
	// leaves the others' functions to their signatures: the record says
	// nothing of what is in them.
	Bodies func(filename string) bool
	// Info makes the record each unit is checked into; nil records Types,
	// Defs and Uses.
	Info func() *types.Info
}

// Unit is one set of files type-checked together.
type Unit struct {
	Package *Listed
	Part    Part
	Files   []*ast.File
	Types   *types.Package
	Info    *types.Info
}

// listedJSON is the part of `go list -json` the check reads.
type listedJSON struct {
	ImportPath   string
	Dir          string
	Export       string
	ForTest      string
	DepOnly      bool
	Module       *struct{ Main bool }
	GoFiles      []string
	TestGoFiles  []string
	XTestGoFiles []string
	Imports      []string
	TestImports  []string
	XTestImports []string
	Error        *struct{ Err string }
}

// Run type-checks the packages of the module rooted at root (which must hold
// its go.mod), handing each unit to each: a package after every module package
// it imports, its in-package tests before its external test package. An error
// from each ends the run. Export data is the BUILD CACHE'S ([buildFlags]);
// [internal/sourcetree/decltype] is the road for a gate that cannot afford to
// build what the judged packages import.
//
// A TEST BINARY IS ITS OWN WORLD: in-package tests are checked against plain
// export data (Go refuses one importing what imports the package); the
// external test package against the TEST VARIANT `p [p.test]` and each
// importer's `q [p.test]`, BUILT FROM SOURCE, never compiled for export data:
// `go list -export -test` does so for every package (390 s cold for 52).
func (c TypeCheck) Run(root string, each func(*Unit) error) error {
	if c.Fset == nil {
		return errors.New("sourcetree: a TypeCheck positions what it parses in a FileSet, and none was given")
	}
	goCmd, err := toolchain()
	if err != nil {
		return err
	}
	listed, binaries, err := c.list(goCmd, root)
	if err != nil {
		return err
	}
	if c.Select != nil {
		listed = slices.DeleteFunc(listed, func(p *Listed) bool { return !c.Select(p) })
	}
	exports, err := exportData(goCmd, root, needs(listed))
	if err != nil {
		return err
	}
	parse := c.Parse
	if parse == nil {
		parse = func(filename string) (*ast.File, error) {
			return parser.ParseFile(c.Fset, filename, nil, parser.SkipObjectResolution)
		}
	}
	newInfo := c.Info
	if newInfo == nil {
		newInfo = func() *types.Info {
			return &types.Info{Types: map[ast.Expr]types.TypeAndValue{},
				Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
		}
	}
	// ONE IMPORTER FOR THE WHOLE RUN: a package read from export data is
	// one *types.Package wherever it is imported, so a time.Time the
	// in-package unit types is the external package's time.Time too.
	plain := exportImporter(c.Fset, exports)
	check := func(p *Listed, path string, names []string, imports types.Importer,
		info *types.Info) (*types.Package, []*ast.File, error) {
		files := make([]*ast.File, 0, len(names))
		read := make([]*ast.File, 0, len(names))
		for _, name := range names {
			filename := filepath.Join(p.Dir, name)
			f, err := parse(filename)
			if err != nil {
				return nil, nil, fmt.Errorf("sourcetree: parsing %s: %w", filename, err)
			}
			files = append(files, f)
			if c.Bodies != nil && !c.Bodies(filename) {
				f = signatures(f)
			}
			read = append(read, f)
		}
		// WITH NO RECORD TO FILL, A PACKAGE IS CHECKED FOR ITS IMPORTERS
		// ALONE, and an importer reads declarations, never a body. An import
		// only a body left out uses is not an unused one.
		pkg, err := (&types.Config{Importer: imports, IgnoreFuncBodies: info == nil,
			DisableUnusedImportCheck: c.Bodies != nil}).Check(path, c.Fset, read, info)
		if err != nil {
			return nil, nil, fmt.Errorf("sourcetree: type-checking %s: %w", path, err)
		}
		return pkg, files, nil
	}
	unit := func(p *Listed, part Part, path string, names []string,
		imports types.Importer) (*types.Package, error) {
		if len(names) == 0 {
			return nil, nil
		}
		info := newInfo()
		pkg, files, err := check(p, path, names, imports, info)
		if err != nil {
			return nil, err
		}
		return pkg, each(&Unit{Package: p, Part: part, Files: files, Types: pkg, Info: info})
	}
	for _, p := range listed {
		if !c.Tests {
			if _, err := unit(p, Package, p.ImportPath, p.GoFiles, plain); err != nil {
				return err
			}
			continue
		}
		withTests := append(append([]string(nil), p.GoFiles...), p.TestGoFiles...)
		variant, err := unit(p, WithTests, p.ImportPath, withTests, plain)
		if err != nil {
			return err
		}
		if len(p.XTestGoFiles) == 0 {
			continue
		}
		binary := binaryImporter{built: map[string]*types.Package{}, plain: plain}
		tb := binaries[p.ImportPath]
		if tb != nil && tb.self && variant != nil {
			// Only where go list says the binary compiles p again: without
			// in-package test files it links plain p, which a package read
			// from export data and handed to the external tests names too.
			binary.built[p.ImportPath] = variant
		}
		var again []*Listed
		if tb != nil {
			again = tb.again
		}
		for _, q := range again {
			pkg, _, err := check(q, q.ImportPath, q.GoFiles, binary, nil)
			if err != nil {
				return fmt.Errorf("%w (compiled again for %s's test binary)", err, p.ImportPath)
			}
			binary.built[q.ImportPath] = pkg
		}
		// The package under test is one of what the external package
		// imports, read from export data where the binary links it plain.
		if _, err := unit(p, External, p.ImportPath+"_test", p.XTestGoFiles, binary); err != nil {
			return err
		}
	}
	return nil
}

// signatures is f with every function's body left out but an init's and a
// generic function's, which go/types refuses to read without one. Everything
// else is f's own nodes, so what is recorded of them is recorded of f.
func signatures(f *ast.File) *ast.File {
	out := *f
	out.Decls = slices.Clone(f.Decls)
	for i, d := range out.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Type.TypeParams == nil && fn.Name.Name != "init" {
			bare := *fn
			bare.Body = nil
			out.Decls[i] = &bare
		}
	}
	return &out
}

// binaryImporter is a test binary's importer: a package the binary compiles
// again, which the run built from source, and every other package from the
// run's export data.
type binaryImporter struct {
	built map[string]*types.Package
	plain types.Importer
}

func (b binaryImporter) Import(path string) (*types.Package, error) {
	if pkg := b.built[path]; pkg != nil {
		return pkg, nil
	}
	return b.plain.Import(path)
}

// testBinary is what go list says one package's test binary compiles again.
type testBinary struct {
	// self is whether it compiles the package under test again, `p
	// [p.test]`, with its in-package test files.
	self bool
	// again is every other package it compiles again, `q [p.test]`, each a
	// package that imports p, in dependency order.
	again []*Listed
}

// exportImporter reads a package from the export data go list answered for
// it.
func exportImporter(fset *token.FileSet, exports map[string]string) types.Importer {
	return importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		file := exports[path]
		if file == "" {
			return nil, fmt.Errorf("sourcetree: go list gave no export data for %s", path)
		}
		return os.Open(file) //nolint:gosec // a path go list answered for the build cache
	})
}

// needs is every package the listed packages import, their tests included: with
// what those import, all the run reads export data of, and so all it builds. A
// package a test binary compiles again is one the tests reach, so what it
// imports is among them.
func needs(listed []*Listed) []string {
	var paths []string
	for _, p := range listed {
		for _, imports := range [][]string{p.imports, p.testImports, p.xtestImports} {
			for _, path := range imports {
				path, _, _ = strings.Cut(path, " ") // "q [p.test]" is q compiled again
				if path != "unsafe" && path != "C" {
					paths = append(paths, path)
				}
			}
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// exportData asks go list for the export data of every package in paths and of
// what they import, by import path. ONCE FOR THE RUN: every call reads the
// whole graph below what it is asked for, two CPU-seconds and more in this
// module, so a call per unit is most of what a gate over it costs. A package
// go list could not compile is answered with none, which the importer names.
func exportData(goCmd, root string, paths []string) (map[string]string, error) {
	files := map[string]string{}
	if len(paths) == 0 {
		return files, nil
	}
	answer, err := goList(goCmd, root, append([]string{"-export", "-json=ImportPath,Export"}, paths...))
	if err != nil {
		return nil, err
	}
	for _, p := range answer {
		files[p.ImportPath] = p.Export
	}
	return files, nil
}

// toolchain is THE TOOLCHAIN THAT BUILT THIS BINARY, because this binary's
// go/types may not read another go's export data: the Makefile's
// (CREWLET_GO), or GOROOT's. Neither found is fatal rather than a guess at
// PATH's; a plain `go test` sets neither, so the caller names its go in
// CREWLET_GO.
func toolchain() (string, error) {
	if goCmd := os.Getenv("CREWLET_GO"); goCmd != "" {
		return goCmd, nil
	}
	goroot := os.Getenv("GOROOT")
	if goroot == "" {
		return "", errors.New("sourcetree: neither CREWLET_GO nor GOROOT names the " +
			"toolchain that built this test: run it through make, which exports CREWLET_GO, " +
			"or set CREWLET_GO to the go command that built it")
	}
	return filepath.Join(goroot, "bin", "go"), nil
}

// list asks go list, building nothing, for the packages under c.Patterns and
// everything they import: the module's packages the patterns name, in
// dependency order, each with what its parts import; and, with c.Tests, the
// packages each test binary compiles again, by package under test, in
// dependency order (the package and its external test package left out, but
// its being compiled again recorded). Export data is asked for after, of what
// the selected packages' units import alone ([needs]).
func (c TypeCheck) list(goCmd, root string) ([]*Listed, map[string]*testBinary, error) {
	patterns := c.Patterns
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	fields := "-json=ImportPath,Dir,ForTest,DepOnly,Module,GoFiles,TestGoFiles,XTestGoFiles," +
		"Imports,TestImports,XTestImports,Error"
	var first []string
	if c.Tests {
		first = []string{"-test"}
	}
	answer, err := goList(goCmd, root, append(append(first, fields), patterns...))
	if err != nil {
		return nil, nil, err
	}
	var listed []*Listed
	binaries := map[string]*testBinary{}
	for _, p := range answer {
		path, _, recompiled := strings.Cut(p.ImportPath, " ")
		switch {
		case recompiled && p.ForTest != "":
			// "q [p.test]": q compiled again for p's test binary. p's own
			// variant is the in-package unit and p_test the External one.
			tb := binaries[p.ForTest]
			if tb == nil {
				tb = &testBinary{}
				binaries[p.ForTest] = tb
			}
			switch path {
			case p.ForTest:
				tb.self = true
			case p.ForTest + "_test":
			default:
				tb.again = append(tb.again, &Listed{ImportPath: path, Dir: p.Dir, GoFiles: p.GoFiles,
					imports: p.Imports})
			}
			continue
		case recompiled || strings.HasSuffix(p.ImportPath, ".test"):
			continue
		}
		if p.DepOnly || p.Module == nil || !p.Module.Main {
			continue
		}
		l := &Listed{ImportPath: path, Dir: p.Dir, GoFiles: p.GoFiles, imports: p.Imports}
		if c.Tests {
			l.TestGoFiles, l.XTestGoFiles = p.TestGoFiles, p.XTestGoFiles
			l.testImports, l.xtestImports = p.TestImports, p.XTestImports
		}
		if len(l.GoFiles)+len(l.TestGoFiles)+len(l.XTestGoFiles) == 0 {
			// A directory this platform builds nothing of: go list -e
			// says so in its Error, and there is nothing to check.
			continue
		}
		if p.Error != nil {
			return nil, nil, fmt.Errorf("sourcetree: go list could not load %s: %s", path, p.Error.Err)
		}
		listed = append(listed, l)
	}
	return listed, binaries, nil
}

// goList runs `go list -e -deps` with args, then this binary's build flags,
// then the patterns args ends with, from root, and decodes its answer.
func goList(goCmd, root string, args []string) ([]listedJSON, error) {
	// Every flag comes before the first argument that does not start with
	// a dash, and the build flags after them, then "--" and the patterns.
	at := 0
	for at < len(args) && strings.HasPrefix(args[at], "-") {
		at++
	}
	full := append([]string{"list", "-e", "-deps"}, args[:at]...)
	full = append(full, buildFlags()...)
	full = append(append(full, "--"), args[at:]...)
	cmd := exec.CommandContext(context.Background(), goCmd, full...) //nolint:gosec // the toolchain that built this test
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("sourcetree: go list: %w\n%s", err, stderr.String())
	}
	var answer []listedJSON
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedJSON
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			return answer, nil
		} else if err != nil {
			return nil, fmt.Errorf("sourcetree: reading go list's answer: %w", err)
		}
		answer = append(answer, p)
	}
}

// buildFlags are the flags this test binary was built with that change what
// is compiled, so go list answers from the compiles the run already made
// rather than building the module again.
func buildFlags() []string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return nil
	}
	var flags []string
	for _, s := range info.Settings {
		switch s.Key {
		case "-race":
			if s.Value == "true" {
				flags = append(flags, "-race")
			}
		case "-tags":
			flags = append(flags, "-tags="+s.Value)
		}
	}
	return flags
}
