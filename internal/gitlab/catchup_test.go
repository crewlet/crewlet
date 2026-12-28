package gitlab_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/gitlab"
)

// hookLog is a fake GitLab's hook API: one hook's logged events newest
// first, served a page at a time, the hooks of group 7 and of each project,
// and every request it was sent.
type hookLog struct {
	mu       sync.Mutex
	events   []gitlab.HookEvent
	group    []gitlab.Hook
	projects map[string][]gitlab.Hook
	// limit, when set, answers every write 429 with it as Retry-After.
	limit    string
	requests []string
}

func (f *hookLog) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4")
	f.requests = append(f.requests, r.Method+" "+path+"?"+r.URL.RawQuery)
	query := r.URL.Query()
	switch {
	case r.Method != http.MethodGet && f.limit != "":
		w.Header().Set("Retry-After", f.limit)
		w.WriteHeader(http.StatusTooManyRequests)
	case r.Method != http.MethodGet:
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("{}"))
	case strings.HasSuffix(path, "/events"):
		size, _ := strconv.Atoi(query.Get("per_page"))
		page, _ := strconv.Atoi(query.Get("page"))
		start := min((page-1)*size, len(f.events))
		_ = json.NewEncoder(w).Encode(f.events[start:min(start+size, len(f.events))])
	case path == "/groups/7/hooks":
		_ = json.NewEncoder(w).Encode(f.group)
	case strings.HasPrefix(path, "/projects/") && strings.HasSuffix(path, "/hooks"):
		project, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/projects/"), "/hooks"))
		hooks, ok := f.projects[project]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"404 Project Not Found"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(hooks)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *hookLog) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// against serves f, answering a client of it.
func against(t *testing.T, f *hookLog) *gitlab.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	c, err := gitlab.NewClient(gitlab.ClientOptions{URL: srv.URL, Token: "glpat-fake", HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// failedEvents is n events newest first, an hour apart, the newest at newest.
func failedEvents(n int, newest time.Time) []gitlab.HookEvent {
	out := make([]gitlab.HookEvent, n)
	for i := range out {
		out[i] = gitlab.HookEvent{ID: int64(n - i), ResponseStatus: "503",
			CreatedAt: newest.Add(-time.Duration(i) * time.Hour)}
	}
	return out
}

var groupHook = gitlab.HookRef{Group: 7, ID: 3}

// A FAILED-EVENT LISTING ASKS FOR SERVER FAILURES ONLY, a page at a time,
// and stops at the first page reaching past the window.
func TestAFailedEventListingAsksForServerFailuresDownToTheWindow(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	f := &hookLog{events: failedEvents(60, since.Add(24*time.Hour+30*time.Minute))}
	got, err := against(t, f).FailedHookEvents(t.Context(), groupHook, since)
	if err != nil {
		t.Fatalf("FailedHookEvents: %v", err)
	}
	if len(got) != 25 {
		t.Fatalf("read %d events, want the 25 inside the window", len(got))
	}
	want := []string{
		"GET /groups/7/hooks/3/events?page=1&per_page=20&status=server_failure",
		"GET /groups/7/hooks/3/events?page=2&per_page=20&status=server_failure",
	}
	if sent := f.sent(); !slices.Equal(sent, want) {
		t.Fatalf("sent %q, want %q", sent, want)
	}
}

// A FAILED-EVENT LISTING READS FIFTY PAGES AT MOST, however many a busy hook
// holds: the rest is left to a person.
func TestAFailedEventListingStopsAtFiftyPages(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	f := &hookLog{events: failedEvents(1100, now)}
	got, err := against(t, f).FailedHookEvents(t.Context(), groupHook, now.Add(-200*24*time.Hour))
	if err != nil {
		t.Fatalf("FailedHookEvents: %v", err)
	}
	if sent := f.sent(); len(sent) != 50 || len(got) != 1000 {
		t.Fatalf("sent %d requests for %d events, want 50 for 1000", len(sent), len(got))
	}
}

// THE CATCH-UP'S CALLS ADDRESS A GROUP HOOK BY THE GROUP, and its hooks are
// this deployment's by name and by the address they deliver to.
func TestTheCatchUpsCallsOnAGroupHook(t *testing.T) {
	t.Parallel()
	base := "https://engine.example"
	here := base + "/webhooks/gitlab"
	f := &hookLog{
		group: []gitlab.Hook{
			{ID: 1, URL: here, Name: "crewlet"},
			{ID: 2, URL: "https://old.example/webhooks/gitlab", Name: "crewlet"},
			{ID: 3, URL: here, Name: "another"},
		},
		projects: map[string][]gitlab.Hook{"acme/api": {{ID: 4, URL: here, Name: "crewlet"}}},
	}
	c := against(t, f)
	hooks, err := c.OwnHooks(t.Context(), 7, []string{"acme/api", "acme/gone"}, "crewlet", base)
	want := []gitlab.HookRef{{Group: 7, ID: 1}, {Project: "acme/api", ID: 4}}
	if err != nil || !slices.Equal(hooks, want) {
		t.Fatalf("OwnHooks = %+v, %v, want %+v", hooks, err, want)
	}
	if none, err := c.OwnHooks(t.Context(), 7, nil, "crewlet", ""); none != nil || err != nil {
		t.Fatalf("with no base, OwnHooks = %+v, %v, want none", none, err)
	}
	if err := c.ResendHookEvent(t.Context(), hooks[0], "55"); err != nil {
		t.Fatalf("ResendHookEvent: %v", err)
	}
	if err := c.TestHook(t.Context(), hooks[0]); err != nil {
		t.Fatalf("TestHook: %v", err)
	}
	sent := f.sent()
	writes := sent[len(sent)-2:]
	if !slices.Equal(writes, []string{
		"POST /groups/7/hooks/1/events/55/resend?", "POST /groups/7/hooks/1/test/push_events?",
	}) {
		t.Fatalf("the writes went to %q, want the group hook's resend and test routes", writes)
	}
}

// A RESEND GITLAB REFUSES FOR ITS RATE LIMIT SAYS SO, with the wait named.
func TestARateLimitedResendNamesItsWait(t *testing.T) {
	t.Parallel()
	err := against(t, &hookLog{limit: "30"}).ResendHookEvent(t.Context(), groupHook, "1")
	var refused *gitlab.APIError
	if !errors.As(err, &refused) || !refused.RateLimited() || refused.RetryAfter != 30*time.Second {
		t.Fatalf("a 429 read as %v, want a rate limit naming thirty seconds", err)
	}
}
