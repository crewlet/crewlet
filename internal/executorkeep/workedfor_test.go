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

// AND SO DOES WHOM A TURN WORKED FOR, WITH WHOSE WORDS: a kind of a newer build's is recorded, and so is a name or a
// thread at its bound. An end that has more is recorded without any of it, which says that nobody can tell.
//
// Mutation: drop one bound of [executorkeep.WorkedFor.Within], or take an escaped byte, and a case goes red.
func TestWhomATurnWorkedForIsOneTheEndRecordHasRoomFor(t *testing.T) {
	t.Parallel()
	const thread = "email:0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7"
	seat := executorkeep.WorkedForSeat
	for name, c := range map[string]struct {
		worked *executorkeep.WorkedFor
		want   bool
	}{
		"nobody said":                 {nil, true},
		"the seat's own work":         {&executorkeep.WorkedFor{Kind: executorkeep.WorkedForOwn}, true},
		"a newer build's kind":        {&executorkeep.WorkedFor{Kind: "robot"}, true},
		"no kind":                     {&executorkeep.WorkedFor{Name: "bob"}, false},
		"a kind past the bound":       {&executorkeep.WorkedFor{Kind: executorkeep.WorkedForKind(strings.Repeat("k", executorkeep.WordMaxBytes+1))}, false},
		"a kind with an escaped byte": {&executorkeep.WorkedFor{Kind: "a<b"}, false},
		"a name at the bound":         {&executorkeep.WorkedFor{Kind: seat, Name: strings.Repeat("n", executorkeep.ActorMaxBytes)}, true},
		"a name past the bound":       {&executorkeep.WorkedFor{Kind: seat, Name: strings.Repeat("n", executorkeep.ActorMaxBytes+1)}, false},
		"words of a thread":           {&executorkeep.WorkedFor{Kind: seat, Name: "bob", WordsOf: thread}, true},
		"words past the bound":        {&executorkeep.WorkedFor{Kind: seat, Name: "bob", WordsOf: thread + "0"}, false},
		"words with an escaped byte":  {&executorkeep.WorkedFor{Kind: seat, Name: "bob", WordsOf: "email:<"}, false},
		"words with a control byte":   {&executorkeep.WorkedFor{Kind: seat, Name: "bob", WordsOf: "email:\n"}, false},
	} {
		if got := c.worked.Within(); got != c.want {
			t.Errorf("%s: %+v is within: %v, want %v", name, c.worked, got, c.want)
		}
	}
}
