package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// launchingTails is a tail reader that answers every launch it is asked about
// as one whose box is still being made.
type launchingTails struct{}

func (launchingTails) Tail(_ context.Context, q sandbox.TailQuery) (sandbox.TailAnswer, error) {
	return sandbox.TailAnswer{Outcome: sandbox.TailLaunching, TurnID: q.TurnID,
		LaunchID: q.LaunchID}, nil
}

// AN EXECUTOR'S LIVE OUTPUT AND ITS BROWSER'S STATE ARE ANSWERED WHERE THE
// NODE'S RUNTIME READS THEM.
//
// The executor questions' readers come from the node's runtime, which every
// composition root builds (cmd/crewlet's, and the e2e suite's copy of it), so
// no root can serve the API without them: an app whose runtime answers a
// reader registers its question and serves its named route and the question
// route from that reader, and one whose runtime answers none registers
// neither, each answered `unknown_query`, whatever run records it reads.
// Mutation: read a reader from the options' Sources rather than the runtime,
// and the first app answers nothing.
func TestAnExecutorsLiveOutputIsAnsweredWhereTheNodesRuntimeReadsIt(t *testing.T) {
	t.Parallel()
	const launch = "0f8c4b1e-6a3d-4c2b-9e1f-7a5d3c2b1e0f"
	questions := []struct {
		what, launch string
		routes       []string
	}{
		{"executor_tail", "l1", []string{"/executors/t1/tail?launch_id=l1",
			"/query/executor_tail?turn_id=t1&launch_id=l1"}},
		{"executor_browser", launch, []string{"/executors/t1/browser?launch_id=" + launch,
			"/query/executor_browser?turn_id=t1&launch_id=" + launch}},
	}
	for _, c := range []struct {
		name    string
		runtime *fakeRuntime
		served  bool
	}{
		{"a runtime that reads them", &fakeRuntime{state: api.RuntimeState{Posture: "serve"},
			tails: launchingTails{}}, true},
		{"a runtime that reads none", &fakeRuntime{state: api.RuntimeState{Posture: "serve"},
			readsNone: true}, false},
	} {
		app := newApp(t, api.Options{Runtime: c.runtime, Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: sandboxtest.Audiences{}, Sandbox: noExecutors{}}})
		for _, q := range questions {
			for _, route := range q.routes {
				status, body := get(t, app, route)
				switch {
				case c.served && (status != http.StatusOK || body["launch_id"] != q.launch):
					t.Errorf("%s: %s answered %d %v, want its reader's answer", c.name, route,
						status, body)
				case !c.served && (status != http.StatusNotFound ||
					body["error"] != "unknown_query"):
					t.Errorf("%s: %s answered %d %v, want %s unregistered (404 "+
						"unknown_query)", c.name, route, status, body, q.what)
				}
			}
		}
	}
}
