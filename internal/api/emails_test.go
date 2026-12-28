package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// WHOEVER ASKS FOR ONE PERSON'S EMAILS GETS THOSE, or a refusal, and never everybody's as if they
// were that person's. The address goes in the body, so a filter in the URL beside it is a slip too.
//
// Mutation: answer the search without its body, or pass over what stands in its URL.
func TestASearchForOneAddressAnswersThatOneAlone(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	toms := shelf.Bring(booktest.Letter{From: booktest.Outsider("tom@customer.example", "Tom"), To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
	shelf.Bring(booktest.Letter{From: booktest.Outsider("eve@stranger.example", "Eve"), To: []string{"ben"}, Subject: "Hello", Text: "Hello."})
	b := closedPosture()
	app := newApp(t, api.Options{Bootstrap: &b, Runtime: &fakeRuntime{state: api.RuntimeState{Posture: "serve"}, emailBook: shelf},
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil)}})
	for _, tc := range []struct {
		method, path, body string
		status, shows      int
	}{
		{http.MethodPost, "/email/messages/search", `{"address": "tom@customer.example"}`, http.StatusOK, 1},
		{http.MethodPost, "/email/messages/search", `{}`, http.StatusOK, 2},
		{http.MethodGet, "/email/messages", "", http.StatusOK, 2},
		{http.MethodGet, "/email/messages?agent=maya", "", http.StatusOK, 1},
		{http.MethodGet, "/email/messages?address=tom@customer.example", "", http.StatusBadRequest, 0},
		{http.MethodPost, "/email/messages/search?agent=maya", `{}`, http.StatusBadRequest, 0},
		{http.MethodPost, "/email/messages/search", `{"address": "tom@customer.example"`, http.StatusBadRequest, 0},
		{http.MethodPost, "/email/messages/search", `["tom@customer.example"]`, http.StatusBadRequest, 0},
		{http.MethodPost, "/email/messages/search", `{"adress": "tom@customer.example"}`, http.StatusBadRequest, 0},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer secret")
		got := httptest.NewRecorder()
		app.ServeHTTP(got, req)
		var page queries.EmailsAnswer
		if got.Code == http.StatusOK {
			if err := json.Unmarshal(got.Body.Bytes(), &page); err != nil {
				t.Fatalf("%s %s answered %s: %v", tc.method, tc.path, got.Body, err)
			}
		}
		if got.Code != tc.status || len(page.Emails) != tc.shows || tc.shows == 1 && page.Emails[0].ID != toms.ID {
			t.Errorf("%s %s with %s is answered %d with %d emails, want %d with %d:\n%s", tc.method, tc.path, tc.body,
				got.Code, len(page.Emails), tc.status, tc.shows, got.Body)
		}
		if got.Code != http.StatusOK && strings.Contains(got.Body.String(), "customer.example") {
			t.Errorf("%s %s repeats the address: %s", tc.method, tc.path, got.Body)
		}
	}
}
