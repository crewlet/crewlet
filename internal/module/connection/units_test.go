package connection_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/setup"
)

// ofUnits is the desk, whose tags are the projects that the company's units name, in capitals.
var ofUnits = strings.Replace(moduletest.Desk, "tags: {kind: list, label: Tags, optional: true}",
	`tags: {kind: list, label: Projects, units: project, shape: {pattern: "[A-Z]+", says: a key in capitals}}`, 1)

const (
	named = `units:
  - {name: Operations, project: OPS, space: DOCS}
  - {name: Web, project: "web of another tracker"}
roles:
  - {name: Ada, project: WEB}
`
	filledIn = `integrations:
  desk: {settings: {url: "https://desk.example.com", key: sk, tags: [%s]}}
`
)

// tags is what stands in the desk's list, for a request or a program.
func tags(t *testing.T, c *connection.Connection) any {
	t.Helper()
	v, _, err := c.Stored(variables{}.read)(t.Context(), "", "company.tags")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A LIST LEFT TO THE UNITS IS WHAT THEY NAME, a seat's among them, and never a name that the
// app would not take. One that somebody fills in is theirs alone.
func TestAListLeftEmptyIsWhatTheUnitsName(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		filled, rest string
		want         any
	}{
		{"", named, []any{"WEB", "OPS"}},
		{"SHOP", named, []any{"SHOP"}},
		{"", "roles: [{name: Ada}]\n", nil},
	} {
		got := tags(t, connected(t, ofUnits, strings.Replace(filledIn, "%s", c.filled, 1)+c.rest))
		if list, _ := got.([]any); len(list) == 0 {
			got = nil
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("with %q filled in it is %v, want %v", c.filled, got, c.want)
		}
	}
	of := func(rest string) *connection.Connection {
		return connected(t, ofUnits, strings.Replace(filledIn, "%s", "", 1)+rest)
	}
	if of(named).Same(of(strings.Replace(named, "OPS", "OPERATIONS", 1))) {
		t.Error("a connection is the same after a unit has another project")
	}
}

// THE FORM SAYS WHAT EMPTY MEANS and never types the units' names in for a person, who would
// then keep them for good.
func TestTheFormSaysWhatTheUnitsName(t *testing.T) {
	t.Parallel()
	const (
		none = "Left empty: the projects your units name. None names one yet."
		both = `Left empty: the projects your units name ("WEB" and "OPS").`
		not  = ` Without "web of another tracker", since it has to be a key in capitals.`
	)
	for name, c := range map[string]struct {
		filled, rest, hint, stored string
		required                   bool
	}{
		"named":           {"", named, both + not, "", false},
		"named, and more": {"SHOP", named, both + not, "SHOP", false},
		"all fit":         {"", "roles: [{name: Ada, project: WEB}, {name: Bo, project: OPS}]\n", both, "", false},
		"none that fits":  {"", "roles: [{name: Ada, project: \"web of another tracker\"}]\n", none + not, "", true},
		"none named":      {"", "roles: [{name: Ada}]\n", none, "", true},
	} {
		r := asked(t, connected(t, ofUnits, strings.Replace(filledIn, "%s", c.filled, 1)+c.rest), variables{}.read)["tags"]
		if r.Hint.String() != c.hint || r.Stored != c.stored || r.Required != c.required || !r.Connect {
			t.Errorf("%s: it is asked as %+v", name, r)
		}
	}
}

// A TEST OF AN EMPTY BOX IS OF WHAT THE UNITS NAME, whatever is stored: that is what a save
// of the form would leave.
func TestATestReadsAnEmptyListAsTheUnits(t *testing.T) {
	t.Parallel()
	definition := strings.Replace(ofUnits, `    get: "{company.url}/api/team"
`, `    post: "{company.url}/api/team"
    json: {projects: "{company.tags}"}
    writes: false
`, 1)
	var got struct{ Projects []string }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"team": {"name": "Acme"}}`))
	}))
	defer srv.Close()
	values := map[string]string{"url": srv.URL, "plan": "team", "key": "sk-typed"}
	c := connected(t, definition, strings.Replace(filledIn, "%s", "SHOP", 1)+named)
	if _, err := c.Probe("", variables{}.read, connection.Means{})(t.Context(), setup.Check{
		Field: "key", Value: func(field string) string { return values[field] },
	}); err != nil || !slices.Equal(got.Projects, []string{"WEB", "OPS"}) {
		t.Errorf("the vendor is asked about %q, %v", got.Projects, err)
	}
}
