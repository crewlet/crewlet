package metaterm

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const fixtureRoot = "testdata/fixture"

// fixtureScan is the fixture module's scan, taken once for its cases.
var fixtureScan = sync.OnceValues(func() (*Report, error) {
	abs, err := filepath.Abs(fixtureRoot)
	if err != nil {
		return nil, err
	}
	return Scan(abs)
})

// wanted is what the fixture's comments say the scan finds: each counted
// request a trailing `// want <method>` names, and each refused marker on the
// line under a `// want-refused`.
func wanted(t *testing.T) (sites, refused []string) {
	t.Helper()
	err := filepath.WalkDir(fixtureRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(fixtureRoot, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for i, line := range strings.Split(string(src), "\n") {
			if strings.TrimSpace(line) == "// want-refused" {
				refused = append(refused, fmt.Sprintf("%s:%d", rel, i+2))
			} else if _, method, ok := strings.Cut(line, "// want "); ok {
				sites = append(sites, fmt.Sprintf("%s:%d: %s", rel, i+1, strings.TrimSpace(method)))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(sites)
	slices.Sort(refused)
	return sites, refused
}

// THE SCAN COUNTS EXACTLY WHAT ITS CLASS NAMES, WHERE NO TERM IS SEEN, in a
// module built for it (testdata/fixture, its nats client a stand-in): a
// request the class names, through any of its declaring types, an embedding
// or a method value, is counted; a message's read or write, a test's file and
// a test-support package's are not; a request inside a context-taking literal
// handed to a jsprovision helper, or to a runner that hands it on whole, is
// not, and one in a callback beside it, in a literal handed to a function that
// also calls it, or in a named function value, is.
//
// Mutations: count every method of a declaring type; cover every literal
// argument of a helper; take a runner whose parameter is also called; drop
// the test-support rule.
func TestTheScanCountsWhatItsClassNamesWhereNoTermIsSeen(t *testing.T) {
	t.Parallel()
	r, err := fixtureScan()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := wanted(t)
	var got []string
	for _, s := range r.Sites {
		got = append(got, s.String())
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the scan counted\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

// A MARKER COVERS ONE LINE, NAMES A REASON AND COVERS A REQUEST: trailing
// code it covers that code's line, alone the line under it; one with no
// reason, one covering no request, and a misspelling of it are refused.
//
// Mutations: let a marker alone cover its own line; accept one with no
// reason; drop the stale check.
func TestAMarkerCoversOneLineWithAReasonAndARequest(t *testing.T) {
	t.Parallel()
	r, err := fixtureScan()
	if err != nil {
		t.Fatal(err)
	}
	_, want := wanted(t)
	var got []string
	for _, refused := range r.Refused {
		at, _, _ := strings.Cut(refused, ": ")
		got = append(got, at)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the scan refused\n\t%s\nwant refusals at\n\t%s", strings.Join(r.Refused, "\n\t"),
			strings.Join(want, "\n\t"))
	}
}

// AN INVENTORY ENTRY MATCHES ITS FILE'S COUNT EXACTLY: a count above it is
// refused with every site, one below it or a file with none is told to lower
// or delete its entry, so the inventory only shrinks.
func TestAnInventoryEntryMatchesItsFilesCountExactly(t *testing.T) {
	t.Parallel()
	r := &Report{Sites: []Site{{File: "a.go", Line: 3, Method: "m"}, {File: "a.go", Line: 9, Method: "m"},
		{File: "b.go", Line: 1, Method: "m"}}}
	cases := []struct {
		name string
		inv  map[string]int
		want []string
	}{
		{"exact", map[string]int{"a.go": 2, "b.go": 1}, nil},
		{"over", map[string]int{"a.go": 1, "b.go": 1}, []string{"a.go holds 2"}},
		{"under", map[string]int{"a.go": 3, "b.go": 1}, []string{"lower its entry in allowed.go to 2"}},
		{"stale", map[string]int{"a.go": 2, "b.go": 1, "c.go": 1}, []string{"c.go holds no metadata request"}},
	}
	for _, c := range cases {
		got := againstInventory(r, c.inv)
		if len(got) != len(c.want) {
			t.Errorf("%s: %d problem(s) %q, want %d", c.name, len(got), got, len(c.want))
			continue
		}
		for i, w := range c.want {
			if !strings.Contains(got[i], w) {
				t.Errorf("%s: %q does not say %q", c.name, got[i], w)
			}
		}
	}
}
