package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/modelcatalog"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// modelsCompany is two models: default, which pm runs on by fallback and qa
// names, and codex-review, which qa names for its reviewing.
const modelsCompany = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    default:
      model: claude-opus-5-5
    codex-review:
      harness: codex
      model: gpt-6.1-sol
roles:
  - name: PM
    handle: pm
  - name: QA
    handle: qa
    llm: default
    llm_review: codex-review
advisor:
  model: default
`

// fakeModels is the engine's half: what this node resolved, and what the
// harness installed on it calls its models, or why it could not be asked.
type fakeModels struct {
	local []queries.LocalModel
	names map[string][]queries.ModelAliasRow
	mute  error
}

func (f fakeModels) LocalModels() []queries.LocalModel { return f.local }

func (f fakeModels) HarnessNames(_ context.Context, harness string) ([]queries.ModelAliasRow, error) {
	return f.names[harness], f.mute
}

// countedSecretRows is a store listing that counts its reads.
type countedSecretRows struct {
	rows  []secrets.Record
	lists *atomic.Int64
}

func (f countedSecretRows) List(context.Context) ([]secrets.Record, error) {
	f.lists.Add(1)
	return f.rows, nil
}

type fakeDevices []coord.DeviceSignIn

func (f fakeDevices) ListDeviceSignIns(context.Context) ([]coord.DeviceSignIn, error) {
	return f, nil
}

// fleetAt is the fleet's time d past pinned, unmeasured.
func fleetAt(d time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return pinned.Add(d) }, nil)
}

// fakeModelChecks is each entry's latest check, as the engine reads it: a lapsed
// record is the engine's to leave out, so this holds none.
type fakeModelChecks map[string]coord.ModelCheck

func (f fakeModelChecks) ModelCheck(_ context.Context, entry string) (coord.ModelCheck, bool, error) {
	c, ok := f[entry]
	return c, ok, nil
}

// modelSources is the fixture company over a lease table, with this node's
// default signing in with a stored token and codex-review signed out.
func modelSources(t *testing.T, backend coord.Backend) queries.Sources {
	t.Helper()
	cfg, err := config.ParseCompany([]byte(modelsCompany))
	if err != nil {
		t.Fatal(err)
	}
	return queries.Sources{Coord: backend, NodeStatuses: recordsOf(backend), Company: companySource(t, cfg), NodeID: "node-a",
		Models: fakeModels{
			local: []queries.LocalModel{
				{Key: "default", Route: "token", Variable: "CLAUDE_CODE_OAUTH_TOKEN",
					Resolves: true, Hint: "sk-ant-oat01-…Qm4x",
					TokenLifetime: 365 * 24 * time.Hour,
					StoredAt:      pinned.Add(-360 * 24 * time.Hour), StoredBy: "morgan"},
				{Key: "codex-review", Route: "none"},
			},
		},
		Alarms: func() []statelog.Alarm {
			return []statelog.Alarm{
				{Kind: statelog.KindLLMSignInRefused, Detail: "codex-review was refused"},
				{Kind: statelog.KindApplyLag, Detail: "not a model's"},
			}
		},
		DeviceSignIns: fakeDevices{},
		ModelChecks:   fakeModelChecks{},
		FleetTime:     fleetAt(0),
	}
}

func agentIDOf(t *testing.T, s queries.Sources, handle string) uuid.UUID {
	t.Helper()
	_, organization := s.Company()
	id, ok := organization.AgentIDFor(organization.AgentSeatByHandle(handle))
	if !ok {
		t.Fatalf("no seat %s", handle)
	}
	return id
}

func entryOf(t *testing.T, answer queries.ModelEntriesAnswer, key string) queries.ModelEntry {
	t.Helper()
	for _, e := range answer.Entries {
		if e.Key == key {
			return e
		}
	}
	t.Fatalf("no entry %s in %+v", key, answer.Entries)
	return queries.ModelEntry{}
}

// A MODEL'S STATE IS THE FLEET'S STATUS RECORDS, JOINED.
//
// Each node publishes what it knows of each model on its status record; the
// answer is the join: the latest sit-out window and every node sitting it out,
// the latest answer and the latest failure (named by its node), and the seats
// parked on it, by handle. A node with no record counted is a column of its
// own, never a row of zeros.
func TestModelStateIsTheFleetsStatusRecords(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	s := modelSources(t, backend)
	qa := agentIDOf(t, s, "qa")
	soon, later := pinned.Add(time.Hour), pinned.Add(3*time.Hour)
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "default", Plan: "3f9a1c0e22b1", SignIn: "token", Resolves: true,
			LastAnswer: pinned.Add(-time.Hour),
			SittingOut: &coord.ModelSitOut{Until: soon, Since: pinned.Add(-time.Minute), Left: time.Hour,
				Window: "session", Said: "You've hit your session limit"}},
		{Key: "codex-review", SignIn: "none",
			LastFailure: &coord.ModelFailure{Kind: "auth", At: pinned.Add(-2 * time.Hour),
				Said: "Not logged in"},
			HostLogin: &coord.HostLogin{State: coord.HostSignedOut, CheckedAt: pinned}},
	}})
	presentNode(t, backend, "node-b", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "default", Plan: "3f9a1c0e22b1", SignIn: "token", Resolves: true,
			LastAnswer: pinned.Add(-10 * time.Minute),
			SittingOut: &coord.ModelSitOut{Until: later, Since: pinned.Add(-time.Minute), Left: 3 * time.Hour,
				Window: "weekly", ResetsAt: later},
			Parked: []coord.ParkedSeat{{Seat: qa, Since: pinned.Add(-20 * time.Minute)}}},
	}})
	presentNode(t, backend, "node-c", nil)

	got, ok := answer(t, s, "llm_entries", nil).(queries.ModelEntriesAnswer)
	if !ok {
		t.Fatalf("llm_entries answered %T", got)
	}
	if got.Reading != queries.ReadingAdmin || got.Node != "node-a" {
		t.Errorf("reading %q node %q", got.Reading, got.Node)
	}
	if want := []queries.ModelNode{{"node-a", true}, {"node-b", true}, {"node-c", false}}; !slices.Equal(got.Nodes, want) {
		t.Errorf("nodes = %v, want %v", got.Nodes, want)
	}
	def := entryOf(t, got, "default")
	if def.Health != queries.HealthSittingOut || def.SittingOut == nil {
		t.Fatalf("default = %+v, want sitting out", def)
	}
	if !def.SittingOut.Until.Equal(later) || def.SittingOut.Window != "weekly" ||
		!slices.Equal(def.SittingOut.Nodes, []string{"node-a", "node-b"}) {
		t.Errorf("sitting_out = %+v, want the latest window and both nodes", def.SittingOut)
	}
	if def.LastSuccess == nil || !def.LastSuccess.Equal(pinned.Add(-10*time.Minute)) {
		t.Errorf("last_success = %v, want node-b's later answer", def.LastSuccess)
	}
	if def.Waiting == nil || !slices.Equal(def.Waiting.Seats, []string{"qa"}) {
		t.Errorf("waiting = %+v, want qa by its handle", def.Waiting)
	}
	if def.Plan != "3f9a1c0e22b1" {
		t.Errorf("plan = %q", def.Plan)
	}
	codex := entryOf(t, got, "codex-review")
	if codex.Health != queries.HealthNoSignIn || codex.LastFailure == nil ||
		codex.LastFailure.Node != "node-a" || codex.LastFailure.Said != "Not logged in" {
		t.Errorf("codex-review = %+v", codex)
	}
	if len(codex.SignIn.HostLogins) != 1 || codex.SignIn.HostLogins[0].State != "signed_out" ||
		codex.SignIn.HostLogins[0].Command != "crewlet llm login codex-review" {
		t.Errorf("host_logins = %+v", codex.SignIn.HostLogins)
	}
	// THIS NODE'S LATEST ALARMS, the model kinds alone.
	if len(got.Alarms) != 1 || got.Alarms[0].Kind != statelog.KindLLMSignInRefused {
		t.Errorf("alarms = %+v, want the one model alarm", got.Alarms)
	}
}

// THE PAGE AND THE ALARM ABOVE IT JUDGE ONE VALUE: the one this node resolves,
// dated as its snapshot holds it, never the store's latest row. A value
// written with its reload deferred is sealed and not yet sent, so the page
// keeps the expiry the alarm judges until the next apply, and lists nothing
// to find it. Mutation: date the sign-in from a listing of the store, and the
// token reads a fresh year and the store is listed.
func TestAModelsExpiryIsTheValueThisNodeResolves(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "default", SignIn: "token", Resolves: true, LastAnswer: pinned.Add(-time.Hour)},
	}})
	s := modelSources(t, backend)
	var lists atomic.Int64
	s.Secrets = countedSecretRows{lists: &lists, rows: []secrets.Record{{Name: "CLAUDE_CODE_OAUTH_TOKEN",
		UpdatedBy: "jane-doe", UpdatedAt: pinned.Add(-time.Hour)}}}
	got := answer(t, s, "llm_entries", nil).(queries.ModelEntriesAnswer)
	def := entryOf(t, got, "default")
	if in := def.SignIn; in.StoredBy == nil || *in.StoredBy != "morgan" || in.ExpiresAt == nil ||
		!in.ExpiresAt.Equal(pinned.Add(5*24*time.Hour)) || def.Health != queries.HealthExpiring {
		t.Errorf("sign_in = %+v, health %s; want morgan's write, expiring in five days", in, def.Health)
	}
	if n := lists.Load(); n != 0 {
		t.Errorf("the page listed the store %d times, want none", n)
	}
}

// A STORED TOKEN IS DATED BY ITS ROW, AND ITS EXPIRY IS COMPUTED AND SAYS SO.
//
// The token is opaque, so its expiry is when it was stored plus the lifetime
// the vendor documents, and the answer names that basis; inside the warning
// window the model reads `expiring`. The row is the one this node's snapshot
// holds (LocalModel.StoredAt), as its expiry alarm reads it.
func TestAStoredTokensExpiryIsComputedFromItsRow(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "default", SignIn: "token", Resolves: true, LastAnswer: pinned.Add(-time.Hour)},
	}})
	got := answer(t, modelSources(t, backend), "llm_entries", nil).(queries.ModelEntriesAnswer)
	def := entryOf(t, got, "default")
	in := def.SignIn
	if in.Variable == nil || *in.Variable != "CLAUDE_CODE_OAUTH_TOKEN" || in.Source != "store" ||
		in.StoredBy == nil || *in.StoredBy != "morgan" || in.Hint == nil {
		t.Fatalf("sign_in = %+v", in)
	}
	if in.ExpiresAt == nil || !in.ExpiresAt.Equal(pinned.Add(5*24*time.Hour)) ||
		in.ExpiryBasis == nil || *in.ExpiryBasis != "stored_at+365d" {
		t.Errorf("expiry = %v basis %v, want stored_at + 365 days, said so", in.ExpiresAt, in.ExpiryBasis)
	}
	if def.Health != queries.HealthExpiring {
		t.Errorf("health = %s, want expiring five days out", def.Health)
	}
	if in.Mode != "subscription" {
		t.Errorf("mode = %q", in.Mode)
	}
}

// WHO USES A MODEL IS THE ENGINE'S OWN RESOLUTION.
//
// pm writes no model, so every job of pm's runs on `default` by fallback;
// qa writes default for its executor and codex-review for its reviewing.
func TestAModelsUsersAreTheEnginesResolution(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{})
	got := answer(t, modelSources(t, backend), "llm_entries", nil).(queries.ModelEntriesAnswer)

	uses := func(key string) []string {
		var out []string
		for _, u := range entryOf(t, got, key).UsedBy {
			out = append(out, u.Seat+"/"+u.Job+"@"+string(rune('0'+u.Position))+":"+u.Source)
		}
		return out
	}
	if got := uses("codex-review"); !slices.Equal(got, []string{"qa/review@0:seat"}) {
		t.Errorf("codex-review is used by %v", got)
	}
	def := uses("default")
	for _, want := range []string{"pm/executor@0:default-entry", "pm/review@0:default-entry",
		"qa/executor@0:seat", "pm/intake@0:default-entry", "qa/intake@0:executor"} {
		if !slices.Contains(def, want) {
			t.Errorf("default's users %v lack %s", def, want)
		}
	}
	for _, u := range entryOf(t, got, "default").UsedBy {
		if u.Seat == "pm" && (u.Written == nil || *u.Written) {
			t.Errorf("pm's %s reads as written: %+v", u.Job, u)
		}
	}
	// THE ADVISOR'S MODEL IS A USE like Ask Crewlet's: the entry `advisor.model`
	// names says so, and no other does.
	advisorOn := func(key string) bool {
		return slices.ContainsFunc(entryOf(t, got, key).UsedBy, func(u queries.ModelUse) bool {
			return u.Advisor == "findings" && u.Position == 0 && u.Seat == ""
		})
	}
	if !advisorOn("default") || advisorOn("codex-review") {
		t.Errorf("the Advisor's use: default %v, codex-review %v; want default alone",
			advisorOn("default"), advisorOn("codex-review"))
	}
}

// EVERY HELPER IS NAMED AMONG A MODEL'S USERS, by the name a caller knows it by: a model is
// removed or kept by who runs on it, and a use that names nobody, or another, misleads. SO DOES
// ONE OF A PART THAT IS OFF: nothing of email is checked before the company has it on.
//
// Mutation: leave a helper out of the switch in usedBy, swap two of its names, or name a check of
// email while email is off.
func TestEveryHelperIsNamedAmongAModelsUsers(t *testing.T) {
	t.Parallel()
	config.RunEmailInTests()
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{})
	known := map[config.ProviderJob]queries.ModelUse{
		config.JobAssistant:        {Assistant: "chat"},
		config.JobAdvisor:          {Advisor: "findings"},
		config.JobEmailCheck:       {Email: "check"},
		config.JobEmailSecondCheck: {Email: "second_check"},
	}
	for _, h := range new(config.Company).HelperModels() {
		company, err := config.ParseCompany([]byte(modelsCompany))
		if err != nil {
			t.Fatal(err)
		}
		for _, other := range company.HelperModels() {
			company.SetHelperModel(other.Job, "")
		}
		company.SetHelperModel(h.Job, "default")
		sources := modelSources(t, backend)
		sources.Company = companySource(t, company)
		uses := func() (helpers []queries.ModelUse) {
			for _, u := range entryOf(t, answer(t, sources, "llm_entries", nil).(queries.ModelEntriesAnswer), "default").UsedBy {
				if u.Seat == "" {
					helpers = append(helpers, u)
				}
			}
			return helpers
		}
		if h.Off {
			if off := uses(); len(off) > 0 {
				t.Errorf("with %s on the model and its part of Crewlet off, its helpers are %+v, want none", h.Path, off)
			}
			company.Email.Enabled = true
		}
		if want, listed := known[h.Job]; !listed || !slices.Equal(uses(), []queries.ModelUse{want}) {
			t.Errorf("with %s on the model, its helpers are %+v, want that one named as %+v", h.Path, uses(), want)
		}
	}
}

// EVERY MODEL SAYS WHETHER A HELPER CAN RUN ON IT, by the engine's one rule:
// the ordinary Claude Code entry the seats run with its web tools on can, and
// Codex, whose apply_patch has no switch, cannot, said in a person's words, so
// a model picker draws the engine's verdict rather than its own. A member's
// reading carries neither. Mutation: answer nil for every entry and Codex is
// offered.
func TestEveryModelEntrySaysWhetherAHelperCanRunOnIt(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{})
	got := answer(t, modelSources(t, backend), "llm_entries", nil).(queries.ModelEntriesAnswer)
	if p := entryOf(t, got, "default").HelperProblem; p != nil {
		t.Errorf("an ordinary Claude Code entry cannot run a helper: %q", *p)
	}
	p := entryOf(t, got, "codex-review").HelperProblem
	if p == nil || !strings.Contains(*p, "cannot run Ask Crewlet, the Advisor or a check of email") ||
		strings.Contains(*p, "providers.llm") {
		t.Errorf("Codex's helper problem = %v, want a person's sentence", p)
	}
}

// A MEMBER READS EVERY MODEL'S CONDITION, AND NOTHING THAT NAMES A CREDENTIAL.
//
// Decision D7: the plan, every sign-in field but the route and whether it
// resolves, the vendor's sentence, the last failure, the usage and the alarms
// are dropped, and the answer says which reading it is.
func TestAMemberReadsNoCredentialAccountOrSentence(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "default", Plan: "3f9a1c0e22b1", SignIn: "token", Resolves: true,
			SittingOut: &coord.ModelSitOut{Until: pinned.Add(time.Hour), Left: time.Hour, Window: "session",
				Said: "You've hit your session limit"},
			LastFailure: &coord.ModelFailure{Kind: "rate_limit", At: pinned, Said: "limit"}},
	}})
	s := modelSources(t, backend)
	s.Now = func() time.Time { return pinned }
	r := queries.NewRegistry()
	queries.Register(r, s)
	member := iam.WithPrincipal(t.Context(), iam.Principal{ID: uuid.New(), Login: "jane",
		Kind: iam.KindPerson, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantWorklet}})
	data, err := r.Answer(member, "llm_entries", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(data)
	body := string(raw)
	for _, leak := range []string{"3f9a1c0e22b1", "CLAUDE_CODE_OAUTH_TOKEN", "Qm4x", "morgan",
		"session limit", `"said"`, `"usage"`, `"plan"`, `"last_failure"`, `"hint"`, `"variable"`,
		`"stored_at"`, "cost_usd", `"nodes":["`} {
		if strings.Contains(body, leak) {
			t.Errorf("a member's reading carries %s: %s", leak, body)
		}
	}
	out := asMap(t, data)
	if out["reading"] != "member" || out["alarms"] != nil {
		t.Errorf("reading %v alarms %v, want member and null", out["reading"], out["alarms"])
	}
	for _, want := range []string{`"health":"sitting_out"`, `"route":"token"`, `"window":"session"`,
		`"used_by"`, `"limits":[{"window":"session"`} {
		if !strings.Contains(body, want) {
			t.Errorf("a member's reading lacks %s: %s", want, body)
		}
	}
}

// BOTH READINGS NAME THE HARNESSES THIS BUILD RUNS AN EXECUTOR ON, in the
// profiles' order: the Models screen reads which models can run a seat's
// coding here, so a runner a build adds reaches it with no dashboard rebuild.
//
// Mutation: drop the list from either reading, or serve another order, and
// this is red.
func TestBothReadingsNameTheHarnessesThisBuildRunsAnExecutorOn(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", nil)
	s := modelSources(t, backend)
	want := config.ExecutorHarnesses()
	if len(want) == 0 {
		t.Fatal("this build runs no executor on any harness")
	}
	admin := answer(t, s, "llm_entries", nil).(queries.ModelEntriesAnswer)
	if !slices.Equal(admin.ExecutorHarnesses, want) {
		t.Errorf("admin reading names %v, want %v", admin.ExecutorHarnesses, want)
	}
	s.Now = func() time.Time { return pinned }
	r := queries.NewRegistry()
	queries.Register(r, s)
	member := iam.WithPrincipal(t.Context(), iam.Principal{ID: uuid.New(), Login: "jane",
		Kind: iam.KindPerson, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantWorklet}})
	data, err := r.Answer(member, "llm_entries", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := data.(queries.MemberEntriesAnswer); !ok || !slices.Equal(got.ExecutorHarnesses, want) {
		t.Errorf("member reading %+v, want executor_harnesses %v", data, want)
	}
}

// AN ENTRY'S LIMIT WINDOWS ARE ONE READING OF THE FLEET: newest report per window,
// a warning from 80%, cleared once turned over, stale past 30 minutes, and the
// sit-out marked reached (added where no report named it).
func TestAnEntrysLimitWindowsAreOneReadingOfTheFleet(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	used := func(f float64) *float64 { return &f }
	week := pinned.Add(72 * time.Hour)
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "default", SignIn: "token", Resolves: true, Limits: []coord.ModelLimit{
			{Window: "session", Hours: 5, State: "ok", Used: used(0.3), ResetsAt: pinned.Add(2 * time.Hour),
				Seen: pinned.Add(-10 * time.Minute)},
			{Window: "weekly", Hours: 168, State: "ok", Used: used(0.85), ResetsAt: week, Seen: pinned.Add(-5 * time.Minute)},
			{Window: "model", Hours: 168, Model: "opus", State: "warning", Used: used(0.9), ResetsAt: week,
				Seen: pinned.Add(-2 * time.Hour)},
			{Window: "fortnight", State: "ok", Seen: pinned},
		}},
		{Key: "codex-review", SignIn: "none", Limits: []coord.ModelLimit{
			{Window: "weekly", Hours: 168, State: "reached", Used: used(1), ResetsAt: pinned.Add(-time.Minute),
				Seen: pinned.Add(-time.Hour)},
		}, SittingOut: &coord.ModelSitOut{Until: pinned.Add(time.Hour), Since: pinned.Add(-time.Minute), Left: time.Hour,
			Window: "session"}},
	}})
	presentNode(t, backend, "node-b", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "default", SignIn: "token", Resolves: true, Limits: []coord.ModelLimit{
			{Window: "session", Hours: 5, State: "ok", Used: used(0.4), Seen: pinned.Add(-time.Minute)},
		}, SittingOut: &coord.ModelSitOut{Until: pinned.Add(time.Hour), ResetsAt: week,
			Since: pinned.Add(-time.Minute), Left: time.Hour, Window: "model"}},
	}})
	s := modelSources(t, backend)
	s.Now = func() time.Time { return pinned }
	got := answer(t, s, "llm_entries", nil).(queries.ModelEntriesAnswer)

	type window struct {
		window, model, state string
		used                 float64
		until, stale         bool
	}
	read := func(key string) []window {
		var out []window
		for _, l := range entryOf(t, got, key).Limits {
			w := window{window: l.Window, model: l.Model, state: l.State, used: -1, until: l.Until != nil, stale: l.Stale}
			if l.Used != nil {
				w.used = *l.Used
			}
			out = append(out, w)
		}
		return out
	}
	for key, want := range map[string][]window{
		"default": {
			{window: "session", state: "ok", used: 0.4},
			{window: "weekly", state: "warning", used: 0.85},
			{window: "model", model: "opus", state: "reached", used: 0.9, until: true},
		},
		"codex-review": {
			{window: "session", state: "reached", used: -1, until: true},
			{window: "weekly", state: "ok", used: -1, stale: true},
		},
	} {
		if have := read(key); !slices.Equal(have, want) {
			t.Errorf("%s limits = %+v, want %+v", key, have, want)
		}
	}
}

// THE WINDOW SHOWN REACHED IS THE ONE THE REFUSAL NAMED, whatever the vendor calls
// it: an entry whose model stands in another window's name keeps that one as it
// was read, and gains no window beside the two.
//
// Mutation: drop the name on the way from the node's record to the page, and the
// window named after the entry's model is shown reached instead.
func TestTheWindowShownReachedIsTheOneTheRefusalNamed(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{{
		Key: "default", SignIn: "token", Resolves: true,
		Limits: []coord.ModelLimit{
			{Window: "model", Hours: 168, Model: "opus", State: "ok", Seen: pinned},
			{Window: "model", Hours: 168, Model: "overage included", State: "ok", Seen: pinned},
		},
		SittingOut: &coord.ModelSitOut{Until: pinned.Add(time.Hour), Since: pinned, Left: time.Hour,
			Window: "model", Of: "overage included"},
	}}})
	s := modelSources(t, backend)
	s.Now = func() time.Time { return pinned }
	limits := entryOf(t, answer(t, s, "llm_entries", nil).(queries.ModelEntriesAnswer), "default").Limits
	if len(limits) != 2 || limits[0].State != "ok" || limits[0].Until != nil ||
		limits[1].Model != "overage included" || limits[1].State != "reached" || limits[1].Until == nil {
		t.Errorf("the entry's limits read %+v, want opus's as it was read and the named one reached", limits)
	}
}

// A MODEL'S HEALTH IS THE FIRST READING THAT HOLDS, in the order a person has
// to act on them.
func TestAModelsHealthIsTheFirstThatHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		row  coord.ModelStatus
		want queries.ModelHealth
	}{
		{"untested", coord.ModelStatus{Key: "default", SignIn: "token", Resolves: true},
			queries.HealthUntested},
		{"ready", coord.ModelStatus{Key: "default", SignIn: "token", Resolves: true,
			LastAnswer: pinned}, queries.HealthReady},
		{"rejected after its last answer", coord.ModelStatus{Key: "default", SignIn: "token",
			Resolves: true, LastAnswer: pinned.Add(-time.Hour),
			LastFailure: &coord.ModelFailure{Kind: "auth", At: pinned}}, queries.HealthRejected},
		{"an older refusal than its answer", coord.ModelStatus{Key: "default", SignIn: "token",
			Resolves: true, LastAnswer: pinned,
			LastFailure: &coord.ModelFailure{Kind: "auth", At: pinned.Add(-time.Hour)}},
			queries.HealthReady},
		{"a sit-out over everything", coord.ModelStatus{Key: "default", SignIn: "token",
			Resolves: true, LastFailure: &coord.ModelFailure{Kind: "auth", At: pinned},
			SittingOut: &coord.ModelSitOut{Until: pinned.Add(time.Minute), Left: time.Minute}}, queries.HealthSittingOut},
		{"a window that ended", coord.ModelStatus{Key: "default", SignIn: "token",
			Resolves: true, LastAnswer: pinned,
			SittingOut: &coord.ModelSitOut{Until: pinned.Add(-time.Minute), Left: -time.Minute}}, queries.HealthReady},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backend := queries.StillLeases()
			presentNode(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{tc.row}})
			s := modelSources(t, backend)
			// NO STORED TOKEN, so the expiry plays no part here.
			local := slices.Clone(s.Models.(fakeModels).local)
			local[0].StoredAt, local[0].StoredBy = time.Time{}, ""
			s.Models = fakeModels{local: local}
			got := answer(t, s, "llm_entries", nil).(queries.ModelEntriesAnswer)
			if h := entryOf(t, got, "default").Health; h != tc.want {
				t.Errorf("health = %s, want %s", h, tc.want)
			}
		})
	}
}

// EVERY RUNNER CELL ON EVERY NODE, and whether the company declares boxes at
// all, said even where it does not: the Models page reads a missing flag as
// none declared.
//
// Mutation: answer declared from anything but the catalogue, or leave it
// out of the wire when false, and this is red.
func TestRunnersAreEachNodesProbe(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{Runners: &coord.RunnerStatus{
		Direct:    coord.RunnerCell{State: coord.RunnerReady, Detail: "Landlock", CheckedAt: pinned},
		Container: coord.RunnerCell{State: coord.RunnerNotReady, Detail: "no docker", Fix: "Install Docker"},
	}})
	presentNode(t, backend, "node-b", nil)
	got := answer(t, modelSources(t, backend), "llm_runners", nil).(queries.RunnersAnswer)
	if got.DefaultRunIn != "direct" || !got.Declared {
		t.Errorf("default_run_in = %q, declared %v; want direct, declared", got.DefaultRunIn, got.Declared)
	}
	if c := got.Cells["direct"]; !slices.Equal(c.ReadyOn, []string{"node-a"}) {
		t.Errorf("direct = %+v", c)
	}
	if c := got.Cells["container"]; !slices.Equal(c.NotReadyOn, []string{"node-a"}) {
		t.Errorf("container = %+v", c)
	}
	if len(got.Nodes) != 2 || !got.Nodes[0].Reported || got.Nodes[1].Reported ||
		got.Nodes[0].Container.Fix == nil || *got.Nodes[0].Container.Fix != "Install Docker" {
		t.Errorf("nodes = %+v", got.Nodes)
	}

	none := modelSources(t, backend)
	none.Company = func() (*config.Company, *org.Organization) { return &config.Company{Name: "Acme"}, nil }
	raw, err := json.Marshal(answer(t, none, "llm_runners", nil))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"declared":false`) {
		t.Errorf("a company with no providers.sandbox answers %s, want declared false, said", raw)
	}
}

type fakeCatalogue struct{}

func (fakeCatalogue) Provider(_ context.Context, provider string) (modelcatalog.Answer, error) {
	if provider == "nowhere" {
		return modelcatalog.Answer{}, modelcatalog.ErrUnknownProvider
	}
	return modelcatalog.Answer{Source: modelcatalog.SourceModelsDev, FetchedAt: pinned,
		Models: []modelcatalog.Model{{ID: "m-1", Name: "Model One"}}}, nil
}

// meeting is a source that answers only once its counterpart has been asked.
type meeting struct {
	fakeModels
	asked, other chan struct{}
}

func (m meeting) meet() {
	close(m.asked)
	<-m.other
}

func (m meeting) HarnessNames(ctx context.Context, harness string) ([]queries.ModelAliasRow, error) {
	m.meet()
	return m.fakeModels.HarnessNames(ctx, harness)
}

func (m meeting) Provider(ctx context.Context, provider string) (modelcatalog.Answer, error) {
	m.meet()
	return fakeCatalogue{}.Provider(ctx, provider)
}

// THE HARNESS AND THE CATALOGUE ARE ASKED AT ONCE: each can take seconds the
// first time, and one after the other they can outlast the page that asked.
//
// Mutation: wait for the harness before asking the catalogue, and neither answers.
func TestAModelStepAsksTheHarnessAndTheCatalogueAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness, catalogue := make(chan struct{}), make(chan struct{})
		names := []queries.ModelAliasRow{{ID: "opus", Name: "Opus", Model: "a-model-shipped-today"}}
		got := answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
			Catalogue: meeting{asked: catalogue, other: harness},
			Models: meeting{asked: harness, other: catalogue,
				fakeModels: fakeModels{names: map[string][]queries.ModelAliasRow{"claude-code": names}}},
		}, "llm_models", map[string]any{"harness": "claude-code"}).(queries.ModelsAnswer)
		if !slices.Equal(got.Aliases, names) || len(got.Models) != 1 {
			t.Errorf("the step was offered %+v, want both answers", got)
		}
	})
}

// A MODEL STEP IS OFFERED THE CATALOGUE'S MODELS, THE NAMES THE INSTALLED HARNESS
// ANSWERED AND THE VENDOR'S PAGE, and OpenCode its provider's models in its own
// grammar. A harness that could not be asked costs its names alone, said as why.
//
// Mutation: fail the question with the harness, or drop what it said, and a step
// loses the catalogue's list or cannot say what is missing.
func TestAModelStepIsOfferedTheCataloguesModels(t *testing.T) {
	t.Parallel()
	names := []queries.ModelAliasRow{{ID: "opus", Name: "Opus", Model: "a-model-shipped-today"}}
	s := queries.Sources{FleetTime: fleettime.New(nil, nil), Catalogue: fakeCatalogue{},
		Models: fakeModels{names: map[string][]queries.ModelAliasRow{"claude-code": names}}}
	got := answer(t, s, "llm_models", map[string]any{"harness": "claude-code"}).(queries.ModelsAnswer)
	if got.Provider != "anthropic" || got.Source != "models.dev" || len(got.Models) != 1 ||
		got.DocsURL == "" || !slices.Equal(got.Aliases, names) || got.AliasesReason != "" {
		t.Errorf("claude-code = %+v", got)
	}
	mute := s
	mute.Models = fakeModels{mute: errors.New("claude is not installed on this node")}
	got = answer(t, mute, "llm_models", map[string]any{"harness": "claude-code"}).(queries.ModelsAnswer)
	if len(got.Models) != 1 || got.Reason != "" || got.Aliases == nil || len(got.Aliases) != 0 ||
		got.AliasesReason != "claude is not installed on this node" {
		t.Errorf("claude-code with no harness to ask = %+v, want the catalogue's list and why no names", got)
	}
	got = answer(t, s, "llm_models", map[string]any{"harness": "opencode",
		"provider": "openrouter"}).(queries.ModelsAnswer)
	if got.Models[0].ID != "openrouter/m-1" {
		t.Errorf("opencode's model id = %q, want <provider>/<id>", got.Models[0].ID)
	}

	r := queries.NewRegistry()
	queries.Register(r, s)
	// EVERY BUILT-IN HARNESS IS ANSWERED: its own page and aliases, a catalogue
	// where one provider serves it, and Pi's provider's models in its grammar.
	got = answer(t, s, "llm_models", map[string]any{"harness": "grok"}).(queries.ModelsAnswer)
	if got.Provider != "xai" || len(got.Models) != 1 {
		t.Errorf("grok = %+v", got)
	}
	got = answer(t, s, "llm_models", map[string]any{"harness": "copilot"}).(queries.ModelsAnswer)
	if got.Source != "none" || got.Provider != "" || len(got.Models) != 0 || got.Reason == "" {
		t.Errorf("copilot = %+v, want no catalogue and a reason", got)
	}
	got = answer(t, s, "llm_models", map[string]any{"harness": "pi", "provider": "anthropic"}).(queries.ModelsAnswer)
	if got.Models[0].ID != "anthropic/m-1" {
		t.Errorf("pi's model id = %q, want <provider>/<id>", got.Models[0].ID)
	}
	for _, params := range []map[string]any{{"harness": "custom"}, {"harness": "nope"},
		{"harness": "opencode"}, {"harness": "pi"}, {}} {
		if _, err := r.Answer(everyGrant(t), "llm_models", params); !errors.Is(err, queries.ErrBadParams) {
			t.Errorf("%v = %v, want bad params", params, err)
		}
	}
	if _, err := r.Answer(everyGrant(t), "llm_models", map[string]any{"harness": "opencode",
		"provider": "nowhere"}); !errors.Is(err, queries.ErrUnknownProvider) {
		t.Errorf("an unknown provider = %v", err)
	}
}

// A DEVICE SIGN-IN IS READ BY ITS ID WHILE ITS RECORD LINGERS, and its
// approval names the revision it re-activated.
func TestADeviceSignInIsReadUntilItLapses(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	s := queries.Sources{DeviceSignIns: fakeDevices{{ID: id, Entry: "codex-review", Node: "node-a",
		Status: coord.DeviceApproved, StartedAt: fleetAt(-5 * time.Minute).Started(),
		ExpiresAt: fleetAt(0).DeadlineIn(10 * time.Minute), RevisionID: "r-9", Epoch: 42}},
		FleetTime: fleetAt(0)}
	got := asMap(t, answer(t, s, "llm_device_sign_in", map[string]any{"id": id.String()}))
	if got["status"] != "approved" || got["entry"] != "codex-review" {
		t.Errorf("answer = %v", got)
	}
	if reload, _ := got["reload"].(map[string]any); reload["revision_id"] != "r-9" || reload["epoch"] != float64(42) {
		t.Errorf("reload = %v", got["reload"])
	}
	s.FleetTime = fleetAt(time.Hour)
	r := queries.NewRegistry()
	queries.Register(r, s)
	if _, err := r.Answer(everyGrant(t), "llm_device_sign_in", map[string]any{"id": id.String()}); !errors.Is(err, queries.ErrNotFound) {
		t.Errorf("a lapsed record = %v, want not found", err)
	}
}

// A MODEL'S CHECK IS READ BY ITS ENTRY WHILE ITS RECORD ANSWERS, from any node:
// running until its deadline, lost past it with the node it was running on
// named, and ended with what it found or why it found nothing. A key with no
// check answering is not found, and no key is a bad question.
//
// Mutation: read a running check past its deadline as running, or drop an
// ended check's lines, and this is red.
func TestAModelsCheckIsReadByItsEntryFromAnyNode(t *testing.T) {
	t.Parallel()
	running := coord.ModelCheck{ID: uuid.New(), Entry: "sonnet", Node: "node-b", Smoke: true,
		StartedAt: fleetAt(-time.Minute).Started(), Deadline: fleetAt(0).DeadlineIn(2 * time.Minute), By: "jane.doe",
		ByKind: iam.ActorHuman}
	checks := fakeModelChecks{"sonnet": running}
	s := queries.Sources{ModelChecks: checks, FleetTime: fleetAt(0)}
	got := asMap(t, answer(t, s, "llm_check", map[string]any{"key": "sonnet"}))
	if got["state"] != "running" || got["node"] != "node-b" || got["ended_at"] != nil || got["check"] != nil ||
		got["failure"] != nil || got["smoke"] != true || got["by"] != "jane.doe" {
		t.Errorf("a running check = %v", got)
	}

	s.FleetTime = fleetAt(3 * time.Minute)
	got = asMap(t, answer(t, s, "llm_check", map[string]any{"key": "sonnet"}))
	if failure, _ := got["failure"].(string); got["state"] != "lost" || !strings.Contains(failure, "node-b") ||
		got["ended_at"] != nil {
		t.Errorf("a check past its deadline = %v, want it lost naming its node", got)
	}

	ended := running
	ended.EndedAt, ended.Answer = fleetAt(0).Started(), json.RawMessage(`{"ok":true,"lines":[{"check":"smoke","ok":true}]}`)
	checks["sonnet"] = ended
	got = asMap(t, answer(t, s, "llm_check", map[string]any{"key": "sonnet"}))
	check, _ := got["check"].(map[string]any)
	if lines, _ := check["lines"].([]any); got["state"] != "ended" || got["ended_at"] == nil || check["ok"] != true ||
		len(lines) != 1 || got["failure"] != nil {
		t.Errorf("an ended check = %v, want what it found", got)
	}
	failed := running
	failed.EndedAt, failed.Failure = fleetAt(0).Started(), "the node checking the model stopped before the check ended; check again"
	checks["sonnet"] = failed
	got = asMap(t, answer(t, s, "llm_check", map[string]any{"key": "sonnet"}))
	if got["state"] != "ended" || got["check"] != nil || got["failure"] != failed.Failure {
		t.Errorf("a check that ended finding nothing = %v, want why", got)
	}

	r := queries.NewRegistry()
	queries.Register(r, s)
	if _, err := r.Answer(everyGrant(t), "llm_check", map[string]any{"key": "opus"}); !errors.Is(err, queries.ErrNotFound) {
		t.Errorf("an entry with no check = %v, want not found", err)
	}
	if _, err := r.Answer(everyGrant(t), "llm_check", map[string]any{}); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("no key = %v, want bad params", err)
	}
	for _, state := range queries.ModelCheckStates {
		if !state.Valid() {
			t.Errorf("%s is not Valid", state)
		}
	}
	if queries.ModelCheckState("checking").Valid() {
		t.Error("a state the build never names is Valid")
	}
}

// THE ADMIN'S QUESTIONS ARE ADMIN'S, AND THE CONDITION IS EVERYBODY'S.
func TestTheModelQuestionsTakeTheirGrants(t *testing.T) {
	t.Parallel()
	s := modelSources(t, queries.StillLeases())
	s.Catalogue = fakeCatalogue{}
	r := queries.NewRegistry()
	queries.Register(r, s)
	for _, what := range []string{"llm_runners", "llm_models", "llm_device_sign_in", "llm_check"} {
		requiresExactly(t, r, what, iam.GrantAdmin)
	}
	if !r.PostureOf("llm_entries").IsEverybody() {
		t.Error("llm_entries is not everybody's")
	}
}

// THE MODELS ANSWER CARRIES NO MONEY, at any depth.
//
// The dashboard renders tokens and never a price (dashboard-design rule 19),
// and the Models screen is this answer's one reader: a `cost_usd` here is a
// figure the screen may not show, and a partial one, since one backend quotes
// a price and the rest do not. Usage is calls and tokens.
func TestTheModelsAnswerCarriesNoMoney(t *testing.T) {
	t.Parallel()
	s := modelSources(t, queries.StillLeases())
	r := queries.NewRegistry()
	queries.Register(r, s)
	admin := iam.WithPrincipal(t.Context(), iam.Principal{ID: uuid.New(), Login: "ops",
		Kind: iam.KindPerson, Stage: iam.StageActive, Grants: iam.AllGrants,
		ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour)})
	data, err := r.Answer(admin, "llm_entries", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch node := v.(type) {
		case map[string]any:
			for key, child := range node {
				lower := strings.ToLower(key)
				for _, money := range []string{"cost", "usd", "price", "priced", "spend", "dollar"} {
					if strings.Contains(lower, money) {
						t.Errorf("the models answer carries a money field at %s.%s", path, key)
					}
				}
				walk(path+"."+key, child)
			}
		case []any:
			for i, child := range node {
				walk(fmt.Sprintf("%s[%d]", path, i), child)
			}
		}
	}
	walk("$", tree)
	if !strings.Contains(string(raw), `"total_tokens"`) {
		t.Errorf("the answer lost its token usage: %s", raw)
	}
}

// THE MODELS SCREEN NAMES EVERY STATE A CHECK IS IN. The Test dialog and the
// wizard ask again while a check is running and stop on any other state; a
// state the engine adds that the page lacks is a check polled for ever, or one
// abandoned while it still runs.
func TestTheModelsScreenNamesEveryCheckState(t *testing.T) {
	t.Parallel()
	got, err := clientsource.Union(clientsource.Tree(t), "ModelCheckState")
	if err != nil {
		t.Fatal(err)
	}
	want := make([]string, 0, len(queries.ModelCheckStates))
	for _, state := range queries.ModelCheckStates {
		want = append(want, string(state))
	}
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Errorf("contract/models.ts ModelCheckState is %v, want exactly the engine's %v", got, want)
	}
}

// A MODEL'S WINDOW IS JUDGED ON THE STATUS BUCKET'S CLOCK AND SHOWN ON THE
// READER'S: each node's time left is carried from its row's stamp, the window
// with the most left is the entry's, and it is shown ending at the reader's now
// plus what is left. A node two hours ahead naming the latest Until is not the
// latest window, and once the bucket's clock passes both, the entry is ready
// whatever the writers' Untils still say.
//
// Mutation: judge Until against the reader's now, pick the latest by Until, or
// show the writer's Until, and this is red.
func TestAModelsWindowIsJudgedOnTheStatusBucketsClock(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	stamped := pinned.Add(-30 * time.Minute)
	fleet := coordmemory.NewFleet()
	fleet.Clock = func() time.Time { return stamped }
	recordsBeside.Store(backend, fleet)
	ahead, behind := pinned.Add(2*time.Hour), pinned.Add(-time.Hour)
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "default", SignIn: "token", Resolves: true,
			SittingOut: &coord.ModelSitOut{Until: ahead.Add(time.Hour), Since: ahead, Left: time.Hour, Window: "session"}},
	}})
	presentNode(t, backend, "node-b", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "default", SignIn: "token", Resolves: true,
			SittingOut: &coord.ModelSitOut{Until: behind.Add(90 * time.Minute), Since: behind, Left: 90 * time.Minute,
				Window: "weekly"}},
	}})
	stamped = pinned
	def := entryOf(t, answer(t, modelSources(t, backend), "llm_entries", nil).(queries.ModelEntriesAnswer), "default")
	if def.SittingOut == nil || def.SittingOut.Window != "weekly" || !def.SittingOut.Until.Equal(pinned.Add(time.Hour)) ||
		!slices.Equal(def.SittingOut.Nodes, []string{"node-a", "node-b"}) {
		t.Errorf("sitting_out = %+v, want node-b's weekly window, ending an hour from the reader's now, "+
			"and both nodes", def.SittingOut)
	}
	stamped = pinned.Add(time.Hour + time.Second)
	def = entryOf(t, answer(t, modelSources(t, backend), "llm_entries", nil).(queries.ModelEntriesAnswer), "default")
	if def.SittingOut != nil || def.Health == queries.HealthSittingOut {
		t.Errorf("past both windows on the bucket's clock, default = %s sitting out %+v, want neither",
			def.Health, def.SittingOut)
	}
}
