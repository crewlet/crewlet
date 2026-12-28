package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/setup"
)

// A NODE'S STATUS RECORD CARRIES THE CLOCK THAT AN APP REFUSES, so every node's notices read it,
// and no longer once the company has no connection to that app.
//
// Mutation: leave Clock out of statusRecordRows' rows, and the notice never opens.
func TestANodesStatusRecordCarriesTheClockThatAnAppRefuses(t *testing.T) {
	t.Parallel()
	const ahead = 5 * time.Minute
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Date", time.Now().Add(-ahead).UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	const plain = `auth:
  company: {headers: {`
	desk := strings.Replace(moduletest.Desk, plain, `auth:
  company: {jwt: {algorithm: HS256, key: "{company.key}", lasts: 10m}, headers: {Authorization: "Bearer {jwt}", `, 1)
	if desk == moduletest.Desk {
		t.Fatalf("the desk no longer signs in with %q", plain)
	}
	e := connectedEngine(t, "")
	e.mcp = mcp.NewBridge(nil, e.sharedSupervision())
	t.Cleanup(func() { _, _ = e.mcp.StopAll(context.Background()) })
	runs(t, e, `integrations: {desk: {settings: {url: "`+srv.URL+`", key: "${DESK_KEY}"}}}`+"\n", desk)
	if k := e.statusRecordRows(t.Context()).Clock; k != nil {
		t.Fatalf("before any request the record carries %+v", k)
	}
	pass, _ := e.connectionPass("desk")
	if _, err := pass.Run(t.Context(), setup.PassInput{WebhookBase: "https://crewlet.example.com"}); err != nil {
		t.Fatal(err)
	}
	k := recordedRows(t, e.statusRecordRows(t.Context())).Clock
	if k == nil || k.Connection != "desk" || k.Ahead != ahead || k.Since.IsZero() {
		t.Fatalf("the record carries %+v, want the desk's, %s ahead", k, ahead)
	}
	runs(t, e, "", desk)
	if k := e.statusRecordRows(t.Context()).Clock; k != nil {
		t.Errorf("without the connection the record carries %+v", k)
	}
}

// THE APP THAT BEGAN TO REFUSE A NODE'S CLOCK FIRST IS THE ONE NAMED, so the notice stays one
// while two of them are a second apart, and none is where another app's clock agrees with the
// node's of late: then it is the refusing app's that is wrong.
func TestTheAppThatRefusesANodesClock(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	refused := func(ahead, since, last time.Duration) call.Clock {
		return call.Clock{Ahead: ahead, Refused: true, Since: now.Add(-since), At: now.Add(-last)}
	}
	stores := refused(5*time.Minute+20*time.Second, 2*time.Hour, time.Minute)
	for _, c := range []struct {
		name  string
		stood map[string]call.Clock
		want  *coord.RefusedClock
	}{
		{"nothing told yet", map[string]call.Clock{"stores": {}, "desk": {}}, nil},
		{"one app", map[string]call.Clock{"stores": stores, "desk": {}},
			&coord.RefusedClock{Connection: "stores", Ahead: 5 * time.Minute, Since: now.Add(-2 * time.Hour)}},
		{"two of them", map[string]call.Clock{"cloud": refused(-9*time.Minute, time.Hour, 0), "stores": stores},
			&coord.RefusedClock{Connection: "stores", Ahead: 5 * time.Minute, Since: now.Add(-2 * time.Hour)}},
		{"another app's agrees", map[string]call.Clock{"stores": stores, "tracker": {Ahead: time.Second, At: now.Add(-59 * time.Minute)}}, nil},
		{"it agreed before that", map[string]call.Clock{"stores": stores, "tracker": {Ahead: time.Second, At: now.Add(-time.Hour)}},
			&coord.RefusedClock{Connection: "stores", Ahead: 5 * time.Minute, Since: now.Add(-2 * time.Hour)}},
		{"another app takes it, apart as they are", map[string]call.Clock{"stores": stores, "tracker": {Ahead: 5 * time.Minute, At: now}},
			&coord.RefusedClock{Connection: "stores", Ahead: 5 * time.Minute, Since: now.Add(-2 * time.Hour)}},
		{"nothing refused for a day", map[string]call.Clock{"stores": refused(5*time.Minute, 48*time.Hour, 24*time.Hour)}, nil},
	} {
		got := refusedOf(c.stood, now)
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: it says %+v, want %+v", c.name, got, c.want)
		}
	}
}
