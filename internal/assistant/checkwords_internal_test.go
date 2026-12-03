package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/check"
)

// stubReader answers every route with one body.
type stubReader string

func (r stubReader) Get(context.Context, string) ([]byte, error) { return []byte(r), nil }

// A PLAN'S CHECK IS SAID IN A PERSON'S WORDS, BUILT FROM ITS OWN FIELDS
// (ADR-0186): an agent's row at an integration by the agent's name, the
// vendor and the Agents tab's word for its status, however the route names
// its wildcards; any other read by what its path reaches and its field; and
// never a route's path. A value the model wrote is quoted and cut. Mutation:
// name a reading by its path, or say the row's status by its key, and this
// fails.
func TestAPlansCheckIsSaidInWordsBuiltFromItsFields(t *testing.T) {
	t.Parallel()
	words := planWords{seat: func(handle string) string {
		if handle == "sre" {
			return "Site Reliability Engineer"
		}
		return ""
	}}
	row := func(route string, path map[string]string, field string, op check.Op, value string) check.Spec {
		return check.Spec{Kind: check.KindEngineRead, Route: route, Path: path, Field: field,
			Cond: check.Condition{Op: op, Value: value}}
	}
	access := map[string]string{"kind": "app_store_connect", "handle": "sre", "lane": "app_store_connect"}
	for _, c := range []struct {
		name string
		spec check.Spec
		body string
		want string
	}{
		{"a refused row", row("GET /setup/integrations/{kind}/access/seats/{handle}/{lane}", access,
			"/status", check.OpNotEquals, "refused"), `{"status":"refused"}`,
			"Site Reliability Engineer's App Store Connect row is Refused."},
		{"a row no longer refused", row("GET /setup/integrations/{k}/access/seats/{h}/{l}",
			map[string]string{"k": "app_store_connect", "h": "sre", "l": "app_store_connect"},
			"/status", check.OpNotEquals, "refused"), `{"status":"in_sync"}`,
			"Site Reliability Engineer's App Store Connect row is not Refused."},
		{"a filled route to an unknown agent", row(
			"GET /setup/integrations/github/access/seats/ops/github", nil, "/identity/status",
			check.OpEquals, "ready"), `{"identity":{"status":"wrong_team"}}`,
			"ops's GitHub row's identity status is “wrong_team”, not “ready”."},
		{"another read", row("GET /agents/{id}", map[string]string{"id": "qa"}, "/live/activity",
			check.OpEquals, "idle"), `{"live":{"activity":"idle"}}`,
			"The live activity of Agent · qa is “idle”."},
		{"a long value", row("GET /agents/{id}", map[string]string{"id": "qa"}, "/role",
			check.OpEquals, strings.Repeat("word ", 30)), `{"role":"qa"}`,
			"The role of Agent · qa is “qa”, not “word word word word word word word word word word word…”."},
	} {
		r, err := check.Evaluate(t.Context(), c.spec, check.Env{Routes: stubReader(c.body), Words: words}, nil)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if r.Said != c.want {
			t.Errorf("%s reads %q, want %q", c.name, r.Said, c.want)
		}
		if strings.Contains(r.Said, "/") {
			t.Errorf("%s names a path: %q", c.name, r.Said)
		}
	}
}
