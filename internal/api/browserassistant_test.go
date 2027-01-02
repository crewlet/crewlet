package api_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// A SEAT'S BROWSER IS NEVER READ OR TAKEN THROUGH THE ASSISTANT (ADR-0052).
//
// An agent's browser is shown as its box reports it, unredacted, so a page can
// carry a credential in clear: watching it, reading its state, taking it and
// acting in it are a person's own gestures. Over the routes this app binds for
// the assistant, its state, stream and control are kept out of the generic
// tools' table, and a read naming either is refused in the person's words,
// naming no verb; so is `executor_browser` on the question route, before any
// request is built. The run's live output, the seat's trail, stays.
// Mutations: leave the questions' verbs out of App.AssistantRoutes' named
// reads (Decides), or the control's verb out of authz's assistantNever, and
// the assistant is offered them.
func TestTheBrowserIsNeverReadThroughTheAssistant(t *testing.T) {
	t.Parallel()
	app := newApp(t, api.Options{Runtime: &fakeRuntime{state: api.RuntimeState{Posture: "serve"},
		tails: launchingTails{}, controls: anyControls()},
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: sandboxtest.Audiences{}, Sandbox: noExecutors{}}})
	table, err := catalog.NewRouteTable(app.AssistantRoutes())
	if err != nil {
		t.Fatal(err)
	}
	const state, frames = "GET /executors/{turn_id}/browser", "GET /executors/{turn_id}/browser/frames"
	const tail = "GET /executors/{turn_id}/tail"
	for _, route := range []string{state, frames} {
		if _, offered := table.Lookup(route); offered ||
			slices.ContainsFunc(table.Routes(), func(r catalog.Route) bool { return r.Pattern == route }) {
			t.Errorf("%s is offered to the assistant", route)
		}
		if verb, kept := table.Kept(route); !kept || verb != authz.ActionBrowserWatch {
			t.Errorf("Kept(%s) = %q, %v; want %s", route, verb, kept, authz.ActionBrowserWatch)
		}
	}
	for _, route := range []string{"PUT /executors/{turn_id}/browser/control",
		"DELETE /executors/{turn_id}/browser/control", "POST /executors/{turn_id}/browser/control/hand-back",
		"POST /executors/{turn_id}/browser/input"} {
		if _, offered := table.Lookup(route); offered {
			t.Errorf("%s is offered to the assistant", route)
		}
		if verb, kept := table.Kept(route); !kept || verb != authz.ActionBrowserControl {
			t.Errorf("Kept(%s) = %q, %v; want %s", route, verb, kept, authz.ActionBrowserControl)
		}
	}
	if verb, kept := table.KeptQuestion("executor_browser"); !kept || verb != authz.ActionBrowserWatch {
		t.Errorf("KeptQuestion(executor_browser) = %q, %v; want %s", verb, kept, authz.ActionBrowserWatch)
	}
	var reader catalog.Tool
	for _, tool := range catalog.GenericTools(table, iam.Principal{Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}, nil) {
		if tool.Name == catalog.ReadAPITool {
			reader = tool
		}
	}
	sentence := authz.AssistNeverSentence(authz.ActionBrowserWatch)
	for _, args := range []map[string]any{
		{"route": state, "path": map[string]any{"turn_id": "t1"}},
		{"route": frames, "path": map[string]any{"turn_id": "t1"}},
		{"route": catalog.QuestionRoute, "path": map[string]any{"what": "executor_browser"}},
	} {
		if _, err := reader.Request(args); err == nil || !strings.Contains(err.Error(), sentence) ||
			strings.Contains(err.Error(), string(authz.ActionBrowserWatch)) {
			t.Errorf("a read of %v was answered %v, want it refused in the person's words %q, naming "+
				"no verb", args, err, sentence)
		}
	}
	if _, offered := table.Lookup(tail); !offered {
		t.Errorf("%s, the seat's trail, is kept from the assistant", tail)
	}
}
