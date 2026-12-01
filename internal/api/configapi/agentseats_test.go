package configapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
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
			!strings.Contains(answer.Problems[0].Said, "at most 1 agent seats") {
			t.Errorf("PATCH %s answered %+v, want one refusal at roles", path, answer.Problems)
		}
	}
	one := `{"roles": [{"name": "CEO", "handle": "ceo", "llm": "zulu"}]}`
	if res := s.do(t, http.MethodPatch, "/config", one, map[string]string{"X-Summary": "One agent"}); res.Code != http.StatusCreated {
		t.Errorf("a seat within the limit = %d, want 201: %s", res.Code, res.Body)
	}
}
