package fleettime_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

const fleettimePath = "github.com/crewlet/crewlet/internal/fleettime"

// THE POLARITY IS THE COMPILER'S TO KEEP: a snippet that hands one promise
// where another is wanted, or judges a stamp by hand, does not type-check, and
// the control beside them does. The package is type-checked from source
// (sourcetree.TypeCheck) and each snippet against it in memory.
func TestTheCompilerRefusesAStampWherePolarityWouldBreak(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	var pkg *types.Package
	err := sourcetree.TypeCheck{
		Fset: fset, Patterns: []string{"./internal/fleettime"},
		Select: func(p *sourcetree.Listed) bool { return p.ImportPath == fleettimePath },
	}.Run(sourcetree.Root(t), func(u *sourcetree.Unit) error {
		pkg = u.Types
		return nil
	})
	if err != nil || pkg == nil {
		t.Fatalf("type-check %s: %v", fleettimePath, err)
	}
	for _, tc := range []struct {
		name, body string
		// refused is what the type error says, empty for a snippet that
		// must compile.
		refused string
	}{
		{"control: each stamp judged by its own method", `
			var dl fleettime.Deadline = c.DeadlineIn(time.Minute)
			_ = dl.Plus(time.Second).Sooner(c.Started().Deadline(time.Hour)).Passed(c)
			_ = c.LapseIn(time.Minute).Passed(c)
			_ = c.Started().Older(c, time.Minute)
			_ = c.Proved().Fresh(c, time.Minute)`, ""},
		{"a lapse where a deadline is wanted", `
			var dl fleettime.Deadline = c.LapseIn(time.Minute)
			_ = dl`, "as fleettime.Deadline value"},
		{"a lapse converted to a deadline", `
			_ = fleettime.Deadline(c.LapseIn(time.Minute))`, "cannot convert"},
		{"a start where a proof is wanted", `
			var p fleettime.Proved = c.Started()
			_ = p`, "as fleettime.Proved value"},
		{"a start converted to a proof", `
			_ = fleettime.Proved(c.Started())`, "cannot convert"},
		{"a deadline compared by Before", `
			a, b := c.DeadlineIn(time.Minute), c.DeadlineIn(time.Hour)
			_ = a.Before(b)`, "has no field or method Before"},
		{"control: two starts ordered, and a start before a deadline", `
			a, b := c.Started(), c.Started()
			_ = a.After(b) || a.Before(b.Deadline(time.Minute)) || a.Ahead(c, time.Minute)`, ""},
		{"a start ordered against a raw time", `
			_ = c.Started().After(c.Started().Shown())`, "cannot use"},
		{"a start before another start", `
			a, b := c.Started(), c.Started()
			_ = a.Before(b)`, "cannot use"},
		{"control: the time left before a deadline", `
			_ = c.DeadlineIn(time.Minute).Until(c) > 0`, ""},
		{"a deadline compared by After", `
			a, b := c.DeadlineIn(time.Minute), c.DeadlineIn(time.Hour)
			_ = a.After(b)`, "has no field or method After"},
		{"control: two lapses ordered, and the time left before one", `
			a, b := c.LapseIn(time.Minute), c.LapseIn(time.Hour)
			_ = a.After(b) || a.Until(c) > 0`, ""},
		{"a lapse ordered against a deadline", `
			_ = c.LapseIn(time.Minute).After(c.DeadlineIn(time.Hour))`, "cannot use"},
		{"a lapse ordered against a raw time", `
			_ = c.LapseIn(time.Minute).After(c.LapseIn(time.Hour).Shown())`, "cannot use"},
		{"control: two proofs ordered, and a proof's age", `
			a, b := c.Proved(), c.ProvedAgo(time.Minute)
			_ = a.After(b) || a.Age(c) > 0`, ""},
		{"a proof ordered against a start", `
			_ = c.Proved().After(c.Started())`, "cannot use"},
		{"a proof ordered against a raw time", `
			_ = c.Proved().After(c.Proved().Shown())`, "cannot use"},
		{"a deadline ordered by <", `
			a, b := c.DeadlineIn(time.Minute), c.DeadlineIn(time.Hour)
			_ = a < b`, "operator < not defined"},
		{"a start subtracted by Sub", `
			a, b := c.Started(), c.Started()
			_ = a.Sub(b.Shown())`, "has no field or method Sub"},
		{"a deadline moved by Add", `
			_ = c.DeadlineIn(time.Minute).Add(time.Hour)`, "has no field or method Add"},
		{"control: a proof's window, the sooner of two lapses, a pinned clock", `
			_ = c.Proved().Lapse(time.Minute).Sooner(c.LapseIn(time.Hour)).Passed(c.Pinned())`, ""},
		{"a proof's window where a deadline is wanted", `
			var dl fleettime.Deadline = c.Proved().Lapse(time.Minute)
			_ = dl`, "as fleettime.Deadline value"},
		{"control: a stored lapse truncated and judged", `
			_ = fleettime.StoredLapse(c.LapseIn(time.Minute).Shown()).Truncate(time.Second).Passed(c)`, ""},
		{"a stored lapse where a deadline is wanted", `
			var dl fleettime.Deadline = fleettime.StoredLapse(c.LapseIn(time.Minute).Shown())
			_ = dl`, "as fleettime.Deadline value"},
		{"a lapse sooner than a deadline", `
			_ = c.LapseIn(time.Minute).Sooner(c.DeadlineIn(time.Hour))`, "cannot use"},
		{"control: two happenings ordered past their error", `
			a, _ := c.Happened(nil)
			b, _ := c.Happened(nil)
			_ = a.SurelyAfter(b) || a.Equal(b)`, ""},
		{"a happening ordered by After", `
			a, _ := c.Happened(nil)
			b, _ := c.Happened(nil)
			_ = a.After(b)`, "has no field or method After"},
		{"a happening ordered against a start", `
			a, _ := c.Happened(nil)
			_ = a.SurelyAfter(c.Started())`, "cannot use"},
		{"a happening converted to a start", `
			a, _ := c.Happened(nil)
			_ = fleettime.Started(a)`, "cannot convert"},
		{"a raw edge read off a clock", `
			_ = c.latest()`, "c.latest undefined"},
	} {
		err := checkSnippet(fset, pkg, tc.body)
		switch {
		case tc.refused == "" && err != nil:
			t.Errorf("%s: refused, want it to compile: %v", tc.name, err)
		case tc.refused != "" && err == nil:
			t.Errorf("%s: compiles, want it refused (%q)", tc.name, tc.refused)
		case tc.refused != "" && !strings.Contains(err.Error(), tc.refused):
			t.Errorf("%s: refused with %v, want %q", tc.name, err, tc.refused)
		}
	}
}

// checkSnippet type-checks body inside a function given c, a fleettime.Clock,
// against pkg and the time package pkg itself imports, so both name one
// time.Duration.
func checkSnippet(fset *token.FileSet, pkg *types.Package, body string) error {
	src := fmt.Sprintf("package snippet\n\nimport (\n\t\"time\"\n\n\t%q\n)\n\n"+
		"var _ = time.Second\n\nfunc judge(c fleettime.Clock) {%s\n}\n", fleettimePath, body)
	f, err := parser.ParseFile(fset, "snippet.go", src, parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	imports := map[string]*types.Package{fleettimePath: pkg}
	for _, imported := range pkg.Imports() {
		imports[imported.Path()] = imported
	}
	var first error
	conf := types.Config{
		Importer: importerFunc(func(path string) (*types.Package, error) {
			if p := imports[path]; p != nil {
				return p, nil
			}
			return nil, fmt.Errorf("the snippet imports %s, which fleettime does not", path)
		}),
		Error: func(err error) {
			if first == nil {
				first = err
			}
		},
	}
	_, _ = conf.Check("snippet", fset, []*ast.File{f}, nil)
	return first
}

type importerFunc func(string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }
