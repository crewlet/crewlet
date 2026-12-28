package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
)

// The org projection is read by everybody a node resolves — it is the
// company's overview, a principal holding no permission at all included — an
// audience far wider than the configuration's, which is an admin's, so what it
// carries is a security decision made one field at a time. These tests are
// what keep it one.

// exposure is the decision recorded for one authored field.
type exposure int

const (
	// exposurePublic: founder prose and structure, carried by /org to
	// every reader.
	exposurePublic exposure = iota + 1
	// exposureGuarded: read only through the admin's configuration
	// answers.
	exposureGuarded
	// exposureResolved: read, with others, into the RESOLVED seat field
	// named by `into`, which carries the labels the value decides (a
	// provider key, a server name) and never the value's own contents —
	// and which only an admin's audience is handed, because the labels are
	// read off a seat's runtime settings, which `GET /config` serves to
	// nobody else.
	exposureResolved
)

// classified is one field's decision and the reason for it. The reason is
// there for the next reader: a table of bare verdicts invites flipping one
// without knowing what it was protecting.
type classified struct {
	exposure exposure
	why      string
	// into is the api.OrgSeat wire field a resolved value reaches.
	into string
}

// companyFields classifies every field of config.Company.
var companyFields = map[string]classified{
	"Name":         {exposure: exposurePublic, why: "the company's identity"},
	"Mission":      {exposure: exposurePublic, why: "founder prose"},
	"Vision":       {exposure: exposurePublic, why: "founder prose"},
	"Policies":     {exposure: exposurePublic, why: "founder prose"},
	"Timezone":     {exposure: exposurePublic, why: "every date a reader is shown is cut on it (ADR-0018)"},
	"TokenBudget":  {exposure: exposurePublic, why: "a statement of what the company may spend, beside the /budgets meter spending against it"},
	"Integrations": {exposure: exposureGuarded, why: "vendor identities, bot tokens and signing secrets"},
	"DelegatedDecisions": {exposure: exposureGuarded,
		why: "which agent decides what in a person's place, and who is told: read through GET /delegated-decisions by the people it names"},
	"Tracker":   {exposure: exposureGuarded, why: "which tracker the company names: a map of what is wired to what. Only the RESOLVED backend's name reaches a reader, as `services`"},
	"Knowledge": {exposure: exposureGuarded, why: "container keys, read scopes and search settings. Only the RESOLVED backend's name reaches a reader, as `services`"},
	"Chat": {exposure: exposureGuarded,
		why: "Chatlet's room policy (the message horizon, a new room's visibility, the working indicator), read through the config query like the tracker's and the knowledge base's. Only the RESOLVED backend's name reaches a reader, as `services`"},
	"Code":           {exposure: exposureGuarded, why: "the company's repositories, their owners and rules, and what a push may hold: an operational setting. Only whether the engine hosts its code reaches a reader, as `services`"},
	"Artifacts":      {exposure: exposureGuarded, why: "the company's artifact policy: what agents may manage and who sees who opened one"},
	"Diagnostics":    {exposure: exposureGuarded, why: "whether the engine reports its own defects: an operational setting and an administrator's, read through the config query and `issue_reports`"},
	"SignIn":         {exposure: exposureGuarded, why: "the company's sign-in policy: the company's own machinery, read by an administrator through sign_in_policy (ADR-0033)"},
	"Inbox":          {exposure: exposureGuarded, why: "how long a person's inbox keeps a notice: an operational setting, read through the config question as Worklet's settings read it"},
	"AccessHistory":  {exposure: exposureGuarded, why: "how long the record of what seats were told about their access and of their SSH use is kept: an operational setting, read through the config query"},
	"Atlas":          {exposure: exposureGuarded, why: "how long the atlas keeps its history: an operational setting, read through the config query"},
	"Modules":        {exposure: exposureGuarded, why: "which modules the company installed, from where: an administrator's setting, read through the config query"},
	"PublicHosts":    {exposure: exposureGuarded, why: "the hosts a check may fetch: an administrator's setting, read through the config query"},
	"SkillVariables": {exposure: exposureGuarded, why: "facts substituted into tool-skill text, routinely hostnames and account names"},
	"Providers": {exposure: exposureResolved, into: "llm",
		why: "only the KEYS reach an admin, as each seat's resolved chain; every entry's model, endpoint and credentials stay guarded"},
	"TurnEngine": {exposure: exposureGuarded, why: "an operational setting"},
	"Scheduling": {exposure: exposureGuarded, why: "an operational setting"},
	"MCPServers": {exposure: exposureResolved, into: "tool_sources",
		why: "only a granted server's NAME reaches an admin, the label its tools carry in every prompt; its command, URL, env and headers stay guarded"},
	"MCPRegistry":                       {exposure: exposureGuarded, why: "the registry the add flow searches, read by the catalogue route on the configuration's verb"},
	"NotificationRateLimit":             {exposure: exposureGuarded, why: "an operational setting"},
	"NotificationCoalesceWindowSeconds": {exposure: exposureGuarded, why: "an operational setting"},
	"NotificationCoalesceMaxBatch":      {exposure: exposureGuarded, why: "an operational setting"},
	"Assistant":                         {exposure: exposureGuarded, why: "the Dashboard Assistant's model chain and limits, an operational setting"},
	"Advisor":                           {exposure: exposureGuarded, why: "the Advisor's model, an operational setting"},
	"Email":                             {exposure: exposureGuarded, why: "how the agents' mail server is set up and what must never leave by email: an administrator's setting, read through the config query. Only the domain of the agents' addresses reaches a reader, as `services`, and only while email is on"},
	"Roles":                             {exposure: exposurePublic, why: "the tree itself"},
	"Units":                             {exposure: exposurePublic, why: "the tree itself"},
}

// projectionOnly is every OrgProjection field no authored company field
// accounts for, and why it may exist anyway.
var projectionOnly = map[string]string{
	"derived": "the hierarchy the fields above resolve to, with no document paths",
	"services": "the tracker, knowledge, chat and git host backends RESOLVED from the guarded " +
		"`tracker:`, `knowledge:`, `chat:` and `code:` blocks and their vendor blocks, each as a " +
		"closed set, and the domain of the agents' addresses: which of the dashboard's own surfaces " +
		"exist, and nothing those blocks were guarded for",
}

// A tracker project and a knowledge space are the decision here that is not
// about credentials: `project` and `space` hold neither a secret nor a ${VAR},
// and both are guarded anyway. A project key or a space key names a
// THIRD-PARTY CONTAINER, so handing one to every reader says where this
// company files its work and writes its pages, and what to go looking at. It
// is the reasoning internal/api/setupapi's package doc records for guarding
// even its reads: what a company has wired up, and to what, is a map of what
// to attack. They are read with the rest of the integration picture instead,
// through the admin's answers, `config` and `integrations`.

// roleFields classifies every field of config.Role.
var roleFields = map[string]classified{
	"Name":                 {exposurePublic, "the seat's identity in the chart", ""},
	"Title":                {exposurePublic, "what the seat does, drawn beside its name", ""},
	"Kind":                 {exposurePublic, "agent or human, which the chart draws differently", ""},
	"Contact":              {exposureGuarded, "a person's account ids on external services", ""},
	"Availability":         {exposurePublic, "free text written to be read by colleagues", ""},
	"Avatar":               {exposureResolved, "the character and colour an agent seat is drawn as, its defaults filled in", "avatar"},
	"Handle":               {exposurePublic, "the declared slug every other surface addresses the seat by", ""},
	"Email":                {exposureGuarded, "a personal identifier, and it may hold a ${VAR} name", ""},
	"Unit":                 {exposureGuarded, "a placement reference; where a seat sits is derived, not authored prose", ""},
	"Goal":                 {exposurePublic, "founder prose", ""},
	"Backstory":            {exposurePublic, "founder prose", ""},
	"Responsibilities":     {exposurePublic, "founder prose", ""},
	"Manages":              {exposurePublic, "the reporting structure the chart draws", ""},
	"BehavioralGuidelines": {exposurePublic, "founder prose", ""},
	"TokenBudget":          {exposurePublic, "the seat's own ceilings, beside the /budgets meter spending against them", ""},
	"EmailBudget":          {exposureGuarded, "how many emails the seat may receive and send: an administrator's setting, as the company's `email:` block is", ""},
	"LLM":                  {exposureResolved, "provider keys, labels for the company's model entries, resolved per phase as a turn resolves them", "llm"},
	"LLMReview":            {exposureResolved, "provider keys, resolved into the reviewer's chain", "llm"},
	"LLMIntake":            {exposureResolved, "provider keys, resolved into the busy seat's intake chain", "llm"},
	"MCPEnv":               {exposureGuarded, "tool credentials and their ${VAR} names; which servers they grant is resolved from mcp_servers", ""},
	"MCPLimits":            {exposureGuarded, "the limits a lead holds the seat's MCP servers to; which servers it holds is resolved into tool_sources, and a lead reads a seat's own through the config query", ""},
	"Sandbox":              {exposureGuarded, "the executor box's setup commands, env and tool servers, the usual home of a registry credential", ""},
	"Placement":            {exposureGuarded, "node ids and labels describing the deployment", ""},
	"Code":                 {exposureGuarded, "how much of a repository this seat may do: which seats can write is a map of what to attack, and it was guarded under integrations.github before it left that block", ""},
	"HealthTools":          {exposureGuarded, "which seats read the administrator's view of the deployment, an authority the role carries and as much a map of what to attack as its code access", ""},
	"Integrations":         {exposureGuarded, "vendor identities, bot tokens and signing secrets", ""},
	"Project":              {exposureGuarded, "a tracker project key: the container this seat files work in", ""},
	"Space":                {exposureGuarded, "a knowledge container key: where this seat writes pages", ""},
	"Schedules":            {exposureGuarded, "configured work, not structure; /schedules is the surface that describes it", ""},
}

// unitFields classifies every field of config.Unit.
var unitFields = map[string]classified{
	"Name":      {exposurePublic, "the unit's identity in the chart", ""},
	"ID":        {exposurePublic, "the unit's KEY: a `manages:` entry and a seat's `unit:` resolve it, so a client reading this projection needs it to resolve a reference the projection itself carries. The chart still draws Name", ""},
	"Type":      {exposurePublic, "an informational label", ""},
	"Purpose":   {exposurePublic, "founder prose", ""},
	"Lead":      {exposurePublic, "the structure the chart draws", ""},
	"Goals":     {exposurePublic, "founder prose", ""},
	"Channel":   {exposurePublic, "where the unit talks, which a colleague needs to know", ""},
	"Knowledge": {exposurePublic, "free-text references, not a read scope", ""},
	"MCPEnv":    {exposureGuarded, "tool credentials inherited by members", ""},
	"MCPLimits": {exposureGuarded, "the limits a lead holds its agent seats' MCP servers to, read through the config query", ""},
	"Project":   {exposureGuarded, "a tracker project key: the container this unit's work is filed in", ""},
	"Space":     {exposureGuarded, "a knowledge container key: where this unit's pages are written", ""},
	"Roles":     {exposurePublic, "the tree itself", ""},
	"Children":  {exposurePublic, "the tree itself", ""},
	"Schedules": {exposureGuarded, "configured work, not structure; /schedules is the surface that describes it", ""},
}

// EVERY AUTHORED FIELD HAS A DECISION, and the public and resolved ones are
// exactly what the projection carries.
//
// A field added to config.Company, config.Role or config.Unit fails the first
// half until somebody decides whether every reader of /org may see it.
// Marking it public without adding it to the projection (or the reverse) fails
// the second half, so the table and the type cannot drift apart. A RESOLVED
// field must name the api.OrgSeat field it reaches, and every resolved seat
// field must be reached by something classified, so a resolved field is never
// a way to publish a value nobody decided on.
func TestEveryOrgFieldIsClassified(t *testing.T) {
	t.Parallel()
	seatWire := map[string]bool{}
	for field := range fieldsOf(reflect.TypeFor[api.OrgSeat]()) {
		seatWire[jsonName(field)] = true
	}
	// resolvedInto is every seat field a resolved value reaches, from any
	// table: a seat's chain is resolved from its own llm fields AND the
	// company's provider keys.
	resolvedInto := map[string]string{}
	for _, table := range []map[string]classified{companyFields, roleFields, unitFields} {
		for name, decision := range table {
			switch {
			case decision.exposure == exposureResolved && !seatWire[decision.into]:
				t.Errorf("%s is resolved into %q, which api.OrgSeat does not carry", name, decision.into)
			case decision.exposure != exposureResolved && decision.into != "":
				t.Errorf("%s names a field it is resolved into but is not classified resolved", name)
			case decision.exposure == exposureResolved:
				resolvedInto[decision.into] = "resolved from " + name
			}
		}
	}
	for _, tc := range []struct {
		authored   reflect.Type
		table      map[string]classified
		projection reflect.Type
		// extra is the projected fields no public authored field accounts
		// for, each with the reason it may exist.
		extra map[string]string
	}{
		{reflect.TypeFor[config.Company](), companyFields, reflect.TypeFor[api.OrgProjection](), projectionOnly},
		{reflect.TypeFor[config.Role](), roleFields, reflect.TypeFor[api.OrgSeat](), resolvedInto},
		{reflect.TypeFor[config.Unit](), unitFields, reflect.TypeFor[api.OrgUnit](), nil},
	} {
		t.Run(tc.authored.Name(), func(t *testing.T) {
			t.Parallel()
			var publicNames []string
			seen := map[string]bool{}
			for field := range fieldsOf(tc.authored) {
				seen[field.Name] = true
				decision, ok := tc.table[field.Name]
				if !ok {
					t.Errorf("config.%s.%s is not classified. Decide whether every "+
						"reader of /org may see it: add it to this test's table as "+
						"public (and to api.%s), resolved (naming the api.OrgSeat field it "+
						"reaches, which only an admin is handed) or guarded (and read it "+
						"through the config query)",
						tc.authored.Name(), field.Name, tc.projection.Name())
					continue
				}
				if decision.why == "" {
					t.Errorf("config.%s.%s is classified with no reason", tc.authored.Name(), field.Name)
				}
				if decision.exposure == exposurePublic {
					publicNames = append(publicNames, jsonName(field))
				}
			}
			for name := range tc.table {
				if !seen[name] {
					t.Errorf("the table classifies config.%s.%s, which no longer exists; "+
						"remove the entry", tc.authored.Name(), name)
				}
			}
			for name := range tc.extra {
				publicNames = append(publicNames, name)
			}
			var projected []string
			for field := range fieldsOf(tc.projection) {
				projected = append(projected, jsonName(field))
			}
			slices.Sort(publicNames)
			slices.Sort(projected)
			if !slices.Equal(publicNames, projected) {
				t.Errorf("the public and resolved fields of config.%s are %v but api.%s carries %v; "+
					"the two must name the same wire fields",
					tc.authored.Name(), publicNames, tc.projection.Name(), projected)
			}
		})
	}
}

// The two credentials an org reader presents in these cases: an admin's, and
// one holding no permission at all — the widest audience the projection
// reaches, since the overview is everybody's.
const (
	orgOpsToken    = "org-ops-token-long-enough-to-pass"
	orgReaderToken = "org-reader-token-long-enough-to-pass"
)

// orgReaders is an app's org surface with both credentials authorised.
func orgReaders(t *testing.T, company *config.Company) *api.App {
	t.Helper()
	b := config.DefaultBootstrap()
	authorize(&b,
		config.APIToken{ID: "ops", Token: orgOpsToken},
		config.APIToken{ID: "reader", Token: orgReaderToken, Grants: []iam.Grant{}},
	)
	return newApp(t, api.Options{
		Bootstrap: &b,
		Sources:   queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, company)},
	})
}

// orgBody is GET /org as the holder of token reads it.
func orgBody(t *testing.T, a *api.App, token string) []byte {
	t.Helper()
	return orgAnswer(t, a, token, "")
}

// orgAnswer is GET /org under query, as the holder of token reads it.
func orgAnswer(t *testing.T, a *api.App, token, query string) []byte {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/org?"+query, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	res := rec.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /org = %d, want 200", res.StatusCode)
	}
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read /org: %v", err)
	}
	return raw
}

// NOTHING GUARDED REACHES ANY READER, and nothing resolved reaches a reader
// who is not an admin — whatever the company holds.
//
// Every guarded field of every seat and unit (and every company field outside
// its charter) is filled, keys included: once with a distinct literal, once
// with a whole ${VAR} reference. The projection is read the three ways a
// browser reaches it, each as a reader and as an admin; none may contain a fill
// value, a `${`, or a key outside the public shape. Public prose MUST appear
// to both (an empty answer cannot pass); resolved labels to the admin only.
//
// Mutation: hand every audience the whole projection, and the reader's
// surfaces carry the resolved labels.
func TestTheOrgProjectionCarriesNothingGuarded(t *testing.T) {
	t.Parallel()
	for _, mode := range []fillMode{fillLiteral, fillReference} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			f := &filler{mode: mode}
			a := orgReaders(t, f.company())
			if len(f.resolvedValues) == 0 {
				t.Fatal("the fixture resolves no label, so the audience split is unasserted")
			}

			for _, reader := range []struct {
				name     string
				token    string
				audience stream.Audience
				resolved bool
			}{
				{"the overview reader", orgReaderToken, overviewReader, false},
				{"the admin", orgOpsToken, adminReader, true},
			} {
				snapshot, err := json.Marshal(a.Stream().Snapshot(reader.audience)["org"])
				if err != nil {
					t.Fatalf("marshal the snapshot's org: %v", err)
				}
				push, err := json.Marshal(stream.ShapeFor(a.Stream().Org(), reader.audience))
				if err != nil {
					t.Fatalf("marshal the org push: %v", err)
				}
				for surface, body := range map[string][]byte{
					"GET /org": orgBody(t, a, reader.token), "snapshot": snapshot, "org push": push,
				} {
					surface = reader.name + " " + surface
					text := string(body)
					if strings.Contains(text, "${") {
						t.Errorf("%s carries a ${VAR} reference:\n%s", surface, text)
					}
					for _, secret := range f.guardedValues {
						if strings.Contains(text, secret) {
							t.Errorf("%s carries the guarded value %q:\n%s", surface, secret, text)
						}
					}
					for _, prose := range f.publicValues {
						if !strings.Contains(text, prose) {
							t.Errorf("%s is missing the public value %q, so a public field "+
								"was dropped:\n%s", surface, prose, text)
						}
					}
					for _, label := range f.resolvedValues {
						if got := strings.Contains(text, label); got != reader.resolved {
							t.Errorf("%s carries the resolved label %q = %v, want %v:\n%s",
								surface, label, got, reader.resolved, text)
						}
					}
					var decoded any
					if err := json.Unmarshal(body, &decoded); err != nil {
						t.Fatalf("%s is not JSON: %v", surface, err)
					}
					for key := range objectKeys(decoded) {
						if !publicKeys[key] {
							t.Errorf("%s carries the key %q, which is not in the public shape",
								surface, key)
						}
					}
				}
			}
		})
	}
}

// THE DIRECTORY IS WHO IS WHO, AND SAYS WHAT IT LEAVES OUT: each reader's
// `GET /org?directory=true` is their own chart with every seat and unit still in
// it and every field it drops named in `left_out`, and only those, so an absent
// field never reads as an empty one. The chart it is taken from stays whole.
//
// Mutations: empty a field without naming it, and it is a gap nobody named;
// narrow the seats in place, and the chart it was taken from lost them.
func TestTheDirectoryNamesEveryFieldItLeavesOut(t *testing.T) {
	t.Parallel()
	a := orgReaders(t, (&filler{mode: fillLiteral}).company())
	for reader, token := range map[string]string{"the overview reader": orgReaderToken, "the admin": orgOpsToken} {
		whole := orgBody(t, a, token)
		var chart, directory map[string]any
		if err := json.Unmarshal(whole, &chart); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(orgAnswer(t, a, token, "directory=true"), &directory); err != nil {
			t.Fatal(err)
		}
		named := map[string]bool{}
		for _, field := range directory["left_out"].([]any) {
			named[field.(string)] = true
		}
		delete(directory, "left_out")
		dropped := map[string]bool{}
		var compare func(at string, whole, part any)
		compare = func(at string, whole, part any) {
			switch whole := whole.(type) {
			case map[string]any:
				part, _ := part.(map[string]any)
				for field, held := range whole {
					if kept, here := part[field]; here {
						compare(at+"."+field, held, kept)
					} else {
						dropped[field] = true
					}
				}
			case []any:
				part, _ := part.([]any)
				if len(part) != len(whole) {
					t.Fatalf("%s: %s holds %d entries of the chart's %d", reader, at, len(part), len(whole))
				}
				for i := range whole {
					compare(at, whole[i], part[i])
				}
			default:
				if whole != part {
					t.Errorf("%s: %s is %v, and the chart says %v", reader, at, part, whole)
				}
			}
		}
		compare("org", chart, directory)
		if !maps.Equal(dropped, named) || len(named) == 0 {
			t.Errorf("%s: the directory drops %v and names %v", reader, dropped, named)
		}
		for _, kept := range []string{"name", "handle", "title", "goal", "purpose", "lead", "manages"} {
			if dropped[kept] {
				t.Errorf("%s: the directory leaves out %s, which says who somebody is", reader, kept)
			}
		}
		var from, untouched api.OrgProjection
		if err := errors.Join(json.Unmarshal(whole, &from), json.Unmarshal(whole, &untouched)); err != nil {
			t.Fatal(err)
		}
		if from.Directory(); !reflect.DeepEqual(from, untouched) {
			t.Errorf("%s: taking the directory changed the chart it was taken from to %+v", reader, from)
		}
	}
}

// THE EXAMPLE COMPANY'S CHART REACHES THE ASSISTANT WHOLE: what its generic read
// asks `GET /org` for, answered by the shipped company and shaped as a model is
// handed it, names every seat and is not cut. The whole chart was cut half way
// through this company's eight seats, so the assistant never read of the rest.
//
// Mutation: drop the chart's own query from the generic read, and it is cut.
func TestTheAssistantReadsTheExampleCompanyWhole(t *testing.T) {
	t.Parallel()
	document, err := os.ReadFile("../../examples/nimbus.company.yaml")
	if err != nil {
		t.Fatal(err)
	}
	company, err := config.ParseCompany(document)
	if err != nil {
		t.Fatal(err)
	}
	chart, err := company.Organization()
	if err != nil {
		t.Fatal(err)
	}
	read := assistanttest.ReadAPI(t, "GET /org")
	args := map[string]any{"route": "GET /org"}
	req, err := read.Request(args)
	if err != nil {
		t.Fatal(err)
	}
	body := orgAnswer(t, orgReaders(t, company), orgOpsToken, req.Query.Encode())
	b := provenance.NewBoundary()
	got, err := catalog.Shape(read, args, exec.Response{Status: http.StatusOK, Body: body}, b,
		time.Date(2031, 5, 6, 7, 8, 0, 0, time.UTC), cards.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > exec.MaxResponseBytes || strings.Contains(got.Model, "[cut here") {
		t.Errorf("the chart read is %d bytes and reaches the model cut", len(body))
	}
	for seat := range chart.AllRoles() {
		if !strings.Contains(got.Model, seat.Handle()) {
			t.Errorf("the model reads nothing of %s", seat.Handle())
		}
	}
	t.Logf("the directory of the example company is %d bytes", len(body))
}

// publicKeys is every JSON key the public shape may contain.
var publicKeys = func() map[string]bool {
	out := map[string]bool{}
	for _, typ := range []reflect.Type{
		reflect.TypeFor[api.OrgProjection](),
		reflect.TypeFor[api.OrgSeat](),
		reflect.TypeFor[api.OrgUnit](),
		reflect.TypeFor[api.OrgTokenBudget](),
		reflect.TypeFor[api.OrgAvatar](),
		reflect.TypeFor[api.OrgServices](),
		// The derived hierarchy is the values above, resolved: handles,
		// names, unit names and the effective lead and channel. Its own
		// keys belong to the public shape for that reason.
		reflect.TypeFor[config.Derived](),
		reflect.TypeFor[config.DerivedSeat](),
		reflect.TypeFor[config.DerivedUnit](),
	} {
		for field := range fieldsOf(typ) {
			out[jsonName(field)] = true
		}
	}
	// A seat's resolved chain is keyed by phase.
	for _, ph := range phase.All {
		out[ph.String()] = true
	}
	return out
}()

// fieldsOf yields a struct type's exported fields.
func fieldsOf(typ reflect.Type) func(func(reflect.StructField) bool) {
	return func(yield func(reflect.StructField) bool) {
		for i := range typ.NumField() {
			if field := typ.Field(i); field.IsExported() && !yield(field) {
				return
			}
		}
	}
}

func jsonName(field reflect.StructField) string {
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	if name == "" {
		return field.Name
	}
	return name
}

// objectKeys yields every object key anywhere in a decoded JSON value.
func objectKeys(v any) func(func(string) bool) {
	return func(yield func(string) bool) {
		var walk func(any) bool
		walk = func(v any) bool {
			switch v := v.(type) {
			case map[string]any:
				for key, child := range v {
					if !yield(key) || !walk(child) {
						return false
					}
				}
			case []any:
				for _, child := range v {
					if !walk(child) {
						return false
					}
				}
			}
			return true
		}
		walk(v)
	}
}

type fillMode string

const (
	fillLiteral   fillMode = "literal"
	fillReference fillMode = "reference"
)

// filler builds a company whose every value is recognisable.
type filler struct {
	mode fillMode
	n    int

	guardedValues []string
	publicValues  []string
	// resolvedValues are the labels a seat's resolved fields carry — each
	// provider key a seat names and the shared server's name — which reach
	// an admin and nobody else.
	resolvedValues []string
	// providerKeys is every provider key a seat was given.
	providerKeys []string
}

// fillDepth bounds the walk into guarded values. The authored types are not
// recursive below a seat, so the bound is never reached by them; it exists so a
// future recursive type makes this test incomplete rather than hang.
const fillDepth = 12

func (f *filler) next() int { f.n++; return f.n }

func (f *filler) secret() string {
	var value string
	if f.mode == fillReference {
		value = fmt.Sprintf("${GUARDED_REFERENCE_%04d}", f.next())
	} else {
		value = fmt.Sprintf("guardedliteral%04d", f.next())
	}
	f.guardedValues = append(f.guardedValues, value)
	return value
}

func (f *filler) prose() string {
	value := fmt.Sprintf("publicprose%04d", f.next())
	f.publicValues = append(f.publicValues, value)
	return value
}

func (f *filler) label() string {
	value := fmt.Sprintf("resolvedlabel%04d", f.next())
	f.resolvedValues = append(f.resolvedValues, value)
	return value
}

// company fills every field by its classification.
func (f *filler) company() *config.Company {
	c := &config.Company{}
	v := reflect.ValueOf(c).Elem()
	for field := range fieldsOf(v.Type()) {
		target := v.FieldByIndex(field.Index)
		switch {
		case field.Name == "Timezone":
			// PUBLIC, and filled with a zone that LOADS rather than with
			// prose: the projection carries the clock the engine resolved,
			// so a value that does not load would surface as UTC and this
			// could not tell a dropped field from a defaulted one.
			target.SetString("Pacific/Chatham")
			f.publicValues = append(f.publicValues, "Pacific/Chatham")
		case field.Name == "Roles" || field.Name == "Units":
			// Filled below, through the classification tables.
		case field.Name == "Tracker" || field.Name == "Knowledge" || field.Name == "Chat":
			// GUARDED, then given a backend from the CLOSED SET below:
			// filled with prose, the resolved backend would be a value no
			// company can hold, and `services` carrying it would read as a
			// guarded value leaking when it is the one name that may.
			f.guarded(target, 0)
		case companyFields[field.Name].exposure == exposurePublic:
			f.public(target)
		default:
			// A resolved field is filled like a guarded one, whole, and
			// then given the labels it resolves from below: whatever the
			// label does not carry must still never appear.
			f.guarded(target, 0)
		}
	}
	// One SHARED server granted to every agent seat (no access), so its
	// name must reach every agent seat's tool_sources while its command,
	// URL, env and headers — filled with secrets above — reach nothing.
	c.MCPServers[0].Name = f.label()
	c.MCPServers[0].Shared = org.On()
	c.MCPServers[0].Access = nil
	c.Tracker.Backend = config.TrackerJira
	c.Knowledge.Backend = config.KnowledgeConfluence
	c.Chat.Backend = config.ChatVendor
	// THE CODE BLOCK IS GUARDED and filled above, its backend named with the
	// rest of it, so its one resolved fact must reach the answer while every
	// repository, owner, rule and limit filled beside it reaches nothing.
	c.Code.Backend = config.CodeGitlet
	f.publicValues = append(f.publicValues,
		`"tracker":"jira"`, `"knowledge":"confluence"`, `"chat":"vendor"`, `"code":"gitlet"`)
	c.Roles = f.seats()
	c.Units = []config.Unit{f.unit(2)}
	// Every provider key a seat names is configured, each entry filled with
	// secrets, so a key reaching the answer is the resolved chain and the
	// entry behind it reaching it is a leak.
	var entry config.LLMProvider
	f.guarded(reflect.ValueOf(&entry).Elem(), 0)
	c.Providers.LLM = map[string]config.LLMProvider{}
	for _, key := range f.providerKeys {
		c.Providers.LLM[key] = entry
	}
	return c
}

// agentOnlyRoleFields are refused on a HUMAN seat, and humanOnlyRoleFields on
// an agent one.
//
// TWO SEATS, NOT ONE, is what these force, and it is the fixture telling the
// truth rather than a concession: a company cannot have a seat carrying both
// sets, so a single filled seat could never have built an org at all. It did
// not have to while the projection was copied out of the document; it does
// now that the projection is DERIVED from the company the node runs.
var agentOnlyRoleFields = map[string]bool{
	"LLM": true, "LLMReview": true, "LLMIntake": true, "Sandbox": true,
	"TokenBudget": true, "Schedules": true,
	"MCPEnv": true, "MCPLimits": true, "BehavioralGuidelines": true,
	// How an AGENT seat is drawn; a human seat is drawn as the person it
	// is, and the company refuses an avatar on one.
	"Avatar": true,
	// Where a seat RUNS: a human seat runs nowhere, so the org model
	// refuses a placement on one.
	"Placement": true,
	// The per-seat vendor blocks and the two keys that ARE a vendor
	// identity — a person acts at a third-party app as themselves, so an
	// app or a project created for one would be a second identity for
	// somebody who already has one.
	"Integrations": true, "Project": true, "Space": true,
}

var humanOnlyRoleFields = map[string]bool{"Contact": true, "Availability": true}

// role fills one seat of the given kind, leaving out the fields the other
// kind owns.
func (f *filler) role(kind org.RoleKind) config.Role {
	var r config.Role
	v := reflect.ValueOf(&r).Elem()
	for field := range fieldsOf(v.Type()) {
		target := v.FieldByIndex(field.Index)
		switch {
		case field.Name == "Kind":
			// A CLOSED SET, not prose. `kind:` is public and it is an
			// enum, so the value that has to reach the projection is a
			// value the org model ACCEPTS — filled with prose, the org
			// refused to build and every seat vanished from /org with
			// nothing in the response to say why.
			target.SetString(string(kind))
		case kind == org.KindHuman && agentOnlyRoleFields[field.Name],
			kind == org.KindAgent && humanOnlyRoleFields[field.Name]:
			// Not this seat's to carry; the other kind's seat has it.
		case roleFields[field.Name].exposure == exposurePublic:
			f.public(target)
		case roleFields[field.Name].exposure == exposureResolved:
			f.resolved(target)
		default:
			f.guarded(target, 0)
		}
	}
	// AND THE GUARDED FIELDS THE ORG MODEL PARSES. A schedule's cron is a
	// five-field expression, its timezone an IANA name and its target a
	// closed set — none of them free text — so prose in any of them
	// refuses the whole company, and the projection is derived from the
	// company now. The schedule's own NAME and TASK stay guarded prose,
	// which is what this case is about; these three are the values it
	// stops asserting are hidden, because a valid cron has to be a valid
	// cron.
	for i := range r.Schedules {
		r.Schedules[i].Cron = "0 9 * * 1"
		r.Schedules[i].Timezone = "UTC"
		r.Schedules[i].Target = org.TargetEach
	}
	return r
}

// seats is one seat of each kind, so every public field of either reaches the
// projection and is asserted there.
func (f *filler) seats() []config.Role {
	f.publicValues = append(f.publicValues,
		string(org.KindAgent), string(org.KindHuman))
	return []config.Role{f.role(org.KindAgent), f.role(org.KindHuman)}
}

// resolved fills a seat field the projection resolves, by what it resolves.
func (f *filler) resolved(v reflect.Value) {
	if avatar, ok := v.Addr().Interface().(**config.RoleAvatar); ok {
		// Both parts written, so each must reach the seat's avatar as written:
		// a default standing in for a part the seat named is a dropped field.
		*avatar = &config.RoleAvatar{
			Character: config.AvatarCharacter(f.prose()),
			Color:     config.AvatarColor(f.prose()),
		}
		return
	}
	f.resolvedLLM(v)
}

// resolvedLLM fills a seat's model field with a provider key the company
// configures, which must then reach the seat's resolved chain.
//
// The mapping form gets its default only: a flat llm_<phase> field wins over
// the same phase inside the mapping, so a key written there would be one no
// chain resolves to and nothing could require it to appear.
func (f *filler) resolvedLLM(v reflect.Value) {
	key := f.label()
	f.providerKeys = append(f.providerKeys, key)
	switch field := v.Addr().Interface().(type) {
	case *config.ProviderKeys:
		*field = config.ProviderKeys{key}
	case *config.PhaseLLM:
		*field = config.PhaseLLM{Default: config.ProviderKeys{key}}
	default:
		panic(fmt.Sprintf("a resolved model field of type %s; teach the filler before classifying it", v.Type()))
	}
}

// unit fills one unit, with a seat of each kind and, above depth zero, a child
// unit.
func (f *filler) unit(depth int) config.Unit {
	var u config.Unit
	v := reflect.ValueOf(&u).Elem()
	for field := range fieldsOf(v.Type()) {
		target := v.FieldByIndex(field.Index)
		switch {
		case field.Name == "Roles" || field.Name == "Children":
			// Structure, filled below.
		case unitFields[field.Name].exposure == exposurePublic:
			f.public(target)
		default:
			f.guarded(target, 0)
		}
	}
	// THE PARSED FIELDS, on [filler.role]'s own reasoning: a unit carries
	// schedules too, and prose in a cron, a timezone or a target refuses
	// the whole company.
	for i := range u.Schedules {
		u.Schedules[i].Cron = "0 9 * * 1"
		u.Schedules[i].Timezone = "UTC"
		u.Schedules[i].Target = org.TargetEach
	}
	u.Roles = f.seats()
	if depth > 0 {
		u.Children = []config.Unit{f.unit(depth - 1)}
	}
	return u
}

// public fills a public field: a string, a list of strings, or a budget.
func (f *filler) public(v reflect.Value) {
	if budget, ok := v.Addr().Interface().(*config.TokenBudget); ok {
		// Distinct ceilings in every window, each of which must appear.
		ceiling := func() *int {
			n := 900000 + f.next()
			f.publicValues = append(f.publicValues, strconv.Itoa(n))
			return &n
		}
		*budget = config.TokenBudget{Day: ceiling(), Week: ceiling(), Month: ceiling()}
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(f.prose())
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		s.Index(0).SetString(f.prose())
		v.Set(s)
	default:
		panic(fmt.Sprintf("a public field of kind %s; teach the filler before classifying it", v.Kind()))
	}
}

// guarded fills every reachable value, keys included.
func (f *filler) guarded(v reflect.Value, depth int) {
	if depth > fillDepth || !v.CanSet() {
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(f.secret())
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(7)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(7)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		f.guarded(p.Elem(), depth+1)
		v.Set(p)
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				f.guarded(v.Field(i), depth+1)
			}
		}
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		f.guarded(s.Index(0), depth+1)
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		key := reflect.New(v.Type().Key()).Elem()
		f.guarded(key, depth+1)
		value := reflect.New(v.Type().Elem()).Elem()
		f.guarded(value, depth+1)
		m.SetMapIndex(key, value)
		v.Set(m)
	}
}

// adminReader is an administrator's audience — the one a seat's resolved
// fields reach.
var adminReader = stream.NewAudience(iam.Principal{Login: "erin.ng",
	Kind: iam.KindPerson, Seat: "founder", Stage: iam.StageActive,
	Grants: []iam.Grant{iam.GrantAdmin}}, nil)

// overviewReader is the audience of a person holding no permission at all:
// the widest the projection reaches, since the overview is everybody's.
var overviewReader = stream.NewAudience(iam.Principal{Login: "pat.kim",
	Kind: iam.KindPerson, Seat: "intern", Stage: iam.StageActive,
	Grants: []iam.Grant{}}, nil)

// projectionOf is the org surface as audience reads it, typed — shaped the
// one way every surface shapes it ([stream.ShapeFor]).
func projectionOf(t *testing.T, a *api.App, audience stream.Audience) api.OrgProjection {
	t.Helper()
	got := stream.ShapeFor(a.Stream().Org(), audience)
	projection, ok := got.(api.OrgProjection)
	if !ok {
		t.Fatalf("the org surface answers %T, want api.OrgProjection", got)
	}
	return projection
}

// THE PROJECTION SHARES NO MEMORY WITH THE APPLIED COMPANY.
//
// The company is shared by every reader of the epoch, and the projection is
// handed to the socket hub and to REST callers. A projection that aliased the
// company's slices would let any of those holders rewrite the applied org for
// everyone else, so every list is copied on the way out.
func TestTheOrgProjectionDoesNotAliasTheCompany(t *testing.T) {
	t.Parallel()
	fresh := func() *config.Company {
		seat := func(name string) config.Role {
			return config.Role{
				Name:                 name,
				Responsibilities:     []string{name + " responsibility"},
				BehavioralGuidelines: []string{name + " guideline"},
				Manages:              []string{name + " report"},
			}
		}
		return &config.Company{
			Name:     "Acme",
			Policies: []string{"policy"},
			Roles:    []config.Role{seat("CEO")},
			Units: []config.Unit{{
				Name: "Engineering", Goals: []string{"goal"}, Knowledge: []string{"reference"},
				Roles: []config.Role{seat("CTO")},
				Children: []config.Unit{{
					Name: "Platform", Goals: []string{"child goal"}, Knowledge: []string{"child reference"},
					Roles: []config.Role{seat("Engineer")},
				}},
			}},
		}
	}
	company := fresh()
	a := newApp(t, api.Options{
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, company)},
	})

	projection := projectionOf(t, a, adminReader)
	scribble := func(lists ...[]string) {
		for _, list := range lists {
			for i := range list {
				list[i] = "rewritten through the projection"
			}
		}
	}
	scribbleSeats := func(seats []api.OrgSeat) {
		for i := range seats {
			scribble(seats[i].Responsibilities, seats[i].BehavioralGuidelines,
				seats[i].Manages, seats[i].ToolSources)
		}
	}
	scribble(projection.Policies)
	scribbleSeats(projection.Roles)
	for _, unit := range projection.Units {
		scribble(unit.Goals, unit.Knowledge)
		scribbleSeats(unit.Roles)
		for _, child := range unit.Children {
			scribble(child.Goals, child.Knowledge)
			scribbleSeats(child.Roles)
		}
	}

	if !reflect.DeepEqual(company, fresh()) {
		t.Errorf("writing into the projection changed the applied company:\n%+v", company)
	}
}

// THE COMPANY'S CLOCK IS ON THE OVERVIEW'S PROJECTION, AS THE ENGINE RESOLVED
// IT (ADR-0018).
//
// Every date a dashboard reader is shown is cut on it, so a screen without it
// cuts "today" on the browser's own zone and disagrees with the engine's own
// due bands beside it. And an unwritten clock arrives as `UTC` rather than
// empty, because a client defaulting an empty string defaults it to ITS OWN
// zone — the very disagreement the field exists to end. A node with no company
// still answers `{}`.
func TestTheOrgProjectionCarriesTheCompanysClock(t *testing.T) {
	t.Parallel()
	reader := overviewReader
	for _, tc := range []struct {
		name    string
		company *config.Company
		want    string
	}{
		{"a written clock", &config.Company{Name: "Acme", Timezone: "America/Los_Angeles"}, "America/Los_Angeles"},
		{"no clock written", &config.Company{Name: "Acme"}, "UTC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newApp(t, api.Options{
				Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, tc.company)},
			})
			if got := projectionOf(t, a, reader).Timezone; got != tc.want {
				t.Errorf("the projection's clock is %q, want %q", got, tc.want)
			}
		})
	}

	a := newApp(t, api.Options{
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, nil)},
	})
	body, err := json.Marshal(stream.ShapeFor(a.Stream().Org(), reader))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "{}" {
		t.Errorf("a node with no company answers %s, want {} — the shape the "+
			"dashboard reads as nothing loaded", body)
	}
}

// EVERY READER IS TOLD WHICH TRACKER, KNOWLEDGE BASE AND CHAT THE COMPANY
// RUNS, and whether the engine hosts its code, only on a running company. The
// derivation is the engine's own ([config.Company.TrackerBackendFor] and
// its siblings): a named backend wins, an empty one follows the connected
// vendor block, else the engine's own; the git host is Gitlet only where
// `code.backend` names it. A node with no company answers `{}`, never a
// `services` of natives, so "not known yet" is not the engine's own.
//
// Mutation: drop `services` from the overview variant, answer the authored
// `backend` rather than the resolved one, or answer the git host `gitlet` on
// a company whose `code.backend` does not name it, and a row below fails.
func TestTheOrgProjectionNamesTheServicesTheCompanyRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                           string
		company                        *config.Company
		tracker, knowledge, chat, code string
	}{
		{"nothing written", &config.Company{Name: "Acme"}, "worklet", "doclet", "chatlet", "none"},
		{"the vendor blocks connected", &config.Company{Name: "Acme",
			Integrations: config.Integrations{
				Jira:       &config.Jira{URL: "https://jira.example.com"},
				Confluence: &config.Confluence{URL: "https://wiki.example.com"},
			}}, "jira", "confluence", "chatlet", "none"},
		{"a module's chat connected", onTheLounge(t), "worklet", "doclet", "vendor", "none"},
		{"all named none", &config.Company{Name: "Acme",
			Tracker:   config.Tracker{Backend: config.TrackerNone},
			Knowledge: config.Knowledge{Backend: config.KnowledgeNone},
			Chat:      config.Chat{Backend: config.ChatNone},
		}, "none", "none", "none", "none"},
		{"one of each", &config.Company{Name: "Acme",
			Tracker:   config.Tracker{Backend: config.TrackerNone},
			Knowledge: config.Knowledge{Backend: config.KnowledgeDoclet},
			Chat:      config.Chat{Backend: config.ChatVendor},
		}, "none", "doclet", "vendor", "none"},
		// GITLET IS ITS OWN AXIS: run beside a company on vendors
		// for the tracker and the knowledge base, and never inferred from
		// them.
		{"code hosted beside the vendors", &config.Company{Name: "Acme",
			Code: config.Code{Backend: config.CodeGitlet},
			Integrations: config.Integrations{
				Jira:       &config.Jira{URL: "https://jira.example.com"},
				Confluence: &config.Confluence{URL: "https://wiki.example.com"},
			}}, "jira", "confluence", "chatlet", "gitlet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := orgReaders(t, tc.company)
			for _, reader := range []struct {
				name     string
				token    string
				audience stream.Audience
			}{
				{"the overview reader", orgReaderToken, overviewReader},
				{"the admin", orgOpsToken, adminReader},
			} {
				snapshot, err := json.Marshal(a.Stream().Snapshot(reader.audience)["org"])
				if err != nil {
					t.Fatal(err)
				}
				for surface, body := range map[string][]byte{
					"snapshot": snapshot, "GET /org": orgBody(t, a, reader.token),
				} {
					var got struct {
						Services *api.OrgServices `json:"services"`
					}
					if err := json.Unmarshal(body, &got); err != nil {
						t.Fatalf("%s %s is not JSON: %v", reader.name, surface, err)
					}
					want := api.OrgServices{Tracker: tc.tracker, Knowledge: tc.knowledge, Chat: tc.chat,
						Code: tc.code}
					if got.Services == nil || !reflect.DeepEqual(*got.Services, want) {
						t.Errorf("%s's %s names services %+v, want %+v",
							reader.name, surface, got.Services, want)
					}
				}
			}
		})
	}
}

// EVERY READER IS TOLD WHERE THE AGENTS HAVE EMAIL, AND ONLY WHILE THEY HAVE: whoever leads an agent
// may not ask how the mail server stands, and has to know the agent's address and that there is one.
// A domain that is only written down, for the day email is turned on, gives nobody an address.
//
// Mutation: name the domain whether or not email is on, or drop it from the overview variant.
func TestTheOrgProjectionNamesTheAgentsMailDomain(t *testing.T) {
	t.Parallel()
	const domain = "agents.example.com"
	for _, enabled := range []bool{false, true} {
		company := &config.Company{Name: "Acme", Email: config.Email{Enabled: enabled, Domain: domain, ServerName: "mx." + domain}}
		var want any
		if company.EmailOn() {
			want = domain
		}
		a := orgReaders(t, company)
		snapshot, err := json.Marshal(a.Stream().Snapshot(overviewReader)["org"])
		if err != nil {
			t.Fatal(err)
		}
		for surface, body := range map[string][]byte{"snapshot": snapshot, "GET /org": orgBody(t, a, orgReaderToken)} {
			var got struct {
				Services map[string]any `json:"services"`
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("%s is not JSON: %v", surface, err)
			}
			if len(got.Services) == 0 || got.Services["email"] != want {
				t.Errorf("with `enabled: %t` %s says that agents have email at %v, want %v", enabled, surface, got.Services["email"], want)
			}
			if strings.Contains(string(body), "mx."+domain) {
				t.Errorf("%s names the mail server, which is an administrator's to read", surface)
			}
		}
	}
	company := &config.Company{Email: config.Email{Domain: domain}}
	for on, want := range map[bool]string{false: "", true: domain} {
		if got := api.ServicesOf(company, on, nil).Email; got != want {
			t.Errorf("with email on: %t readers are told of the domain %q, want %q", on, got, want)
		}
	}
}

// A SERVICE THIS NODE SERVES ONLY ONCE RESTARTED IS NAMED BESIDE THE BACKENDS,
// to every reader, on the snapshot and on `GET /org`: the company runs
// Chatlet, and this node, built before it was turned on, has nothing to serve
// it with. Unsaid, a reader was drawn a workspace whose every question this
// node refused. A node that serves everything names nothing, and the key is
// absent rather than empty.
//
// Mutation: drop `Restart` from [api.OrgServices], or stop handing the
// projection the node's reading, and the first case fails; marshal an empty
// list, and the second does.
func TestTheOrgProjectionNamesTheServicesAwaitingARestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		awaiting []string
		want     string
	}{
		{"a node built before Chatlet was turned on", []string{"chat"}, `["chat"]`},
		{"a node serving everything", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := config.DefaultBootstrap()
			authorize(&b, config.APIToken{ID: "reader", Token: orgReaderToken, Grants: []iam.Grant{}})
			company := &config.Company{Name: "Acme"}
			a := newApp(t, api.Options{Bootstrap: &b, Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
				Company: companySource(t, company),
				AwaitingRestart: func(c *config.Company) []string {
					if c != company {
						t.Errorf("asked about a company other than the one projected")
					}
					return tc.awaiting
				},
			}})
			snapshot, err := json.Marshal(a.Stream().Snapshot(overviewReader)["org"])
			if err != nil {
				t.Fatal(err)
			}
			for surface, body := range map[string][]byte{
				"snapshot": snapshot, "GET /org": orgBody(t, a, orgReaderToken),
			} {
				var got struct {
					Services map[string]json.RawMessage `json:"services"`
				}
				if err := json.Unmarshal(body, &got); err != nil {
					t.Fatalf("%s is not JSON: %v", surface, err)
				}
				if string(got.Services["chat"]) != `"chatlet"` {
					t.Errorf("%s names chat %s, want the company's own", surface, got.Services["chat"])
				}
				if restart := string(got.Services["restart"]); restart != tc.want {
					t.Errorf("%s names the services awaiting a restart %q, want %q",
						surface, restart, tc.want)
				}
			}
		})
	}
}

// THE SERVICES ARE A CLOSED SET, and the set is the engine's: every value the
// projection can carry is a member of the backend's own list, and every member
// is one the projection carries for some company. The dashboard's copy of the
// four sets is held to the same lists by
// [TestTheDashboardKnowsExactlyTheServicesTheEngineSends].
//
// Mutation: project an unset `code.backend` as anything but `none`, and the
// code half fails.
func TestTheOrgServicesAreTheBackendsClosedSets(t *testing.T) {
	t.Parallel()
	for _, b := range config.TrackerBackends {
		got := projectionOf(t, newApp(t, api.Options{Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
			Company: companySource(t, &config.Company{Name: "Acme",
				Tracker: config.Tracker{Backend: b},
				Integrations: config.Integrations{Jira: func() *config.Jira {
					if b == config.TrackerJira {
						return &config.Jira{URL: "https://jira.example.com"}
					}
					return nil
				}()}}),
		}}), overviewReader)
		if got.Services == nil || got.Services.Tracker != string(b) {
			t.Errorf("a company running tracker %q is projected as %+v", b, got.Services)
		}
	}
	// A CONNECTION IS A VENDOR'S, whatever the company calls it: the name is not every
	// reader's.
	if got := projectionOf(t, newApp(t, api.Options{Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, &config.Company{Name: "Acme", Tracker: config.Tracker{Backend: "acme_tracker"},
			Knowledge: config.Knowledge{Backend: "acme_shelf"}}),
	}}), overviewReader); got.Services == nil || got.Services.Tracker != api.VendorService || got.Services.Knowledge != api.VendorService {
		t.Errorf("a company whose tracker and wiki are connections is projected as %+v", got.Services)
	}
	for _, b := range config.KnowledgeBackends {
		got := projectionOf(t, newApp(t, api.Options{Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
			Company: companySource(t, &config.Company{Name: "Acme",
				Knowledge: config.Knowledge{Backend: b},
				Integrations: config.Integrations{Confluence: func() *config.Confluence {
					if b == config.KnowledgeConfluence {
						return &config.Confluence{URL: "https://wiki.example.com"}
					}
					return nil
				}()}}),
		}}), overviewReader)
		if got.Services == nil || got.Services.Knowledge != string(b) {
			t.Errorf("a company running knowledge %q is projected as %+v", b, got.Services)
		}
	}
	// UNSET IS NONE, the one git host a company names without naming it.
	for _, b := range append([]config.CodeBackend{""}, config.CodeBackends...) {
		got := projectionOf(t, newApp(t, api.Options{Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
			Company: companySource(t, &config.Company{Name: "Acme", Code: config.Code{Backend: b}}),
		}}), overviewReader)
		want := b
		if want == "" {
			want = config.CodeNone
		}
		if got.Services == nil || got.Services.Code != string(want) {
			t.Errorf("a company running code.backend %q is projected as %+v, want %q", b, got.Services, want)
		}
	}
	for _, b := range config.ChatBackends {
		got := projectionOf(t, newApp(t, api.Options{Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
			Company: companySource(t, &config.Company{Name: "Acme", Chat: config.Chat{Backend: b}}),
		}}), overviewReader)
		if got.Services == nil || got.Services.Chat != string(b) {
			t.Errorf("a company running chat %q is projected as %+v", b, got.Services)
		}
	}
}

// onTheLounge is a company with a connection to the made-up chat.
func onTheLounge(t *testing.T) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" +
		strings.ReplaceAll(moduletest.Installed, "desk", "lounge") + "integrations: {lounge: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Lounge}); err != nil {
		t.Fatal(err)
	}
	return c
}

// deskModule is a module with one tool, whichever is asked for.
type deskModule struct{}

func (deskModule) Definition(_ context.Context, _ string, m config.Module) (*module.Definition, error) {
	return &module.Definition{Version: m.Version, Tools: []module.Tool{{Name: "find"}}}, nil
}

// WHAT A SEAT RUNS ON AND WHAT IT CAN REACH ARE PUBLISHED AS THE ENGINE
// RESOLVES THEM — to an admin, and to nobody else.
//
// The model chain is every phase's as a turn resolves it: a flat llm_<phase>
// wins, a phase naming nothing falls to the seat's llm, then the company's
// `default` provider. Tool sources are the builtins, every shared server, and a
// per-seat template only where the seat or its unit declares credentials for
// it (the engine's grant rule). Both come from the seat AS THE CHART HOLDS IT,
// the composed org; a human seat runs neither. Budgets are the ceilings in
// force, company and seat, an uncapped window absent rather than zero, and
// every reader gets them, unlike the resolved labels.
func TestTheOrgProjectionPublishesWhatASeatRunsOn(t *testing.T) {
	t.Parallel()
	ceiling := func(n int) *int { return &n }
	company := &config.Company{
		Name:        "Acme",
		TokenBudget: config.TokenBudget{Month: ceiling(40_000_000)},
		Providers: config.Providers{
			LLM: map[string]config.LLMProvider{
				"fast": {}, "big": {}, "default": {},
			},
			LLMOrder: []string{"fast", "big", "default"},
		},
		MCPServers: []config.MCPServer{
			{Name: "github", Shared: org.Off(), Access: &config.MCPAccess{Units: []string{"Engineering"}}},
			{Name: "search"},
			{Name: "jira", Shared: org.Off(), Access: &config.MCPAccess{Seats: []string{"cto"}}},
		},
		Roles: []config.Role{
			{
				Name: "CTO", LLM: config.PhaseLLM{Default: config.ProviderKeys{"fast"}, Review: config.ProviderKeys{"fast"}},
				LLMReview:   config.ProviderKeys{"big", "fast"},
				TokenBudget: config.TokenBudget{Day: ceiling(2_000_000)},
				MCPEnv:      org.MCPEnv{"jira": {"JIRA_TOKEN": "${CTO_JIRA}"}},
			},
			{Name: "Founder", Kind: org.KindHuman, Contact: &org.HumanContact{AtlassianAccountID: "acc-founder"}},
		},
		Units: []config.Unit{{
			Name:   "Engineering",
			MCPEnv: org.MCPEnv{"github": {"GITHUB_TOKEN": "${ENG_GITHUB}"}},
			Roles:  []config.Role{{Name: "SRE"}},
		}},
	}
	// A connected module's tools are the agents' that are on, but for one a
	// limit turns them off for.
	on := true
	company.Modules = map[string]config.Module{"desk": {Version: "1.0.0", Digest: "sha256:" + strings.Repeat("a", 64)}}
	company.Integrations.Connections = map[string]config.Connection{"desk": {}, "desk_eu": {Module: "desk"}}
	company.Roles[0].Integrations.Connections = map[string]config.RoleConnection{
		"desk": {Enabled: &on}, "desk_eu": {Enabled: &on}}
	company.Roles[0].MCPLimits = org.MCPLimits{"desk_eu": {Enabled: org.Off()}}
	if err := company.AttachModules(t.Context(), deskModule{}); err != nil {
		t.Fatal(err)
	}
	a := newApp(t, api.Options{
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, company)},
	})
	// THE FIXTURE CREDENTIAL IS AN ADMIN'S, so GET /org is the admin's
	// shape.
	got := orgOf(t, a)

	if got.TokenBudget == nil || got.TokenBudget.Month == nil || *got.TokenBudget.Month != 40_000_000 ||
		got.TokenBudget.Day != nil || got.TokenBudget.Week != nil {
		t.Errorf("the company's budget = %+v, want only a month of 40000000", got.TokenBudget)
	}

	cto, founder, sre := got.Roles[0], got.Roles[1], got.Units[0].Roles[0]
	if cto.TokenBudget == nil || cto.TokenBudget.Day == nil || *cto.TokenBudget.Day != 2_000_000 ||
		cto.TokenBudget.Week != nil || cto.TokenBudget.Month != nil {
		t.Errorf("the CTO's budget = %+v, want only a day of 2000000", cto.TokenBudget)
	}
	if sre.TokenBudget != nil {
		t.Errorf("a seat capping nothing carries a budget %+v", sre.TokenBudget)
	}

	for _, tc := range []struct {
		seat  string
		llm   map[string][]string
		tools []string
	}{
		{
			seat: "CTO",
			llm: map[string][]string{
				// The flat field wins over the mapping's own review.
				"review":  {"big", "fast"},
				"execute": {"fast"}, "intake": {"fast"},
			},
			// jira's grant names it; github's names a unit it does not
			// sit in. Declaration order, builtins first.
			tools: []string{"builtin", "mcp:search", "mcp:jira", "mcp:desk"},
		},
		{
			seat: "SRE",
			llm: map[string][]string{
				"execute": {"default"}, "review": {"default"},
				"intake": {"default"},
			},
			// Through its unit's grant.
			tools: []string{"builtin", "mcp:github", "mcp:search"},
		},
	} {
		seat := cto
		if tc.seat == "SRE" {
			seat = sre
		}
		if !reflect.DeepEqual(seat.LLM, tc.llm) {
			t.Errorf("%s's chain = %v, want %v", tc.seat, seat.LLM, tc.llm)
		}
		if !slices.Equal(seat.ToolSources, tc.tools) {
			t.Errorf("%s's tool sources = %v, want %v", tc.seat, seat.ToolSources, tc.tools)
		}
	}
	if founder.LLM != nil || founder.ToolSources != nil {
		t.Errorf("a human seat carries a chain %v and tool sources %v; it runs neither",
			founder.LLM, founder.ToolSources)
	}
	for phaseName := range cto.LLM {
		if !slices.ContainsFunc(phase.All, func(p phase.Phase) bool { return p.String() == phaseName }) {
			t.Errorf("the chain names %q, which is not a phase", phaseName)
		}
	}
	if len(cto.LLM) != len(phase.All) {
		t.Errorf("the CTO's chain covers %d phases, want every one of %d", len(cto.LLM), len(phase.All))
	}

	// A READER WHO IS NOT AN ADMIN IS HANDED THE SAME TREE WITHOUT THEM, at
	// every depth — and the budgets all the same.
	reader := projectionOf(t, a, overviewReader)
	for name, seat := range map[string]api.OrgSeat{
		"CTO": reader.Roles[0], "SRE": reader.Units[0].Roles[0],
	} {
		if seat.LLM != nil || seat.ToolSources != nil {
			t.Errorf("a reader who is not an admin is handed %s's chain %v and tool sources %v",
				name, seat.LLM, seat.ToolSources)
		}
	}
	if b := reader.Roles[0].TokenBudget; b == nil || b.Day == nil || *b.Day != 2_000_000 {
		t.Errorf("a reader who is not an admin is handed the CTO's budget %+v, want its day of 2000000", b)
	}

	// A company with no provider has no chain to show, and says nothing
	// rather than an empty one.
	bare := &config.Company{Name: "Acme", Roles: []config.Role{{Name: "CTO"}}}
	b := newApp(t, api.Options{
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, bare)},
	})
	if seat := orgOf(t, b).Roles[0]; seat.LLM != nil || !slices.Equal(seat.ToolSources, []string{"builtin"}) {
		t.Errorf("with no provider and no server, the seat carries %v and %v; want no chain and only the builtins",
			seat.LLM, seat.ToolSources)
	}
}

// AN AGENT SEAT IS PUBLISHED WITH THE AVATAR IT IS DRAWN AS, an absent part
// picked from its handle, and A PERSON WITH NONE. Every screen draws a seat
// from this one answer rather than from a copy of the default of its own.
func TestTheOrgProjectionPublishesHowEachAgentIsDrawn(t *testing.T) {
	t.Parallel()
	company := &config.Company{
		Name: "Acme",
		Roles: []config.Role{
			{Name: "CTO", Avatar: &config.RoleAvatar{Character: "hexlet", Color: config.AvatarCyan}},
			{Name: "PM", Avatar: &config.RoleAvatar{Color: config.AvatarRose}},
			{Name: "SWE"},
			{Name: "Founder", Kind: org.KindHuman, Contact: &org.HumanContact{AtlassianAccountID: "acc-founder"}},
		},
	}
	a := newApp(t, api.Options{
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, company)},
	})
	got := orgOf(t, a)
	for i, want := range []*api.OrgAvatar{
		{Character: "hexlet", Color: "cyan"},
		{Character: string(config.DefaultAvatar("pm").Character), Color: "rose"},
		{Character: string(config.DefaultAvatar("swe").Character), Color: string(config.DefaultAvatar("swe").Color)},
		nil,
	} {
		seat := got.Roles[i]
		if !reflect.DeepEqual(seat.Avatar, want) {
			t.Errorf("%s's avatar = %+v, want %+v", seat.Name, seat.Avatar, want)
		}
	}
}
