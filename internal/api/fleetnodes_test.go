package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/selfprofile"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fakeFleetNodes is the seam a node is told through: the orders it was given, the
// refusal it answers them with, what a node says of its settings, its log, its programs or what
// its engine does, and what comes of a change of the settings.
type fakeFleetNodes struct {
	orders   []toldNode
	refuse   error
	away     []engine.AwayNode
	settings func(node string) (engine.NodeSettings, error)
	change   func(node string, c engine.SettingsChange) (engine.SettingsChanged, error)
	keep     func(node string, k engine.SettingsKeep) (*settingsfile.Change, error)
	log      func(node string, q nodelog.Query) (nodelog.Answer, error)
	programs func(node string) (machine.Programs, error)
	profile  func(node string) (selfprofile.Profile, error)
}

type toldNode struct {
	node  string
	order engine.NodeOrder
}

func (f *fakeFleetNodes) Order(_ context.Context, node string, order engine.NodeOrder) (engine.AwayNode, error) {
	f.orders = append(f.orders, toldNode{node, order})
	if f.refuse != nil {
		return engine.AwayNode{}, f.refuse
	}
	return engine.AwayNode{Node: node, Reason: coord.AwayRestart, State: coord.AwayDraining, Mode: string(order.Mode),
		By: order.By.Name, ByKind: order.By.Kind, OperatorID: order.By.OperatorID, Since: clock, InFlight: 2}, nil
}

func (f *fakeFleetNodes) Away(context.Context) ([]engine.AwayNode, error) { return f.away, nil }

func (f *fakeFleetNodes) Settings(_ context.Context, node string) (engine.NodeSettings, error) {
	if f.settings == nil {
		return engine.NodeSettings{Node: node}, nil
	}
	return f.settings(node)
}

func (f *fakeFleetNodes) Change(_ context.Context, node string, c engine.SettingsChange) (engine.SettingsChanged, error) {
	if f.change == nil {
		return engine.SettingsChanged{Node: node}, nil
	}
	return f.change(node, c)
}

func (f *fakeFleetNodes) KeepSettings(_ context.Context, node string, k engine.SettingsKeep) (*settingsfile.Change, error) {
	if f.keep == nil {
		return &settingsfile.Change{State: settingsfile.ChangeKept}, nil
	}
	return f.keep(node, k)
}

func (f *fakeFleetNodes) Log(_ context.Context, node string, q nodelog.Query) (nodelog.Answer, error) {
	if f.log == nil {
		return nodelog.Answer{Names: []nodelog.Name{}, Lines: []nodelog.Line{}}, nil
	}
	return f.log(node, q)
}

func (f *fakeFleetNodes) Programs(_ context.Context, node string) (machine.Programs, error) {
	if f.programs == nil {
		return machine.Programs{Programs: []machine.Program{}}, nil
	}
	return f.programs(node)
}

func (f *fakeFleetNodes) Profile(_ context.Context, node string) (selfprofile.Profile, error) {
	if f.profile == nil {
		return selfprofile.Profile{}, nil
	}
	return f.profile(node)
}

// AN ORDER REACHES THE ENGINE AS IT WAS ASKED, for the node the path names and by whoever
// asked, once the node was named twice: a person's slip on a list of nodes hands back
// every seat of the wrong one.
//
// Mutation: take an order nobody confirmed; swap the verbs; force, or hurry, one that
// didn't ask for it.
func TestAnOrderReachesTheEngineAsItWasAsked(t *testing.T) {
	t.Parallel()
	seam, b := &fakeFleetNodes{}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetNodes: seam})

	anonymous := httptest.NewRecorder()
	a.ServeHTTP(anonymous, httptest.NewRequest(http.MethodPost, "/fleet/restart/node-b?confirm=node-b", nil))
	if anonymous.Code != http.StatusUnauthorized {
		t.Errorf("a restart nobody signed in for answered %d", anonymous.Code)
	}
	for path, code := range map[string]string{
		"/fleet/restart/node-b":                "confirm_required",
		"/fleet/drain/node-b?confirm=node-c":   "confirm_required",
		"/fleet/restart/-node?confirm=-node":   "node_order_invalid",
		"/fleet/drain/node%20b?confirm=node b": "node_order_invalid",
	} {
		status, body := removeBroker(t, a, strings.ReplaceAll(path, " ", "%20"))
		if hint, _ := body["hint"].(string); status != http.StatusBadRequest || body["error"] != code || hint == "" {
			t.Errorf("POST %s answered %d %v, want 400 %s with a hint", path, status, body, code)
		}
	}
	if len(seam.orders) != 0 {
		t.Fatalf("the engine was asked %+v by requests that name no order", seam.orders)
	}

	by := iam.Actor{Name: "token:founder", Kind: iam.ActorOperator, OperatorID: "token:founder"}
	for path, want := range map[string]toldNode{
		"/fleet/restart/node-b?confirm=node-b": {"node-b", engine.NodeOrder{Op: engine.NodeRestart, By: by}},
		"/fleet/drain/node-a?confirm=node-a":   {"node-a", engine.NodeOrder{Op: engine.NodeDrain, By: by}},
		"/fleet/restart/node-b?confirm=node-b&mode=maintenance&now=true": {"node-b",
			engine.NodeOrder{Op: engine.NodeRestart, Mode: statelog.ModeMaintenance, Now: true, By: by}},
		"/fleet/drain/node-b?confirm=node-b&force=true": {"node-b",
			engine.NodeOrder{Op: engine.NodeDrain, Force: true, By: by}},
		"/fleet/start/node-b?confirm=node-b&mode=normal": {"node-b",
			engine.NodeOrder{Op: engine.NodeStart, Mode: statelog.ModeNormal, By: by}},
		"/fleet/stop/node-b?confirm=node-b&now=true&force=true": {"node-b",
			engine.NodeOrder{Op: engine.NodeStop, Now: true, Force: true, By: by}},
	} {
		seam.orders = nil
		status, body := removeBroker(t, a, path)
		if status != http.StatusAccepted || body["node"] != want.node || body["state"] != "draining" ||
			body["in_flight"] != 2.0 {
			t.Errorf("POST %s answered %d %v, want 202 and what the node says of itself", path, status, body)
		}
		if len(seam.orders) != 1 || seam.orders[0] != want {
			t.Errorf("POST %s asked the engine %+v, want %+v", path, seam.orders, want)
		}
	}
}

// EVERY REFUSAL SENDS A PERSON SOMEWHERE OF ITS OWN and leaves a record that says so. One
// nobody answered isn't a refusal: the node may be doing it, and a record that calls it
// refused hides what stopped the node. ONE THAT FORCING GETS PAST says so, and no other: a
// surface offers what the refusal names. A FLEET THAT DOESN'T ANSWER is said in words, not in
// the errors its stores answer with.
//
// Mutation: answer two of them alike; record an unanswered order as refused; send a 503
// without its wait, or with the store's own error; offer forcing for a node that is starting, or for
// one whose copy may be the only whole one, or not for one the broker needs otherwise.
func TestEveryRefusalOfAnOrderIsAnsweredAndRecordedAsItIs(t *testing.T) {
	t.Parallel()
	seam, audit, b := &fakeFleetNodes{}, &operateAudit{}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetNodes: seam, Audit: audit})
	wrapped := func(err error) error { return fmt.Errorf("%w (node-b: why)", err) }
	for _, tc := range []struct {
		err     error
		status  int
		code    string
		detail  string
		outcome types.AuditOutcome
		refusal string
	}{
		{nil, http.StatusAccepted, "", "", types.AuditApplied, ""},
		{&engine.OthersAway{Nodes: []coord.NodeAway{{Node: "node-c", Reason: coord.AwayRestart}}},
			http.StatusConflict, "nodes_away", "node-c is restarting", types.AuditRefused, "nodes_away"},
		{&engine.BrokerNeedsNode{Node: "node-b", Down: []string{"node-c"}},
			http.StatusConflict, "node_needed", `"node-c" isn't running`, types.AuditRefused, "node_needed"},
		{&engine.BrokerNeedsNode{Node: "node-b", Short: []string{"node-c"}, ShortStreams: 1}, http.StatusConflict,
			"node_needed", `he copy of 1 stream on "node-c" lacks messages`, types.AuditRefused, "node_needed"},
		{&engine.BrokerNeedsNode{Node: "node-b", FewCopies: 2}, http.StatusConflict, "node_needed",
			"2 streams have too few copies to go on without node-b", types.AuditRefused, "node_needed"},
		{&engine.LastCopies{Node: "node-b", Streams: 2, Lacking: []string{"node-c"}}, http.StatusConflict, "node_last_copies",
			"they are the last whole ones: those on \"node-c\" lack messages. A restart would start them again at once", types.AuditRefused, "node_last_copies"},
		{&engine.RolesNeedNode{Node: "node-b", Roles: []placement.NodeRole{placement.RoleWorkers}},
			http.StatusConflict, "node_needed", `o other node that takes work has the role "workers"`, types.AuditRefused,
			"node_needed"},
		{&engine.WouldNotStart{Node: "node-b", Reason: "no such key"}, http.StatusConflict, "node_would_not_start",
			"node-b wouldn't start again: no such key", types.AuditRefused, "node_would_not_start"},
		{wrapped(engine.ErrInvalidNodeOrder), http.StatusBadRequest, "node_order_invalid", "why",
			types.AuditRefused, "node_order_invalid"},
		{wrapped(engine.ErrNodeNotRunning), http.StatusNotFound, "node_not_running", "why",
			types.AuditRefused, "node_not_running"},
		{wrapped(engine.ErrNodeStarting), http.StatusConflict, "node_starting", "why", types.AuditRefused, "node_starting"},
		{wrapped(engine.ErrNodeRestarting), http.StatusConflict, "node_restarting", "why",
			types.AuditRefused, "node_restarting"},
		{wrapped(engine.ErrNodeRunning), http.StatusConflict, "node_running", "why", types.AuditRefused, "node_running"},
		{wrapped(engine.ErrNodeDrained), http.StatusConflict, "node_drained", "why", types.AuditRefused, "node_drained"},
		{wrapped(engine.ErrNodeStopping), http.StatusConflict, "node_stopping", "why", types.AuditRefused, "node_stopping"},
		{wrapped(engine.ErrNodeStopped), http.StatusConflict, "node_stopped", "why", types.AuditRefused, "node_stopped"},
		{wrapped(engine.ErrNodeKeptRunning), http.StatusConflict, "node_kept_running", "why",
			types.AuditRefused, "node_kept_running"},
		{wrapped(engine.ErrNodeRestarted), http.StatusConflict, "node_restarted", "why",
			types.AuditRefused, "node_restarted"},
		{wrapped(engine.ErrNodeUndecided), http.StatusServiceUnavailable, "node_undecided", "why",
			types.AuditRefused, "node_undecided"},
		{wrapped(engine.ErrNodeNotAsked), http.StatusServiceUnavailable, "node_not_asked", "why",
			types.AuditRefused, "node_not_asked"},
		{fmt.Errorf("%w: %w", engine.ErrNodeUndecided, coord.ErrUnavailable), http.StatusServiceUnavailable,
			"node_undecided", "This node couldn't reach the rest of the fleet.", types.AuditRefused, "node_undecided"},
		{fmt.Errorf("%w: %w", engine.ErrNodeNotAsked, coord.ErrUnavailable), http.StatusServiceUnavailable,
			"node_not_asked", "This node couldn't reach the rest of the fleet.", types.AuditRefused, "node_not_asked"},
		{wrapped(engine.ErrNodeUnanswered), http.StatusGatewayTimeout, "node_unanswered", "why", types.AuditUnknown, ""},
		{errors.New("the disk is full"), http.StatusInternalServerError, "node_order_failed", "The disk is full",
			types.AuditFailed, ""},
	} {
		seam.refuse, audit.records = tc.err, nil
		rec := send(t, a, http.MethodPost, "/fleet/restart/node-b?confirm=node-b&mode=maintenance&now=true&force=true")
		var body struct {
			Error, Detail, Hint string
			Actions             []statelog.GateAction
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if rec.Code != tc.status || body.Error != tc.code {
			t.Errorf("%v answered %d %s, want %d %s", tc.err, rec.Code, rec.Body, tc.status, tc.code)
		}
		var past []statelog.GateAction
		if slices.Contains([]string{"nodes_away", "node_needed", "node_would_not_start", "node_undecided"}, tc.code) &&
			!strings.Contains(tc.detail, "lacks messages") {
			past = []statelog.GateAction{statelog.GateWait, statelog.GateForce}
		}
		if !slices.Equal(body.Actions, past) {
			t.Errorf("%v offers %v to get past it, want %v", tc.err, body.Actions, past)
		}
		if !strings.Contains(body.Detail, tc.detail) || (tc.err != nil) != (body.Hint != "") {
			t.Errorf("%v says %+v, want %q and what to do", tc.err, body, tc.detail)
		}
		if waits := rec.Header().Get("Retry-After") != ""; waits != (tc.status == http.StatusServiceUnavailable) {
			t.Errorf("%v answered %d with Retry-After %q", tc.err, rec.Code, rec.Header().Get("Retry-After"))
		}
		if len(audit.records) != 1 {
			t.Errorf("%v left %d records, want one", tc.err, len(audit.records))
			continue
		}
		want := types.NewNodeOrdered(types.NodeOrdered{ActorName: "token:founder", ActorKind: string(iam.ActorOperator),
			OperatorID: "token:founder", Ordered: "node-b", Action: "restart", Mode: "maintenance", Now: true, Force: true,
			Remote: "192.0.2.1", Outcome: tc.outcome, Refusal: tc.refusal})
		if got, ok := audit.records[0].(*types.NodeOrdered); !ok || !reflect.DeepEqual(*got, want) {
			t.Errorf("%v is recorded as %+v, want %+v", tc.err, audit.records[0], want)
		}
	}
}

// A PERSON IS TOLD TO WAIT ONLY FOR WHAT PASSES: a member that catches up, a node that comes back. What
// stays as it is until somebody does something is said to be that: a node that was drained or stopped,
// an engine that can't run, a copy that only a restart has written again, too few copies, a role that
// nobody else has. Nor is one to wait for a start alone that may fail each time: the node takes orders
// between two. WHICH NODE IS FORCED is said, which isn't the one to see to, and forcing isn't offered
// where what this node holds may be all there is, nor where that may turn out in a minute, nor without a word
// where it couldn't be told.
//
// Mutation: answer every node that is needed alike, or every node that is away; have a person wait until a
// node has started; name no node; or offer forcing alike whether the copies were compared or not, or whoever just crashed.
func TestAPersonIsToldToWaitOnlyForWhatPasses(t *testing.T) {
	t.Parallel()
	const waits, forced = "wait for it, or force node-b to go all the same", ", or force node-b to go all the same"
	const fills = "wait until no copy lacks any: one is filled by itself, or by restarting its node where that one's stream_copy_short alarm says so"
	const told, mayLose = "wait until that can be told", ", which may lose messages that only its copies hold"
	const copied = "copy node-b's stream.store_dir now, while it runs, to be able to read afterwards what only it holds. Then restart it with " +
		"crewlet fleet restart node-b -force, which can lose that"
	const yet = `, and don't force node-b yet: the copies on "node-c" may turn out within a minute or two to lack messages that its own hold`
	away := func(nodes ...coord.NodeAway) error { return &engine.OthersAway{Nodes: nodes} }
	early := func(refusal error) error { return &engine.HoldsMore{Refusal: refusal, FirstStart: []string{"node-c"}} }
	once := []shortcopy.Settling{{Member: "node-c", Starts: 1}}
	lasts := &engine.LastCopies{Node: "node-b", Streams: 2, Lacking: []string{"node-c"}}
	restarts, drained := coord.NodeAway{Node: "node-c", Reason: coord.AwayRestart}, coord.NodeAway{Node: "node-d", Reason: coord.AwayDrain}
	for _, tc := range []struct {
		err  error
		says string
	}{
		{away(restarts), waits},
		{away(restarts, coord.NodeAway{Node: "node-e", Reason: coord.AwayStop}), "wait for them" + forced},
		{away(drained), "restart node-d first" + forced},
		{away(restarts, drained), "restart node-d first" + forced},
		{away(coord.NodeAway{Node: "node-c", Reason: coord.AwayRestart, State: coord.AwayFailed}), "put right what node-c's engine fails at" + forced},
		{&engine.BrokerNeedsNode{Node: "node-b", Behind: []string{"node-c"}, Streams: 1}, waits},
		{&engine.BrokerNeedsNode{Node: "node-b", Off: []string{"node-c"}}, "do that first" + forced},
		{&engine.BrokerNeedsNode{Node: "node-b", Stopped: []string{"node-c"}, StoppedStreams: 1}, "do that first" + forced},
		{&engine.BrokerNeedsNode{Node: "node-b", Unlisted: []string{"node-c"}}, "do that first" + forced},
		{&engine.BrokerNeedsNode{Node: "node-b", Unlisted: []string{"node-c"}, Short: []string{"node-d"}, ShortStreams: 1}, fills},
		{&engine.BrokerNeedsNode{Node: "node-b", FewMembers: true, Short: []string{"node-d"}, ShortStreams: 1}, fills},
		{&engine.BrokerNeedsNode{Node: "node-b", FewMembers: true},
			"have the broker keep three copies on three members, or force node-b to go, and do without it until it is started"},
		{&engine.BrokerNeedsNode{Node: "node-b", Down: []string{"node-c"}, FewCopies: 1},
			"have the broker keep three copies on three members, or force node-b to go, and do without it until it is started"},
		{&engine.RolesNeedNode{Node: "node-b", Alone: true},
			"have another node do that first, or force node-b to go, and do without it until it is started"},
		{&engine.WouldNotStart{Node: "node-b", Reason: "no such key"}, "put that right and ask again" + forced},
		{engine.ErrNodeStarting, "ask again once it has started, or once this start has failed"},
		{engine.ErrNodeUndecided, "ask again, or force node-b to go without knowing"},
		{&engine.BrokerNeedsNode{Node: "node-b", Aside: []string{"node-c"}}, `restart "node-c" first` + forced},
		{&engine.ListUnwritten{Node: "node-b"},
			"restart it first, then stop it, or force node-b to go, and do without it until it is started"},
		{early(&engine.BrokerNeedsNode{Node: "node-b", Settling: once}), told + yet},
		{early(&engine.BrokerNeedsNode{Node: "node-b", FewMembers: true, Settling: once}), told + yet},
		{early(&engine.BrokerNeedsNode{Node: "node-b", Off: []string{"node-d"}, Settling: once}), `start "node-d" first, then ` + told + yet},
		{early(&engine.BrokerNeedsNode{Node: "node-b", Stopped: []string{"node-d"}, StoppedStreams: 1, Settling: once}), `restart "node-d" first, then ` + told + yet},
		{early(&engine.BrokerNeedsNode{Node: "node-b", Unlisted: []string{"node-d"}, Settling: once}), `restart "node-d" first, then ` + told + yet},
		{early(&engine.BrokerNeedsNode{Node: "node-b", Off: []string{"node-d"}, Aside: []string{"node-e"}, Settling: once}),
			`start "node-d" and restart "node-e" first, then ` + told + yet},
		{&engine.HoldsMore{Refusal: &engine.BrokerNeedsNode{Node: "node-b", Short: []string{"node-c"}, ShortStreams: 1, Settling: once},
			Lacking: []string{"node-c"}, Likely: true, FirstStart: []string{"node-c"}}, fills + yet},
		{&engine.HoldsMore{Refusal: &engine.BrokerNeedsNode{Node: "node-b", Short: []string{"node-c"}, ShortStreams: 1, Settling: []shortcopy.Settling{{Member: "node-c", Starts: 2}}},
			Lacking: []string{"node-c"}, Likely: true}, fills + forced + mayLose},
		{early(&engine.BrokerNeedsNode{Node: "node-b", Settling: []shortcopy.Settling{{Member: "node-c", Starts: 1}, {Member: "node-d", Starts: 2}}}),
			told + `, look at why "node-d" didn't stay up` + yet},
		{&engine.HoldsMore{Refusal: &engine.BrokerNeedsNode{Node: "node-b", Settling: []shortcopy.Settling{{Member: "node-c", Starts: 3}, {Member: "node-d", Starts: 2}}}},
			told + `, look at why "node-c" and "node-d" didn't stay up` + forced + mayLose},
		{&engine.HoldsMore{Refusal: &engine.BrokerNeedsNode{Node: "node-b", Settling: []shortcopy.Settling{{Member: "node-c", Starts: 2}}}, Lacking: []string{"node-d"}},
			told + `, look at why "node-c" didn't stay up, and don't force node-b: copies on "node-d" lack messages that its own hold`},
		{&engine.HoldsMore{Refusal: &engine.BrokerNeedsNode{Node: "node-b", Short: []string{"node-c"}, ShortStreams: 1}, Lacking: []string{"node-c"}}, fills},
		{&engine.HoldsMore{Refusal: &engine.BrokerNeedsNode{Node: "node-b", Short: []string{"node-c"}, ShortStreams: 1}, Lacking: []string{"node-c"}, Likely: true},
			fills + forced + mayLose},
		{&engine.HoldsMore{Refusal: away(restarts), Lacking: []string{"node-c"}, Likely: true}, waits + mayLose},
		{&engine.HoldsMore{Refusal: away(restarts)}, waits + mayLose},
		{early(away(restarts)), "wait for it" + yet},
		{&engine.HoldsMore{Refusal: away(restarts), Lacking: []string{"node-c"}, Likely: true, FirstStart: []string{"node-c"}}, "wait for it" + yet},
		{early(&engine.ListUnwritten{Node: "node-b"}), "restart it first, then stop it" + yet},
		{early(&engine.RolesNeedNode{Node: "node-b", Alone: true}), "have another node do that first" + yet},
		{early(&engine.WouldNotStart{Node: "node-b", Reason: "no such key"}), "put that right and ask again" + yet},
		{early(engine.ErrNodeUndecided), "ask again" + yet},
		{&engine.HoldsMore{Refusal: away(restarts), Lacking: []string{"node-d"}, FirstStart: []string{"node-c"}},
			`wait for it, and don't force node-b: copies on "node-d" lack messages that its own hold`},
		{&engine.HoldsMore{Refusal: engine.ErrNodeUndecided},
			"ask again, or force node-b to go without knowing" + mayLose},
		{&engine.HoldsMore{Refusal: engine.ErrNodeUndecided, Lacking: []string{"node-c"}},
			`ask again, and don't force node-b: copies on "node-c" lack messages that its own hold`},
		{&engine.HoldsMore{Refusal: away(restarts), Lacking: []string{"node-c", "node-d"}},
			`wait for it, and don't force node-b: copies on "node-c" and "node-d" lack messages that its own hold`},
		// Never without a way that works, and force behind the copying alone.
		{&engine.LastCopies{Node: "node-b", Streams: 1, Untold: []string{"node-c"}, Down: []string{"node-c"}},
			`start "node-c" and ask again once it is up. If it won't come back, ` + copied},
		{&engine.LastCopies{Node: "node-b", Streams: 1, Lacking: []string{"node-c"}}, copied},
		{&engine.HoldsMore{Refusal: engine.ErrNodeUndecided, Last: &engine.LastCopies{Node: "node-b", Streams: 41, Untold: []string{"node-a", "node-c"}}},
			"ask again. If that doesn't help, " + copied + ": node-b no longer writes its copies of 41 streams, and they may be the last whole ones"},
		{&engine.HoldsMore{Refusal: away(restarts), Last: &engine.LastCopies{Node: "node-b", Streams: 2, Untold: []string{"node-c"}}},
			"wait for it. If that doesn't help, " + copied + ": node-b no longer writes its copies of 2 streams, and they may be the last whole ones"},
		{&engine.ListUnwritten{Node: "node-b", Last: lasts},
			copied + ", and then stop it, or force node-b to go, and do without it until it is started"},
		{&engine.HoldsMore{Refusal: lasts, Lacking: []string{"node-c"}, Last: lasts},
			`wait until the copies on "node-c" lack no more messages that its own hold. If that doesn't end, ` + copied},
		{&engine.HoldsMore{Refusal: lasts, FirstStart: []string{"node-c"}, Last: lasts},
			`ask again in a minute or two: until then it can't be told whether the copies on "node-c" lack messages that its own hold`},
		{&engine.HoldsMore{Refusal: engine.ErrNodeUndecided, FirstStart: []string{"node-c"}, Last: lasts}, "ask again" + yet},
		{&engine.HoldsMore{Refusal: &engine.ListUnwritten{Node: "node-b", Last: lasts}, Lacking: []string{"node-c"}},
			`wait until the copies on "node-c" lack no more messages that its own hold. If that doesn't end, ` + copied + ", and then stop it"},
		{&engine.HoldsMore{Refusal: &engine.ListUnwritten{Node: "node-b", Last: lasts}, FirstStart: []string{"node-c"}},
			`ask again in a minute or two: until then it can't be told whether the copies on "node-c" lack messages that its own hold`},
	} {
		refusal, known := api.RenderNodeRefusal("node-b", tc.err)
		if hint, _ := refusal.Fields["hint"].(string); !known || hint != tc.says {
			t.Errorf("%v: somebody is told %q, want %q", tc.err, hint, tc.says)
		}
		if _, offers := refusal.Fields["actions"]; offers != strings.Contains(tc.says, "or force node-b") {
			t.Errorf("%v: forcing is offered: %t, beside %q", tc.err, offers, tc.says)
		}
	}
}
