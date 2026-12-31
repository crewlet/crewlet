package call

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// issuer answers a fetch with a credential of its own count, and refuses every
// other request whose credential is not the last one it gave out.
func issuer(expires string) func(http.ResponseWriter, seen, int) {
	var mu sync.Mutex
	given := 0
	return func(w http.ResponseWriter, r seen, _ int) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.url, "/oauth/token") {
			given++
			fmt.Fprintf(w, `{"access_token": "access-%d"%s}`, given, expires)
			return
		}
		if r.header.Get("Authorization") != fmt.Sprintf("Bearer access-%d", given) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{}`)
	}
}

// TestAFetchedCredentialServesUntilItsEnd holds that everybody shares one, that
// it is fetched again before it ends, and that a key replaced fetches anew.
func TestAFetchedCredentialServesUntilItsEnd(t *testing.T) {
	const fetches = "/oauth/token"
	b := newBench(t)
	b.vendor.answer = issuer(`, "expires_in": 3600`)
	read := func() {
		t.Helper()
		if _, err := b.tool(t, "read", "ada", map[string]any{"id": "1"}); err != nil {
			t.Error(err)
		}
	}
	var all sync.WaitGroup
	for range 10 {
		all.Go(read)
	}
	all.Wait()
	if n := b.vendor.to(fetches); n != 1 {
		t.Errorf("ten requests at once fetched %d credentials", n)
	}
	_ = b.clock.Wait(t.Context(), time.Hour-spare-time.Second)
	read()
	if n := b.vendor.to(fetches); n != 1 {
		t.Errorf("a credential with more than %s to go was fetched again: %d", spare, n)
	}
	_ = b.clock.Wait(t.Context(), time.Second)
	read()
	if n := b.vendor.to(fetches); n != 2 {
		t.Errorf("a credential near its end was fetched %d times, want a second", n)
	}
	b.stored.set("agent.refresh", "refresh-replaced")
	read()
	if got := b.vendor.requests(); b.vendor.to(fetches) != 3 || !strings.Contains(got[len(got)-2].body, "refresh-replaced") {
		t.Errorf("after the key was replaced it was fetched %d times", b.vendor.to(fetches))
	}
	if _, err := b.tool(t, "read", "bob", map[string]any{"id": "1"}); err != nil || b.vendor.to(fetches) != 4 {
		t.Errorf("another agent's credential: %v, fetched %d times", err, b.vendor.to(fetches))
	}
}

// TestACredentialsEndIsWhatTheAnswerSays holds how long one is used for each
// way a vendor has of saying it.
func TestACredentialsEndIsWhatTheAnswerSays(t *testing.T) {
	for expires, want := range map[string]time.Duration{
		`, "expires_in": 3600`:                   time.Hour - spare,
		`, "expires_in": "2026-12-26T10:30:00Z"`: 30*time.Minute - spare,
		`, "expires_in": 240`:                    3 * time.Minute, // three quarters of four minutes
		`, "expires_in": 0`:                      unsaid * 3 / 4,
		``:                                       unsaid * 3 / 4,
	} {
		b := newBench(t)
		b.vendor.answer = issuer(expires)
		if _, err := b.tool(t, "read", "ada", map[string]any{"id": "1"}); err != nil {
			t.Fatal(err)
		}
		for _, h := range b.fetches.held {
			until := b.clock.Now().Add(want)
			if !h.credential.serves(until.Add(-time.Nanosecond), aRequest) || h.credential.serves(until, aRequest) {
				t.Errorf("a credential answered with %q ends at %s, want it used for %s from now", expires, h.credential.Ends, want)
			}
		}
		if len(b.fetches.held) != 1 {
			t.Errorf("it holds %d credentials", len(b.fetches.held))
		}
	}
}

// TestACredentialTakenAwayIsFetchedAgain holds that a refusal costs one more
// fetch and nobody's request, a write's included, and that a refusal of the new
// one is the vendor's answer.
func TestACredentialTakenAwayIsFetchedAgain(t *testing.T) {
	b := newBench(t)
	b.vendor.answer = issuer(`, "expires_in": 3600`)
	if _, err := b.tool(t, "read", "ada", map[string]any{"id": "1"}); err != nil {
		t.Fatal(err)
	}
	// The vendor gives one out to somebody else, which ends this one.
	b.vendor.answer(discard{}, seen{url: "/oauth/token"}, 0)
	before := len(b.vendor.requests())
	if _, err := b.tool(t, "write", "ada", map[string]any{"text": "x"}); err != nil {
		t.Errorf("a write refused for a credential that had ended said %v", err)
	}
	if n := len(b.vendor.requests()) - before; n != 3 {
		t.Errorf("it took %d requests, want the refused write, a fetch and the write", n)
	}

	b = newBench(t)
	b.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
		if strings.HasSuffix(r.url, "/oauth/token") {
			fmt.Fprint(w, `{"access_token": "never-good", "expires_in": 3600}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}
	_, err := b.tool(t, "write", "ada", map[string]any{"text": "x"})
	if failure(t, err).Outcome != module.Refused || b.vendor.to("/oauth/token") != 2 || b.vendor.to("/tickets") != 2 {
		t.Errorf("a vendor that takes no credential said %v after %d fetches and %d writes", err, b.vendor.to("/oauth/token"), b.vendor.to("/tickets"))
	}
}

// TestALateNoLeavesTheNextCredentialAlone holds that a refusal ends the
// credential it was for and no other.
func TestALateNoLeavesTheNextCredentialAlone(t *testing.T) {
	var f fetches
	key := fetchKey{agent: "ada", place: "agent.access"}
	now := time.Now()
	f.put(key, Credential{Text: "new", From: now, Ends: now.Add(time.Hour)})
	f.drop(fetch{key: key, text: "old"})
	if held, ok, err := f.get(key, now, use{needs: aRequest}); !ok || held.Text != "new" || err != nil {
		t.Errorf("a no for the last credential left %+v, %t, %v", held, ok, err)
	}
	f.drop(fetch{key: key, text: "new"})
	if held, ok, err := f.get(key, now, use{needs: aRequest}); ok {
		t.Errorf("the credential refused is still held: %+v, %v", held, err)
	}
}

// TestAFetchThatFailsSaysWhatFailed holds that a dead key is asked for once
// among many, and that what is said names the key and the vendor's reason.
func TestAFetchThatFailsSaysWhatFailed(t *testing.T) {
	b := newBench(t)
	status, body := http.StatusBadRequest, `{"error": {"message": "The refresh token is revoked"}}`
	plain := func(w http.ResponseWriter, _ seen, _ int) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
	b.vendor.answer = plain
	read := func() error {
		_, err := b.tool(t, "read", "ada", map[string]any{"id": "1"})
		return err
	}
	var all sync.WaitGroup
	for range 5 {
		all.Go(func() {
			if err := read(); err == nil || !strings.Contains(err.Error(), "fetching {agent.access}") || !strings.Contains(err.Error(), "The refresh token is revoked") {
				t.Errorf("a dead key said %v", err)
			}
		})
	}
	all.Wait()
	if n := len(b.vendor.requests()); n != 1 {
		t.Errorf("five requests asked for a dead key %d times", n)
	}
	_ = b.clock.Wait(t.Context(), refusedFor)
	status, body = http.StatusOK, `{"other": 1}`
	if err := read(); err == nil || !strings.Contains(err.Error(), "the answer has nothing at access_token") {
		t.Errorf("an answer without the credential said %v", err)
	}

	// What signed the fetch is not in what is said of it.
	b.stored.set("agent.refresh", "refresh-quoted")
	b.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
		quoted, _ := json.Marshal(fmt.Sprint(r.header, r.body))
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error": {"message": %s}}`, quoted)
	}
	both := base64.StdEncoding.EncodeToString([]byte("key-of-the-company:"))
	if err := read(); err == nil || strings.Contains(err.Error(), both) || strings.Contains(err.Error(), "refresh-quoted") || strings.Count(err.Error(), "[withheld]") != 2 {
		t.Errorf("a vendor that quotes the fetch said %v", err)
	}
	b.vendor.answer = plain

	// The vendor's own fault is nobody else's answer.
	b.stored.set("agent.refresh", "another")
	status = http.StatusServiceUnavailable
	_ = read()
	status, body = http.StatusOK, `{"access_token": "good"}`
	if err := read(); err != nil {
		t.Errorf("after a fetch the vendor failed, the next said %v", err)
	}
}

// TestWaitingForAFetchEndsWithItsCaller holds that a caller that leaves does
// not wait for another's fetch.
func TestWaitingForAFetchEndsWithItsCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // which fails at once where the caller waits on
		b, ada := newBench(t), For{Agent: "ada"}
		i, place, _ := b.def.Issued("agent.access")
		key, err := b.basis(t.Context(), ada, place, &i.Request)
		if err != nil {
			t.Fatal(err)
		}
		done, err := b.fetches.turns.Take(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		defer done()
		gone, leave := context.WithCancel(t.Context())
		leave()
		if _, _, err = b.fetch(gone, ada, place, i, use{needs: aRequest}); !errors.Is(err, context.Canceled) ||
			!strings.Contains(err.Error(), "fetching {agent.access}") {
			t.Errorf("a caller that left got %v", err)
		}
	})
}

// discard is a response nobody reads.
type discard struct{}

func (discard) Header() http.Header         { return http.Header{} }
func (discard) Write(b []byte) (int, error) { return len(b), nil }
func (discard) WriteHeader(int)             {}
