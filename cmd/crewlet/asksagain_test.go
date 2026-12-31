package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/opkey"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/iam"
)

// nodeSaid is a node's answer to a write.
type nodeSaid struct {
	status int
	body   string

	// wait is when a 503 says to ask again, zero where it names no time: then no
	// wait clears it.
	wait time.Duration
}

// asksAgain makes a write until the node's answer is no 503 that a wait clears, which a
// loaded runner's node gives, and reports whether it was asked more than once. ask makes
// the same write each time, under the same key where its route reads one.
func asksAgain(t *testing.T, what string, ask func(context.Context) nodeSaid) (_ nodeSaid, again bool) {
	t.Helper()
	return asksAgainUntil(t, t.Deadline, what, ask)
}

// asksAgainUntil is [asksAgain] with timeout for the test's own deadline. It ends with the
// test, saying the last answer.
func asksAgainUntil(t *testing.T, timeout func() (time.Time, bool), what string,
	ask func(context.Context) nodeSaid) (_ nodeSaid, again bool) {

	t.Helper()
	ctx, cancel := untilLastWords(t.Context(), timeout)
	defer cancel()
	for ; ; again = true {
		said := ask(ctx)
		if said.status != http.StatusServiceUnavailable || said.wait == 0 {
			return said, again
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s was answered 503 to the end: %s", what, said.body)
		case <-time.After(said.wait): //fixedwait:liveness
		}
	}
}

// postAs is [sendAs] with a POST.
func postAs(ctx context.Context, t *testing.T, client *http.Client, url string, body []byte,
	header http.Header) nodeSaid {

	t.Helper()
	return sendAs(ctx, t, client, http.MethodPost, url, body, header)
}

// sendAs makes one JSON write with header.
func sendAs(ctx context.Context, t *testing.T, client *http.Client, method, url string, body []byte,
	header http.Header) nodeSaid {

	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for name, values := range header {
		req.Header[http.CanonicalHeaderKey(name)] = values
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = res.Body.Close() }()
	said, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	after, _ := strconv.Atoi(res.Header.Get("Retry-After"))
	return nodeSaid{status: res.StatusCode, body: string(said), wait: time.Duration(after) * time.Second}
}

// commandSaid is what a command that ended with err was told, whose error begins with the
// answer's code and says no status.
func commandSaid(err error, printed string) nodeSaid {
	if err == nil {
		return nodeSaid{status: http.StatusOK}
	}
	said := nodeSaid{status: http.StatusInternalServerError, body: fmt.Sprintf("%v\n%s", err, printed)}
	for _, code := range []httpjson.Code{httpjson.CodeUnavailable, httpjson.CodeIdentityUnavailable} {
		if strings.HasPrefix(err.Error(), string(code)) {
			said.status, said.wait = http.StatusServiceUnavailable, time.Second
		}
	}
	return said
}

// A FIXTURE'S WRITE IS ASKED AGAIN AFTER A 503, under the key it was first sent with, and
// no other answer is.
//
// Mutation: take a new key for each attempt, or the first answer for the last.
func TestAnInvitationIsAskedAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	var keys []string
	var base string
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if keys = append(keys, r.Header.Get(opkey.Header)); len(keys) == 1 {
			httpjson.UnavailableWith(w, httpjson.CodeUnavailable, 1, httpjson.Detail{})
			return
		}
		httpjson.Write(w, http.StatusCreated, map[string]string{"url": base + "/dashboard#/invite/one.secret"})
	}))
	t.Cleanup(node.Close)
	base = node.URL
	id, secret := inviteOverHTTP(t, httpxtest.Pool(t), base, "jane@example.com", "founder", []iam.Grant{iam.GrantAdmin})
	if id != "one" || secret != "secret" || len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Errorf("link %q.%q from the keys %q, want one.secret from one key sent twice", id, secret, keys)
	}
}

// A COMPANY IS WRITTEN ONCE, whatever became of the first answer: one refused before
// anything was stored is sent again, and one whose answer was lost isn't, since the fleet's
// pointer names the revision it stored.
//
// Mutation: send the write again after `outcome: unknown`, and the node stores two.
func TestAFirstCompanyIsAskedAgainOnlyWhereItDoesNotStand(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lands bool
		asked int32
	}{
		"refused before it was stored": {lands: false, asked: 2},
		"stored, and its answer lost":  {lands: true, asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := bootUnconfigured(t, "a-token-for-the-first-company")
			there, err := url.Parse(n.base)
			if err != nil {
				t.Fatal(err)
			}
			forward := httputil.NewSingleHostReverseProxy(there)
			var asked atomic.Int32
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if asked.Add(1) > 1 {
					forward.ServeHTTP(w, r)
					return
				}
				if !tc.lands {
					httpjson.UnavailableWith(w, httpjson.CodeUnavailable, 1, httpjson.Detail{})
					return
				}
				forward.ServeHTTP(httptest.NewRecorder(), r)
				stands, _, err := n.e.Backends().Fleet.Target(r.Context())
				if err != nil {
					t.Errorf("read which revision stands: %v", err)
				}
				httpjson.UnknownOutcome(w, 1, "", false, httpjson.Detail{"stored_revision_id": cmp.Or(stands.RevisionID, "none")})
			}))
			t.Cleanup(front.Close)
			n.base = front.URL
			epoch := n.put(peopleCompanyYAML)
			stands, _, err := n.e.Backends().Fleet.Target(t.Context())
			if err != nil || epoch != stands.Epoch || asked.Load() != tc.asked {
				t.Errorf("epoch %d after %d writes, the fleet's is %d (%v), want it after %d", epoch, asked.Load(),
					stands.Epoch, err, tc.asked)
			}
		})
	}
}
