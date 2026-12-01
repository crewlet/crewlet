package configapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/config"
)

// A WRITE ADDING AGENT SEATS PAST THE LIMIT SET THROUGH THE OPERATE GRANT IS
// REFUSED AT ITS DOOR, check and save alike, naming `roles`; one within it
// saves.
//
// Mutation: drop the limit from the write path, and the second seat is stored.
func TestAnAgentSeatPastTheLimitIsRefusedAtItsDoor(t *testing.T) {
	t.Parallel()
	s := newSurfaceWith(t, func(o *configapi.Options) {
		o.AgentSeatLimit = func(context.Context) (int, bool, error) { return 1, true, nil }
	})
	s.seed(t, companyDoc)
	two := `{"roles": [{"name": "CEO", "handle": "ceo", "llm": "zulu"},
		{"name": "CTO", "handle": "cto", "llm": "zulu"}]}`
	for _, path := range []string{"/config?dry_run=true", "/config"} {
		res := s.do(t, http.MethodPatch, path, two, map[string]string{"X-Summary": "Two agents"})
		if res.Code != http.StatusBadRequest {
			t.Fatalf("PATCH %s past the limit = %d, want 400: %s", path, res.Code, res.Body)
		}
		var answer struct {
			Problems []config.Problem `json:"problems"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode: %v (%s)", err, res.Body)
		}
		if len(answer.Problems) != 1 || answer.Problems[0].Path != "roles" ||
			!strings.Contains(answer.Problems[0].Said, "at most 1 agent seat.") {
			t.Errorf("PATCH %s answered %+v, want one refusal at roles", path, answer.Problems)
		}
	}
	one := `{"roles": [{"name": "CEO", "handle": "ceo", "llm": "zulu"}]}`
	if res := s.do(t, http.MethodPatch, "/config", one, map[string]string{"X-Summary": "One agent"}); res.Code != http.StatusCreated {
		t.Errorf("a seat within the limit = %d, want 201: %s", res.Code, res.Body)
	}
}

// A REVERT IS HELD TO THE SEAT LIMIT TOO: reverting to a revision written
// before the limit was lowered is an increase over the active one, refused as
// a write adding the seats would be; a revert adding none is not held.
//
// Mutation: check only authored writes, and the revert re-adds the seat.
func TestARevertPastTheAgentSeatLimitIsRefused(t *testing.T) {
	t.Parallel()
	var limit atomic.Int64
	limit.Store(-1)
	s := newSurfaceWith(t, func(o *configapi.Options) {
		o.AgentSeatLimit = func(context.Context) (int, bool, error) {
			n := limit.Load()
			return int(n), n >= 0, nil
		}
	})
	s.seed(t, companyDoc)
	two := `{"roles": [{"name": "CEO", "handle": "ceo", "llm": "zulu"},
		{"name": "CTO", "handle": "cto", "llm": "zulu"}]}`
	res := s.do(t, http.MethodPatch, "/config", two, map[string]string{"X-Summary": "Two agents"})
	if res.Code != http.StatusCreated {
		t.Fatalf("two agents with no limit = %d: %s", res.Code, res.Body)
	}
	wide := decode(t, res)["revision_id"].(string)
	one := `{"roles": [{"name": "CEO", "handle": "ceo", "llm": "zulu"}]}`
	if res := s.do(t, http.MethodPatch, "/config", one, map[string]string{"X-Summary": "One agent"}); res.Code != http.StatusCreated {
		t.Fatalf("down to one agent = %d: %s", res.Code, res.Body)
	}
	limit.Store(1)
	res = s.do(t, http.MethodPost, "/config/revisions/"+wide+"/revert", "", nil)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"roles"`) {
		t.Fatalf("a revert back past the limit = %d, want 400 at roles: %s", res.Code, res.Body)
	}
	limit.Store(2)
	if res := s.do(t, http.MethodPost, "/config/revisions/"+wide+"/revert", "", nil); res.Code != http.StatusCreated {
		t.Errorf("a revert within the limit = %d, want 201: %s", res.Code, res.Body)
	}
}

// A SEAT LIMIT THIS NODE CANNOT READ REFUSES THE WRITE rather than letting it
// past, check and save alike.
//
// Mutation: read an error as no limit, and the seat is stored.
func TestAnUnreadableAgentSeatLimitRefusesTheWrite(t *testing.T) {
	t.Parallel()
	unread := errors.New("the coordination store did not answer")
	s := newSurfaceWith(t, func(o *configapi.Options) {
		o.AgentSeatLimit = func(context.Context) (int, bool, error) { return 0, false, unread }
	})
	s.seed(t, companyDoc)
	one := `{"roles": [{"name": "CEO", "handle": "ceo", "llm": "zulu"}]}`
	for _, path := range []string{"/config?dry_run=true", "/config"} {
		res := s.do(t, http.MethodPatch, path, one, map[string]string{"X-Summary": "One agent"})
		if res.Code < 500 {
			t.Errorf("PATCH %s under an unreadable limit = %d, want it refused as this node's "+
				"failure: %s", path, res.Code, res.Body)
		}
	}
	active := s.do(t, http.MethodGet, "/config", "", nil)
	if strings.Contains(active.Body.String(), `"ceo"`) {
		t.Error("a seat written under an unreadable limit was stored")
	}
}
