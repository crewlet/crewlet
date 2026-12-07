package api_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
)

// AN APP WITH NO FOLLOWERS MOUNTS NO FRAMES ROUTE: a person's stream of a
// seat's browser is fed by this node's followers, so a node whose engine built
// none serves no route that could only refuse, and one whose engine built them
// mounts it on the watch verb, where every route walk reads it.
//
// Mutation: mount the stream whatever the runtime answers, and the app with no
// followers serves it.
func TestAnAppWithNoFollowersMountsNoFramesRoute(t *testing.T) {
	t.Parallel()
	const frames = "GET /executors/{turn_id}/browser/frames"
	for _, c := range []struct {
		name    string
		runtime *fakeRuntime
		mounted bool
	}{
		{"an engine that built followers", &fakeRuntime{state: api.RuntimeState{Posture: "serve"}}, true},
		{"an engine that built none", &fakeRuntime{state: api.RuntimeState{Posture: "serve"}, followsNone: true},
			false},
	} {
		app := newApp(t, api.Options{Runtime: c.runtime})
		if mounted := slices.Contains(app.Routes(), frames); mounted != c.mounted {
			t.Errorf("%s: the stream is mounted %v, want %v", c.name, mounted, c.mounted)
		}
		if policy, guarded := app.Policies()[frames]; c.mounted &&
			(!guarded || policy.Action != authz.ActionBrowserWatch) {
			t.Errorf("%s: the stream is mounted on %+v, want %s", c.name, policy, authz.ActionBrowserWatch)
		}
	}
}

// A CONTROL IS MOUNTED ONLY WHERE THE STORE OFFERS ONE: a node whose store
// offers the control class mounts the take and the release on their own verb,
// one whose store offers none serves no route that could only refuse, and one
// offering it beside no run records, which a take and every renewal are
// decided on, is refused as it is built rather than mounting a control that
// decides nothing.
//
// Mutation: mount the control whatever the runtime answers, and the app with
// none serves it; drop the records from browserapi.New's check, and the app
// without them builds.
func TestAControlIsMountedOnlyWhereTheStoreOffersOne(t *testing.T) {
	t.Parallel()
	routes := []string{"PUT /executors/{turn_id}/browser/control", "DELETE /executors/{turn_id}/browser/control"}
	for _, c := range []struct {
		name     string
		controls browserapi.Controls
		mounted  bool
	}{
		{"a store offering the control class", anyControls(), true},
		{"a store offering none", nil, false},
	} {
		app := newApp(t, api.Options{Runtime: &fakeRuntime{state: api.RuntimeState{Posture: "serve"},
			controls: c.controls}, Sources: queries.Sources{Sandbox: noExecutors{}}})
		for _, route := range routes {
			policy, guarded := app.Policies()[route]
			mounted := slices.Contains(app.Routes(), route)
			if mounted != c.mounted || mounted && (!guarded || policy.Action != authz.ActionBrowserControl) {
				t.Errorf("%s: %s is mounted %v on %+v, want %v on %s", c.name, route, mounted, policy,
					c.mounted, authz.ActionBrowserControl)
			}
		}
	}
	if _, err := api.New(withRequired(api.Options{Runtime: &fakeRuntime{
		state: api.RuntimeState{Posture: "serve"}, controls: anyControls()}})); err == nil ||
		!strings.Contains(err.Error(), "Runs, Views and Company with Controls") {
		t.Errorf("an app offering a control beside no run records was built: %v", err)
	}
}
