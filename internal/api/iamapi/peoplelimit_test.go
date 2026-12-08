package iamapi_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// AN ADD PAST THE PEOPLE LIMIT IS A CONFLICT NAMING THE LIMIT, never a missing
// permission: no grant lifts an operator's limit, and room is made by removing
// somebody or withdrawing an invitation.
func TestAnAddPastThePeopleLimitIsRefusedNamingIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target string
		body         map[string]any
	}{
		{"a person's create", "/iam/people", map[string]any{
			"login": "dana.sre", "email": "dana@example.com", "seat": "founder", "grants": []string{}}},
		{"an invitation", "/iam/invitations", map[string]any{
			"email": "dana@example.com", "seat": "founder", "grants": []string{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.err = fmt.Errorf("%w: it holds 5 people and open invitations, and its limit is 5",
				iamdomain.ErrPeopleLimit)
			got := r.as(administrator(), http.MethodPost, tc.target, tc.body)
			if got.status != http.StatusConflict || got.body["error"] != string(httpjson.CodeLimitReached) ||
				got.body["limit"] != "max_people" {
				t.Errorf("answered %d %v, want 409 limit_reached naming max_people", got.status, got.body)
			}
			if detail, _ := got.body["detail"].(string); !strings.Contains(detail,
				"the limit set for this company") {
				t.Errorf("the refusal reads %q, want it to name the company's limit", detail)
			}
		})
	}
}
