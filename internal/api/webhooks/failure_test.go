package webhooks_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/webhooks"
)

// The paths that only open when something else is already broken. Each is a
// decision about what a partial failure costs, and none of them is reachable
// from a well-behaved request — which is exactly why they need reaching.

// brokenBody fails part way through, the way a client that hung up mid-upload
// or a socket that broke does.
type brokenBody struct{ read int }

func (b *brokenBody) Read(p []byte) (int, error) {
	if b.read > 0 {
		return 0, errors.New("connection reset")
	}
	b.read++
	p[0] = '{'
	return 1, nil
}

func (b *brokenBody) Close() error { return nil }

func TestABodyThatStopsMidWayIsNotHalfAccepted(t *testing.T) {
	t.Parallel()
	// There is nothing to verify and nobody left to tell — but the status
	// still has to be written, or the handler falls off the end and Go
	// answers 200 to a delivery it never read.
	e := newEdge(t)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/jira", &brokenBody{})
	res := httptest.NewRecorder()
	e.mux.ServeHTTP(res, req)

	if res.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", res.Code)
	}
	if got := refusalCode(t, res); got != httpjson.CodeUnreadableBody {
		t.Errorf("error = %q, want the vocabulary's %q", got, httpjson.CodeUnreadableBody)
	}
	if e.published.count() != 0 || len(e.rows(t)) != 0 {
		t.Error("a truncated body reached the queue or the store")
	}
}

func TestAFailedStoreWriteDoesNotFailTheDelivery(t *testing.T) {
	t.Parallel()
	// The store row is observability and the republish is the wake. A
	// receiver that answered 503 because it could not write a feed row
	// would make the provider retry work that has ALREADY been queued —
	// so the seat does it twice, and the dashboard is the reason.
	e := newEdge(t)
	e.closeStore(t)

	res := e.post(t, "/webhooks/jira", issueBody, jiraDelivery(issueBody, "jira-secret"))
	if res.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", res.Code)
	}
	if e.published.count() != 1 {
		t.Error("the delivery did not reach the queue")
	}
	// And it still reached the dashboard live, which is the surface that
	// does not depend on the store at all.
	if e.stream.count() != 1 {
		t.Error("the live push was skipped along with the row")
	}
}

// A RECEIVER IS REFUSED, BY NAME, FOR EVERY DEPENDENCY THE ENGINE SUPPLIES.
//
// Each used to have a defined absence (no secrets verified nothing, no claim
// registry deduplicated nothing, no configured flag read as serving) for a
// receiver built with nothing beside it. No process builds one that way, and a
// receiver that did less around a nil turned a wiring mistake into a duplicate
// turn or an empty feed that looked like a quiet company.
func TestNewRefusesEveryMissingDependencyByName(t *testing.T) {
	t.Parallel()
	_, err := webhooks.New(webhooks.Options{})
	if err == nil {
		t.Fatal("a receiver wired to nothing was built")
	}
	for _, field := range []string{
		"Secrets", "Publisher", "Claims", "Configured", "SettingsAt", "CloudIDs",
	} {
		if !strings.Contains(err.Error(), "Options."+field) {
			t.Errorf("the refusal does not name Options.%s: %v", field, err)
		}
	}
}
