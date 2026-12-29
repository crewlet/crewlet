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

// A REQUEST THAT TAKES THE FIRST ANSWER IS FOUND WHEREVER IT STANDS: bare, in a
// literal handed to a term's helper, and on a line a marker names, which each
// settle how long it waits and not whose word it takes.
//
// Mutation: count none a helper or a marker covers.
func TestTheScanFindsEveryRequestThatTakesTheFirstAnswer(t *testing.T) {
	t.Parallel()
	r, err := fixtureScan()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range r.FirstAnswers {
		got = append(got, s.String())
	}
	for _, want := range []string{
		"internal/cases/bare/bare.go:16: jetstream.StreamManager.Stream",
		"internal/cases/bare/bare.go:17: jetstream.Stream.Info",
		"internal/cases/bare/bare.go:26: jetstream.KeyValue.Status",
		"internal/cases/helped/helped.go:15: jetstream.StreamManager.Stream",
		"internal/cases/marked/marked.go:14: jetstream.StreamManager.Stream",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("the scan missed %s; it found\n\t%s", want, strings.Join(got, "\n\t"))
		}
	}
	if stray := slices.IndexFunc(got, func(site string) bool {
		return !strings.Contains(site, ".go:") ||
			strings.Contains(site, "_test.go") || strings.Contains(site, "casestest") || strings.Contains(site, "AccountInfo")
	}); stray >= 0 {
		t.Errorf("the scan took %s for one", got[stray])
	}
}
