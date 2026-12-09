package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
)

// asFixture sends one JSON request under the fixture's Tier A token and
// answers its status and body.
func asFixture(t *testing.T, client *http.Client, method, url string, body any) (int, string) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(t.Context(), method, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cliFixtureToken)
	req.Header.Set("X-Summary", "a change under the operator limits")
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(answer)
}

// THE OPERATOR LIMITS HOLD ON A REAL NODE, END TO END: a record written to the
// fleet's store refuses a configuration write adding an agent seat past its
// limit and an invitation past its people limit, through the API the node
// serves, as `crewlet run` wires both readers.
//
// Mutation: leave either reader unwired, and its write lands.
func TestOperatorLimitsHoldOnARealNode(t *testing.T) {
	// NOT PARALLEL, for the first person's case's reason.
	port := reservePort(t)
	boot := bootstrapFor(t, port)
	parsed, err := config.ParseCompany([]byte(peopleCompanyYAML))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	passwordOnly(boot, parsed)
	e, err := engine.New(t.Context(), engine.Options{Bootstrap: boot, Company: parsed})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	surface, reconciler, err := serveNodeWith(t, boot, e, logging.Get("test"))
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	t.Cleanup(func() { surface.stop(context.Background(), logging.Get("test")) })
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	client := httpxtest.Pool(t)

	people, seats := 1, 2
	if _, ok, err := e.Backends().Fleet.SetOperatorLimits(t.Context(), coord.OperatorLimits{
		MaxPeople: &people, MaxAgentSeats: &seats, SetAt: time.Now()}); err != nil || !ok {
		t.Fatalf("write the operator limits: (%v, %v)", ok, err)
	}
	role := func(name, handle, kind string) map[string]any {
		r := map[string]any{"name": name, "handle": handle}
		if kind == "human" {
			r["kind"] = "human"
		} else {
			r["llm"] = "primary"
		}
		return r
	}
	company := func(roles ...any) map[string]any {
		return map[string]any{"name": "Acme",
			"providers": map[string]any{"sandbox": map[string]any{"fake": true},
				"llm": map[string]any{"primary": map[string]any{"model": "claude-sonnet-5"}}},
			"roles": roles}
	}
	status, body := asFixture(t, client, http.MethodPut, base+"/config", company(
		role("CEO", "ceo", ""), role("CTO", "cto", ""), role("COO", "coo", ""),
		role("Founder", "founder", "human")))
	if status != http.StatusBadRequest || !strings.Contains(body, `"roles"`) {
		t.Fatalf("a third agent seat past a limit of two answered %d: %s", status, body)
	}
	if status, body = asFixture(t, client, http.MethodPut, base+"/config", company(
		role("CEO", "ceo", ""), role("CTO", "cto", ""),
		role("Founder", "founder", "human"), role("Lead", "lead", "human"))); status != http.StatusCreated {
		t.Fatalf("a human seat within the limits answered %d: %s", status, body)
	}
	// THE NODE APPLIES IT, as its reconcile loop would, so the new seat is
	// one an invitation may name.
	if err := reconciler.Tick(t.Context()); err != nil {
		t.Fatalf("apply the revision: %v", err)
	}
	invite := func(email, seat string) (int, string) {
		return asFixture(t, client, http.MethodPost, base+"/iam/invitations", map[string]any{
			"email": email, "seat": seat, "grants": []iam.Grant{iam.GrantAdmin}})
	}
	if status, body := invite("jane@example.com", "founder"); status != http.StatusCreated {
		t.Fatalf("the first invitation under a limit of one answered %d: %s", status, body)
	}
	if status, body := invite("omar@example.com", "lead"); status != http.StatusConflict ||
		!strings.Contains(body, "limit_reached") {
		t.Fatalf("a second invitation past a limit of one answered %d: %s", status, body)
	}
}
