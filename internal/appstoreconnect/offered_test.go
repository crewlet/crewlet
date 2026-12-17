package appstoreconnect_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/growth"
)

// A METHOD ABOVE THE SEAT NAMES A TOOL TO ASK WITH ONLY WHERE THE SEAT IS
// OFFERED IT: the way up a read seat's refusal says names the comment tool and
// request_access from its call's offer, and neither for a seat of a company on
// another tracker or none, which holds neither.
//
// Mutation: hand the catalog no offer, and the seat offered both reads neither.
func TestTheWayUpNamesOnlyTheToolsTheSeatIsOffered(t *testing.T) {
	t.Parallel()
	p, _ := product(t, &store{}, "read", false)
	handle := "growth"
	tool, id := aboveRead(t, p.Catalog())
	asking := []string{"comment_on_work_item", "request_access"}
	for _, offered := range [][]string{asking, nil} {
		_, err := p.Run(t.Context(), growth.Call{ID: "call-1", Handle: handle, Turn: "turn-1", Tool: tool,
			Args: map[string]any{"operation": id}, Offered: offered})
		var r *growth.Refusal
		if !errors.As(err, &r) || !strings.Contains(r.Said, ", in words") {
			t.Fatalf("%s through %s answered %v, want the way up", id, tool, err)
		}
		for _, name := range asking {
			if strings.Contains(r.Said, name) != slices.Contains(offered, name) {
				t.Errorf("offered %v, the way up reads %q", offered, r.Said)
			}
		}
	}
}

// A CHANGE ITS TARGET'S STATE RAISES NAMES A TOOL TO ASK WITH ONLY WHERE THE
// SEAT IS OFFERED IT: an edit of a live version is public, and the way up a seat
// below that level reads names the comment tool and request_access from its
// call's offer alone.
//
// Mutation: hand the state's way up no offer, and the seat offered both reads
// neither.
func TestTheWayUpAStateRaisesNamesOnlyTheToolsTheSeatIsOffered(t *testing.T) {
	t.Parallel()
	p, _ := product(t, &store{state: "READY_FOR_SALE"}, "read", false)
	asking := []string{"comment_on_work_item", "request_access"}
	for _, offered := range [][]string{asking, nil} {
		call := draftEdit()
		call.Offered = offered
		_, err := p.Prepare(t.Context(), call)
		var r *growth.Refusal
		if !errors.As(err, &r) || !strings.Contains(r.Said, "is public here") || !strings.Contains(r.Said, ", in words") {
			t.Fatalf("an edit of a live version answered %v, want the way up", err)
		}
		for _, name := range asking {
			if strings.Contains(r.Said, name) != slices.Contains(offered, name) {
				t.Errorf("offered %v, the way up reads %q", offered, r.Said)
			}
		}
	}
}

// aboveRead is c's read tool taking an operation, and a method of a higher
// class that another of its tools makes.
func aboveRead(t *testing.T, c growth.Catalog) (string, string) {
	t.Helper()
	for _, read := range c.Tools {
		if read.Class != growth.ClassRead || !read.TakesOperation() {
			continue
		}
		for _, op := range c.Operations {
			if op.Class == growth.ClassRead || !op.Class.Callable() || slices.Contains(read.Operations, op.ID) {
				continue
			}
			for _, tool := range c.Tools {
				if slices.Contains(tool.Operations, op.ID) {
					return read.Name, op.ID
				}
			}
		}
	}
	t.Fatal("the catalog has no read tool taking an operation, or no method a higher tool makes")
	return "", ""
}
