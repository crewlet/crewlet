package connection_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// company is one with the desk installed, whose document says the rest.
func company(t *testing.T, definition, rest string) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed + rest))
	if err != nil {
		t.Fatal(err)
	}
	if definition == "" {
		return c
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
		t.Fatal(err)
	}
	return c
}

// connected is the company's one connection to the desk, by what its document
// says under integrations and roles.
func connected(t *testing.T, definition, rest string) *connection.Connection {
	t.Helper()
	c, err := connection.Of(company(t, definition, rest), "desk")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// variables answers a read by name.
type variables map[string]string

func (v variables) read(name string) (string, bool) {
	value, ok := v[name]
	return value, ok
}

// A NAME IS SOMETHING TO CONNECT where the company connected it or installed a
// module of that name, and nothing else is: neither what a newer build calls an
// integration of its own nor a module a connection only names.
func TestWhatCanBeConnected(t *testing.T) {
	t.Parallel()
	c := company(t, moduletest.Desk, `integrations:
  desk_eu: {module: desk, settings: {url: "https://eu.example.com"}}
  newer: {settings: {anything: at all}}
  gone: {module: linear}
`)
	if got, want := connection.Names(c), []string{"desk", "desk_eu"}; !slices.Equal(got, want) {
		t.Errorf("there is %q to connect, want %q", got, want)
	}
	for name, made := range map[string]bool{"desk": false, "desk_eu": true} {
		got, err := connection.Of(c, name)
		if err != nil {
			t.Fatal(err)
		}
		if got.Name != name || got.Installed != "desk" || got.Made != made || got.Module.Title != "Acme Desk" {
			t.Errorf("%s is %+v", name, got)
		}
	}
	for _, name := range []string{"newer", "gone", "linear", "slack", ""} {
		if _, err := connection.Of(c, name); !errors.Is(err, connection.ErrNone) {
			t.Errorf("%q answered %v, want that there is none", name, err)
		}
	}
	if _, err := connection.Of(nil, "desk"); !errors.Is(err, connection.ErrNone) {
		t.Errorf("no company at all answered %v", err)
	}
}

// A SECOND ACCOUNT AT AN APP IS A CONNECTION OF ITS OWN: before it is made it has
// the module's empty form, whose answers and secrets go under the name chosen,
// and nothing of the connection there is.
func TestAModuleIsConnectedAgainUnderAnotherName(t *testing.T) {
	t.Parallel()
	c := company(t, moduletest.Desk, `integrations:
  desk: {settings: {url: "https://desk.example.com", key: "${MODULE_DESK__KEY}"}}
`)
	got, err := connection.New(c, "desk_eu", "desk")
	if err != nil {
		t.Fatal(err)
	}
	form := asked(t, got, variables{"MODULE_DESK__KEY": "sk-1"}.read)
	if r := form[connection.ModuleField]; r.Default != "desk" || r.Present || r.ConfigPath != "integrations.desk_eu.module" {
		t.Errorf("which module it is, is asked as %+v", r)
	}
	if r := form["key"]; r.Present || r.SecretName != "CONNECTION_DESK_EU__DESK__KEY" || r.ConfigPath != "integrations.desk_eu.settings.key" {
		t.Errorf("the key is asked as %+v", r)
	}
	if got.Installed != "desk" || got.Package != c.Modules["desk"] || got.Package.Digest == "" {
		t.Errorf("it is of %s, at %+v", got.Installed, got.Package)
	}
	if got.Made || got.Inbound("") != "/webhooks/desk_eu" {
		t.Errorf("it is made=%v, with its events at %q", got.Made, got.Inbound(""))
	}

	if _, err := connection.New(c, "desk", "desk"); err == nil {
		t.Error("the name of a connection there is was given twice")
	}
	if _, err := connection.New(company(t, "", ""), "desk_eu", "desk"); !errors.Is(err, config.ErrModuleUnavailable) {
		t.Errorf("a module this node has not read answered %v", err)
	}
}

// AN AGENT USES A CONNECTION ONCE IT IS TURNED ON THERE, and a person never does.
func TestWhoUsesAConnection(t *testing.T) {
	t.Parallel()
	c := connected(t, moduletest.Desk, `integrations: {desk: {}}
roles:
  - {name: Ada, integrations: {desk: {enabled: true}}}
  - {name: Bob, integrations: {desk: {enabled: false}}}
  - {name: Cleo, integrations: {desk: {}}}
  - {name: Dan}
  - {name: Eve, kind: human, integrations: {desk: {enabled: true}}}
`)
	for handle, want := range map[string]bool{"ada": true, "bob": false, "cleo": false, "dan": false, "eve": false, "nobody": false} {
		if got := c.On(handle); got != want {
			t.Errorf("@%s is on: %v, want %v", handle, got, want)
		}
	}
}

// A MODULE THIS NODE HAS NOT READ is not one the company hasn't got: whoever
// asks comes back, and does not take the connection for removed.
func TestAModuleNobodyReadYetIsNotGone(t *testing.T) {
	t.Parallel()
	c := company(t, "", "integrations:\n  desk: {}\n")
	_, err := connection.Of(c, "desk")
	if !errors.Is(err, config.ErrModuleUnavailable) || errors.Is(err, connection.ErrNone) {
		t.Errorf("it answered %v", err)
	}
	if got := connection.Names(c); !slices.Equal(got, []string{"desk"}) {
		t.Errorf("there is %q to connect", got)
	}
}

// WHAT IS STORED IS WHAT A REQUEST IS MADE WITH: a variable by its value, a
// kept value and an agent's secret by the name each is sealed under, and
// nothing for what names a variable nobody set, or is of an agent who left.
func TestAStoredValueIsReadByItsPlace(t *testing.T) {
	t.Parallel()
	c := connected(t, moduletest.Desk, `integrations:
  desk:
    settings: {url: "${DESK_URL}/v2", key: "${DESK_KEY}", tags: ["${TAG}", b], country: "${UNSET}", quiet: true}
roles:
  - {name: Ada, integrations: {desk: {enabled: true}}}
  - {name: Bea, kind: human}
`)
	stored := c.Stored(variables{
		"DESK_URL": "https://desk.example.com", "DESK_KEY": " key-1 ", "TAG": "a",
		"MODULE_DESK__SIGNING_SECRET": "signs", "MODULE_DESK__TOKEN__ADA": "adas", "MODULE_DESK__TOKEN": "nobodys",
		"MODULE_DESK__TEAM": "", "MODULE_DESK__TOKEN__BEA": "beas", "MODULE_DESK__TOKEN__CLEO": "cleos",
	}.read)
	for _, tc := range []struct {
		agent, place string
		want         any
	}{
		{"", "company.url", "https://desk.example.com/v2"},
		{"", "company.key", "key-1"},
		{"", "company.country", nil},
		{"", "company.owner", nil},
		{"", "company.quiet", true},
		{"", "company.signing_secret", "signs"},
		{"", "company.team", nil},
		{"ada", "company.key", "key-1"},
		{"ada", "company.signing_secret", "signs"},
		{"ada", "agent.token", "adas"},
		{"ada", "agent.handle", "ada"},
		{"ada", "agent.name", "Ada"},
		{"", "agent.token", nil},
		{"bea", "agent.token", nil},
		{"bea", "agent.handle", nil},
		{"cleo", "agent.token", nil},
		{"cleo", "agent.handle", nil},
	} {
		got, ok, err := stored(t.Context(), tc.agent, tc.place)
		if err != nil {
			t.Fatal(err)
		}
		if ok != (tc.want != nil) || ok && got != tc.want {
			t.Errorf("%s of %q is %v (%v), want %v", tc.place, tc.agent, got, ok, tc.want)
		}
	}
	if got, ok, _ := stored(t.Context(), "", "company.tags"); !ok || !slices.Equal(got.([]any), []any{"a", "b"}) {
		t.Errorf("the tags are %v (%v)", got, ok)
	}
	c = connected(t, moduletest.Desk, "integrations: {desk: {settings: {tags: [\"${UNSET}\", b]}}}\n")
	if got, ok, _ := c.Stored(variables{}.read)(t.Context(), "", "company.tags"); ok {
		t.Errorf("with one of them unset, the tags are %v", got)
	}
}

// A PLACE READ AS ONE TEXT holds what a request would have there.
func TestAPlaceAsOneText(t *testing.T) {
	t.Parallel()
	c := connected(t, moduletest.Desk, "integrations: {desk: {settings: {country: de, tags: [a], quiet: true}}}\n")
	for place, want := range map[string]string{
		"company.country": "de", "company.quiet": "true", "company.plan": "team", "company.plan.page": "api",
		"company.owner": "", "company.audit_key": "", "company.tags": "",
	} {
		if got, ok, err := c.Text(variables{}.read, "", place); err != nil || got != want || ok != (want != "") {
			t.Errorf("%s is %q (%v, %v), want %q", place, got, ok, err, want)
		}
	}
}

// A CONNECTION'S EVENTS COME TO ONE KIND OF ADDRESS, and only the company's has steps on
// the company's form. Whoever gave it to the vendor keeps it current there.
func TestWhereAConnectionsEventsArrive(t *testing.T) {
	t.Parallel()
	perAgent := strings.NewReplacer("  steps:\n    - Under **Webhooks**, add the address with the signing secret.\n", "  address: agent\n",
		"{company.signing_secret}", "{agent.token}", "    signing_secret: {secret: true, make: token}\n", "").Replace(moduletest.Desk)
	none := moduletest.Desk[:strings.Index(moduletest.Desk, "webhook:")] + moduletest.Desk[strings.Index(moduletest.Desk, "tools:"):]
	none = strings.NewReplacer("    signing_secret: {secret: true, make: token}\n", "",
		"    triage: {kind: agent, label: Who gets a ticket nobody owns, optional: true}\n", "").Replace(none)
	for name, tc := range map[string]struct {
		definition     string
		company, agent string
		steps          int
		keeps          integration.Ingress
	}{
		"the company's":  {moduletest.Desk, "/webhooks/desk", "", 1, integration.IngressOperator},
		"each agent's":   {perAgent, "", "/webhooks/desk/ada", 0, integration.IngressOperator},
		"by the program": {registers(t, false), "/webhooks/desk", "", 0, integration.IngressEngine},
		"none":           {none, "", "", 0, integration.IngressNone},
	} {
		c := connected(t, tc.definition, "")
		if got := c.Ingress(); got != tc.keeps {
			t.Errorf("%s: the address is kept by %q, want %q", name, got, tc.keeps)
		}
		if got := c.Inbound(""); got != tc.company {
			t.Errorf("%s: the company's address is %q, want %q", name, got, tc.company)
		}
		if got := c.Inbound("ada"); got != tc.agent {
			t.Errorf("%s: an agent's address is %q, want %q", name, got, tc.agent)
		}
		if got := c.Announce("", nil); len(got) != tc.steps {
			t.Errorf("%s: the company's form says %+v", name, got)
		}
	}
}
