package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// askedChange is a change as the engine was asked for it.
type askedChange struct {
	node   string
	change engine.SettingsChange
}

// changesNodes is an app whose nodes answer a change as says does, what they were asked, and what the audit has.
func changesNodes(t *testing.T, says func() (engine.SettingsChanged, error)) (*api.App, *[]askedChange, *operateAudit) {
	t.Helper()
	asked, audit, b := &[]askedChange{}, &operateAudit{}, closedPosture()
	return newApp(t, api.Options{Bootstrap: &b, Audit: audit, FleetNodes: &fakeFleetNodes{
		change: func(node string, c engine.SettingsChange) (engine.SettingsChanged, error) {
			*asked = append(*asked, askedChange{node, c})
			return says()
		}}}), asked, audit
}

// patchSettings sends body to path as a merge patch, with more headers, and is what that is answered.
func patchSettings(t *testing.T, a *api.App, path, body string, header map[string]string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer secret")
	r.Header.Set("Content-Type", "application/merge-patch+json")
	for name, value := range header {
		r.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, r)
	var answer map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("PATCH %s answers %d %q: %v", path, rec.Code, rec.Body, err)
	}
	return rec, answer
}

// A CHANGE REACHES THE NODE AS IT WAS ASKED FOR: which node, what of its file, from which answer, and whether it is only to
// be judged. A number keeps every digit. What the node makes of it is answered whole, with whether it restarts told by the
// status as well; only a change that restarts it is on the record, by the settings it names and nothing else that it says.
//
// Mutations: read the patch into floats; make a check a change; leave the tag out, or its quotes in; answer 202 to a change
// that does nothing, or say nothing of one that somebody has to have it keep, or of when the node tries it; record a check,
// what a setting holds, or what is none.
func TestAChangeReachesTheNodeAsItWasAskedFor(t *testing.T) {
	t.Parallel()
	var out engine.SettingsChanged
	a, asked, audit := changesNodes(t, func() (engine.SettingsChanged, error) { return out, nil })
	moves := []config.SettingMove{{Path: "node.max_concurrent", SettingRule: config.SettingRule{Class: config.SettingOpen}, Before: 2, After: 4}}
	warnings := []config.CheckedWarning{{Warning: config.Warning{Path: "store.path", Message: "it is on a small disk"}, Introduced: true}}
	saidMoves := []any{map[string]any{"path": "node.max_concurrent", "class": "open", "person": false, "before": 2.0, "after": 4.0}}
	away := &engine.AwayNode{Node: "node-b", Reason: coord.AwayRestart, State: coord.AwayDraining, Since: clock}
	by := iam.Actor{Name: "token:founder", Kind: iam.ActorOperator, OperatorID: "token:founder"}
	// The last is no setting, and may be anything.
	const patch = `{"node": {"max_concurrent": 4}, "stream": {"store_max_bytes": 9007199254740993}, "a word of theirs": true}`
	change := func(more engine.SettingsChange) engine.SettingsChange {
		more.Patch, more.Trusted, more.By = json.RawMessage(patch), true, by
		return more
	}
	for _, tc := range []struct {
		query   string
		header  map[string]string
		out     engine.SettingsChanged
		want    engine.SettingsChange
		status  int
		changed bool
	}{
		{"", nil, engine.SettingsChanged{Node: "node-b", Moves: moves, Warnings: warnings, NeedsKeeping: true,
			TriedBy: engine.TriedByRestart, Away: away}, change(engine.SettingsChange{}), http.StatusAccepted, true},
		{"&now=true&force=true", map[string]string{"If-Match": `"abc123"`, "Content-Type": "application/json"},
			engine.SettingsChanged{Node: "node-b", Moves: moves, Warnings: warnings, TriedBy: engine.TriedByStart, Away: away},
			change(engine.SettingsChange{Now: true, Force: true, Base: "abc123"}), http.StatusAccepted, true},
		{"&dry_run=true&now=false", map[string]string{"If-Match": "abc123"},
			engine.SettingsChanged{Node: "node-b", Moves: moves, Warnings: warnings, TriedBy: engine.TriedByNextStart},
			change(engine.SettingsChange{Check: true, Base: "abc123"}), http.StatusOK, true},
		{"&dry_run=false", map[string]string{"If-Match": "*"},
			engine.SettingsChanged{Node: "node-b", Moves: []config.SettingMove{}, Warnings: []config.CheckedWarning{}},
			change(engine.SettingsChange{}), http.StatusOK, false},
	} {
		out, *asked, audit.records = tc.out, nil, nil
		rec, body := patchSettings(t, a, "/fleet/settings/node-b?confirm=node-b"+tc.query, `{"settings": `+patch+`}`, tc.header)
		if want := []askedChange{{"node-b", tc.want}}; !reflect.DeepEqual(*asked, want) {
			t.Errorf("%q has the engine asked %+v, want %+v", tc.query, *asked, want)
		}
		restarts := tc.out.Away != nil
		if _, said := body["away"].(map[string]any); rec.Code != tc.status || said != restarts || body["node"] != "node-b" ||
			body["changed"] != tc.changed || body["needs_keeping"] != tc.out.NeedsKeeping || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%q is answered %d %v, want %d and what the node says of itself", tc.query, rec.Code, body, tc.status)
		}
		if tried, _ := body["tried_by"].(string); tried != string(tc.out.TriedBy) {
			t.Errorf("%q is answered as tried by %q, want by %q", tc.query, tried, tc.out.TriedBy)
		}
		moved, warned := []any{}, []any{}
		if tc.changed {
			moved, warned = saidMoves, []any{"store.path: it is on a small disk (true)"}
		}
		said, listed := body["warnings"].([]any)
		for i, warning := range said {
			w, _ := warning.(map[string]any)
			said[i] = fmt.Sprintf("%v: %v (%v)", w["path"], w["message"], w["introduced"])
		}
		if !reflect.DeepEqual(body["moves"], moved) || !listed || !reflect.DeepEqual(said, warned) {
			t.Errorf("%q is answered with the moves %v and the warnings %v, want %v and %v", tc.query, body["moves"], said, moved, warned)
		}
		var records []any
		for _, record := range audit.records {
			records = append(records, *record.(*types.NodeOrdered))
		}
		var recorded []any
		if restarts {
			recorded = []any{types.NewNodeOrdered(types.NodeOrdered{ActorName: by.Name, ActorKind: string(by.Kind),
				OperatorID: by.OperatorID, Ordered: "node-b", Action: "change", Now: tc.want.Now, Force: tc.want.Force,
				Settings: []string{"node.max_concurrent", "stream.store_max_bytes"}, Remote: "192.0.2.1",
				Outcome: types.AuditApplied})}
		}
		if !reflect.DeepEqual(records, recorded) {
			t.Errorf("%q is recorded as %+v, want %+v", tc.query, records, recorded)
		}
	}
	*asked = nil
	anonymous := httptest.NewRecorder()
	a.ServeHTTP(anonymous, httptest.NewRequest(http.MethodPatch, "/fleet/settings/node-b?confirm=node-b",
		strings.NewReader(`{"settings": {}}`)))
	if anonymous.Code != http.StatusUnauthorized || len(*asked) > 0 {
		t.Errorf("a change nobody signed in for is answered %d, and has the engine asked %+v", anonymous.Code, *asked)
	}
}

// A REQUEST THAT DOESN'T SAY WHAT IT WANTS CHANGES NOTHING, on a node or for the whole fleet, and is told what to send: a word
// for a check that means none is no change either, nor is a key beside the settings that nobody reads.
//
// Mutations: take what isn't `true` for false; ignore another key; take null, or a list, for a change to nothing; read a body
// of any size; take a list of tags for one.
func TestARequestThatDoesNotSayWhatItChangesIsRefused(t *testing.T) {
	t.Parallel()
	b, audit, asked, fleet := closedPosture(), &operateAudit{}, 0, &fakeFleetSettings{}
	a := newApp(t, api.Options{Bootstrap: &b, Audit: audit, FleetSettings: fleet, FleetNodes: &fakeFleetNodes{
		change: func(string, engine.SettingsChange) (engine.SettingsChanged, error) {
			asked++
			return engine.SettingsChanged{}, nil
		}}})
	const node, whole, fine = "/fleet/settings/node-b?confirm=node-b", "/fleet/settings?", `{"settings": {"node": {"max_concurrent": 4}}}`
	for name, tc := range map[string]struct {
		path, body string
		header     map[string]string
		status     int
		code       string
	}{
		"another node confirmed":   {"/fleet/settings/node-b?confirm=node-c", fine, nil, http.StatusBadRequest, "confirm_required"},
		"no node confirmed":        {"/fleet/settings/node-b", fine, nil, http.StatusBadRequest, "confirm_required"},
		"no node id":               {"/fleet/settings/-b?confirm=-b", fine, nil, http.StatusBadRequest, "node_order_invalid"},
		"a check misspelled":       {node + "&dry_run=yes", fine, nil, http.StatusBadRequest, "invalid_query"},
		"a check twice":            {node + "&dry_run=true&dry_run=false", fine, nil, http.StatusBadRequest, "invalid_query"},
		"a hurry misspelled":       {node + "&now=1", fine, nil, http.StatusBadRequest, "invalid_query"},
		"a force misspelled":       {node + "&force=TRUE", fine, nil, http.StatusBadRequest, "invalid_query"},
		"no body":                  {node, "", nil, http.StatusBadRequest, "invalid_body"},
		"no settings":              {node, `{}`, nil, http.StatusBadRequest, "invalid_body"},
		"settings that are null":   {node, `{"settings": null}`, nil, http.StatusBadRequest, "invalid_body"},
		"settings that are a list": {node, `{"settings": []}`, nil, http.StatusBadRequest, "invalid_body"},
		"a key beside them":        {node, `{"settings": {}, "dry_run": true}`, nil, http.StatusBadRequest, "invalid_body"},
		"a body cut short":         {node, `{"settings": {`, nil, http.StatusBadRequest, "invalid_body"},
		"a body past the bound": {node, `{"settings": {"node": {"managed_by": "` + strings.Repeat("a", 256<<10) + `"}}}`, nil,
			http.StatusRequestEntityTooLarge, "body_too_large"},
		"a JSON patch": {node, fine, map[string]string{"Content-Type": "application/json-patch+json"},
			http.StatusUnsupportedMediaType, "unsupported_patch_media_type"},
		"two tags":     {node, fine, map[string]string{"If-Match": `"a", "b"`}, http.StatusBadRequest, "bad_if_match"},
		"an empty tag": {node, fine, map[string]string{"If-Match": `""`}, http.StatusBadRequest, "bad_if_match"},
	} {
		paths := []string{tc.path}
		if rest, both := strings.CutPrefix(tc.path, node); both && !strings.Contains(rest, "now") && !strings.Contains(rest, "force") {
			paths = append(paths, whole+strings.TrimPrefix(rest, "&"))
		}
		for _, path := range paths {
			rec, body := patchSettings(t, a, path, tc.body, tc.header)
			// A body past the bound is told so by the sentence of its code.
			hint, _ := body["hint"].(string)
			if rec.Code != tc.status || body["error"] != tc.code || hint == "" && tc.status != http.StatusRequestEntityTooLarge {
				t.Errorf("%s to %s is answered %d %v, want %d %s and what to send", name, path, rec.Code, body, tc.status, tc.code)
			}
		}
	}
	if asked > 0 || len(fleet.asked) > 0 || len(audit.records) > 0 {
		t.Errorf("the engine was asked %d times for a node and %d times for the fleet, and %d changes are on record", asked,
			len(fleet.asked), len(audit.records))
	}
}

// EVERY REFUSAL OF A CHANGE SENDS A PERSON SOMEWHERE OF ITS OWN: what is wrong with it is said setting by setting, and where
// it has to be made by hand they are handed it, ready to be written, as they asked for it: the same whether the node can't
// write the file at all or only this change of it. Forcing gets past none of these,
// so none offers it. What was refused is on the record as that, but for a check.
//
// Mutations: answer two of them alike; leave the change to make out, or hand it out where making it by hand is no way out;
// offer to force a file that the node wouldn't start with; have a restart forced in place of the change; record a check.
func TestEveryRefusalOfAChangeIsAnsweredAsItIs(t *testing.T) {
	t.Parallel()
	var refuses error
	a, _, audit := changesNodes(t, func() (engine.SettingsChanged, error) { return engine.SettingsChanged{}, refuses })
	moves := []config.SettingMove{{Path: "store.path"}, {Path: "secrets.keys"}}
	kept := func(code engine.SettingsRefusalCode) error {
		return &engine.SettingsRefusal{Code: code, Tool: "ansible", Detail: "the folder is read-only"}
	}
	theirs := map[string]any{"give": "node:\n  max_concurrent: 4\n", "remove": []any{"logging.level"}}
	hints := map[string]string{}
	for _, tc := range []struct {
		err    error
		status int
		code   string
		detail string
		// more is what else the refusal says.
		more map[string]any
	}{
		{&engine.SettingsInvalid{Problems: []config.Problem{{Path: "node.max_concurrent", Segments: config.Path{"node", "max_concurrent"},
			Kind: "out_of_range", Message: "node.max_concurrent: at least 1"}}}, http.StatusBadRequest, "validation_error",
			"node.max_concurrent: at least 1.", map[string]any{"problems": []any{map[string]any{"path": "node.max_concurrent",
				"segments": []any{"node", "max_concurrent"}, "kind": "out_of_range", "message": "node.max_concurrent: at least 1"}}}},
		{&config.FleetSettingError{Moves: moves}, http.StatusConflict, "node_settings_fleet", "store.path",
			map[string]any{"settings": []any{"store.path", "secrets.keys"}}},
		{&config.ProcedureError{Moves: moves}, http.StatusConflict, "node_settings_procedure", "store.path",
			map[string]any{"settings": []any{"store.path", "secrets.keys"}}},
		{engine.ErrSettingsMoved, http.StatusPreconditionFailed, "version_moved", "since they were read", nil},
		{kept(engine.SettingsManaged), http.StatusConflict, "node_settings_managed", "Ansible writes the file", map[string]any{"change": theirs}},
		{kept(engine.SettingsUnwritable), http.StatusConflict, "node_settings_unwritable", "folder is read-only", map[string]any{"change": theirs}},
		{kept(engine.SettingsShared), http.StatusConflict, "node_settings_shared", "", map[string]any{"change": theirs}},
		{kept(engine.SettingsByHand), http.StatusConflict, "node_settings_by_hand", "", map[string]any{"change": theirs}},
		{kept(engine.SettingsUndecided), http.StatusServiceUnavailable, "node_settings_undecided", "", map[string]any{"change": theirs}},
		{kept(engine.SettingsChanging), http.StatusConflict, "node_settings_changing", "", nil},
		{kept(engine.SettingsEdited), http.StatusConflict, "node_settings_edited", "", nil},
		{kept(engine.SettingsUnreadable), http.StatusConflict, "node_settings_unreadable", "", nil},
		{&engine.WouldNotStart{Node: "node-b", Reason: "no such key"}, http.StatusConflict, "node_would_not_start", "no such key", nil},
		// And as an order is refused.
		{&engine.OthersAway{Nodes: []coord.NodeAway{{Node: "node-c", Reason: coord.AwayRestart}}}, http.StatusConflict, "nodes_away",
			"node-c is restarting", map[string]any{"actions": []any{"wait", "force"}}},
		{&engine.HoldsMore{Refusal: &engine.OthersAway{Nodes: []coord.NodeAway{{Node: "node-c", Reason: coord.AwayRestart}}},
			Lacking: []string{"node-d"}}, http.StatusConflict, "nodes_away", "node-c is restarting", nil},
		{&engine.HoldsMore{Refusal: &engine.OthersAway{Nodes: []coord.NodeAway{{Node: "node-c", Reason: coord.AwayRestart}}},
			Last: &engine.LastCopies{Node: "node-b", Streams: 2, Lacking: []string{"node-c"}}}, http.StatusConflict, "nodes_away",
			"node-c is restarting", nil},
		{&engine.LastCopies{Node: "node-b", Streams: 2, Lacking: []string{"node-c"}}, http.StatusConflict, "node_last_copies",
			"othing was changed: node-b no longer writes its copies of 2 streams, and they are the last whole ones: those on \"node-c\" lack messages. " +
				"This change restarts the node, which would start them again at once", nil},
		{&engine.RolesNeedNode{Node: "node-b", Roles: []placement.NodeRole{placement.RoleWorkers}}, http.StatusConflict, "node_needed",
			`"workers"`, map[string]any{"actions": []any{"wait", "force"}}},
		{fmt.Errorf("%w (node-b: it isn't at work)", engine.ErrNodeNotRunning), http.StatusNotFound, "node_not_running", "it isn't at work", nil},
		{fmt.Errorf("%w (node-b)", engine.ErrNodeStopping), http.StatusConflict, "node_stopping", "", nil},
		{errors.New("the disk is full"), http.StatusInternalServerError, "node_settings_failed", "The disk is full", nil},
	} {
		refuses = tc.err
		for _, query := range []string{"", "&dry_run=true"} {
			audit.records = nil
			rec, body := patchSettings(t, a, "/fleet/settings/node-b?confirm=node-b"+query,
				`{"settings": {"node": {"max_concurrent": 4}, "logging": {"level": null}}}`, nil)
			detail, _ := body["detail"].(string)
			hint, _ := body["hint"].(string)
			message, _ := body["message"].(string)
			if rec.Code != tc.status || body["error"] != tc.code || !strings.Contains(detail, tc.detail) || detail == "" ||
				hint == "" || message == "" {
				t.Errorf("%v is answered %d %v, want %d %s: %s", tc.err, rec.Code, body, tc.status, tc.code, tc.detail)
			}
			for _, name := range []string{"problems", "settings", "change", "actions"} {
				if !reflect.DeepEqual(body[name], tc.more[name]) {
					t.Errorf("%v is answered with the %s %v, want %v", tc.err, name, body[name], tc.more[name])
				}
			}
			if _, force := tc.more["actions"]; force && !strings.Contains(hint, "force node-b") {
				t.Errorf("%v is answered with the hint %q, want it to name the node that is forced", tc.err, hint)
			}
			if strings.Contains(hint, "-force") && !strings.Contains(hint, "crewlet fleet set node-b … -force") {
				t.Errorf("%v is answered with the hint %q, want it to force the change and by its command", tc.err, hint)
			}
			if other, said := hints[hint]; said && other != tc.code && tc.code != "node_settings_by_hand" {
				t.Errorf("%s and %s have a person do the same: %q", other, tc.code, hint)
			}
			hints[hint] = tc.code
			if waits := rec.Header().Get("Retry-After") != ""; waits != (tc.status == http.StatusServiceUnavailable) {
				t.Errorf("%v is answered %d with Retry-After %q", tc.err, rec.Code, rec.Header().Get("Retry-After"))
			}
			if recorded := len(audit.records) == 1; recorded != (query == "") {
				t.Errorf("%v of %q left %d records", tc.err, query, len(audit.records))
			}
			for _, record := range audit.records {
				got := *record.(*types.NodeOrdered)
				outcome, refusal := types.AuditRefused, tc.code
				if tc.status == http.StatusInternalServerError {
					outcome, refusal = types.AuditFailed, ""
				}
				if got.Outcome != outcome || got.Refusal != refusal || got.Action != "change" || got.Ordered != "node-b" ||
					!slices.Equal(got.Settings, []string{"logging.level", "node.max_concurrent"}) {
					t.Errorf("%v is recorded as %+v, want it %s for %q", tc.err, got, outcome, refusal)
				}
			}
		}
	}
}

// A NODE IS TOLD TO KEEP ITS CHANGED SETTINGS BY WHOEVER ASKED, with whether they may change what only a person may, and what
// became of the change is answered. It is on record with the settings that it is about; so is one that was refused, each of
// which sends a person somewhere of its own.
//
// Mutations: ask another node, or for nobody; leave it off the record, or the settings out; answer what the node has nothing
// of as a failure.
func TestANodeIsToldToKeepItsSettings(t *testing.T) {
	t.Parallel()
	type told struct {
		node string
		keep engine.SettingsKeep
	}
	var asked []told
	var refuses error
	audit, b := &operateAudit{}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, Audit: audit, FleetNodes: &fakeFleetNodes{
		keep: func(node string, k engine.SettingsKeep) (*settingsfile.Change, error) {
			if asked = append(asked, told{node, k}); refuses != nil {
				return nil, refuses
			}
			return &settingsfile.Change{Asked: settingsfile.Asked{By: "ada", Settings: []string{"api.port"}, NeedsKeeping: true},
				State: settingsfile.ChangeKept}, nil
		}}})
	by := iam.Actor{Name: "token:founder", Kind: iam.ActorOperator, OperatorID: "token:founder"}
	hints := map[any]string{}
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{nil, http.StatusOK, ""},
		{engine.ErrNothingToKeep, http.StatusConflict, "node_settings_nothing_to_keep"},
		{fmt.Errorf("%w (node-b)", engine.ErrNodeStarting), http.StatusConflict, "node_starting"},
		{fmt.Errorf("%w (node-b)", engine.ErrNodeRestarting), http.StatusConflict, "node_restarting"},
		{fmt.Errorf("%w (node-b)", engine.ErrNodeNotRunning), http.StatusNotFound, "node_not_running"},
		{errors.New("the disk is full"), http.StatusInternalServerError, "node_settings_failed"},
	} {
		refuses, asked, audit.records = tc.err, nil, nil
		rec := send(t, a, http.MethodPost, "/fleet/settings/node-b/keep")
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if want := []told{{"node-b", engine.SettingsKeep{Trusted: true, By: by}}}; !reflect.DeepEqual(asked, want) {
			t.Errorf("the engine was asked %+v, want %+v", asked, want)
		}
		record := types.NodeOrdered{ActorName: by.Name, ActorKind: string(by.Kind), OperatorID: by.OperatorID, Ordered: "node-b",
			Action: "keep", Remote: "192.0.2.1", Outcome: types.AuditRefused, Refusal: tc.code}
		if tc.err == nil {
			change, _ := body["change"].(map[string]any)
			if rec.Code != tc.status || body["node"] != "node-b" || change["state"] != "kept" || change["by"] != "ada" ||
				rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("it is answered %d %v, want what became of the change", rec.Code, body)
			}
			record.Outcome, record.Settings = types.AuditApplied, []string{"api.port"}
		} else {
			if rec.Code != tc.status || body["error"] != tc.code || body["message"] == nil || body["detail"] == nil || body["hint"] == nil {
				t.Errorf("%v is answered %d %v, want %d %s", tc.err, rec.Code, body, tc.status, tc.code)
			}
			if other, said := hints[body["hint"]]; said {
				t.Errorf("%s and %s have a person do the same: %q", other, tc.code, body["hint"])
			}
			hints[body["hint"]] = tc.code
			if tc.status == http.StatusInternalServerError {
				record.Outcome, record.Refusal = types.AuditFailed, ""
			}
		}
		recorded := make([]types.NodeOrdered, len(audit.records))
		for i, said := range audit.records {
			recorded[i] = *said.(*types.NodeOrdered)
		}
		if want := []types.NodeOrdered{types.NewNodeOrdered(record)}; !reflect.DeepEqual(recorded, want) {
			t.Errorf("%v is recorded as %+v, want %+v", tc.err, recorded, want)
		}
	}
	asked = nil
	anonymous := httptest.NewRecorder()
	a.ServeHTTP(anonymous, httptest.NewRequest(http.MethodPost, "/fleet/settings/node-b/keep", nil))
	if anonymous.Code != http.StatusUnauthorized {
		t.Errorf("a word nobody signed in for is answered %d", anonymous.Code)
	}
	if rec := send(t, a, http.MethodPost, "/fleet/settings/-b/keep"); rec.Code != http.StatusBadRequest || len(asked) > 0 {
		t.Errorf("a word for no node is answered %d %s, and has the engine asked %+v", rec.Code, rec.Body, asked)
	}
}

// A SCREEN HOLDS WHAT IT SHOWS BY THE TAG IT WAS ANSWERED WITH: it is spared the same answer again, and sends that tag with
// a change. The defaults that are left out move the tag no more than whoever asks does.
//
// Mutations: tag what is answered in place of what the node says; answer 304 to another tag; leave it out of either place;
// have a browser keep the answer.
func TestTheSettingsAnswerIsHeldByItsTag(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetNodes: &fakeFleetNodes{
		settings: func(node string) (engine.NodeSettings, error) {
			return engine.NodeSettings{Node: node, Tag: "abc123", Settings: map[string]any{}}, nil
		}}})
	for _, tc := range []struct {
		path, held string
		status     int
	}{
		{"/fleet/settings/node-b", "", http.StatusOK},
		{"/fleet/settings/node-b?defaults=false", "", http.StatusOK},
		{"/fleet/settings/node-b", `"another"`, http.StatusOK},
		{"/fleet/settings/node-b", `"abc123"`, http.StatusNotModified},
		{"/fleet/settings/node-b?defaults=false", `W/"abc123"`, http.StatusNotModified},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.Header.Set("Authorization", "Bearer secret")
		if tc.held != "" {
			r.Header.Set("If-None-Match", tc.held)
		}
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, r)
		if rec.Code != tc.status || rec.Header().Get("ETag") != `"abc123"` || rec.Header().Get("Cache-Control") != "no-store" ||
			(rec.Code == http.StatusOK) != strings.Contains(rec.Body.String(), `"tag":"abc123"`) {
			t.Errorf("GET %s with %q is answered %d %v %s, want %d", tc.path, tc.held, rec.Code, rec.Header(), rec.Body, tc.status)
		}
	}
}

// theNodesFile is the settings file of the node whose settings Ask Crewlet proposes to change here.
const theNodesFile = `node:
  id: node-b
  max_concurrent: 2
  labels: {zone: a}
store:
  path: /srv/crewlet/crewlet.db
stream:
  store_dir: /srv/crewlet/stream
  store_max_bytes: 8589934592
secrets:
  active_key_id: k1
  keys: [{id: k1, material: "${CREWLET_KEY}"}]
logging:
  level: debug
`

// proposedChange is the card that Ask Crewlet's change of [theNodesFile] by patch comes to, over the API and as config has
// that change, where the node has says to tell of it besides, and what the node was asked.
func proposedChange(t *testing.T, patch string, says engine.SettingsChanged) (proposal.Preview, []engine.SettingsChange, error) {
	t.Helper()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	env := config.NewResolver(config.MapSource{"CREWLET_KEY": secrets.EncodeKey(key)})
	file, err := config.ParseNodeFile([]byte(theNodesFile))
	if err != nil {
		t.Fatal(err)
	}
	var asked []engine.SettingsChange
	a := newApp(t, api.Options{FleetNodes: &fakeFleetNodes{
		settings: func(node string) (engine.NodeSettings, error) {
			inForce, err := config.InForce([]byte(theNodesFile), env, nil, func(*config.Bootstrap) error { return nil })
			return engine.NodeSettings{Node: node, Tag: "abc123", Settings: file.Shown(), Effective: inForce}, err
		},
		change: func(node string, c engine.SettingsChange) (engine.SettingsChanged, error) {
			asked = append(asked, c)
			var sent map[string]any
			numbers := json.NewDecoder(strings.NewReader(string(c.Patch)))
			numbers.UseNumber()
			if err := numbers.Decode(&sent); err != nil {
				return engine.SettingsChanged{}, err
			}
			made, err := file.Change(sent, env)
			if err != nil {
				return engine.SettingsChanged{}, err
			}
			out := says
			out.Node, out.Moves = node, made.Moves
			return out, nil
		}}})
	var settings map[string]any
	if err = json.Unmarshal([]byte(patch), &settings); err != nil {
		t.Fatal(err)
	}
	card, err := cardOf(t, a, map[string]any{"route": "PATCH /fleet/settings/{node}", "path": map[string]any{"node": "node-b"},
		"query": map[string]any{"confirm": "node-b"}, "body": map[string]any{"settings": settings}})
	return card, asked, err
}

// cardOf is the card that Ask Crewlet's change by args comes to over a's API, for an administrator.
func cardOf(t *testing.T, a *api.App, args map[string]any) (proposal.Preview, error) {
	t.Helper()
	table, err := catalog.NewRouteTable(a.AssistantRoutes())
	if err != nil {
		t.Fatal(err)
	}
	tools := catalog.GenericTools(table, iam.Principal{Kind: iam.KindPerson, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}, nil)
	at := slices.IndexFunc(tools, func(tool catalog.Tool) bool { return tool.Name == catalog.ProposeAPIChangeTool })
	if at < 0 {
		t.Fatal("Ask Crewlet has no tool that changes anything")
	}
	send := func(_ context.Context, req exec.Request) (exec.Response, error) {
		r := httptest.NewRequest(req.Method, req.Path+"?"+req.Query.Encode(), strings.NewReader(string(req.Body)))
		if req.IfMatch != "" {
			r.Header.Set("If-Match", req.IfMatch)
		}
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, authed(r))
		return exec.Response{Status: rec.Code, Header: rec.Header(), Body: rec.Body.Bytes()}, nil
	}
	return tools[at].Preview(t.Context(), send, time.Now(), args)
}

// WHOEVER APPROVES ASK CREWLET'S CHANGE OF A NODE'S SETTINGS READS WHAT THE NODE ANSWERED to being asked of it: every setting
// that comes to hold something else, with both ends of that, and what it said against it. It is asked once, of the settings
// that the card is drawn from, and changes nothing by that.
//
// Mutations: draw what was asked for in place of what moves; leave out what a setting held, or that it goes back to its
// default; show bytes by the billion, or a list as one line alone; leave the check out, or the tag it is asked by; propose
// what the node has already.
func TestAskCrewletsChangeOfANodesSettingsShowsWhatTheNodeSaysMoves(t *testing.T) {
	t.Parallel()
	card, asked, err := proposedChange(t, `{"node": {"id": "node-b", "max_concurrent": 4, "labels": {"disk": "ssd"}},
		"logging": {"level": null}, "stream": {"debug": true, "store_max_bytes": 17179869184}}`, engine.SettingsChanged{
		TriedBy:  engine.TriedByRestart,
		Warnings: []config.CheckedWarning{{Warning: config.Warning{Message: "the machine has two cores"}, Introduced: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if card.Title != "Change node-b's settings" || !card.StepUp {
		t.Errorf("the card is titled %q, with a recent proof: %t", card.Title, card.StepUp)
	}
	rows := map[string]string{}
	for _, row := range card.Changes {
		rows[row.Label] = fmt.Sprintf("%s → %s (%d, %d)", row.From.Text(), row.To.Text(), len(row.FromItems), len(row.Items))
	}
	want := map[string]string{
		"logging.level":          "debug → its default (0, 0)",
		"node.labels":            "zone=a → disk=ssd, zone=a (1, 2)",
		"node.max_concurrent":    "2 → 4 (0, 0)",
		"stream.debug":           "its default → Yes (0, 0)",
		"stream.store_max_bytes": "8 GiB → 16 GiB (0, 0)",
	}
	for label, row := range rows {
		if strings.Contains(row, "the machine has two cores") {
			want[label] = row
		}
	}
	if len(want) != 6 || !maps.Equal(rows, want) {
		t.Errorf("the card shows %q, want %q and the warning", rows, want)
	}
	if len(asked) != 1 || !asked[0].Check || asked[0].Base != "abc123" {
		t.Errorf("the node was asked %+v, want to check the change of what it said", asked)
	}
	if card, _, err = proposedChange(t, `{"node": {"max_concurrent": 2}}`, engine.SettingsChanged{}); !errors.Is(err, proposal.ErrNoChange) {
		t.Errorf("a change to what the file holds is proposed as %+v (%v)", card, err)
	}
}

// AND WHAT THEN BECOMES OF THE NODE, AS THE NODE ANSWERED THAT TOO: whether it restarts with the changed file, is started
// with it, or tries it only once somebody starts it, that it goes back by itself, and whether somebody has to have it keep
// the change. Each names how long that takes as the engine has it.
//
// Mutations: say of one that is down, or was stopped, that it restarts; say nothing of the file that comes back, or of having
// the change kept; say so where nobody has to; name another time.
func TestAskCrewletsChangeOfANodesSettingsSaysWhatBecomesOfTheNode(t *testing.T) {
	t.Parallel()
	const restarts, starts, stays = "then restarts with the changed file", "is started with the changed file at once", "It's stopped, and stays so"
	within := fmt.Sprintf("within %d minutes", int(engine.NodeReturnWait().Minutes()))
	for _, tc := range []struct {
		says engine.SettingsChanged
		want string
	}{
		{engine.SettingsChanged{TriedBy: engine.TriedByRestart}, restarts},
		{engine.SettingsChanged{TriedBy: engine.TriedByStart}, starts},
		{engine.SettingsChanged{TriedBy: engine.TriedByNextStart}, stays},
		{engine.SettingsChanged{TriedBy: engine.TriedByRestart, NeedsKeeping: true}, restarts},
	} {
		card, _, err := proposedChange(t, `{"node": {"max_concurrent": 4}}`, tc.says)
		if err != nil {
			t.Fatal(err)
		}
		for _, does := range []string{restarts, starts, stays} {
			if said := strings.Contains(card.Summary.Text(), does); said != (does == tc.want) {
				t.Errorf("%+v is told as %q, want %q", tc.says, card.Summary.Text(), tc.want)
			}
		}
		note, times := card.Note.Text(), 1
		if tc.says.NeedsKeeping {
			times = 2
		}
		if !strings.Contains(note, "goes back to the file it had") || strings.Count(note, within) != times ||
			strings.Contains(note, "has to have it keep the change") != tc.says.NeedsKeeping {
			t.Errorf("%+v is told with %q, want %q %d times", tc.says, note, within, times)
		}
	}
}
