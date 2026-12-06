package github_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
	if err := client.RedeliverHook(t.Context(), github.HookRef{Target: github.Target{Org: "acme"}, ID: 9}, 3); err != nil {
		t.Fatalf("RedeliverHook: %v", err)
	}
	if !slices.Equal(redelivered, []string{"/orgs/acme/hooks/9/deliveries/3/attempts"}) {
		t.Fatalf("redelivered %v", redelivered)
	}
}
