package boxserve_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/boxserve"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// clock is a lease clock a test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newOne(t *testing.T, now *clock) (*boxserve.One, *httptest.Server) {
	t.Helper()
	return startOne(t, boxserve.OneOptions{Now: now.Now})
}

// newOneWith is a helper's server built with opts.
func newOneWith(t *testing.T, opts boxserve.OneOptions) *httptest.Server {
	t.Helper()
	_, srv := startOne(t, opts)
	return srv
}

func startOne(t *testing.T, opts boxserve.OneOptions) (*boxserve.One, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: filepath.Join(dir, "state"),
		Home: filepath.Join(dir, "home")})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	one, err := boxserve.NewOne(t.Context(), local, "box-0123456789ab", boxproto.CreateBox{
		Owner: "f1eet/node-1", Turn: "turn-1", LeaseSeconds: 60, PausedLeaseSeconds: 600,
	}, "the-token", opts)
	if err != nil {
		t.Fatalf("NewOne: %v", err)
	}
	srv := httptest.NewServer(one.Handler())
	t.Cleanup(srv.Close)
	return one, srv
}

func call(t *testing.T, srv *httptest.Server, method, path, token string) int {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), method, srv.URL+path, strings.NewReader(`{"command":"true"}`))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// THE HELPER ANSWERS FOR ITS ONE BOX ALONE, TO THE ENGINE ALONE: a request
// without the token is refused, another box id is gone, and no second box is
// made. Mutation: skip the token check, or answer any id, and this fails.
func TestTheHelperAnswersForItsOneBoxToTheEngineAlone(t *testing.T) {
	t.Parallel()
	_, srv := newOne(t, &clock{now: time.Unix(1_800_000_000, 0)})
	base := "/" + boxproto.Version + "/boxes/"
	for _, tc := range []struct {
		name, method, path, token string
		want                      int
	}{
		{"its box, with the token", http.MethodGet, base + "box-0123456789ab", "the-token", http.StatusOK},
		{"its box, without a token", http.MethodGet, base + "box-0123456789ab", "", http.StatusUnauthorized},
		{"its box, with another token", http.MethodGet, base + "box-0123456789ab", "guess", http.StatusUnauthorized},
		{"another box", http.MethodGet, base + "box-ffffffffffff", "the-token", http.StatusNotFound},
		{"a second box", http.MethodPost, "/" + boxproto.Version + "/boxes", "the-token", http.StatusTooManyRequests},
		{"a command in its box", http.MethodPost, base + "box-0123456789ab/exec", "the-token", http.StatusOK},
	} {
		if got := call(t, srv, tc.method, tc.path, tc.token); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}

// THE BOX ENDS WHEN ITS ENGINE STOPS TOUCHING IT: past its lease the helper
// removes it and says it is done, so its pod stops and frees its room, and
// every route answers it gone. A touch inside the lease keeps it.
//
// Mutation: never expire, or expire a touched box, and this fails.
func TestTheBoxEndsWhenItsEngineStopsTouchingIt(t *testing.T) {
	t.Parallel()
	now := &clock{now: time.Unix(1_800_000_000, 0)}
	one, srv := newOne(t, now)
	touch := "/" + boxproto.Version + "/boxes/box-0123456789ab/touch"
	now.Add(50 * time.Second)
	if got := call(t, srv, http.MethodPost, touch, "the-token"); got != http.StatusNoContent {
		t.Fatalf("touch = %d", got)
	}
	now.Add(50 * time.Second)
	if one.Expire(t.Context()) {
		t.Fatal("a box touched inside its lease was ended")
	}
	now.Add(11 * time.Second)
	if !one.Expire(t.Context()) {
		t.Fatal("a box untouched past its lease was kept")
	}
	select {
	case <-one.Done():
	default:
		t.Fatal("the helper did not say its box ended")
	}
	if got := call(t, srv, http.MethodPost, touch, "the-token"); got != http.StatusNotFound {
		t.Errorf("touch after the end = %d, want the box gone", got)
	}
}
