package api_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
)

// aGoneStore is a store as the fleet names it, and namesIt that in a query.
const aGoneStore = "s3:https://s3.example.com/files/"

var namesIt = "/objects/give-up?store=" + url.QueryEscape(aGoneStore)

// A STORE IS GIVEN UP BY ITS NAME, which whoever asks has said twice, and who said it is on record. WHAT IT COMES TO IS SAID TO WHOEVER ASKS, without
// naming it twice, and is on no record, as nothing was done; neither is what somebody had done before.
//
// Mutations: take one that was named once, or by nobody; take a check for the word, or record it; answer 202 where nothing was done, or 200 where
// it was; leave out what becomes of the files.
func TestAStoreIsGivenUpByItsName(t *testing.T) {
	t.Parallel()
	seam := &fakeFleetSettings{}
	a, audit := changesTheFleet(t, seam)
	named := "&confirm=" + url.QueryEscape(aGoneStore)

	anonymous := httptest.NewRecorder()
	a.ServeHTTP(anonymous, httptest.NewRequest(http.MethodPost, namesIt+named, nil))
	if anonymous.Code != http.StatusUnauthorized {
		t.Errorf("a store that nobody signed in to give up answered %d", anonymous.Code)
	}
	for path, code := range map[string]string{
		"/objects/give-up":                "invalid_query",
		"/objects/give-up?dry_run=true":   "invalid_query",
		"/objects/give-up?confirm=nats":   "invalid_query",
		namesIt:                           "confirm_required",
		namesIt + "&confirm=nats":         "confirm_required",
		namesIt + named + "&dry_run=soon": "invalid_query",
	} {
		if status, body := removeBroker(t, a, path); status != http.StatusBadRequest || body["error"] != code {
			t.Errorf("POST %s answered %d %v, want 400 %s", path, status, body, code)
		}
	}
	if len(seam.gone)+len(audit.records) != 0 {
		t.Fatalf("requests that name no store asked for %+v, and are on record as %+v", seam.gone, audit.records)
	}

	const files = "Not in the broker's own bucket yet: 1 file."
	for _, tc := range []struct {
		query        string
		check, again bool
		status       int
	}{
		{named, false, false, http.StatusAccepted},
		{named, false, true, http.StatusOK},
		{"&dry_run=true", true, false, http.StatusOK},
		{"&dry_run=true", true, true, http.StatusOK},
	} {
		seam.comes = engine.StoreGivenUp{Store: aGoneStore, Again: tc.again, Files: files}
		seam.gone, audit.records = nil, nil
		status, body := removeBroker(t, a, namesIt+tc.query)
		if want := map[string]any{"store": aGoneStore, "again": tc.again, "files": files}; status != tc.status || !reflect.DeepEqual(body, want) {
			t.Errorf("POST %s, done before: %v, answered %d %v, want %d %v", tc.query, tc.again, status, body, tc.status, want)
		}
		if !slices.Equal(seam.gone, []storeGone{{aGoneStore, tc.check}}) {
			t.Errorf("POST %s asked the engine for %+v", tc.query, seam.gone)
		}
		record := types.NewObjectStoreGivenUp(types.ObjectStoreGivenUp{ActorName: "token:founder", ActorKind: "operator", OperatorID: "token:founder",
			Store: aGoneStore, Remote: "192.0.2.1", Outcome: types.AuditApplied})
		if done := tc.status == http.StatusAccepted; len(audit.records) > 0 != done || done && !reflect.DeepEqual(audit.records[0], any(&record)) {
			t.Errorf("POST %s, done before: %v, is recorded as %+v, want %+v only where it was done", tc.query, tc.again, audit.records, record)
		}
	}
}

// EVERY REFUSAL TO GIVE UP A STORE SENDS A PERSON SOMEWHERE OF ITS OWN and leaves a record that says so, and a check that is refused none. What somebody
// typed is on record only where the fleet has such a store. One whose write nobody answered is on record as unknown, since the files may go on all the same.
//
// Mutations: answer two of them alike; record what somebody typed; record the unanswered one as refused, or a check; send a 503 without its wait; tell
// whoever asks what the store of the record answered.
func TestEveryRefusalToGiveUpAStoreIsAnsweredAndRecordedAsItIs(t *testing.T) {
	t.Parallel()
	seam := &fakeFleetSettings{}
	a, audit := changesTheFleet(t, seam)
	noLeader := errors.New("nats: no leader")
	for _, tc := range []struct {
		err          error
		known        string // the store, where the fleet has it
		status       int
		code, detail string
		outcome      types.AuditOutcome
	}{
		{&engine.StoreNotLeft{Store: aGoneStore, Why: "the company's files are all in nats"}, "", http.StatusConflict, "object_store_not_left",
			"The company's files are all in nats.", types.AuditRefused},
		{&engine.StoreNotLeft{Store: aGoneStore, Why: "the company's new files go there"}, aGoneStore, http.StatusConflict, "object_store_not_left",
			"The company's new files go there.", types.AuditRefused},
		{fmt.Errorf("%w: %w", engine.ErrFleetSettingsUnread, noLeader), "", http.StatusServiceUnavailable, "unavailable", "can't be read now, so nothing was changed",
			types.AuditRefused},
		{engine.ErrFleetSettingsMoved, aGoneStore, http.StatusServiceUnavailable, "unavailable", "changed each time", types.AuditRefused},
		{fmt.Errorf("%w: %w", engine.ErrFleetSettingsUnanswered, noLeader), aGoneStore, http.StatusServiceUnavailable, "unavailable",
			"may have been given up all the same", types.AuditUnknown},
		{&auth.Ended{Refusal: signedOut}, aGoneStore, http.StatusUnauthorized, "invalid_token", "has ended meanwhile", types.AuditRefused},
		{&auth.Ended{Refusal: seatGone}, aGoneStore, http.StatusForbidden, "seat_unavailable", "holds no such seat", types.AuditRefused},
		{&auth.Ended{Unsure: noLeader}, aGoneStore, http.StatusServiceUnavailable, "unavailable",
			"still signed in can't be read now", types.AuditRefused},
		{errors.New("something else"), aGoneStore, http.StatusInternalServerError, "fleet_settings_failed", "Something else.", types.AuditFailed},
	} {
		for query, recorded := range map[string]int{"&confirm=" + url.QueryEscape(aGoneStore): 1, "&dry_run=true": 0} {
			seam.comes, seam.refuses, audit.records = engine.StoreGivenUp{Store: tc.known}, tc.err, nil
			rec := send(t, a, http.MethodPost, namesIt+query)
			if said := rec.Body.String(); rec.Code != tc.status || !strings.Contains(said, `"error":"`+tc.code+`"`) || !strings.Contains(said, tc.detail) ||
				!strings.Contains(said, `"hint":"`) || strings.Contains(said, "no leader") {
				t.Errorf("%s with %v answered %d %s, want %d %s that says %q", query, tc.err, rec.Code, said, tc.status, tc.code, tc.detail)
			}
			if waits := rec.Header().Get("Retry-After") != ""; waits != (tc.status == http.StatusServiceUnavailable) {
				t.Errorf("%s with %v answered %d with Retry-After %q", query, tc.err, rec.Code, rec.Header().Get("Retry-After"))
			}
			refusal := ""
			if tc.outcome == types.AuditRefused {
				refusal = tc.code
			}
			if len(audit.records) != recorded {
				t.Errorf("%s with %v left %d records, want %d", query, tc.err, len(audit.records), recorded)
				continue
			}
			for _, record := range audit.records {
				if is, ok := record.(*types.ObjectStoreGivenUp); !ok || is.Outcome != tc.outcome || is.Refusal != refusal || is.Store != tc.known {
					t.Errorf("%s with %v is recorded as %+v, want it %s with %q of the store %q", query, tc.err, record, tc.outcome, refusal, tc.known)
				}
			}
		}
	}
}
