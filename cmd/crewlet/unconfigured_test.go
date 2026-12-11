package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// healthSample is the part of a /health body a client reads to decide whether
// a node has diverged from its fleet, and which epoch it has applied.
type healthSample struct {
	Status       string `json:"status"`
	Posture      string `json:"posture"`
	Configured   bool   `json:"configured"`
	AppliedEpoch int64  `json:"applied_epoch"`
}

// unconfiguredNode is a node booted with NO company and served the way
// runEngine serves one — the API over the engine, the config writer beside it,
// the reconciler that owns the posture — which is the quickstart's live
// bootstrap: its first revision arrives through PUT /config and is applied by
// the running reconcile loop, after every surface the API carries was built.
type unconfiguredNode struct {
	t          *testing.T
	boot       *config.Bootstrap
	e          *engine.Engine
	reconciler *engine.Reconciler
	// surface is the HTTP surface serveNodeWith bound, stopped when the test
	// ends.
	surface *httpSurface
	// base is the API's own address, and token the operator credential
	// `ops` that every write and operator-only read here carries.
	base   string
	token  string
	client *http.Client
}

// bootUnconfigured boots and serves a node with no company, its API guarded by
// one admin token with the id `ops`. The reconcile loop is NOT started:
// a case that observes the apply from inside it installs its observer first,
// then calls [unconfiguredNode.reconcile].
func bootUnconfigured(t *testing.T, token string) *unconfiguredNode {
	t.Helper()
	return bootUnconfiguredWith(t, token, nil)
}

// bootUnconfiguredWith is [bootUnconfigured] over a Tier A amend has changed
// first, for a case whose subject needs a setting of its own; nil changes
// nothing.
func bootUnconfiguredWith(t *testing.T, token string, amend func(*config.Bootstrap)) *unconfiguredNode {
	t.Helper()
	return bootUnconfiguredAs(t, false, token, amend)
}

// bootGitletUnconfigured is [bootUnconfiguredWith] for a node that hosts code
// once a later company asks it to: its cache budget and lanes declared
// ([brokertest.GitletCacheIn]) and booted on the memory a fixture's Gitlet is
// told it has ([brokertest.GitletMemoryIn]), so neither the disk nor the
// memory and cores of the machine running the case decide what it serves.
func bootGitletUnconfigured(t *testing.T, token string, amend func(*config.Bootstrap)) *unconfiguredNode {
	t.Helper()
	return bootUnconfiguredAs(t, true, token, func(b *config.Bootstrap) {
		brokertest.GitletCacheIn(&b.Gitlet)
		if amend != nil {
			amend(b)
		}
	})
}

// bootUnconfiguredAs is [bootUnconfiguredWith], the engine booted under
// brokertest.GitletMemoryIn where gitlet says so.
func bootUnconfiguredAs(t *testing.T, gitlet bool, token string, amend func(*config.Bootstrap)) *unconfiguredNode {
	t.Helper()
	// HELD, never found free and let go ([reservePort]), and the one token
	// an admin, since a credential carries its grants.
	boot := bootstrapFor(t, reservePort(t))
	boot.API.Auth.Tokens = []config.APIToken{
		{ID: "ops", Token: token, Grants: []iam.Grant{iam.GrantAdmin}},
	}
	if amend != nil {
		amend(boot)
	}
	seedEngineStore(t, boot)
	ctx := t.Context()
	if gitlet {
		ctx = brokertest.GitletMemoryIn(ctx)
	}
	e, err := engine.New(ctx, engine.Options{Bootstrap: boot})
	if err != nil {
		t.Fatalf("an engine with no company was refused: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	surface, reconciler, err := serveNodeWith(t, boot, e, logging.Get("test"))
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	t.Cleanup(func() { surface.stop(context.Background(), logging.Get("test")) })
	return &unconfiguredNode{
		t: t, boot: boot, e: e, reconciler: reconciler, surface: surface,
		base:   "http://127.0.0.1:" + strconv.Itoa(boot.API.Port),
		token:  token,
		client: httpxtest.Pool(t),
	}
}

// reconcile runs the node's reconcile loop as runEngine does, until the test
// ends — stopped, and waited for, before the API and the engine are.
func (n *unconfiguredNode) reconcile() {
	ctx, cancel := context.WithCancel(n.t.Context())
	var loop sync.WaitGroup
	loop.Go(func() { n.reconciler.Run(ctx) })
	n.t.Cleanup(func() {
		cancel()
		loop.Wait()
	})
}

// health reads /health once.
func (n *unconfiguredNode) health(ctx context.Context) (healthSample, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.base+"/health", nil)
	if err != nil {
		return healthSample{}, err
	}
	res, err := n.client.Do(req)
	if err != nil {
		return healthSample{}, err
	}
	defer func() { _ = res.Body.Close() }()
	var sample healthSample
	return sample, json.NewDecoder(res.Body).Decode(&sample)
}

// put writes doc as the company through PUT /config, as the operator, and
// returns the epoch the write activated.
func (n *unconfiguredNode) put(doc string) int64 {
	n.t.Helper()
	req, err := http.NewRequestWithContext(n.t.Context(), http.MethodPut, n.base+"/config",
		strings.NewReader(doc))
	if err != nil {
		n.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+n.token)
	req.Header.Set("X-Summary", "a company applied after boot")
	res, err := n.client.Do(req)
	if err != nil {
		n.t.Fatalf("PUT /config: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		n.t.Fatalf("PUT /config = %d", res.StatusCode)
	}
	var applied struct {
		Epoch int64 `json:"epoch"`
	}
	if err := json.NewDecoder(res.Body).Decode(&applied); err != nil || applied.Epoch <= 0 {
		n.t.Fatalf("PUT /config answered no epoch (%d): %v", applied.Epoch, err)
	}
	return applied.Epoch
}

// settle waits until the node reports epoch applied and serves it: /health's
// `applied_epoch` at or past it, and `posture: serve` — which a node reaches
// only once the apply has recorded its outcome, so everything the apply built
// (a native runtime at the first company that runs a state log among it)
// exists by the time this returns.
func (n *unconfiguredNode) settle(epoch int64) error {
	deadline := time.Now().Add(30 * time.Second)
	var last healthSample
	for time.Now().Before(deadline) {
		sample, err := n.health(n.t.Context())
		if err == nil {
			last = sample
			if sample.AppliedEpoch >= epoch && sample.Posture == "serve" {
				return nil
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("epoch %d was never applied and served (last /health: %+v)", epoch, last)
}

// get reads path from the node's API as the operator, answering the status
// and the body.
func (n *unconfiguredNode) get(t *testing.T, path string) (int, string) {
	t.Helper()
	return n.send(t, http.MethodGet, path)
}

// send makes one request with no body to path as the operator, answering the
// status and the body — JSON, as every answer this API writes is.
func (n *unconfiguredNode) send(t *testing.T, method, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, n.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+n.token)
	res, err := n.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if !json.Valid(body) {
		t.Fatalf("%s %s answered %d with a body that is not JSON: %q", method, path,
			res.StatusCode, body)
	}
	return res.StatusCode, string(body)
}

// bindToken binds the Tier A token id to the human seat seat through the
// node's identity directory — what `crewlet iam create -kind machine -login
// token:<id> -seat <seat> -grants none` sends — and returns once the node
// reports the binding. A Tier A token acts as a seat only through the active
// machine row under its login, `token:<id>`, which the guard resolves against
// the running company on every request; a request before the row lands acts
// as a token bound to nobody. The company must already declare seat as a
// human seat: the directory refuses a binding to any other.
func (n *unconfiguredNode) bindToken(id, seat string) {
	n.t.Helper()
	login := iam.TokenLogin(id)
	body, err := json.Marshal(map[string]any{
		"kind": iam.KindMachine, "login": login, "name": "the " + id + " token",
		"seat": seat, "grants": []iam.Grant{}, "reason": "the case binds its token to " + seat,
	})
	if err != nil {
		n.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(n.t.Context(), http.MethodPost, n.base+"/iam/people",
		strings.NewReader(string(body)))
	if err != nil {
		n.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+n.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := n.client.Do(req)
	if err != nil {
		n.t.Fatalf("POST /iam/people for %s: %v", login, err)
	}
	created, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		n.t.Fatalf("POST /iam/people for %s = %d %s, want 201", login, res.StatusCode, created)
	}
	var last string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		status, answer := n.get(n.t, "/iam/node-tokens")
		last = answer
		var listing struct {
			Tokens []struct {
				ID   string `json:"id"`
				Row  string `json:"row"`
				Seat string `json:"seat"`
			} `json:"tokens"`
		}
		if status != http.StatusOK || json.Unmarshal([]byte(answer), &listing) != nil {
			continue
		}
		for _, token := range listing.Tokens {
			if token.ID == id && token.Row == "held" && token.Seat == seat {
				return
			}
		}
	}
	n.t.Fatalf("the node never reported %s bound to %s: GET /iam/node-tokens = %s", login, seat, last)
}
