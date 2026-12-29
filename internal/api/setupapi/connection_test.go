package setupapi_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/secrets"
)

// agentsWaiting is the answer's `agents_waiting`, as handles.
func agentsWaiting(t *testing.T, state map[string]any) []string {
	t.Helper()
	raw, ok := state["agents_waiting"].([]any)
	if !ok {
		t.Fatalf("agents_waiting = %#v, want a list", state["agents_waiting"])
	}
	out := make([]string, 0, len(raw))
	for _, h := range raw {
		s, _ := h.(string)
		out = append(out, s)
	}
	return out
}

func (s *surface) seal(t *testing.T, values map[string]string) {
	t.Helper()
	for name, value := range values {
		if err := s.vault.Set(t.Context(), name, value, testAuthor, secrets.SourceAPI, pinned); err != nil {
			t.Fatalf("seal %s: %v", name, err)
		}
	}
}

// jiraOneAgentDoc is a company whose Jira reads its token from a variable, and
// one agent, on at nothing.
const jiraOneAgentDoc = `{
  "name": "Acme",
  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
  "integrations": {"jira": {"url": "https://acme.atlassian.net", "email": "ops@example.com", "token": "${OPS_TOKEN}"}},
  "roles": [{"name": "SRE Lead", "handle": "sre-lead", "llm": "zulu"}]
}`

// A CONNECTION WHOSE OWN TOKEN IS MISSING IS UNFINISHED, whatever its agents.
func TestAConnectionWithoutItsTokenIsUnfinished(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, jiraOneAgentDoc)

	state := decode(t, s.do(t, http.MethodGet, "/setup/integrations/jira", "", nil))
	if state["satisfied"] != false {
		t.Errorf("satisfied = %v with no token", state["satisfied"])
	}
	if got := agentsWaiting(t, state); len(got) != 0 {
		t.Errorf("agents_waiting = %v, and no agent is turned on", got)
	}
}

// NO AGENT ABLE TO ACT IS STILL AN AGENT STEP: the connection is finished and
// nobody is waiting, since no agent is turned on to wait.
func TestAConnectionWithNoWorkingAgentIsConnected(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, jiraOneAgentDoc)
	s.seal(t, map[string]string{"OPS_TOKEN": "a-jira-token"})

	state := decode(t, s.do(t, http.MethodGet, "/setup/integrations/jira", "", nil))
	if state["satisfied"] != true {
		t.Errorf("satisfied = %v: what is left is choosing an agent, on its row", state["satisfied"])
	}
	if got := agentsWaiting(t, state); len(got) != 0 {
		t.Errorf("agents_waiting = %v, and no agent is turned on", got)
	}
}

// twoOnTheDesk is a company with two agents on at the made-up support desk and one
// that isn't, its own key and the first agent's token sealed.
func twoOnTheDesk(t *testing.T) *surface {
	t.Helper()
	s := newSurface(t)
	s.seedDocument(t, `{
  "name": "Acme",
  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
  "integrations": {"desk": {"settings": {"url": "https://desk.example.com", "key": "${MODULE_DESK__KEY}"}}},
  "modules": {"desk": {"source": "ghcr.io/acme/crewlet-desk", "version": "1.0.0", "digest": "`+moduletest.Digest+`"}},
  "roles": [
    {"name": "SRE Lead", "handle": "sre-lead", "llm": "zulu", "integrations": {"desk": {"enabled": true}}},
    {"name": "Builder", "handle": "builder", "llm": "zulu", "integrations": {"desk": {"enabled": true}}},
    {"name": "Writer", "handle": "writer", "llm": "zulu"}
  ]
}`)
	s.seal(t, map[string]string{"MODULE_DESK__KEY": "sk-1", "MODULE_DESK__TOKEN__SRE_LEAD": "pat-1"})
	return s
}

// AN AGENT'S OWN STEP IS NOT THE CONNECTION'S: one agent's missing token is
// that agent's step. Read as the whole connection unfinished, the page hid
// every agent behind a settings form with nothing left to answer.
func TestAConnectionWithOneAgentMissingItsTokenIsConnected(t *testing.T) {
	t.Parallel()
	state := twoOnTheDesk(t).state(t, "desk")
	if state["configured"] != true || state["satisfied"] != true {
		t.Errorf("configured=%v satisfied=%v: one agent acts there, so it is connected",
			state["configured"], state["satisfied"])
	}
	if got := agentsWaiting(t, state); !slices.Equal(got, []string{"builder"}) {
		t.Errorf("agents_waiting = %v, want the agent whose token is missing", got)
	}
}

// THE LOOP'S FINDINGS MOVE THE AGENTS, NEVER THE CONNECTION: a seat a finding
// names for a person is waiting; an unreadable record confirms no seat and
// names none as waiting, since nobody has a step to take.
//
// Mutation: list an unconfirmed seat as waiting, or let either case un-satisfy
// the connection, and an arm fails.
func TestTheLoopsFindingsMoveAgentsNotTheConnection(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		unread   bool
		findings []integration.Finding
		waiting  []string
	}{
		"a finding naming the working agent": {
			findings: []integration.Finding{{Kind: integration.FindingCredentialRejected, Subject: "sre-lead",
				Detail: "sre-lead's key was refused"}},
			waiting: []string{"sre-lead", "builder"},
		},
		"the engine's own step on that agent": {
			findings: []integration.Finding{{Kind: integration.FindingIdentityMissing, Subject: "sre-lead",
				Detail: "sre-lead's account is being made"}},
			waiting: []string{"builder"},
		},
		"the record unread": {unread: true, waiting: []string{"builder"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := twoOnTheDesk(t)
			status, _ := s.withPass(t, &recordingPass{})
			mustSaveStatus(t, status, integration.State{Kind: "desk", Module: "desk",
				Report:   integration.Report{Phase: integration.PhaseDegraded, Actor: integration.ActorOperator},
				Findings: c.findings})
			status.mu.Lock()
			status.findingsUnread = c.unread
			status.mu.Unlock()

			state := s.state(t, "desk")
			if state["satisfied"] != true {
				t.Errorf("satisfied = %v: the loop's findings are about agents", state["satisfied"])
			}
			if got := agentsWaiting(t, state); !slices.Equal(got, c.waiting) {
				t.Errorf("agents_waiting = %v, want %v", got, c.waiting)
			}
		})
	}
}
