package setupapi_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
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

// A connected GitHub: organization and webhook secret answered, one agent
// working, one turned on with no app of its own, one whose app nothing
// installed, and two off, one with the block the seat access migration writes.
const connectedGitHubDoc = `{
  "name": "Acme",
  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
  "integrations": {
    "github": {"enabled": true, "webhook_secret": "${GH_SIGN}", "provisioning": {"org": "acme"}}},
  "roles": [
    {"name": "Reviewer", "handle": "reviewer", "llm": "zulu",
     "integrations": {"github": {"enabled": true, "app_id": 42, "app_slug": "acme-reviewer",
       "installation_id": 7, "private_key": "${GITHUB_APP_KEY_REVIEWER}"}}},
    {"name": "Coder", "handle": "coder", "llm": "zulu",
     "integrations": {"github": {"enabled": true}}},
    {"name": "Builder", "handle": "builder", "llm": "zulu",
     "integrations": {"github": {"enabled": true, "app_id": 41, "app_slug": "acme-builder"}}},
    {"name": "Writer", "handle": "writer", "llm": "zulu"},
    {"name": "Designer", "handle": "designer", "llm": "zulu",
     "integrations": {"github": {"enabled": false}}}
  ]
}`

func (s *surface) seal(t *testing.T, values map[string]string) {
	t.Helper()
	for name, value := range values {
		if err := s.vault.Set(t.Context(), name, value, testAuthor, secrets.SourceAPI, pinned); err != nil {
			t.Fatalf("seal %s: %v", name, err)
		}
	}
}

// AN AGENT'S OWN STEP IS NOT THE CONNECTION'S.
//
// One agent without its app read as the whole connection unfinished, so the
// page hid every agent behind a settings form with nothing left to answer.
func TestAConnectedGitHubWithOneAgentWithoutItsAppIsConnected(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, connectedGitHubDoc)
	s.seal(t, map[string]string{"GH_SIGN": "s", "GITHUB_APP_KEY_REVIEWER": "not-a-real-key"})

	state := decode(t, s.do(t, http.MethodGet, "/setup/integrations/github", "", nil))
	if state["satisfied"] != true {
		t.Errorf("satisfied = %v: the connection has every answer it needs", state["satisfied"])
	}
	if state["form_complete"] != true {
		t.Errorf("form_complete = %v: no box is left to fill", state["form_complete"])
	}
	if got := agentsWaiting(t, state); !slices.Equal(got, []string{"coder", "builder"}) {
		t.Errorf("agents_waiting = %v, want the two turned on that cannot act, and neither one off", got)
	}
}

// AND A CONNECTION MISSING ITS ORGANIZATION IS UNFINISHED, whatever its agents.
func TestAGitHubWithoutItsOrganizationIsUnfinished(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, `{
	  "name": "Acme",
	  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
	  "integrations": {"github": {"enabled": true, "webhook_secret": "${GH_SIGN}"}},
	  "roles": [
	    {"name": "Reviewer", "handle": "reviewer", "llm": "zulu",
	     "integrations": {"github": {"enabled": true, "app_id": 42, "app_slug": "acme-reviewer",
	       "installation_id": 7, "private_key": "${GITHUB_APP_KEY_REVIEWER}"}}}
	  ]
	}`)
	s.seal(t, map[string]string{"GH_SIGN": "s", "GITHUB_APP_KEY_REVIEWER": "not-a-real-key"})

	state := decode(t, s.do(t, http.MethodGet, "/setup/integrations/github", "", nil))
	if state["satisfied"] != false {
		t.Errorf("satisfied = %v with no organization", state["satisfied"])
	}
	if got := agentsWaiting(t, state); len(got) != 0 {
		t.Errorf("agents_waiting = %v: the one agent works", got)
	}
}

// NO AGENT ABLE TO ACT IS STILL AN AGENT STEP: the connection is finished and
// nobody is waiting, since no agent is turned on to wait.
func TestAConnectedGitHubWithNoWorkingAgentIsConnected(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, `{
	  "name": "Acme",
	  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
	  "integrations": {
	    "github": {"enabled": true, "webhook_secret": "${GH_SIGN}", "provisioning": {"org": "acme"}}},
	  "roles": [{"name": "SRE Lead", "handle": "sre-lead", "llm": "zulu"}]
	}`)
	s.seal(t, map[string]string{"GH_SIGN": "s"})

	state := decode(t, s.do(t, http.MethodGet, "/setup/integrations/github", "", nil))
	if state["satisfied"] != true {
		t.Errorf("satisfied = %v: what is left is choosing an agent, on its row", state["satisfied"])
	}
	if got := agentsWaiting(t, state); len(got) != 0 {
		t.Errorf("agents_waiting = %v, and no agent is turned on", got)
	}
}

// SLACK THE SAME: one agent's missing token is that agent's step.
func TestAConnectedSlackWithOneAgentMissingItsTokenIsConnected(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, `{
	  "name": "Acme",
	  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
	  "roles": [
	    {"name": "SRE Lead", "handle": "sre-lead", "llm": "zulu",
	     "integrations": {"slack": {"enabled": true, "bot_token": "${SLACK_BOT_SRE}", "signing_secret": "${SLACK_SIGN_SRE}"}}},
	    {"name": "Builder", "handle": "builder", "llm": "zulu",
	     "integrations": {"slack": {"enabled": true, "bot_token": "${SLACK_BOT_BUILDER}", "signing_secret": "${SLACK_SIGN_BUILDER}"}}},
	    {"name": "Writer", "handle": "writer", "llm": "zulu"}
	  ]
	}`)
	s.seal(t, map[string]string{"SLACK_BOT_SRE": "xoxb-x", "SLACK_SIGN_SRE": "s", "SLACK_SIGN_BUILDER": "s"})

	state := decode(t, s.do(t, http.MethodGet, "/setup/integrations/slack", "", nil))
	if state["configured"] != true || state["satisfied"] != true {
		t.Errorf("configured=%v satisfied=%v: one agent posts, so Slack is connected",
			state["configured"], state["satisfied"])
	}
	if got := agentsWaiting(t, state); !slices.Equal(got, []string{"builder"}) {
		t.Errorf("agents_waiting = %v, want the agent whose token is missing", got)
	}
	// ITS TOKEN IS A BOX ON THE FORM, so the form is not complete.
	if state["form_complete"] != false {
		t.Errorf("form_complete = %v with a seat's token unanswered", state["form_complete"])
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
			findings: []integration.Finding{{Kind: integration.FindingCredentialRejected, Subject: "reviewer",
				Detail: "reviewer's key was refused"}},
			waiting: []string{"reviewer", "coder", "builder"},
		},
		"the engine's own step on that agent": {
			findings: []integration.Finding{{Kind: integration.FindingIdentityMissing, Subject: "reviewer",
				Detail: "reviewer's account is being made"}},
			waiting: []string{"coder", "builder"},
		},
		"the record unread": {unread: true, waiting: []string{"coder", "builder"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t)
			status, _ := s.withPass(t, &recordingPass{})
			s.seedDocument(t, connectedGitHubDoc)
			s.seal(t, map[string]string{"GH_SIGN": "s", "GITHUB_APP_KEY_REVIEWER": "not-a-real-key"})
			mustSaveStatus(t, status, integration.State{Kind: integration.KindGitHub,
				Report:   integration.Report{Phase: integration.PhaseDegraded, Actor: integration.ActorOperator},
				Findings: c.findings})
			status.mu.Lock()
			status.findingsUnread = c.unread
			status.mu.Unlock()

			state := decode(t, s.do(t, http.MethodGet, "/setup/integrations/github", "", nil))
			if state["satisfied"] != true {
				t.Errorf("satisfied = %v: the loop's findings are about agents", state["satisfied"])
			}
			if got := agentsWaiting(t, state); !slices.Equal(got, c.waiting) {
				t.Errorf("agents_waiting = %v, want %v", got, c.waiting)
			}
		})
	}
}
