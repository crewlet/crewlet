package executorkeep_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A WORK ITEM'S REFERENCE COSTS THE END RECORD ITS OWN BYTES: one within the
// bound and of bytes JSON writes as themselves is recorded, none included, and
// any other is not, since the record's bound has no room for it escaped.
//
// Mutation: hold the reference to its length alone, or drop the length, and a
// case goes red.
func TestAWorkItemsReferenceIsOneTheEndRecordHasRoomFor(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ref  string
		want bool
	}{
		"none":            {"", true},
		"a tracker's":     {"worklet:0193f7c1-7f1e-7cc0-8a5e-3f0f2f8f3b11", true},
		"a repository's":  {"github:acme/site#12", true},
		"at the bound":    {strings.Repeat("w", executorkeep.WorkItemMaxBytes), true},
		"past the bound":  {strings.Repeat("w", executorkeep.WorkItemMaxBytes+1), false},
		"an escaped byte": {"jira:A<1", false},
		"a control byte":  {"jira:A\n1", false},
		"not UTF-8":       {"jira:\xff", false},
	} {
		if got := executorkeep.WorkItemWithin(c.ref); got != c.want {
			t.Errorf("%s: %q is within: %v, want %v", name, c.ref, got, c.want)
		}
	}
}
