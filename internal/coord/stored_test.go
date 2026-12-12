package coord_test

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

const coordPath = "github.com/crewlet/crewlet/internal/coord"

// A STAMP IS JUDGED ONLY AGAINST ITS OWN BUCKET'S CLOCK, and the compiler keeps
// it (ADR-0210): a stamp of one bucket judged against another's clock, against
// a raw time, converted to another bucket's, or a bucket declared outside the
// package, does not type-check, and the control beside them does.
func TestAStampIsJudgedOnlyAgainstItsOwnBucketsClock(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	var pkg *types.Package
	err := sourcetree.TypeCheck{
		Fset: fset, Patterns: []string{"./internal/coord"},
		Select: func(p *sourcetree.Listed) bool { return p.ImportPath == coordPath },
	}.Run(sourcetree.Root(t), func(u *sourcetree.Unit) error {
		pkg = u.Types
		return nil
	})
	if err != nil || pkg == nil {
		t.Fatalf("type-check %s: %v", coordPath, err)
	}
	for _, tc := range []struct {
		name, body string
		// refused is what the type error says, empty for a snippet that
		// must compile.
		refused string
	}{
		{"control: a stamp judged against its own bucket's clock", `
			var s coord.Stored[coord.InPositions]
			var n coord.StoreNow[coord.InPositions]
			_ = s.StoodFor(n, time.Minute) || s.Until(n, time.Minute) > 0 || s.Before(s)`, ""},
		{"a stamp judged against another bucket's clock", `
			var s coord.Stored[coord.InMailboxes]
			var n coord.StoreNow[coord.InPositions]
			_ = s.StoodFor(n, time.Minute)`, "cannot use"},
		{"two buckets' stamps ordered", `
			var a coord.Stored[coord.InMailboxes]
			var b coord.Stored[coord.InDeliveries]
			_ = a.Before(b)`, "cannot use"},
		{"a stamp judged against a raw time", `
			var s coord.Stored[coord.InPositions]
			_ = s.StoodFor(time.Now(), time.Minute)`, "cannot use"},
		{"a stamp converted to another bucket's", `
			_ = coord.Stored[coord.InClaims](coord.Stored[coord.InSpends]{})`, "cannot convert"},
		{"a stamp subtracted by hand", `
			var s coord.Stored[coord.InPositions]
			_ = s.Sub(time.Now())`, "has no field or method Sub"},
		{"a bucket declared outside the package", `
			type mine struct{}
			_ = coord.Stored[mine]{}`, "does not satisfy"},
	} {
		err := checkStoredSnippet(fset, pkg, tc.body)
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

// A MISSING STAMP OR CLOCK HAS STOOD FOR NOTHING. A write's answer carries no
// stamp, and a reader that judged it would read it as older than any window: a
// send claim it had just taken would read as dead and be taken over. A clock
// nothing read lets nothing stand. A stamp stands once d has passed on its
// bucket's clock, not a nanosecond before, and its age is never negative: a
// stamp past the clock read (a failover to a leader behind) has stood nothing.
//
// Mutation: let Age go negative, or count a missing stamp's age from zero
// time, and this is red.
func TestAMissingStampOrClockHasStoodForNothing(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 6, 7, 42, 13, 0, time.UTC)
	now := coord.StoreNowOn[coord.InPositions](at)
	window := time.Hour
	cases := map[string]struct {
		stored coord.Stored[coord.InPositions]
		now    coord.StoreNow[coord.InPositions]
		stood  bool
		left   time.Duration
		age    time.Duration
	}{
		"no stamp":                     {now: now, left: window},
		"no clock":                     {stored: coord.StoredOn[coord.InPositions](at.Add(-2 * window)), left: window},
		"stamped the window ago":       {stored: coord.StoredOn[coord.InPositions](at.Add(-window)), now: now, stood: true, age: window},
		"stamped a nanosecond later":   {stored: coord.StoredOn[coord.InPositions](at.Add(-window + 1)), now: now, left: 1, age: window - 1},
		"stamped a minute ago":         {stored: coord.StoredOn[coord.InPositions](at.Add(-time.Minute)), now: now, left: window - time.Minute, age: time.Minute},
		"stamped after the clock read": {stored: coord.StoredOn[coord.InPositions](at.Add(time.Minute)), now: now, left: window + time.Minute},
	}
	for name, c := range cases {
		if got := c.stored.StoodFor(c.now, window); got != c.stood {
			t.Errorf("%s: StoodFor = %v, want %v", name, got, c.stood)
		}
		if got := c.stored.Until(c.now, window); got != c.left {
			t.Errorf("%s: Until = %v, want %v", name, got, c.left)
		}
		if got := c.stored.Age(c.now); got != c.age {
			t.Errorf("%s: Age = %v, want %v", name, got, c.age)
		}
	}
}

// A STAMP KEEPS A RECORD'S BYTES: it encodes as time.Time does, so a record
// retyped from a time carries the same JSON, and decodes in UTC, so a stamp
// read back equals the one a backend minted.
func TestAStampEncodesAsTheTimeItHolds(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 6, 7, 42, 13, 5, time.FixedZone("x", 3600))
	want, err := json.Marshal(at.UTC())
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(coord.StoredOn[coord.InMailboxes](at))
	if err != nil || string(got) != string(want) {
		t.Fatalf("encoded %s, %v; want %s", got, err, want)
	}
	raw, err := json.Marshal(at)
	if err != nil {
		t.Fatal(err)
	}
	var back coord.Stored[coord.InMailboxes]
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Equal(coord.StoredOn[coord.InMailboxes](at)) || back.Shown().Location() != time.UTC {
		t.Errorf("decoded %v, want %v in UTC", back, at.UTC())
	}
}

// checkStoredSnippet type-checks body inside a function against pkg and the
// packages pkg itself imports, so both name one time.Duration.
func checkStoredSnippet(fset *token.FileSet, pkg *types.Package, body string) error {
	src := fmt.Sprintf("package snippet\n\nimport (\n\t\"time\"\n\n\t%q\n)\n\n"+
		"var _ = time.Second\n\nfunc judge() {%s\n}\n", coordPath, body)
	f, err := parser.ParseFile(fset, "snippet.go", src, parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	imports := map[string]*types.Package{coordPath: pkg}
	for _, imported := range pkg.Imports() {
		imports[imported.Path()] = imported
	}
	var first error
	conf := types.Config{
		Importer: storedImporter(func(path string) (*types.Package, error) {
			if p := imports[path]; p != nil {
				return p, nil
			}
			return nil, fmt.Errorf("the snippet imports %s, which coord does not", path)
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

type storedImporter func(string) (*types.Package, error)

func (f storedImporter) Import(path string) (*types.Package, error) { return f(path) }
