package configapi_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/coord"
)

// withholdingDoc is companyDoc with an agent delegate, a person to escalate to
// and a seat holding a daily ceiling, delegated decisions as delegation says.
func withholdingDoc(delegation string) string {
	return companyDoc + `roles:
  - {name: CEO, handle: ceo, llm: zulu}
  - {name: Reviewer, handle: reviewer, llm: zulu, token_budget: {day: 500000}}
  - {name: Ops Lead, handle: ops-lead, kind: human}
delegated_decisions:
  enabled: ` + delegation + `
  rules:
    - {kinds: [pr_merge], delegates: [reviewer], escalate_to: [ops-lead]}
`
}

// withholding is a surface whose host withholds what features holds, with a
// plan page, changeable while it runs.
func withholding(t *testing.T) (*surface, func(...coord.Feature)) {
	t.Helper()
	var mu sync.Mutex
	var held coord.Withholding
	s := newSurfaceWith(t, func(o *configapi.Options) {
		o.Withheld = func(f coord.Feature) error {
			mu.Lock()
			defer mu.Unlock()
			return held.Refuse(f)
		}
	})
	return s, func(features ...coord.Feature) {
		mu.Lock()
		defer mu.Unlock()
		held = coord.Withholding{Features: features, PlanPage: "https://console.example.com/plan"}
	}
}

// refusedWithheld fails unless res is a 409 feature_withheld naming feature,
// linking to the plan page with it asked for, at path.
func refusedWithheld(t *testing.T, what string, res interface {
	Result() *http.Response
}, body string, feature coord.Feature, path string) {
	t.Helper()
	var answer struct {
		Error    string `json:"error"`
		Feature  string `json:"feature"`
		PlanPage string `json:"plan_page"`
		Path     string `json:"path"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("%s: decode: %v (%s)", what, err, body)
	}
	if res.Result().StatusCode != http.StatusConflict || answer.Error != "feature_withheld" ||
		answer.Feature != string(feature) || answer.Path != path ||
		answer.PlanPage != "https://console.example.com/plan?want="+string(feature) {
		t.Errorf("%s = %d %s, want 409 feature_withheld naming %s at %s with its plan link", what,
			res.Result().StatusCode, body, feature, path)
	}
}

// WHILE APPROVALS ARE WITHHELD NO WRITE TURNS DELEGATED DECISIONS ON OR CHANGES
// THEM, check and save alike, and every other write saves: the rules a company
// already holds are kept, and turning delegation off gives them up. Given back,
// the same write saves.
//
// Mutation: drop the approvals arm of the gate, and delegation is turned on.
func TestAWriteTurningDelegationOnIsRefusedWhileApprovalsAreWithheld(t *testing.T) {
	t.Parallel()
	s, withhold := withholding(t)
	s.seed(t, withholdingDoc("false"))
	withhold(coord.FeatureApprovals)
	on := `{"delegated_decisions": {"enabled": true}}`
	for _, path := range []string{"/config?dry_run=true", "/config"} {
		res := s.do(t, http.MethodPatch, path, on, map[string]string{"X-Summary": "Delegate merges"})
		refusedWithheld(t, "PATCH "+path+" turning delegation on", res, res.Body.String(),
			coord.FeatureApprovals, "delegated_decisions")
	}
	if res := s.do(t, http.MethodPatch, "/config", `{"timezone": "Europe/Berlin"}`,
		map[string]string{"X-Summary": "Move the clock"}); res.Code != http.StatusCreated {
		t.Errorf("a write leaving delegation off = %d, want 201: %s", res.Code, res.Body)
	}
	withhold()
	if res := s.do(t, http.MethodPatch, "/config", on, map[string]string{"X-Summary": "Delegate merges"}); res.Code != http.StatusCreated {
		t.Fatalf("turning delegation on with approvals given back = %d, want 201: %s", res.Code, res.Body)
	}
	withhold(coord.FeatureApprovals)
	if res := s.do(t, http.MethodPatch, "/config", `{"timezone": "Europe/Paris"}`,
		map[string]string{"X-Summary": "Move the clock"}); res.Code != http.StatusCreated {
		t.Errorf("a write keeping delegation as it is = %d, want 201: %s", res.Code, res.Body)
	}
	res := s.do(t, http.MethodPatch, "/config", `{"delegated_decisions": {"deadline_seconds": 600}}`,
		map[string]string{"X-Summary": "Shorter deadline"})
	refusedWithheld(t, "a change to delegation while on", res, res.Body.String(), coord.FeatureApprovals,
		"delegated_decisions")
	if res := s.do(t, http.MethodPatch, "/config", `{"delegated_decisions": {"enabled": false}}`,
		map[string]string{"X-Summary": "Stop delegating"}); res.Code != http.StatusCreated {
		t.Errorf("turning delegation off = %d, want 201: %s", res.Code, res.Body)
	}
}

// WHILE TEAM BUDGETS ARE WITHHELD NO WRITE ADDS OR CHANGES A CEILING BENEATH
// THE COMPANY'S OWN, a seat's or each person's Ask Crewlet one, and a ceiling
// already set is kept, or removed, by any write. Given back, one is added.
//
// Mutation: drop the team budgets arm of the gate, and the seat's ceiling is
// raised.
func TestAWriteAddingOrChangingASeatsCeilingIsRefusedWhileTeamBudgetsAreWithheld(t *testing.T) {
	t.Parallel()
	s, withhold := withholding(t)
	s.seed(t, withholdingDoc("false"))
	withhold(coord.FeatureTeamBudgets)
	roles := func(budget string) string {
		return `{"roles": [{"name": "CEO", "handle": "ceo", "llm": "zulu"},
			{"name": "Reviewer", "handle": "reviewer", "llm": "zulu"` + budget + `},
			{"name": "Ops Lead", "handle": "ops-lead", "kind": "human"}]}`
	}
	for _, c := range []struct{ name, patch, path string }{
		{"a raised seat ceiling", roles(`, "token_budget": {"day": 900000}`), "roles[1].token_budget"},
		{"a seat's new window", roles(`, "token_budget": {"day": 500000, "month": 9000000}`),
			"roles[1].token_budget"},
		{"each person's ceiling", `{"assistant": {"token_budget": {"day": 100000}}}`, "assistant.token_budget"},
	} {
		res := s.do(t, http.MethodPatch, "/config", c.patch, map[string]string{"X-Summary": "Budgets"})
		refusedWithheld(t, c.name, res, res.Body.String(), coord.FeatureTeamBudgets, c.path)
	}
	if res := s.do(t, http.MethodPatch, "/config", `{"timezone": "Europe/Berlin"}`,
		map[string]string{"X-Summary": "Move the clock"}); res.Code != http.StatusCreated {
		t.Errorf("a write keeping the seat's ceiling = %d, want 201: %s", res.Code, res.Body)
	}
	if res := s.do(t, http.MethodPatch, "/config", roles(""),
		map[string]string{"X-Summary": "No seat ceiling"}); res.Code != http.StatusCreated {
		t.Errorf("removing the seat's ceiling = %d, want 201: %s", res.Code, res.Body)
	}
	withhold()
	if res := s.do(t, http.MethodPatch, "/config", roles(`, "token_budget": {"day": 900000}`),
		map[string]string{"X-Summary": "Budgets"}); res.Code != http.StatusCreated {
		t.Errorf("a seat ceiling with budgets per team given back = %d, want 201: %s", res.Code, res.Body)
	}
}

// A FEATURE THIS NODE CANNOT SAY IS WITHHELD REFUSES THE WRITE that takes it up,
// rather than letting it past: 503, which a wait clears.
//
// Mutation: read an error as nothing withheld, and delegation is turned on.
func TestAWriteTakingUpAFeatureThisNodeCannotReadIsRefused(t *testing.T) {
	t.Parallel()
	s := newSurfaceWith(t, func(o *configapi.Options) {
		o.Withheld = func(coord.Feature) error {
			return errors.Join(coord.ErrUnavailable, errors.New("the record is not read yet"))
		}
	})
	s.seed(t, withholdingDoc("false"))
	res := s.do(t, http.MethodPatch, "/config", `{"delegated_decisions": {"enabled": true}}`,
		map[string]string{"X-Summary": "Delegate merges"})
	if res.Code != http.StatusServiceUnavailable || res.Header().Get("Retry-After") == "" {
		t.Errorf("turning delegation on unread = %d, want 503 with a Retry-After: %s", res.Code, res.Body)
	}
	if strings.Contains(s.do(t, http.MethodGet, "/config", "", nil).Body.String(), `"delegated_decisions":{"enabled":true`) {
		t.Error("delegation turned on under an unread record was stored")
	}
}
