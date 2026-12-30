package configapi_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/api/configapi"
)

// endedStatuses records each status the surface took away, and what the fleet
// ran as it did.
type endedStatuses struct {
	mu    sync.Mutex
	taken []string
	err   error
	runs  func() string
}

func (e *endedStatuses) DeleteIntegrationStatus(_ context.Context, kind string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runs != nil {
		kind += " over " + e.runs()
	}
	e.taken = append(e.taken, kind)
	return e.err
}

func (e *endedStatuses) since(t *testing.T) []string {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	taken := e.taken
	e.taken = nil
	return taken
}

// connecting is a company with two modules installed and these integrations.
func connecting(integrations string) string {
	digest := func(of string) string { return "sha256:" + strings.Repeat(of, 64) }
	return `{"name":"Acme","modules":{"tracker":{"version":"2.1.0","digest":"` + digest("a") +
		`"},"wiki":{"version":"2.1.0","digest":"` + digest("b") + `"}},"integrations":` + integrations + `}`
}

// A CONNECTION'S STATUS IS ITS OWN: taken away with the one that ends, and before the fleet runs
// one that is made, however the document says so. One that goes on with other answers keeps it.
//
// Mutation: judge a connection the same by its name alone, and the wiki takes the tracker's.
func TestAConnectionsStatusIsItsOwn(t *testing.T) {
	t.Parallel()
	s := newSurfaceWith(t, func(o *configapi.Options) { o.Modules = &packages{} })
	at := func() string {
		if _, pointed, err := s.plane.Target(t.Context()); err != nil || !pointed {
			return "nothing"
		}
		doc := s.activeDocument(t)
		switch {
		case strings.Contains(doc, `"helpdesk"`) && strings.Contains(doc, `"module":"wiki"`):
			return "the wiki"
		case strings.Contains(doc, `"helpdesk"`):
			return "the tracker"
		}
		return "none"
	}
	s.statuses.runs = at
	for _, step := range []struct{ name, integrations, want string }{
		{"the first", `{"helpdesk":{"module":"tracker"}}`, "helpdesk over nothing"},
		{"other answers", `{"helpdesk":{"module":"tracker","settings":{"triage":""}}}`, ""},
		{"one beside it", `{"helpdesk":{"module":"tracker"},"ssh":{"enabled":false}}`, "ssh over the tracker"},
		{"another app under its name", `{"helpdesk":{"module":"wiki"},"ssh":{"enabled":false}}`, "helpdesk over the tracker"},
		{"both ended", `{}`, "helpdesk over none, ssh over none"},
		{"made again", `{"helpdesk":{"module":"wiki"}}`, "helpdesk over none"},
	} {
		if res := s.do(t, http.MethodPut, "/config", connecting(step.integrations), summaryHeader); res.Code >= 300 {
			t.Fatalf("%s answers %d %s", step.name, res.Code, res.Body)
		}
		got := s.statuses.since(t)
		slices.Sort(got)
		if strings.Join(got, ", ") != step.want {
			t.Errorf("%s took %q away, want %q", step.name, got, step.want)
		}
	}
}

// A CONNECTION IS NOT MADE OVER THE STATUS OF ONE THAT ENDED: where that can't be taken away the
// answer says so, and nothing was stored or activated. One that ends all the same ended.
func TestAConnectionIsNotMadeOverAnotherOnesStatus(t *testing.T) {
	t.Parallel()
	s := newSurfaceWith(t, func(o *configapi.Options) { o.Modules = &packages{} })
	put := func(integrations string) (int, string) {
		t.Helper()
		res := s.do(t, http.MethodPut, "/config", connecting(integrations), summaryHeader)
		return res.Code, res.Body.String()
	}
	if code, body := put(`{"wiki":{}}`); code >= 300 {
		t.Fatalf("the first answers %d %s", code, body)
	}
	before, kept := s.activeID(t), s.revisionCount(t)
	s.statuses.err = errors.New("the store did not answer")
	code, body := put(`{"wiki":{},"tracker":{}}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "earlier connection named tracker, so it was not connected") {
		t.Errorf("it answers %d %s", code, body)
	}
	if s.activeID(t) != before || s.revisionCount(t) != kept {
		t.Errorf("a refused connection stored %d revisions and the fleet runs %s", s.revisionCount(t)-kept, s.activeID(t))
	}
	if code, body := put(`{}`); code >= 300 || s.activeID(t) == before {
		t.Errorf("a disconnect answers %d %s", code, body)
	}
}
