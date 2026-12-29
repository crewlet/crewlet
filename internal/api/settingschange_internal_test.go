package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// trustingNode is a node that takes a change of who gets in, and the word to keep it, from somebody trusted with that alone.
type trustingNode struct {
	FleetNodeControl
	changed int
}

// Publish drops what is put on record.
func (*trustingNode) Publish(context.Context, string, *events.Event) error { return nil }

func (n *trustingNode) Change(_ context.Context, node string, c engine.SettingsChange) (engine.SettingsChanged, error) {
	if !c.Trusted {
		return engine.SettingsChanged{}, &engine.PersonOnly{Moves: []config.SettingMove{{Path: "api.host"}, {Path: "secrets.keys"}}}
	}
	n.changed++
	return engine.SettingsChanged{Node: node}, nil
}

func (n *trustingNode) KeepSettings(ctx context.Context, node string, k engine.SettingsKeep) (*settingsfile.Change, error) {
	_, err := n.Change(ctx, node, engine.SettingsChange{Trusted: k.Trusted})
	return &settingsfile.Change{State: settingsfile.ChangeKept}, err
}

// trustingFleet is the same of what the whole fleet has one value of.
type trustingFleet struct {
	FleetSettingsControl
	node *trustingNode
}

func (f trustingFleet) Change(ctx context.Context, c engine.FleetSettingsChange) (engine.FleetSettingsChanged, error) {
	_, err := f.node.Change(ctx, "", engine.SettingsChange{Trusted: c.Trusted})
	return engine.FleetSettingsChanged{Moves: []config.SettingMove{}, Warnings: []config.CheckedWarning{}}, err
}

// WHO GETS IN TO A NODE, WHAT IT TRUSTS AND WHERE THE COMPANY'S FILES ARE IS A PERSON'S TO CHANGE, whatever else a credential of
// theirs may do: their machine token and Ask Crewlet, with their approval too, are refused as whoever changes what the Advisor may
// do unasked is, for each setting it would have changed, and so are a check of theirs and their word that a node keep such a change.
// The person at a keyboard changes it, and so does the token that the node's own file gives.
//
// Mutations: trust whoever may operate a node; trust a check, or whoever says to keep it; leave the settings out of the
// refusal; tell a model something else than what its person is to do; trust everybody with the whole fleet's settings, or answer their
// refusal as a fault of the engine's.
func TestWhoGetsInToANodeIsAPersonsToChange(t *testing.T) {
	t.Parallel()
	node, clock, b := &trustingNode{}, fleettime.New(nil, nil), config.DefaultBootstrap()
	a := &App{fleetNodes: node, fleetSettings: trustingFleet{node: node}, fleet: clock, audit: node, guard: auth.New(&b, clock)}
	person := iam.Principal{ID: uuid.New(), Login: "ana.admin", Kind: iam.KindPerson, Stage: iam.StageActive,
		Grants: []iam.Grant{iam.GrantAdmin}, ReauthAt: clock.LapseIn(time.Hour)}
	token, assisted, own := person, person, person
	token.Via = iam.MachineTokenPrefix + "ci"
	assisted.Via, assisted.AssistScope = iam.AssistName(uuid.New()), iam.AssistScopeExec
	own.Kind, own.Login = iam.KindMachine, "token:ops"
	for name, tc := range map[string]struct {
		p      iam.Principal
		code   string
		reason authz.Reason
	}{
		"a person":                     {person, "", ""},
		"a token of the node's file":   {own, "", ""},
		"a machine token":              {token, "token_refused", authz.ReasonTokenRefused},
		"Ask Crewlet with an approval": {assisted, "unauthorized", authz.ReasonAssistRefused},
	} {
		for _, query := range []string{"", "&dry_run=true", " and keeps it", " for the whole fleet", " for the whole fleet, checked"} {
			node.changed = 0
			serve, method, path := a.changeNodeSettings, http.MethodPatch, "/fleet/settings/node-b?confirm=node-b"+query
			switch query {
			case " and keeps it":
				serve, method, path = a.keepNodeSettings, http.MethodPost, "/fleet/settings/node-b/keep"
			case " for the whole fleet":
				serve, path = a.changeFleetSettings, "/fleet/settings"
			case " for the whole fleet, checked":
				serve, path = a.changeFleetSettings, "/fleet/settings?dry_run=true"
			}
			r := httptest.NewRequest(method, path, strings.NewReader(`{"settings": {"api": {"host": "0.0.0.0"}}}`))
			r.SetPathValue("node", "node-b")
			r.Header.Set("Content-Type", "application/merge-patch+json")
			ctx := iam.WithPrincipal(r.Context(), tc.p)
			if strings.Contains(path, "dry_run=true") {
				ctx = authz.WithCheck(ctx)
			}
			rec := httptest.NewRecorder()
			serve(rec, r.WithContext(ctx))
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if tc.code == "" {
				if rec.Code != http.StatusOK || node.changed != 1 {
					t.Errorf("%s%s is answered %d %v", name, query, rec.Code, body)
				}
				continue
			}
			settings, _ := body["settings"].([]any)
			hint, _ := body["hint"].(string)
			if rec.Code != http.StatusForbidden || body["error"] != tc.code || body[authz.DetailReason] != string(tc.reason) ||
				len(settings) != 2 || settings[0] != "api.host" || !strings.Contains(hint, "api.host and secrets.keys") || node.changed > 0 {
				t.Errorf("%s%s is answered %d %v, want 403 %s naming what only a person changes", name, query, rec.Code, body, tc.code)
			}
			if told := body["detail"] == authz.AssistNeverSentence(authz.ActionFleetTrust); told != (tc.reason == authz.ReasonAssistRefused) {
				t.Errorf("%s%s is told %v", name, query, body["detail"])
			}
		}
	}
}
