package api_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// AN AGENT'S EMAIL IS NEVER READ THROUGH ASK CREWLET, whoever it works for (ADR-0052). One can carry a
// link that signs somebody in, and what the checks refused or held must reach no model. Its list, the
// list that a body narrows to an address, one email and the original of one are kept out of the table
// its general tools choose from, and a read that names one is refused in the person's words. An erase
// it may prepare, once the route has checked it. What a turn made of an email it read is
// TestEveryReadOfATrailAsksTheRightToItsEmails's, over every read of an agent's trail.
//
// Mutation: take the right to read off authz's list of what the assistant never does.
func TestAgentsEmailIsNeverReadThroughTheAssistant(t *testing.T) {
	t.Parallel()
	app := newApp(t, api.Options{Runtime: &fakeRuntime{state: api.RuntimeState{Posture: "serve"}},
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil)}})
	table, err := catalog.NewRouteTable(app.AssistantRoutes())
	if err != nil {
		t.Fatal(err)
	}
	const one = "GET /email/messages/{id}"
	for _, route := range []string{"GET /email/messages", "POST /email/messages/search", one, one + "/original"} {
		if _, offered := table.Lookup(route); offered {
			t.Errorf("%s is offered to the assistant", route)
		}
		if verb, kept := table.Kept(route); !kept || verb != authz.ActionEmailRead {
			t.Errorf("Kept(%s) = %q, %v; want %s", route, verb, kept, authz.ActionEmailRead)
		}
	}
	for _, question := range []string{"email_messages", "email_message"} {
		if verb, kept := table.KeptQuestion(question); !kept || verb != authz.ActionEmailRead {
			t.Errorf("KeptQuestion(%s) = %q, %v; want %s", question, verb, kept, authz.ActionEmailRead)
		}
	}
	if erase, offered := table.Lookup("POST /email/erase"); !offered || !erase.DryRun || erase.Effect != authz.EffectDestroys {
		t.Errorf("an erase is offered as %+v, %v; want it with a check, and as what destroys", erase, offered)
	}
	sentence, id := authz.AssistNeverSentence(authz.ActionEmailRead), map[string]any{"id": uuid.NewString()}
	for _, tool := range catalog.GenericTools(table, iam.Principal{Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}, nil) {
		if tool.Name != catalog.ReadAPITool {
			continue
		}
		for _, args := range []map[string]any{
			{"route": "GET /email/messages"},
			{"route": one, "path": id},
			{"route": one + "/original", "path": id},
			{"route": catalog.QuestionRoute, "path": map[string]any{"what": "email_messages"}},
		} {
			if _, err := tool.Request(args); err == nil || !strings.Contains(err.Error(), sentence) {
				t.Errorf("a read of %v was answered %v, want it refused with %q", args, err, sentence)
			}
		}
	}
}
