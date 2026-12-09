package api_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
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
