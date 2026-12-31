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
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// fakeFleetSettings is the seam to what the whole fleet has one value of: what it says of that, and what comes of a change.
type fakeFleetSettings struct {
	said    engine.FleetSettingsSaid
	unread  error
	changed engine.FleetSettingsChanged
	refuses error
	asked   []engine.FleetSettingsChange
	comes   engine.StoreGivenUp // what it comes to that a store is given up
	gone    []storeGone
}

// storeGone is a store that somebody gives up, or asks about.
type storeGone struct {
	store string
	check bool
}

func (f *fakeFleetSettings) GiveUp(_ context.Context, store string, check bool) (engine.StoreGivenUp, error) {
	f.gone = append(f.gone, storeGone{store, check})
	return f.comes, f.refuses
}

func (f *fakeFleetSettings) Said(context.Context) (engine.FleetSettingsSaid, error) {
	return f.said, f.unread
}

func (f *fakeFleetSettings) Change(_ context.Context, c engine.FleetSettingsChange) (engine.FleetSettingsChanged, error) {
	f.asked = append(f.asked, c)
	return f.changed, f.refuses
}

// changesTheFleet is an app over seam, and what its audit has.
func changesTheFleet(t *testing.T, seam *fakeFleetSettings) (*api.App, *operateAudit) {
	t.Helper()
	audit, b := &operateAudit{}, closedPosture()
	return newApp(t, api.Options{Bootstrap: &b, Audit: audit, FleetSettings: seam}), audit
}

// WHAT THE WHOLE FLEET HAS ONE VALUE OF IS SAID WITH THE SETTINGS THERE ARE, each with how far the streams have come to it,
// and with whose the last change is, which a change names by its tag. A node's own settings say nothing of the kind. A store
// that can't be read keeps nobody from the rest, and then that is said.
//
// Mutations: say it of a node's own setting; leave out one that nobody set; name nobody, or somebody where nobody ever
// changed anything; answer nothing where the store can't be read, or don't say that it can't; let a cache keep the answer;
// leave out the entity tag, by which Ask Crewlet's change is of what the person was shown, or give one where nobody knows
// what is set; take a class for a word of the description, or answer everything to one that there isn't; leave out where the
// company's files are, or say it unread.
func TestWhatTheWholeFleetHasIsSaidWithTheSettingsThereAre(t *testing.T) {
	t.Parallel()
	since := clock.Add(-time.Minute)
	seam := &fakeFleetSettings{said: engine.FleetSettingsSaid{Tag: "7", By: "ada", At: clock,
		Files: engine.FilesSaid{In: "nats", Also: []string{}, GivenUp: []string{}, Waits: "node-c is away"},
		Settings: map[string]engine.FleetSettingSaid{
			"stream.replicas": {Value: 3, Looked: true, Is: json.RawMessage("1"), Streams: 50, Done: 12, Since: &since,
				Waits: "node-c is away", HoldsMore: true},
			"stream.event_retention_hours": {Is: json.RawMessage("168"), Streams: 1, Done: 1, Met: true}}}}
	a, _ := changesTheFleet(t, seam)
	read := func(tag string) (map[string]any, map[string]any) {
		rec := send(t, a, http.MethodGet, "/fleet/settings")
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK ||
			rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("ETag") != tag {
			t.Fatalf("GET /fleet/settings is answered %d %v (%v), want 200 that no cache keeps, by the tag %q", rec.Code,
				rec.Header(), err, tag)
		}
		rows, _ := body["settings"].([]any)
		if len(rows) != len(config.Settings()) {
			t.Errorf("%d settings are answered, want all %d", len(rows), len(config.Settings()))
		}
		fleets := map[string]any{}
		for _, row := range rows {
			row, _ := row.(map[string]any)
			if fleet, said := row["fleet"]; said {
				fleets[fmt.Sprint(row["path"])] = fleet
			}
		}
		return body, fleets
	}
	body, fleets := read(`"7"`)
	if want := map[string]any{"tag": "7", "by": "ada", "at": "2026-06-14T12:00:00Z"}; !reflect.DeepEqual(body["fleet"], want) {
		t.Errorf("the last change is answered as %v, want %v", body["fleet"], want)
	}
	if _, said := body["fleet_error"]; said {
		t.Errorf("a store that was read is said to be unread: %v", body["fleet_error"])
	}
	if want := map[string]any{"in": "nats", "also": []any{}, "next": "", "given_up": []any{}, "count": nil, "met": false, "since": nil,
		"waits": "node-c is away", "goes_by": false, "pass": nil, "emptying": nil}; !reflect.DeepEqual(body["files"], want) {
		t.Errorf("where the company's files are is answered as %v, want %v", body["files"], want)
	}
	if want := map[string]any{
		"stream.replicas": map[string]any{"value": 3.0, "looked": true, "is": 1.0, "streams": 50.0, "done": 12.0, "met": false,
			"since": "2026-06-14T11:59:00Z", "waits": "node-c is away", "holds_more": true},
		"stream.event_retention_hours": map[string]any{"value": nil, "looked": false, "is": 168.0, "streams": 1.0, "done": 1.0, "met": true,
			"since": nil, "waits": "", "holds_more": false},
	}; !reflect.DeepEqual(fleets, want) {
		t.Errorf("the fleet's settings are answered as %v, want %v", fleets, want)
	}

	all := 0
	for _, s := range config.Settings() {
		if s.Class == config.SettingFleet {
			all++
		}
	}
	for query, want := range map[string]int{"?class=fleet": all, "?class=fleet&q=event_retention": 1, "?class=fleet&q=max_concurrent": 0} {
		var answer struct{ Settings []struct{ Class string } }
		if rec := send(t, a, http.MethodGet, "/fleet/settings"+query); json.Unmarshal(rec.Body.Bytes(), &answer) != nil ||
			len(answer.Settings) != want || slices.ContainsFunc(answer.Settings, func(s struct{ Class string }) bool { return s.Class != "fleet" }) {
			t.Errorf("GET /fleet/settings%s is answered %d %s, want %d of the fleet's settings", query, rec.Code, rec.Body, want)
		}
	}
	if rec := send(t, a, http.MethodGet, "/fleet/settings?class=fleets"); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "invalid_query") || !strings.Contains(rec.Body.String(), `\"fleet\"`) {
		t.Errorf("a class that there is none of is answered %d %s, want the ones there are", rec.Code, rec.Body)
	}

	seam.said = engine.FleetSettingsSaid{Tag: "0"}
	if body, _ = read(`"0"`); !reflect.DeepEqual(body["fleet"], map[string]any{"tag": "0", "by": "", "at": nil}) {
		t.Errorf("where nobody ever changed them, the last change is answered as %v", body["fleet"])
	}

	seam.said, seam.unread = engine.FleetSettingsSaid{}, fmt.Errorf("%w: %w", engine.ErrFleetSettingsUnread, errors.New("no leader"))
	body, fleets = read("")
	why, _ := body["fleet_error"].(string)
	if fleet, said := body["fleet"]; fleet != nil || !said || len(fleets) > 0 || !strings.Contains(why, "can't be read") ||
		strings.Contains(why, "no leader") {
		t.Errorf("with the store unread, the fleet's are answered as %v (%v) and %q, want null and why", fleet, fleets, why)
	}
	if files, said := body["files"]; files != nil || !said {
		t.Errorf("with the store unread, where the company's files are is answered as %v, want null", files)
	}
}

// A CHANGE FOR THE WHOLE FLEET REACHES THE ENGINE AS IT WAS ASKED FOR, whoever asks and from which answer, and whether it is
// only to be judged. A number keeps every digit. What comes of it is answered whole, with whether anything is written told by
// the status as well; only a change that is made is on the record, each setting with what it was and what it is to be.
//
// Mutations: read the patch into floats; make a check a change; leave the tag out, or its quotes in; answer 200 to a change
// that is on its way, or 202 to one that does nothing; record a check, or what changes nothing; leave a value out of the
// record, or say null for none; leave out what becomes of the company's files, or whether whoever asks may move them.
func TestAChangeForTheWholeFleetIsAskedForAsItWasSent(t *testing.T) {
	t.Parallel()
	seam := &fakeFleetSettings{}
	a, audit := changesTheFleet(t, seam)
	const gone = "Events and dead letters older than 24 hours are deleted at once, and nothing brings them back."
	const files = "The company's files stay in the broker's own bucket."
	how := config.RuleOf("stream.replicas").How
	moves := []config.SettingMove{
		{Path: "stream.event_retention_hours", SettingRule: config.RuleOf("stream.event_retention_hours"), Before: 72.5},
		{Path: "stream.replicas", SettingRule: config.RuleOf("stream.replicas"), After: 3}}
	warnings := []config.CheckedWarning{{Warning: config.Warning{Path: "stream.replicas", Message: "one server runs"}, Introduced: true}}
	made := engine.FleetSettingsChanged{Moves: moves, Deletes: gone, Files: files, Warnings: warnings, Tag: "8"}
	nothing := engine.FleetSettingsChanged{Moves: []config.SettingMove{}, Warnings: []config.CheckedWarning{}, Tag: "7"}
	by := iam.Actor{Name: "token:founder", Kind: iam.ActorOperator, OperatorID: "token:founder"}
	const patch = `{"stream": {"replicas": 9007199254740993, "event_retention_hours": null}}`
	for _, tc := range []struct {
		query    string
		header   map[string]string
		out      engine.FleetSettingsChanged
		base     string
		check    bool
		status   int
		recorded bool
	}{
		{"", nil, made, "", false, http.StatusAccepted, true},
		{"", map[string]string{"If-Match": `"7"`, "Content-Type": "application/json"}, made, "7", false, http.StatusAccepted, true},
		{"?dry_run=false", map[string]string{"If-Match": "*"}, nothing, "", false, http.StatusOK, false},
		{"?dry_run=true", map[string]string{"If-Match": "7"}, made, "7", true, http.StatusOK, false},
	} {
		seam.changed, seam.asked, audit.records = tc.out, nil, nil
		rec, body := patchSettings(t, a, "/fleet/settings"+tc.query, `{"settings": `+patch+`}`, tc.header)
		if want := []engine.FleetSettingsChange{{Patch: json.RawMessage(patch), Base: tc.base, Check: tc.check, Trusted: true, By: by}}; !reflect.DeepEqual(
			seam.asked, want) {
			t.Errorf("%q with %v has the engine asked %+v, want %+v", tc.query, tc.header, seam.asked, want)
		}
		want := map[string]any{"changed": false, "moves": []any{}, "deletes": "", "files": "", "warnings": []any{}, "tag": "7"}
		if len(tc.out.Moves) > 0 {
			want = map[string]any{"changed": true, "tag": "8", "deletes": gone, "files": files,
				"moves": []any{map[string]any{"path": "stream.event_retention_hours", "class": "fleet", "how": how, "person": false, "before": 72.5},
					map[string]any{"path": "stream.replicas", "class": "fleet", "how": how, "person": false, "after": 3.0}},
				"warnings": []any{map[string]any{"path": "stream.replicas", "message": "one server runs", "introduced": true}}}
		}
		said, _ := body["warnings"].([]any)
		for i, warning := range said { // A warning of the config's has more to it, which other cases are about.
			warning, _ := warning.(map[string]any)
			said[i] = map[string]any{"path": warning["path"], "message": warning["message"], "introduced": warning["introduced"]}
		}
		if rec.Code != tc.status || !reflect.DeepEqual(body, want) || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%q with %v is answered %d %v, want %d %v", tc.query, tc.header, rec.Code, body, tc.status, want)
		}
		var records, recorded []any
		for _, record := range audit.records {
			records = append(records, *record.(*types.FleetSettingsChanged))
		}
		if tc.recorded {
			recorded = []any{types.NewFleetSettingsChanged(types.FleetSettingsChanged{ActorName: by.Name, ActorKind: string(by.Kind),
				OperatorID: by.OperatorID, Remote: "192.0.2.1", Outcome: types.AuditApplied, Settings: []types.FleetSettingMove{
					{Name: "stream.event_retention_hours", Before: "72.5"}, {Name: "stream.replicas", After: "3"}}})}
		}
		if !reflect.DeepEqual(records, recorded) {
			t.Errorf("%q with %v is recorded as %+v, want %+v", tc.query, tc.header, records, recorded)
		}
	}
	seam.asked = nil
	anonymous := httptest.NewRecorder()
	a.ServeHTTP(anonymous, httptest.NewRequest(http.MethodPatch, "/fleet/settings", strings.NewReader(`{"settings": {}}`)))
	if anonymous.Code != http.StatusUnauthorized || len(seam.asked) > 0 {
		t.Errorf("a change nobody signed in for is answered %d, and has the engine asked %+v", anonymous.Code, seam.asked)
	}
}

// WHOEVER APPROVES ASK CREWLET'S CHANGE FOR THE WHOLE FLEET READS WHAT ITS CHECK ANSWERED: each setting that moves with both
// ends of that, after what it warns of, and before all of it what goes for good, which has the card be that of a destruction. It is
// of what was set as the card was drawn, so what somebody else sets before the approval isn't written over.
//
// Mutations: leave out what is deleted, or say it as one warning of many; make every change of these a destruction, or none;
// say of one that nobody set that it is at its default; leave the check out, or the tag it is asked by; speak of a restart.
func TestAskCrewletsChangeForTheWholeFleetIsDrawnFromItsCheck(t *testing.T) {
	t.Parallel()
	const goes, stays = "Events older than 24 hours go.", "Nothing restarts, and every node goes on working while the streams come to it."
	for deletes, want := range map[string]struct {
		risk    wire.ProposalRisk
		summary string
	}{"": {"", stays}, goes: {wire.RiskDestructive, goes + " " + stays}} {
		seam := &fakeFleetSettings{said: engine.FleetSettingsSaid{Tag: "7", By: "ada", At: clock}, changed: engine.FleetSettingsChanged{
			Tag: "7", Deletes: deletes, Moves: []config.SettingMove{{Path: "stream.event_retention_hours", Before: 72.5, After: 24.0},
				{Path: "stream.replicas", After: 3}},
			Warnings: []config.CheckedWarning{{Warning: config.Warning{Message: "one server runs"}, Introduced: true}}}}
		audit := &operateAudit{}
		a := newApp(t, api.Options{Audit: audit, FleetSettings: seam})
		card, err := cardOf(t, a, map[string]any{"route": "PATCH /fleet/settings", "body": map[string]any{"settings": map[string]any{
			"stream": map[string]any{"event_retention_hours": 24, "replicas": 3}}}})
		if err != nil {
			t.Fatal(err)
		}
		if card.Title != "Change the whole fleet's settings" || !card.StepUp || card.Risk != want.risk || card.Summary.Text() != want.summary {
			t.Errorf("deleting %q, the card is titled %q, at risk %q, and says %q, want %+v", deletes, card.Title, card.Risk, card.Summary.Text(), want)
		}
		var rows []string
		for _, row := range card.Changes {
			rows = append(rows, row.Label+": "+row.From.Text()+" → "+row.To.Text())
		}
		if want := []string{"Warning:  → one server runs", "stream.event_retention_hours: 72.5 → 24", "stream.replicas: not set → 3"}; !slices.Equal(rows, want) {
			t.Errorf("the card shows %q, want %q", rows, want)
		}
		if len(seam.asked) != 1 || !seam.asked[0].Check || seam.asked[0].Base != "7" || len(audit.records) > 0 ||
			card.SourceRevision != "entity:/fleet/settings@7" {
			t.Errorf("the engine was asked %+v for a change of %q, with %d on the record; want one check of what was read, and none", seam.asked,
				card.SourceRevision, len(audit.records))
		}
	}
}

// signedOut and seatGone are what whoever asked for a change may be refused with by the time that it could be made.
var (
	signedOut = &auth.Refusal{Status: http.StatusUnauthorized, Code: httpjson.CodeInvalidToken,
		Detail: "the sign-in that this was sent with has ended meanwhile"}
	seatGone = &auth.Refusal{Status: http.StatusForbidden, Code: httpjson.CodeSeatUnavailable, Detail: "the company holds no such seat"}
)

// EVERY REFUSAL OF A CHANGE FOR THE WHOLE FLEET SENDS A PERSON SOMEWHERE OF ITS OWN, and says which settings or nodes it is
// about. A write that nobody answered isn't said to have failed, here or on the record: it may have been made. Of one that
// wasn't made the record has the settings it names, and never what it asked for.
//
// Mutations: answer two of them alike; say nothing was changed of a write that nobody answered, or have it asked again at
// once; leave the nodes, the settings or the problems out; record the values of a refused change, or a check; leave out when
// to ask a store again that gave no answer.
func TestEveryRefusalOfAChangeForTheWholeFleetIsAnsweredAsItIs(t *testing.T) {
	t.Parallel()
	seam := &fakeFleetSettings{}
	a, audit := changesTheFleet(t, seam)
	noLeader := errors.New("nats: no leader")
	hints := map[string]error{}
	for _, tc := range []struct {
		err    error
		status int
		code   string
		detail string
		// more is what else the refusal says.
		more    map[string]any
		outcome types.AuditOutcome
	}{
		{&engine.SettingsInvalid{Problems: []config.Problem{{Path: "stream.replicas", Segments: config.Path{"stream", "replicas"},
			Kind: "out_of_range", Message: "stream.replicas: must be 1 to 5, got 7"}}}, http.StatusBadRequest, "validation_error",
			"must be 1 to 5", map[string]any{"problems": []any{map[string]any{"path": "stream.replicas",
				"segments": []any{"stream", "replicas"}, "kind": "out_of_range", "message": "stream.replicas: must be 1 to 5, got 7"}}},
			types.AuditRefused},
		{&config.NodeSettingError{Paths: []string{"api.port", "node.roles"}}, http.StatusConflict, "fleet_settings_node",
			"api.port is each node's own", map[string]any{"settings": []any{"api.port", "node.roles"}}, types.AuditRefused},
		{&engine.CopiesRestedOn{Nodes: []string{"node-b", "node-c"}, Copies: 3}, http.StatusConflict, "fleet_settings_needed",
			"at least 3 copies", map[string]any{"nodes": []any{"node-b", "node-c"}}, types.AuditRefused},
		{engine.ErrFleetSettingsMoved, http.StatusPreconditionFailed, "version_moved", "since they were read", nil, types.AuditRefused},
		{fmt.Errorf("%w: %w", engine.ErrFleetSettingsUnread, noLeader), http.StatusServiceUnavailable, "unavailable",
			"nothing was changed", nil, types.AuditRefused},
		{fmt.Errorf("%w: %w", engine.ErrFleetSettingsUnanswered, noLeader), http.StatusServiceUnavailable, "unavailable",
			"may have been made", nil, types.AuditUnknown},
		{&auth.Ended{Refusal: signedOut}, http.StatusUnauthorized, "invalid_token", "has ended meanwhile", nil, types.AuditRefused},
		{&auth.Ended{Refusal: seatGone}, http.StatusForbidden, "seat_unavailable", "holds no such seat", nil, types.AuditRefused},
		{&auth.Ended{Unsure: noLeader}, http.StatusServiceUnavailable, "unavailable",
			"still signed in can't be read now", nil, types.AuditRefused},
		{errors.New("the disk is full"), http.StatusInternalServerError, "fleet_settings_failed", "The disk is full", nil, types.AuditFailed},
	} {
		seam.refuses = tc.err
		if tc.outcome == types.AuditUnknown {
			seam.changed.Moves = []config.SettingMove{{Path: "stream.replicas", Before: 1, After: 3}}
		} else {
			seam.changed.Moves = nil
		}
		for _, query := range []string{"", "?dry_run=true"} {
			audit.records = nil
			rec, body := patchSettings(t, a, "/fleet/settings"+query, `{"settings": {"stream": {"replicas": 3}}}`, nil)
			detail, _ := body["detail"].(string)
			hint, _ := body["hint"].(string)
			message, _ := body["message"].(string)
			if rec.Code != tc.status || body["error"] != tc.code || !strings.Contains(detail, tc.detail) || hint == "" || message == "" ||
				strings.Contains(detail, "no leader") {
				t.Errorf("%v is answered %d %v, want %d %s: %s", tc.err, rec.Code, body, tc.status, tc.code, tc.detail)
			}
			for _, name := range []string{"problems", "settings", "nodes"} {
				if !reflect.DeepEqual(body[name], tc.more[name]) {
					t.Errorf("%v is answered with the %s %v, want %v", tc.err, name, body[name], tc.more[name])
				}
			}
			if other, said := hints[hint]; said && !errors.Is(tc.err, other) {
				t.Errorf("%v and %v have a person do the same: %q", other, tc.err, hint)
			}
			hints[hint] = tc.err
			if waits := rec.Header().Get("Retry-After") != ""; waits != (tc.status == http.StatusServiceUnavailable) {
				t.Errorf("%v is answered %d with Retry-After %q", tc.err, rec.Code, rec.Header().Get("Retry-After"))
			}
			if recorded := len(audit.records) == 1; recorded != (query == "") {
				t.Errorf("%v of %q left %d records", tc.err, query, len(audit.records))
			}
			for _, record := range audit.records {
				got := *record.(*types.FleetSettingsChanged)
				settings, refusal := []types.FleetSettingMove{{Name: "stream.replicas"}}, ""
				switch tc.outcome {
				case types.AuditUnknown:
					settings[0].Before, settings[0].After = "1", "3"
				case types.AuditRefused:
					refusal = tc.code
				}
				if got.Outcome != tc.outcome || got.Refusal != refusal || !reflect.DeepEqual(got.Settings, settings) ||
					got.Failed == (tc.outcome == types.AuditUnknown) {
					t.Errorf("%v is recorded as %+v, want it %s for %q with %+v", tc.err, got, tc.outcome, refusal, settings)
				}
			}
		}
	}
}
