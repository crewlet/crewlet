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
	got, err := connection.New(c, "desk_eu", config.Connection{Module: "desk"})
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

	if _, err := connection.New(c, "desk", config.Connection{Module: "desk"}); err == nil {
		t.Error("the name of a connection there is was given twice")
	}
	if _, err := connection.New(company(t, "", ""), "desk_eu", config.Connection{Module: "desk"}); !errors.Is(err, config.ErrModuleUnavailable) {
		t.Errorf("a module this node has not read answered %v", err)
	}
}

// AN AGENT THAT WORKS AS THE COMPANY IS OFFERED NO TOOL THAT NEEDS AN ACCOUNT OF ITS OWN: one that
// signs with what such an account has, or names it, would refuse every call. Nor is any agent
// offered a tool that takes a higher level.
//
// Mutations, each red: offer the first every tool of its level; offer every level each tool.
func TestWhichToolsAnAgentIsOffered(t *testing.T) {
	t.Parallel()
	definition := strings.NewReplacer("  keeps:\n", "  keeps:\n    account_id: {label: Account, by: program}\n",
		"    scope: {label: Projects, one: project, empty: every project}\n", "").Replace(moduletest.Shared("allowed")) + `
tools:
  jobs: {about: List the jobs., get: "https://api.robots.example.com/jobs", as: company}
  me: {about: Read who you are., get: "https://api.robots.example.com/me", as: agent}
  mine: {about: List your jobs., get: "https://api.robots.example.com/jobs/{agent.account_id}", as: company}
  members: {about: List the members., get: "https://api.robots.example.com/members", as: company, from: admin}
`
	for access, want := range map[string][]string{
		"level: build, identity: own":     {"jobs", "me", "mine"},
		"level: build, identity: company": {"jobs"},
		"level: admin, identity: company": {"jobs", "members"},
	} {
		c := connected(t, definition, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}
roles: [{name: Ada, integrations: {desk: {enabled: true, `+access+`}}}]
`)
		var got []string
		for i := range c.Module.Tools {
			if tool := &c.Module.Tools[i]; c.Offers("ada", tool) {
				got = append(got, tool.Name)
			}
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("with %s it is offered %q, want %q", access, got, want)
		}
	}
}

// NOBODY SIGNS IN AT A CONNECTION before an agent is on, where the company gave no key of its
// own: what only proves an event is none. Mutation: count that, and it says that it works.
func TestAConnectionNobodySignsInAtIsUnused(t *testing.T) {
	t.Parallel()
	provesToo := strings.NewReplacer("    signing_secret: {secret: true, make: token}\n", "",
		`secret: "{company.signing_secret}"`, `secret: "{company.key}"`).Replace(moduletest.Desk)
	const off, on = "\nroles: [{name: Ada}]\n", "\nroles: [{name: Ada, integrations: {desk: {enabled: true}}}]\n"
	for name, c := range map[string]struct {
		file, rest string
		want       bool
	}{
		"no key and nobody on": {moduletest.Desk, "integrations: {desk: {}}" + off, true},
		"an agent on":          {moduletest.Desk, "integrations: {desk: {}}" + on, false},
		"a key of its own":     {moduletest.Desk, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}` + off, false},
		"one that proves too":  {provesToo, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}` + off, false},
	} {
		if got := connected(t, c.file, c.rest).Unused(); got != c.want {
			t.Errorf("%s: unused %v, want %v", name, got, c.want)
		}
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

// EVENTS COME TO THE COMPANY'S ADDRESS, TO EACH AGENT'S, OR TO BOTH, and each has its steps
// on its own form, where a person gives it to the vendor. Only one that the program registers
// is kept current there by the engine: once the deployment's address moves, any other stays
// behind, whoever set it up.
func TestWhereAConnectionsEventsArrive(t *testing.T) {
	t.Parallel()
	perAgent := strings.NewReplacer("  steps:\n    - Under **Webhooks**, add the address with the signing secret.\n", "  address: agent\n",
		"{company.signing_secret}", "{agent.token}", "    signing_secret: {secret: true, make: token}\n", "").Replace(moduletest.Desk)
	none := moduletest.Desk[:strings.Index(moduletest.Desk, "webhook:")] + moduletest.Desk[strings.Index(moduletest.Desk, "tools:"):]
	none = strings.NewReplacer("    signing_secret: {secret: true, make: token}\n", "",
		"    triage: {kind: agent, label: Who gets a ticket nobody owns, optional: true}\n", "").Replace(none)
	const byProgram, atAgents = "  register: {by: program}\n", "    - Under **Webhooks**, add the address of {agent.name}.\n"
	one := func(old, new string) string { return strings.Replace(moduletest.Apps(), old, new, 1) }
	withAccount := strings.NewReplacer("  address: [agent, company]\n"+byProgram, "  address: agent\n", `{agent: "{agent.hook}", company: "{company.hook}"}`, `"{agent.hook}"`,
		"  keeps:\n    hook: {secret: true, make: token}\n", "").Replace(moduletest.Apps())
	for name, tc := range map[string]struct {
		definition     string
		company, agent string
		pasted         []string // whose of the two a person gives the vendor
		keeps          integration.Ingress
	}{
		"the company's":        {moduletest.Desk, "/webhooks/desk", "", []string{""}, integration.IngressOperator},
		"each agent's":         {perAgent, "", "/webhooks/desk/ada", []string{"ada"}, integration.IngressOperator},
		"with each account":    {withAccount, "", "/webhooks/desk/ada", nil, integration.IngressOperator},
		"by the program":       {registers(t, false), "/webhooks/desk", "", nil, integration.IngressEngine},
		"none":                 {none, "", "", nil, integration.IngressNone},
		"both, by the program": {moduletest.Apps(), "/webhooks/desk", "/webhooks/desk/ada", nil, integration.IngressEngine},
		"both, the agents' by a person": {one(byProgram, byProgram+"  steps:\n    agent:\n  "+atAgents), "/webhooks/desk", "/webhooks/desk/ada",
			[]string{"ada"}, integration.IngressOperator},
		"both, the company's by a person": {one(byProgram, byProgram+"  steps:\n    company: [Add the address.]\n"), "/webhooks/desk", "/webhooks/desk/ada",
			[]string{""}, integration.IngressOperator},
		"both, the company's by a person and the agents' with the account": {one(byProgram, "  steps:\n    company: [Add the address.]\n"),
			"/webhooks/desk", "/webhooks/desk/ada", []string{""}, integration.IngressOperator},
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
		for _, whose := range []string{"", "ada"} {
			want := ""
			if slices.Contains(tc.pasted, whose) {
				want = c.Inbound(whose)
			}
			if got := c.Pasted(whose); got != want {
				t.Errorf("%s: the form of %q asks a person to paste %q, want %q", name, whose, got, want)
			}
			// A person who has an address to paste may have no step for it, and never the reverse.
			if got := c.Announce(whose, nil); len(got) > 0 && want == "" {
				t.Errorf("%s: the form of %q says %+v", name, whose, got)
			}
		}
	}
}

// WHAT THE PROGRAM TELLS THE VENDOR IS NOT A PERSON'S TO PASTE, so no form shows it, and it
// goes with the connection all the same. One that a person does paste is on their form.
func TestASecretNobodyPastesIsNotShown(t *testing.T) {
	t.Parallel()
	c := connected(t, moduletest.Apps(), "")
	of := func(kept []connection.Kept) (names []string) {
		for _, k := range kept {
			names = append(names, k.SecretName)
		}
		return names
	}
	if got := of(c.Kept("", nil)); len(got) > 0 {
		t.Errorf("the company's form shows %q", got)
	}
	if got := of(c.Kept("ada", nil)); !slices.Equal(got, []string{"MODULE_DESK__TOKEN__ADA"}) {
		t.Errorf("the agent's shows %q", got)
	}
	if got := append(c.Sealed(""), c.Sealed("ada")...); !slices.Equal(got, []string{"MODULE_DESK__HOOK", "MODULE_DESK__TOKEN__ADA", "MODULE_DESK__HOOK__ADA"}) {
		t.Errorf("%q go with the connection", got)
	}
	if got := of(connected(t, moduletest.Desk, "").Kept("", nil)); !slices.Contains(got, "MODULE_DESK__SIGNING_SECRET") {
		t.Errorf("a person pastes the signing secret, and their form shows %q", got)
	}
}

// WHOSE DELIVERIES A NODE CAN PROVE is by the secret it holds for each address, in the form
// the proof needs.
func TestWhoseDeliveriesCanBeProven(t *testing.T) {
	t.Parallel()
	const company, adas, bobs = "MODULE_DESK__HOOK", "MODULE_DESK__HOOK__ADA", "MODULE_DESK__HOOK__BOB"
	c := connected(t, moduletest.Apps(), "roles: [{name: Bob}, {name: Ada}, {name: Pat, kind: human}]\n")
	for name, tc := range map[string]struct {
		held variables
		want []string
	}{
		"nothing":        {},
		"the company's":  {variables{company: "s-0"}, []string{""}},
		"one agent's":    {variables{adas: "s-1"}, []string{"ada"}},
		"everybody's":    {variables{company: "s-0", bobs: "s-2", adas: "s-1"}, []string{"", "ada", "bob"}},
		"an empty one's": {variables{company: "", adas: "s-1"}, []string{"ada"}},
	} {
		if got := c.Proven(tc.held.read); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q can be proven, want %q", name, got, tc.want)
		}
	}
	byToken := strings.Replace(moduletest.Apps(), "    kind: hmac\n    header: X-Robots-Signature\n    hash: sha256\n    value: \"sha256={hex}\"\n    signs: \"{body}\"\n",
		"    kind: token\n    header: X-Robots-Token\n", 1)
	guessed := variables{company: "s-0", adas: "a-token-that-is-long-enough-not-to-be-guessed-1"}
	if got := connected(t, byToken, "roles: [{name: Ada}]\n").Proven(guessed.read); !slices.Equal(got, []string{"ada"}) {
		t.Errorf("with a token that anybody could guess for the company's, %q can be proven", got)
	}
	if got := connected(t, moduletest.Robots, "").Proven(variables{}.read); got != nil {
		t.Errorf("a module without a webhook can prove %q", got)
	}
}
