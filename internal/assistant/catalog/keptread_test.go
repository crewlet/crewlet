package catalog_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/authz"
)

// A READ DECIDED BY A VERB THE ASSISTANT NEVER TAKES IS KEPT, as a route
// mounted on one is.
//
// A read that decides inside its handler names the verb its answer decides
// by, and the question route each question's. One decided by a verb on the
// human-only list is in neither Routes nor Lookup, Kept names its verb, and a
// read naming it is refused in the person's own sentence, which names no
// verb; a question so decided is refused by name on the question route before
// any request is built, and KeptQuestion names its verb. A read and a question
// decided by a verb the assistant reads stay. Mutation: leave Decides out of
// NewRouteTable, or drop the kept-question check, and a kept read is built.
func TestAReadDecidedByAVerbTheAssistantNeverTakesIsKept(t *testing.T) {
	t.Parallel()
	never, read := authz.ActionSSHAuditRead, authz.ActionSeatTrailRead
	if class, _ := authz.AssistOf(never); class != authz.AssistNever {
		t.Fatalf("%s is %q to the assistant, so this case holds nothing", never, class)
	}
	const kept, stays = "GET /setup/ssh/audit/{id}", "GET /executors/{turn_id}/tail"
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: kept, Decides: never},
		{Pattern: stays, Decides: read},
		{Pattern: catalog.QuestionRoute, Questions: map[string]catalog.Question{
			"ssh_audit": {Decides: never}, "executor_tail": {Decides: read},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, offered := table.Lookup(kept); offered ||
		slices.ContainsFunc(table.Routes(), func(r catalog.Route) bool { return r.Pattern == kept }) {
		t.Errorf("%s is decided by %s and the table offers it", kept, never)
	}
	if verb, isKept := table.Kept(kept); !isKept || verb != never {
		t.Errorf("Kept(%s) = %q, %v; want %s", kept, verb, isKept, never)
	}
	if verb, isKept := table.KeptQuestion("ssh_audit"); !isKept || verb != never {
		t.Errorf("KeptQuestion(ssh_audit) = %q, %v; want %s", verb, isKept, never)
	}

	var reader catalog.Tool
	for _, tool := range catalog.GenericTools(table, admin, nil) {
		if tool.Name == catalog.ReadAPITool {
			reader = tool
		}
	}
	sentence := authz.AssistNeverSentence(never)
	for _, args := range []map[string]any{
		{"route": kept, "path": map[string]any{"id": "a1"}},
		{"route": catalog.QuestionRoute, "path": map[string]any{"what": "ssh_audit"}},
	} {
		if _, err := reader.Request(args); err == nil || !strings.Contains(err.Error(), sentence) ||
			strings.Contains(err.Error(), string(never)) {
			t.Errorf("a read of %v was answered %v, want it refused in the person's sentence %q "+
				"and naming no verb", args, err, sentence)
		}
	}

	if _, offered := table.Lookup(stays); !offered {
		t.Errorf("%s is decided by %s, which the assistant reads, and the table leaves it out",
			stays, read)
	}
	if _, isKept := table.KeptQuestion("executor_tail"); isKept {
		t.Errorf("executor_tail is decided by %s, which the assistant reads, and it is kept", read)
	}
	if _, err := reader.Request(map[string]any{"route": catalog.QuestionRoute,
		"path": map[string]any{"what": "executor_tail"}}); err != nil {
		t.Errorf("a question the assistant reads was refused: %v", err)
	}
}
