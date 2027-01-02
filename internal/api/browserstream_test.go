package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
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
// offers the control class mounts the take, the release, the hand-back and a
// person's input on their own verb, the hand-back declared destroying and the
// input rewriting; one whose store offers none serves no route that could
// only refuse; and one offering it beside no run records, which a take and
// every renewal are decided on, is refused as it is built rather than
// mounting a control that decides nothing.
//
// Mutations: mount the control whatever the runtime answers, and the app
// with none serves it; drop the records from browserapi.New's check, and the
// app without them builds; declare the input destroying, and its policy names
// the wrong effect.
func TestAControlIsMountedOnlyWhereTheStoreOffersOne(t *testing.T) {
	t.Parallel()
	routes := map[string]authz.Effect{"PUT /executors/{turn_id}/browser/control": "",
		"DELETE /executors/{turn_id}/browser/control":         "",
		"POST /executors/{turn_id}/browser/control/hand-back": authz.EffectDestroys,
		"POST /executors/{turn_id}/browser/input":             authz.EffectRewrites}
	for _, c := range []struct {
		name     string
		controls browserapi.Controls
		mounted  bool
	}{
		{"a store offering the control class", anyControls(), true},
		{"a store offering none", nil, false},
	} {
		app := newApp(t, api.Options{Runtime: &fakeRuntime{state: api.RuntimeState{Posture: "serve"},
			controls: c.controls}, Sources: queries.Sources{Audience: sandboxtest.Audiences{}, Sandbox: noExecutors{}}})
		for route, effect := range routes {
			policy, guarded := app.Policies()[route]
			mounted := slices.Contains(app.Routes(), route)
			if mounted != c.mounted || mounted && (!guarded || policy.Action != authz.ActionBrowserControl ||
				policy.Effect != effect) {
				t.Errorf("%s: %s is mounted %v on %+v, want %v on %s, effect %q", c.name, route, mounted, policy,
					c.mounted, authz.ActionBrowserControl, effect)
			}
		}
	}
	if _, err := api.New(withRequired(api.Options{Runtime: &fakeRuntime{
		state: api.RuntimeState{Posture: "serve"}, controls: anyControls()}})); err == nil ||
		!strings.Contains(err.Error(), "Runs, Views, Inputs, Company and Drain with Controls") {
		t.Errorf("an app offering a control beside no run records was built: %v", err)
	}
}

// THE BROWSER'S STATE OFFERS ITS BROWSER WHERE THE NODE SERVES A TAKE: the app
// asks `executor_browser` through the browser surface, which admits the
// person reading's take or not by the take's own admission, so an
// administrator signed in through their own session is offered a browser a
// take can hold on both routes where the node's store offers the control
// class, where their take of that run is then taken, and nowhere a node serves
// no take.
//
// Mutation: register the question over the runtime's reader alone, and the
// administrator is offered nothing; name the run as no take can, and the take
// is refused before its admission.
func TestTheBrowsersStateOffersItsBrowserWhereTheNodeServesATake(t *testing.T) {
	t.Parallel()
	const turn, launch = "7d0e5c9a-3b1f-4e2d-8c6a-5f4b3a2e1d0c", "0f8c4b1e-6a3d-4c2b-9e1f-7a5d3c2b1e0f"
	run := sandbox.PendingRun{TurnID: turn, LaunchID: launch, AgentHandle: "swe", AgentID: uuid.NewString(),
		Status: sandbox.StatusRunning}
	for _, c := range []struct {
		name     string
		controls browserapi.Controls
		want     bool
	}{
		{"a store offering the control class", anchoredControls{BrowserControls: coordmemory.New()}, true},
		{"a store offering none", nil, false},
	} {
		fx := newAssistAppWith(t, []iam.Grant{iam.GrantAdmin}, func(opts *api.Options) {
			opts.Runtime = &fakeRuntime{state: api.RuntimeState{Posture: "serve"}, controls: c.controls,
				browsers: takableBrowsers{}}
			opts.Sources.Sandbox = oneExecutor{run: run}
			// AN AUDIT THAT TAKES EVERY RECORD, since a take publishes its
			// own before it answers, and the fixture's queue is not live.
			opts.Audit = &recordedAudit{}
		})
		for _, path := range []string{"/executors/" + turn + "/browser?launch_id=" + launch,
			"/query/executor_browser?turn_id=" + turn + "&launch_id=" + launch} {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.AddCookie(fx.cookie)
			r.Header.Set("X-Crewlet-Reader", fx.person)
			rec := httptest.NewRecorder()
			fx.app.ServeHTTP(rec, r)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK ||
				body["may_control"] != c.want {
				t.Errorf("%s: %s answered %d %s, want may_control %v", c.name, path, rec.Code, rec.Body, c.want)
			}
		}
		if !c.want {
			continue
		}
		// THE TAKE IT STANDS FOR IS TAKEN: admitted, and finding the browser
		// the state told.
		take, err := json.Marshal(map[string]any{"launch_id": launch, "take": uuid.New()})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPut, "/executors/"+turn+"/browser/control", bytes.NewReader(take))
		r.AddCookie(fx.cookie)
		r.Header.Set("Origin", fx.b.API.ExternalURL)
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		fx.app.ServeHTTP(rec, r)
		var body map[string]any
		if err = json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusAccepted ||
			body["epoch"] != float64(1) {
			t.Errorf("%s: the take answered %d %s, want it taken (202, epoch 1)", c.name, rec.Code, rec.Body)
		}
	}
}

// takableBrowsers answers every launch it is asked about as a ready browser
// whose box checked in and plays a hold, nobody holding it, offered as
// screen.Reader tells it: to an asker whose take the question admits. It
// shares no read to forget.
type takableBrowsers struct{}

func (takableBrowsers) Forget(uuid.UUID) {}

func (takableBrowsers) View(_ context.Context, q screen.ViewQuery) (screen.Status, error) {
	return screen.Status{V: screen.StatusVersion, TurnID: q.TurnID, LaunchID: q.LaunchID,
		Outcome: screen.OutcomeReady, Floor: browser.MinChromiumMajor, Watchers: []screen.StatusWatcher{},
		Checkin: &screen.Checkin{Connected: true, Supervisor: browser.SupervisorAnswering}, ControlServed: true,
		Control: &screen.StatusControl{Phase: control.PhaseFree}, MayControl: q.TakeAdmitted}, nil
}

// anchoredControls is a memory store's control class whose every run's sealed
// anchor names the run's own seat.
type anchoredControls struct{ coord.BrowserControls }

func (anchoredControls) RunSeat(run sandbox.PendingRun) (builtin.RunSeat, func()) {
	return builtin.RunSeat{Agent: run.AgentID, Handle: run.AgentHandle}, func() {}
}

// oneExecutor is a node running one executor, whose record names run.
type oneExecutor struct{ run sandbox.PendingRun }

func (e oneExecutor) ListActive(context.Context) ([]sandbox.PendingRun, error) {
	return []sandbox.PendingRun{e.run}, nil
}

func (oneExecutor) BridgeLog(context.Context, sandbox.PendingRun) (sandbox.BridgeLog, error) {
	return sandbox.BridgeLog{}, nil
}

func (e oneExecutor) Get(_ context.Context, turnID string) (sandbox.PendingRun, bool, error) {
	return e.run, turnID == e.run.TurnID, nil
}
