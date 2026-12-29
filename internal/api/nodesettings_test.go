package api_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// A NODE'S SETTINGS ARE ANSWERED AS THE NODE SAYS THEM, whichever node is meant, with what nobody gave left out
// for whoever asks for that. A node with nothing against a change says so, rather than leaving it out. What became of
// the last one is said where there was one.
//
// Mutations: answer for the node that was asked; leave the refusal out where there is none; leave out what a flag
// gave, or nothing; leave out the change, or by when somebody has to have it kept.
func TestANodesSettingsAreAnsweredAsItSaysThem(t *testing.T) {
	t.Parallel()
	roles := config.SettingInForce{Path: "node.roles", Value: []any{"data"}, From: config.FromFlag, By: "-roles"}
	port := config.SettingInForce{Path: "api.port", Value: 8080, From: config.FromDefault}
	at := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	changed := &settingsfile.Change{Asked: settingsfile.Asked{By: "ada", ByKind: iam.ActorHuman, OperatorID: "op-1",
		At: at, Settings: []string{"api.port"}}, State: settingsfile.ChangePutBack, Why: "address already in use",
		SettledAt: at.Add(time.Minute)}
	waits := &settingsfile.Change{Asked: settingsfile.Asked{By: "ada", ByKind: iam.ActorHuman, OperatorID: "op-1", At: at,
		Settings: []string{"api.port"}, NeedsKeeping: true}, State: settingsfile.ChangeTrying, KeepBy: at.Add(12 * time.Minute)}
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetNodes: &fakeFleetNodes{
		settings: func(node string) (engine.NodeSettings, error) {
			says := engine.NodeSettings{Node: node, File: "/srv/" + node + ".yaml", Tag: "abc123",
				Settings:  map[string]any{"node": map[string]any{"id": node}},
				Effective: []config.SettingInForce{port, roles}}
			switch node {
			case "node-c":
				says.Change = changed
			case "node-d":
				says.Change = waits
			}
			return says, nil
		}}})
	saidRoles := map[string]any{"path": "node.roles", "value": []any{"data"}, "from": "flag", "by": "-roles"}
	saidPort := map[string]any{"path": "api.port", "value": 8080.0, "from": "default"}
	for path, effective := range map[string][]any{
		"/fleet/settings/node-b":                {saidPort, saidRoles},
		"/fleet/settings/node-b?defaults=true":  {saidPort, saidRoles},
		"/fleet/settings/node-b?defaults=false": {saidRoles},
	} {
		status, body := getAs(t, a, path)
		if want := map[string]any{"node": "node-b", "file": "/srv/node-b.yaml", "tag": "abc123", "refusal": nil,
			"settings":  map[string]any{"node": map[string]any{"id": "node-b"}},
			"effective": effective}; status != http.StatusOK || !reflect.DeepEqual(body, want) {
			t.Errorf("GET %s answered %d %v, want 200 %v", path, status, body, want)
		}
	}
	for node, more := range map[string]map[string]any{
		"node-c": {"state": "put_back", "why": "address already in use", "settled_at": "2026-04-01T09:01:00Z", "needs_keeping": false},
		"node-d": {"state": "trying", "keep_by": "2026-04-01T09:12:00Z", "needs_keeping": true},
	} {
		want := map[string]any{"by": "ada", "by_kind": "human", "operator_id": "op-1", "at": "2026-04-01T09:00:00Z",
			"settings": []any{"api.port"}}
		maps.Copy(want, more)
		if _, body := getAs(t, a, "/fleet/settings/"+node); !reflect.DeepEqual(body["change"], want) {
			t.Errorf("%s, whose file was changed, answers %v of that, want %v", node, body["change"], want)
		}
	}
}

// WHICH SETTINGS THERE ARE IS ANSWERED WITH ALL THAT A CHANGE OF ONE HAS TO BE, and with what can't be said of one as
// null, for whoever offers a change: what the setting takes, whether it is a credential's, and who may change it here.
//
// Mutations: answer the names alone; leave out a bound that isn't there; answer a node's own settings.
func TestTheSettingsThereAreSayWhatAChangeOfOneHasToBe(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	status, body := getAs(t, newApp(t, api.Options{Bootstrap: &b}), "/fleet/settings")
	said := map[any]map[string]any{}
	rows, _ := body["settings"].([]any)
	for _, row := range rows {
		row := row.(map[string]any)
		if said[row["path"]] = row; row["description"] == "" {
			t.Errorf("%v isn't described", row["path"])
		}
		delete(row, "description")
	}
	if status != http.StatusOK || len(rows) != len(config.Settings()) || len(said) != len(rows) {
		t.Fatalf("GET /fleet/settings answered %d with %d settings, %d of them by a name of their own, want %d", status,
			len(rows), len(said), len(config.Settings()))
	}
	for _, want := range []map[string]any{
		{"path": "logging.level", "class": "open", "person": false, "type": "string", "enum": []any{"debug", "info", "warn", "error"},
			"minimum": nil, "maximum": nil, "secret": false, "fleet_wide": false},
		{"path": "api.port", "class": "open", "person": false, "type": "integer", "minimum": 0.0, "maximum": 65535.0, "secret": false,
			"fleet_wide": false},
		{"path": "api.auth.tokens", "class": "person", "person": true, "type": "array", "items": "object", "minimum": nil, "maximum": nil,
			"secret": true, "fleet_wide": true},
		{"path": "node.id", "class": "procedure", "how": config.RuleOf("node.id").How, "person": false, "type": "string", "minimum": nil,
			"maximum": nil, "secret": false, "fleet_wide": false},
		{"path": "stream.replicas", "class": "fleet", "how": config.RuleOf("stream.replicas").How, "person": false, "type": "integer",
			"minimum": 0.0, "maximum": 5.0, "secret": false, "fleet_wide": false},
		{"path": "store.objects.s3.bucket", "class": "fleet", "how": config.RuleOf("stream.replicas").How, "person": true, "type": "string",
			"minimum": nil, "maximum": nil, "secret": false, "fleet_wide": false},
	} {
		if got := said[want["path"]]; !reflect.DeepEqual(got, want) {
			t.Errorf("%v is answered as %v, want %v", want["path"], got, want)
		}
	}
}

// A SETTING IS FOUND BY WHAT IT IS CALLED AND BY WHAT IT DOES, by every word of what is looked for and in either case. What
// nothing is about is answered with no setting, which a client reads as one.
//
// Mutations: take one word of them for enough; look at the names alone, or at what they do alone; tell the cases apart;
// answer null for none.
func TestASettingIsFoundByItsNameAndByWhatItDoes(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b})
	for q, want := range map[string][]any{
		"max_open_conns":          {"store.max_open_conns"},
		"Readers of the DATABASE": {"store.max_open_conns"},
		"logging rotated":         {"logging.file.max_backups"},
		"sails":                   {},
	} {
		status, body := getAs(t, a, "/fleet/settings?q="+url.QueryEscape(q))
		rows, listed := body["settings"].([]any)
		found := []any{}
		for _, row := range rows {
			found = append(found, row.(map[string]any)["path"])
		}
		if status != http.StatusOK || !listed || !slices.Equal(found, want) {
			t.Errorf("%q finds %v (%d), want %v", q, found, status, want)
		}
	}
}

// WHY NOTHING IN A NODE'S FILE IS CHANGED FROM HERE IS SAID AS THE REFUSAL OF A CHANGE, each reason with a code and
// something to do of its own, and with whether a person can still make a change where the file is. One that a node of a
// newer release gives, which this one can't know, is no yes.
//
// Mutations: say two of them alike; leave the tool's name out; take a reason nobody knows for none; have a person write
// to a file that can't be read, or that the node is trying.
func TestWhyNothingInANodesFileIsChangedIsARefusalOfItsOwn(t *testing.T) {
	t.Parallel()
	var why *engine.SettingsRefusal
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetNodes: &fakeFleetNodes{
		settings: func(node string) (engine.NodeSettings, error) {
			return engine.NodeSettings{Node: node, Refusal: why}, nil
		}}})
	hints := map[string]string{}
	for _, tc := range []struct {
		why          engine.SettingsRefusal
		code         string
		detail, hint string
		byHand       bool
	}{
		{engine.SettingsRefusal{Code: engine.SettingsManaged, Tool: "ansible"}, "node_settings_managed",
			"Ansible writes the file, and would write over a change made here.", "Make the change where ansible takes the file from.", true},
		{engine.SettingsRefusal{Code: engine.SettingsUnreadable, Detail: "line 3: did not find expected key"},
			"node_settings_unreadable", "The file can't be read as it is now: line 3: did not find expected key.", "Put the file right", false},
		{engine.SettingsRefusal{Code: engine.SettingsUnwritable, Detail: "its folder, /etc/crewlet, is mounted to be read only"},
			"node_settings_unwritable", "Its folder, /etc/crewlet, is mounted to be read only.", "Make the change in the file yourself", true},
		{engine.SettingsRefusal{Code: engine.SettingsShared, Nodes: []string{"node-c"}}, "node_settings_shared",
			`"node-c" reads the same file, and would go by what is changed here as well.`, "Give each node a file of its own", true},
		{engine.SettingsRefusal{Code: engine.SettingsChanging}, "node_settings_changing",
			"The file was changed, and the node hasn't got to work with that yet.", "Wait until the node is at work", false},
		{engine.SettingsRefusal{Code: engine.SettingsChanging, AtWork: true}, "node_settings_changing",
			"The node is at work with its last change, and goes back to what it had unless somebody has it keep that.",
			"Have the node keep that first", false},
		{engine.SettingsRefusal{Code: engine.SettingsEdited}, "node_settings_edited",
			"The file was edited since the node started, so what it says now was never tried.", "Restart the node", false},
		{engine.SettingsRefusal{Code: engine.SettingsUndecided, Detail: "no such device"}, "node_settings_undecided",
			"Whether the file can be changed couldn't be told: no such device.", "Put that right", true},
		{engine.SettingsRefusal{Code: "sealed"}, "node_settings_undecided", "that this one has no words for: sealed.", "Put that right", true},
	} {
		why = &tc.why
		status, body := getAs(t, a, "/fleet/settings/node-b")
		refusal, _ := body["refusal"].(map[string]any)
		detail, _ := refusal["detail"].(string)
		hint, _ := refusal["hint"].(string)
		message, _ := refusal["message"].(string)
		if status != http.StatusOK || refusal["error"] != tc.code || !strings.HasSuffix(detail, tc.detail) ||
			!strings.HasPrefix(hint, tc.hint) || message == "" || refusal["by_hand"] != tc.byHand {
			t.Errorf("%+v is answered %d %v, want %s: %s %s, by hand: %t", tc.why, status, refusal, tc.code, tc.detail,
				tc.hint, tc.byHand)
		}
		if other, said := hints[hint]; said && other != tc.code {
			t.Errorf("%s and %s have a person do the same: %q", other, tc.code, hint)
		}
		hints[hint] = tc.code
	}
}

// SETTINGS THAT COULDN'T BE READ ARE REFUSED AS AN ORDER IS, so whoever asks tells a node that is down from one to
// ask again, but nobody is told to look at what a node may be doing that was only asked something.
//
// Mutation: answer an empty file; keep an order's advice.
func TestSettingsThatCantBeReadAreRefused(t *testing.T) {
	t.Parallel()
	var err error
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetNodes: &fakeFleetNodes{
		settings: func(string) (engine.NodeSettings, error) { return engine.NodeSettings{}, err }}})
	const again = "Ask again in a moment, or ask the node itself at its own address."
	for _, tc := range []struct {
		err    error
		status int
		code   string
		hint   string
	}{
		{engine.ErrNodeNotRunning, http.StatusNotFound, "node_not_running", "Name a node that runs, or ask again once this one is back."},
		{engine.ErrNodeStopping, http.StatusConflict, "node_stopping", again},
		{engine.ErrNodeRestarted, http.StatusConflict, "node_restarted", "Look at how it is now, and ask again if you still want it."},
		{engine.ErrNodeNotAsked, http.StatusServiceUnavailable, "node_not_asked", "Ask again, or ask the node itself at its own address."},
		{fmt.Errorf("%w: %w", engine.ErrNodeNotAsked, coord.ErrUnavailable), http.StatusServiceUnavailable, "node_not_asked",
			"Ask again, or ask the node itself at its own address."},
		{engine.ErrNodeUnanswered, http.StatusGatewayTimeout, "node_unanswered", again},
		{errors.New("the disk is full"), http.StatusInternalServerError, "node_settings_failed", "Look at that node's log."},
	} {
		err = tc.err
		rec := send(t, a, http.MethodGet, "/fleet/settings/node-b")
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if _, answered := body["settings"]; rec.Code != tc.status || body["error"] != tc.code || body["hint"] != tc.hint || answered {
			t.Errorf("%v is answered %d %v, want %d %s: %s", tc.err, rec.Code, body, tc.status, tc.code, tc.hint)
		}
		if waits := rec.Header().Get("Retry-After") != ""; waits != (tc.status == http.StatusServiceUnavailable) {
			t.Errorf("%v is answered %d with Retry-After %q", tc.err, rec.Code, rec.Header().Get("Retry-After"))
		}
	}
}

// ASK CREWLET READS WHAT SOMEBODY GAVE A NODE, not the hundred defaults beside it: an answer that one step doesn't
// hold is cut, and what is left out may be what was asked about.
//
// Mutation: have it read the defaults as well.
func TestAskCrewletReadsWhatSomebodyGaveANode(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{FleetNodes: &fakeFleetNodes{
		settings: func(node string) (engine.NodeSettings, error) {
			says := engine.NodeSettings{Node: node, File: "/etc/crewlet/crewlet.yaml", Settings: map[string]any{}}
			for path := range config.SettingRules() {
				says.Effective = append(says.Effective, config.SettingInForce{Path: path, Value: 1, From: config.FromDefault})
			}
			says.Effective = append(says.Effective, config.SettingInForce{Path: "node.roles", Value: "data", From: config.FromFile})
			return says, nil
		}}})
	table, err := catalog.NewRouteTable(a.AssistantRoutes())
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range catalog.GenericTools(table, iam.Principal{Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}, nil) {
		if tool.Name != catalog.ReadAPITool {
			continue
		}
		args := map[string]any{"route": "GET /fleet/settings/{node}", "path": map[string]any{"node": "node-b"}}
		req, err := tool.Request(args)
		if err != nil {
			t.Fatal(err)
		}
		shaped, err := catalog.Shape(tool, args, exec.Response{Status: http.StatusOK, Body: askHarness(t, a, req)},
			provenance.NewBoundary(), time.Now(), cards.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(shaped.Model, "node.roles") || strings.Contains(shaped.Model, string(config.FromDefault)) {
			t.Errorf("the model reads %s, want what somebody gave and nothing else", shaped.Model)
		}
		return
	}
	t.Fatal("Ask Crewlet has no tool that reads the API")
}
