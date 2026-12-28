package github_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/github"
)

// A DELIVERY LISTING FOLLOWS ITS LINK CURSOR, newest first, and stops at the
// first page reaching past the window, keeping only the attempts inside it.
func TestADeliveryListingFollowsItsCursorDownToTheWindow(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	pages := map[string][]github.Delivery{
		"": {
			{ID: 3, GUID: "c", DeliveredAt: since.Add(3 * time.Hour), StatusCode: 503},
			{ID: 2, GUID: "b", DeliveredAt: since.Add(2 * time.Hour), StatusCode: 200},
		},
		"page2": {
			{ID: 1, GUID: "a", DeliveredAt: since.Add(time.Hour)},
			{ID: 0, GUID: "old", DeliveredAt: since.Add(-time.Hour), StatusCode: 503},
		},
		"page3": {{ID: -1, GUID: "never-read", DeliveredAt: since.Add(-2 * time.Hour)}},
	}
	next := map[string]string{"": "page2", "page2": "page3"}
	var mu sync.Mutex
	var cursors []string
	var redelivered []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost {
			redelivered = append(redelivered, r.URL.Path)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		cursor := r.URL.Query().Get("cursor")
		cursors = append(cursors, cursor)
		if after, ok := next[cursor]; ok {
			w.Header().Set("Link", fmt.Sprintf(`<%s%s?per_page=100&cursor=%s>; rel="next"`,
				"http://"+r.Host, r.URL.Path, after))
		}
		_ = json.NewEncoder(w).Encode(pages[cursor])
	}))
	t.Cleanup(srv.Close)
	client, err := github.NewClient(github.ClientOptions{APIBase: srv.URL, Token: "t", HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.HookDeliveries(t.Context(), github.HookRef{Target: github.Target{Org: "acme"}, ID: 9}, since)
	if err != nil {
		t.Fatalf("HookDeliveries: %v", err)
	}
	var guids []string
	for _, d := range got {
		guids = append(guids, d.GUID)
	}
	if !slices.Equal(guids, []string{"c", "b", "a"}) || !slices.Equal(cursors, []string{"", "page2"}) {
		t.Fatalf("read %v over cursors %q, want c, b, a over the first two pages", guids, cursors)
	}
	if err := client.RedeliverHook(t.Context(), github.HookRef{Target: github.Target{Org: "acme"}, ID: 9}, "3"); err != nil {
		t.Fatalf("RedeliverHook: %v", err)
	}
	if !slices.Equal(redelivered, []string{"/orgs/acme/hooks/9/deliveries/3/attempts"}) {
		t.Fatalf("redelivered %v", redelivered)
	}
}

// AN APP HOOK'S LISTING SIGNS EACH PAGE AFRESH, its query in the path, and
// an app with no hook answers 404, which reads as no hook rather than a
// failure.
func TestAnAppHookListingSignsEachPageAndAMissingHookReadsAsNone(t *testing.T) {
	t.Parallel()
	_, keyPEM := testKey(t)
	since := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var signed, queries, redelivered []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/app/hook/config":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost:
			redelivered = append(redelivered, r.URL.Path)
			w.WriteHeader(http.StatusAccepted)
		default:
			signed = append(signed, r.Header.Get("Authorization"))
			queries = append(queries, r.URL.RawQuery)
			page := []github.Delivery{{ID: 2, GUID: "b", DeliveredAt: since.Add(2 * time.Hour), StatusCode: 503}}
			if r.URL.Query().Get("cursor") == "" {
				w.Header().Set("Link", `<http://`+r.Host+`/app/hook/deliveries?per_page=100&cursor=p2>; rel="next"`)
				page = []github.Delivery{{ID: 3, GUID: "c", DeliveredAt: since.Add(3 * time.Hour), StatusCode: 0}}
			}
			_ = json.NewEncoder(w).Encode(page)
		}
	}))
	t.Cleanup(srv.Close)
	clock := since
	app, err := github.NewAppClient(7, keyPEM, srv.URL, func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(time.Minute)
		return clock
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := app.HookDeliveries(t.Context(), since)
	if err != nil || len(got) != 2 {
		t.Fatalf("HookDeliveries = %+v, %v, want both pages' attempts", got, err)
	}
	mu.Lock()
	if !slices.Equal(queries, []string{"per_page=100", "cursor=p2&per_page=100"}) ||
		len(signed) != 2 || signed[0] == signed[1] || !strings.HasPrefix(signed[1], "Bearer ") {
		mu.Unlock()
		t.Fatalf("read with queries %q and assertions %q, want the cursor and a fresh assertion per page", queries, signed)
	}
	mu.Unlock()
	if url, err := app.HookURL(t.Context()); url != "" || err != nil {
		t.Fatalf("an app with no hook read as %q, %v, want none and no error", url, err)
	}
	if err := app.RedeliverHook(t.Context(), "3"); err != nil || !slices.Equal(redelivered, []string{"/app/hook/deliveries/3/attempts"}) {
		t.Fatalf("RedeliverHook went to %v (%v)", redelivered, err)
	}
}

// A REFUSAL FOR GITHUB'S RATE LIMIT NAMES ITS WAIT: the secondary limit's
// retry-after, or the rest of the primary window; any other 403 none.
func TestARateLimitedRefusalNamesItsWait(t *testing.T) {
	t.Parallel()
	headers := map[string]map[string]string{
		"secondary": {"Retry-After": "120"},
		"primary":   {"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(time.Now().Add(90*time.Second).Unix(), 10)},
		"refused":   {},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		org, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/orgs/"), "/")
		for name, value := range headers[org] {
			w.Header().Set(name, value)
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	client, err := github.NewClient(github.ClientOptions{APIBase: srv.URL, Token: "t", HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	wait := func(org string) (bool, time.Duration) {
		err := client.RedeliverHook(t.Context(), github.HookRef{Target: github.Target{Org: org}, ID: 1}, "1")
		var refused *github.APIError
		if !errors.As(err, &refused) {
			t.Fatalf("%s: %v is not an API error", org, err)
		}
		return refused.RateLimited, refused.RetryAfter
	}
	if limited, after := wait("secondary"); !limited || after != 120*time.Second {
		t.Errorf("the secondary limit read as %v for %v, want a limit of 120s", limited, after)
	}
	if limited, after := wait("primary"); !limited || after <= 60*time.Second || after > 90*time.Second {
		t.Errorf("the primary limit read as %v for %v, want a limit of about 90s", limited, after)
	}
	if limited, after := wait("refused"); limited || after != 0 {
		t.Errorf("a credential's 403 read as a limit (%v, %v)", limited, after)
	}
}
