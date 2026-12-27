package engine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
)

// oneAccountGitLab is a GitLab whose group `acme` can hold one service account,
// and what was asked of it that changes something.
type oneAccountGitLab struct {
	mu     sync.Mutex
	writes []string
	made   map[string]any // the account, nil until it is made
	level  any            // its level in the group, nil until it is a member
	token  bool
}

func (g *oneAccountGitLab) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v4")
	if r.Method != http.MethodGet {
		g.writes = append(g.writes, r.Method+" "+path)
	}
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	reply := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	account, members := []any{}, []any{}
	if g.made != nil {
		account = append(account, g.made)
	}
	if g.level != nil {
		members = append(members, map[string]any{"id": 101, "username": g.made["username"],
			"state": "active", "access_level": g.level})
	}
	token := map[string]any{"id": 1, "name": "crewlet", "active": true, "revoked": false,
		"scopes": []string{"api"}}
	const accounts = "/groups/9/service_accounts"
	switch r.Method + " " + path {
	case "GET /groups/acme":
		reply(http.StatusOK, map[string]any{"id": 9, "full_path": "acme"})
	case "GET /user":
		if r.Header.Get("PRIVATE-TOKEN") == "minted-for-the-agent" {
			reply(http.StatusOK, g.made)
			return
		}
		reply(http.StatusOK, map[string]any{"id": 1, "username": "owner"})
	case "GET /users", "GET " + accounts:
		reply(http.StatusOK, account)
	case "GET /users/101":
		reply(http.StatusOK, g.made)
	case "POST " + accounts:
		g.made = map[string]any{"id": 101, "username": in["username"], "name": in["name"],
			"state": "active", "bot": true}
		reply(http.StatusCreated, g.made)
	case "GET /groups/9/members":
		reply(http.StatusOK, members)
	case "POST /groups/9/members", "PUT /groups/9/members/101":
		g.level = in["access_level"]
		reply(http.StatusCreated, map[string]any{})
	case "GET " + accounts + "/101/personal_access_tokens":
		if !g.token {
			reply(http.StatusOK, []any{})
			return
		}
		reply(http.StatusOK, []any{token})
	case "POST " + accounts + "/101/personal_access_tokens":
		g.token = true
		token["token"], token["scopes"], token["name"] = "minted-for-the-agent", in["scopes"], in["name"]
		reply(http.StatusCreated, token)
	default:
		reply(http.StatusNotFound, map[string]string{"message": "404 Not Found"})
	}
}

// A NEWLY CONNECTED INTEGRATION'S AGENTS ARE SYNCED FROM THE FIRST PASS: a
// company that has just connected GitLab, with nothing in its document but the
// connection and the agent's own switch, has nothing written there while the
// agent is off, and its account, its place in the group and its sealed token
// once somebody turns it on.
//
// Mutation: hold a sync back until something else in the document says it may
// run, and the agent that is on has no account.
func TestAnAgentTurnedOnAtANewlyConnectedAppIsSynced(t *testing.T) {
	t.Parallel()
	site := &oneAccountGitLab{}
	srv := httptest.NewServer(site)
	t.Cleanup(srv.Close)
	company := func(agent string) *Company {
		return specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
integrations:
  gitlab:
    enabled: true
    url: `+srv.URL+`
    signing_secret: "whsec_Y3Jld2xldC10ZXN0LXNpZ25pbmcta2V5LTMyYnl0ZXM="
    provisioning: {group: acme, admin_token: owner-token}
roles:
  - name: SWE
    handle: swe
    llm: zulu
`+agent)
	}
	e := &Engine{backends: &Backends{Fleet: memory.NewFleet()}}
	sink := seataccesstest.NewSink()

	e.epoch.current.Store(company(""))
	if _, err := e.syncSeatAccess(t.Context(), integration.KindGitLab, seatSync{sink: sink}); err != nil {
		t.Fatalf("the sync with the agent off: %v", err)
	}
	if len(site.writes) != 0 {
		t.Fatalf("with the agent off, GitLab was asked to %v", site.writes)
	}

	e.epoch.current.Store(company("    integrations: {gitlab: {enabled: true, access_level: 30}}\n"))
	report, err := e.syncSeatAccess(t.Context(), integration.KindGitLab, seatSync{sink: sink})
	if err != nil {
		t.Fatalf("the sync with the agent on: %v", err)
	}
	if site.made == nil || site.level != float64(30) {
		t.Fatalf("the agent has account %v at level %v after %v; findings %+v",
			site.made, site.level, site.writes, report.Findings)
	}
	if v, ok, _ := sink.Value(t.Context(), "GITLAB_TOKEN_SWE"); !ok || v != "minted-for-the-agent" {
		t.Errorf("the agent's sealed token = %q, %v", v, ok)
	}
	if got := report.Records["swe"].Account; got == nil || got.ID != "101" {
		t.Errorf("the ledger keeps the account %+v for the agent", got)
	}
}
