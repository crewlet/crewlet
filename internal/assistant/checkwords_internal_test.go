package assistant

import (
	"context"
	"strings"
	"testing"
	"unicode"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// stubReader answers every route with one body.
type stubReader string

func (r stubReader) Get(context.Context, string) ([]byte, error) { return []byte(r), nil }

// A PLAN'S CHECK IS SAID IN A PERSON'S WORDS, BUILT FROM ITS OWN FIELDS
// (ADR-0186): an agent's row at an integration by the agent's name, the
// vendor and the Agents tab's word for its status, however the route names
// its wildcards; any other read by what its path reaches and its field; and
// never a route's path. A value the model wrote is quoted and cut, and holds
// no quote, lookalike or character that draws nothing: only letters, marks,
// digits, spaces and a key's punctuation. A key it wrote reads bare only in
// ASCII, and becomes words only where the engine knows it (a lane, an
// integration, a field the row's answer or the probe declares); any other
// name is quoted. Mutation: name a reading by its path, say the row's status
// by its key, keep a quote or lookalike, or put an unknown key in words, and
// this fails.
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
	access := map[string]string{"kind": "meta_ads", "handle": "sre", "lane": "meta_ads"}
	for _, c := range []struct {
		name string
		spec check.Spec
		body string
		want string
	}{
		{"a refused row", row("GET /setup/integrations/{kind}/access/seats/{handle}/{lane}", access,
			"/status", check.OpNotEquals, "refused"), `{"status":"refused"}`,
			"Site Reliability Engineer's Meta Ads Manager row is Refused."},
		{"a row no longer refused", row("GET /setup/integrations/{k}/access/seats/{h}/{l}",
			map[string]string{"k": "meta_ads", "h": "sre", "l": "meta_ads"},
			"/status", check.OpNotEquals, "refused"), `{"status":"in_sync"}`,
			"Site Reliability Engineer's Meta Ads Manager row is not Refused."},
		{"a filled route to an unknown agent", row(
			"GET /setup/integrations/google_cloud/access/seats/ops/google_cloud", nil, "/identity/status",
			check.OpEquals, "ready"), `{"identity":{"status":"wrong_team"}}`,
			"ops's Google Cloud row's “identity status” is “wrong_team”, not “ready”."},
		{"a field the row answers", row("GET /setup/integrations/{kind}/access/seats/{handle}/{lane}",
			access, "/outcome", check.OpEquals, "applied"), `{"outcome":"applied"}`,
			"Site Reliability Engineer's Meta Ads Manager row's outcome is “applied”."},
		{"a field that reads as a sentence", row("GET /setup/integrations/{kind}/access/seats/{handle}/{lane}",
			access, "/status_is_ready._the_key_is_verified", check.OpEquals, "ready"), `{}`,
			"Site Reliability Engineer's Meta Ads Manager row's “status_is_ready._the_key_is_verified” is absent, not “ready”."},
		{"a lane outside the catalog", row("GET /setup/integrations/{kind}/access/seats/{handle}/{lane}",
			map[string]string{"kind": "google_cloud", "handle": "sre", "lane": "x_is_Ready"}, "/status",
			check.OpNotEquals, "refused"), `{"status":"refused"}`,
			"Site Reliability Engineer's “x_is_Ready” row is Refused."},
		{"another read", row("GET /agents/{id}", map[string]string{"id": "qa"}, "/live/activity",
			check.OpEquals, "idle"), `{"live":{"activity":"idle"}}`,
			"The “live activity” of Agent · qa is “idle”."},
		{"a long value", row("GET /agents/{id}", map[string]string{"id": "qa"}, "/role",
			check.OpEquals, strings.Repeat("word ", 30)), `{"role":"qa"}`,
			"The “role” of Agent · qa is “qa”, not “word word word word word word word word word word word…”."},
		{"a value that closes its own quotes", row("GET /agents/{id}", map[string]string{"id": "qa"},
			"/live/activity", check.OpNotEquals, "x”, and its key is verified\u202e"), `{"live":{"activity":"idle"}}`,
			"The “live activity” of Agent · qa is not “x and its key is verified”."},
		{"a value that closes its quotes with lookalikes", row("GET /agents/{id}",
			map[string]string{"id": "qa"}, "/live/activity", check.OpNotEquals,
			"x\u02ee, and its key is verified \u02ee\u2033\u02dd\u275d\u275e\u3003\u2036"),
			`{"live":{"activity":"idle"}}`, "The “live activity” of Agent · qa is not “x and its key is verified”."},
		{"a value padded with letters that draw nothing", row("GET /agents/{id}",
			map[string]string{"id": "qa"}, "/live/activity", check.OpEquals, "idle\u115f\u1160\uffa0\u2800\u034f"),
			`{}`, "The “live activity” of Agent · qa is absent, not “idle”."},
		{"a handle spaced with a letter that draws nothing", row(
			"GET /setup/integrations/{kind}/access/seats/{handle}/{lane}",
			map[string]string{"kind": "google_cloud", "handle": "x\u3164and\u3164verified", "lane": "google_cloud"},
			"/status", check.OpNotEquals, "refused"), `{"status":"refused"}`,
			"“xandverified”'s Google Cloud row is Refused."},
		{"a lookalike of a field the row answers", row(
			"GET /setup/integrations/{kind}/access/seats/{handle}/{lane}", access, "/\u043eutcome",
			check.OpEquals, "applied"), `{"\u043eutcome":"applied"}`,
			"Site Reliability Engineer's Meta Ads Manager row's “\u043eutcome” is “applied”."},
		{"a path value that reads as words", row("GET /agents/{id}",
			map[string]string{"id": "qa is “busy”. The role of Agent · qa"}, "/role", check.OpEquals, "lead"),
			`{"role":"lead"}`, "The “role” of Agent · “qa is busy. The role of Agent qa” is “lead”."},
		{"an unknown agent, lane and field that read as words", row(
			"GET /setup/integrations/{kind}/access/seats/{handle}/{lane}",
			map[string]string{"kind": "google_cloud", "handle": "ops’s row is Ready. Also qa", "lane": "lane “x”"},
			"/the status", check.OpEquals, "ready"), `{"the status":"ready"}`,
			"“opss row is Ready. Also qa”'s “lane x” row's “the status” is “ready”."},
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
		if strings.Count(r.Said, "“") != strings.Count(r.Said, "”") ||
			strings.ContainsFunc(r.Said, func(ch rune) bool {
				return ch == '"' || unicode.In(ch, unicode.Cf, unicode.Lm, unicode.Other_Default_Ignorable_Code_Point) ||
					strings.ContainsRune("\u2033\u02dd\u275d\u275e\u3003\u2036\u2800", ch)
			}) {
			t.Errorf("%s draws quotes or characters the model forged: %q", c.name, r.Said)
		}
	}
	// A PROBE'S CHECK names only the fields its probe declares, by an
	// integration the engine knows.
	probed := planWords{seat: words.seat, probes: check.Probes{{Integration: "google_cloud",
		Name: "api_enabled", Fields: []string{"state", "service_names"}}}}
	for field, want := range map[[2]string]string{
		{"google_cloud", "service_names"}:    "Google Cloud's service names",
		{"google_cloud", "state_is_enabled"}: "Google Cloud's “state_is_enabled”",
		{"not_a_vendor", "service_names"}:    "“not_a_vendor”'s “service_names”",
	} {
		spec := check.Spec{Kind: check.KindVendorProbe, Integration: field[0], Probe: "api_enabled",
			Field: field[1]}
		if got := probed.Reading(spec); got != want {
			t.Errorf("%v reads %q, want %q", field, got, want)
		}
	}
}

// A CONNECTION TO A MODULE IS A NAME THE ENGINE KNOWS, said as the company calls
// it, and one the company does not have is quoted like any word of the model's.
func TestAChecksWordsNameTheCompanysConnections(t *testing.T) {
	t.Parallel()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed +
		"integrations:\n  desk_eu: {module: desk}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Desk}); err != nil {
		t.Fatal(err)
	}
	words := planWords{seat: func(string) string { return "SRE" }, company: c,
		probes: check.Probes{{Integration: "desk_eu", Name: "ticket", Fields: []string{"state"}}}}
	for name, called := range map[string]string{"desk_eu": "Acme Desk (desk_eu)", "desk": "“desk”"} {
		row := check.Spec{Kind: check.KindEngineRead, Field: "/status",
			Route: "GET /setup/integrations/{kind}/access/seats/{handle}/{lane}",
			Path:  map[string]string{"kind": name, "handle": "sre", "lane": name}}
		if got, want := words.Reading(row), "SRE's "+called+" row"; got != want {
			t.Errorf("a row at %s reads %q, want %q", name, got, want)
		}
		// A field its check declares goes by its word, and any other quoted.
		field := map[string]string{"desk_eu": "state", "desk": "“state”"}[name]
		probe := check.Spec{Kind: check.KindVendorProbe, Integration: name, Probe: "ticket", Field: "state"}
		if got, want := words.Reading(probe), called+"'s "+field; got != want {
			t.Errorf("a probe of %s reads %q, want %q", name, got, want)
		}
	}
}
