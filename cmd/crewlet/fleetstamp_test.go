package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
)

// A LOGIN IS STAMPED ON THIS HOST'S CLOCK ONLY WHERE NO FLEET RUNS: no Tier A
// and no -api, or a stopped node that is the whole fleet. A stopped node of a
// larger fleet is refused, naming -api, since another node orders the login by
// the fleet's time; and none of these reaches a node or prints a line.
//
// Mutation: answer the stopped cluster member with this host's clock, and
// this is red.
func TestALoginIsStampedOnThisHostsClockOnlyWhereNoFleetRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		store func(t *testing.T) *companyStore
		own   bool
	}{
		{"no Tier A and no -api", func(t *testing.T) *companyStore {
			return llmStoreAt(t, noEnviron, "login")
		}, true},
		{"a stopped single node", func(t *testing.T) *companyStore {
			return llmStoreAt(t, noEnviron, "login", "-config", bootstrapWithKeyring(t, "k1"))
		}, true},
		{"a stopped cluster member", func(t *testing.T) *companyStore {
			return llmStoreAt(t, noEnviron, "login", "-config", clusterMemberConfig(t))
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var said bytes.Buffer
			stamp, err := loginStamp(tc.store(t), &said)
			if !tc.own {
				if err == nil || !strings.Contains(err.Error(), "-api") {
					t.Fatalf("stamped on %T (%v), want a refusal naming -api", stamp, err)
				}
				return
			}
			if _, own := stamp.(fleettime.Clock); err != nil || !own {
				t.Fatalf("stamped on %T (%v), want this host's own clock", stamp, err)
			}
			if _, err := stamp.Happened(t.Context()); err != nil {
				t.Fatalf("this host's clock did not stamp: %v", err)
			}
			if said.Len() != 0 {
				t.Errorf("stamping on this host's clock printed %q", said.String())
			}
		})
	}
}

// A NODE NAMED OR FOUND IS THE ONLY CLOCK: -api with no token is refused naming
// the variable, and a node that cannot be reached fails the stamp rather than
// fall back to this host's clock.
//
// Mutation: stamp on this host's clock when the node does not answer, and
// this is red.
func TestANodeThatCannotStampFailsTheLogin(t *testing.T) {
	t.Parallel()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	stamp := routedStamp{store: llmStoreAt(t, noEnviron, "login", "-api", gone.URL), stderr: io.Discard}
	if _, err := stamp.Happened(t.Context()); err == nil || !strings.Contains(err.Error(), apiTokenEnv) {
		t.Errorf("-api with no token stamped (%v), want a refusal naming %s", err, apiTokenEnv)
	}
	stamp.store = llmStoreAt(t, tokenEnviron(cliFixtureToken), "login", "-api", gone.URL)
	if h, err := stamp.Happened(t.Context()); err == nil {
		t.Errorf("a node that cannot be reached stamped %v", h.Shown())
	}
}

// refusingNode answers every request as a node whose clock is not measured
// does: 503 unavailable, Retry-After 10, the engine's mark on it.
type refusingNode struct{ asked atomic.Int32 }

func (n *refusingNode) RoundTrip(*http.Request) (*http.Response, error) {
	n.asked.Add(1)
	rec := httptest.NewRecorder()
	rec.Header().Set(httpjson.EngineHeader, httpjson.EngineHeaderValue)
	httpjson.UnavailableWith(rec, httpjson.CodeUnavailable, 10, httpjson.Detail{
		"detail": "this node's clock is not measured against the fleet's"})
	return rec.Result(), nil
}

// A NODE THAT CANNOT STAMP YET IS ASKED AGAIN ONCE, A BEAT LATER, AND THEN
// FAILS THE LOGIN: its Retry-After is honoured once, and a second refusal is
// the command's failure, never a stamp on this host's clock.
//
// Mutation: fall back to this host's clock after the refusal, or ask once,
// and this is red.
func TestANodeThatCannotStampIsAskedAgainOnceThenFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		node := &refusingNode{}
		var said bytes.Buffer
		c := &fleetTimeClient{stderr: &said, node: &nodeClient{base: "http://node.example",
			token: cliFixtureToken, http: &http.Client{Transport: node}}}
		start := time.Now()
		h, err := c.Happened(t.Context())
		if err == nil {
			t.Fatalf("a node refusing every stamp stamped %v", h.Shown())
		}
		if got := node.asked.Load(); got != fleetTimeTries {
			t.Errorf("the node was asked %d times, want %d", got, fleetTimeTries)
		}
		if waited := time.Since(start); waited != 10*time.Second {
			t.Errorf("asked again after %v, want the node's Retry-After of 10s", waited)
		}
		if !strings.Contains(said.String(), "asking again in") {
			t.Errorf("the retry was not said: %q", said.String())
		}
	})
}

// A LOCKED NODE THAT CANNOT STAMP SAYS BOTH WHY: the lock's holder, which may
// be another crewlet command rather than the engine, and why its API cannot
// be used, whether the client could not be built (no token) or the node did
// not answer. The lock alone reads as no way forward; the API's complaint
// alone as though nothing held the store.
//
// Mutation: answer the probe's lock with the fleet-time client alone, outside
// throughTheRunningNode or without the lock on the client, and this is red.
func TestALockedNodeThatCannotStampSaysBothWhy(t *testing.T) {
	t.Parallel()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	cfg := bootstrapForURL(t, gone.URL)
	holdTheStore(t, storePathOf(t, cfg), store.EstateNode)

	for _, tc := range []struct {
		name    string
		environ config.Source
		want    string
	}{
		{"no token", noEnviron, apiTokenEnv},
		{"a node that does not answer", tokenEnviron(cliFixtureToken), gone.URL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stamp := routedStamp{store: llmStoreAt(t, tc.environ, "login", "-config", cfg),
				stderr: io.Discard}
			h, err := stamp.Happened(t.Context())
			if err == nil {
				t.Fatalf("a locked node with no usable API stamped %v", h.Shown())
			}
			if !errors.Is(err, store.ErrLocked) {
				t.Errorf("the lock was lost from the refusal: %v", err)
			}
			for _, want := range []string{"is held by pid ", "another crewlet command", cfg, tc.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal omits %q: %v", want, err)
				}
			}
		})
	}
}
