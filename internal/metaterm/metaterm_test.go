package metaterm

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// moduleScan is the module's own scan, taken once for the suite.
var moduleScan = sync.OnceValues(func() (*Report, error) {
	root, err := sourcetree.ModuleRoot()
	if err != nil {
		return nil, err
	}
	return Scan(root)
})

// EVERY METADATA REQUEST GOES THROUGH A TERM'S HELPER OR NAMES ITS BOUND
// (#2482). A stream's or consumer's create, update, delete, purge or info is
// file-store work a loaded member takes seconds over; asked with no deadline
// it waits the client's request term, five seconds, and fails as an outage
// while the member is still at it (#2468). Each one outside the inventory is
// refused with its place; each file's count must match its entry exactly.
func TestEveryMetadataRequestGoesThroughATermsHelperOrNamesItsBound(t *testing.T) {
	t.Parallel()
	r, err := moduleScan()
	if err != nil {
		t.Fatal(err)
	}
	if r.Packages == 0 {
		t.Fatal("the scan judged no package")
	}
	for _, refused := range r.Refused {
		t.Error(refused)
	}
	for _, problem := range againstInventory(r, inventory) {
		t.Error(problem)
	}
}

// againstInventory is every way r's counts differ from inv, each saying what
// to do.
func againstInventory(r *Report, inv map[string]int) []string {
	counts := r.Counts()
	byFile := map[string][]string{}
	for _, s := range r.Sites {
		byFile[s.File] = append(byFile[s.File], s.String())
	}
	var out []string
	for _, file := range slices.Sorted(maps.Keys(counts)) {
		got, want := counts[file], inv[file]
		switch {
		case got > want:
			out = append(out, fmt.Sprintf("%s holds %d metadata request(s) the inventory holds %d of. A "+
				"request reaches the member with the client's five-second request term unless it "+
				"is a function literal handed to a jsprovision helper (Read, ReadWith or ReadBounded "+
				"for a read; Place or Ask at AskTerm for a write) or its line is marked %s <why "+
				"its bound is its real one>:\n\t%s", file, got, want, Marker,
				strings.Join(byFile[file], "\n\t")))
		case got < want:
			out = append(out, fmt.Sprintf("%s holds %d metadata request(s) and the inventory %d: "+
				"lower its entry in allowed.go to %d (delete it at 0)", file, got, want, got))
		}
	}
	for _, file := range slices.Sorted(maps.Keys(inv)) {
		if counts[file] == 0 {
			out = append(out, fmt.Sprintf("%s holds no metadata request the gate counts: delete its "+
				"entry in allowed.go", file))
		}
	}
	return out
}
