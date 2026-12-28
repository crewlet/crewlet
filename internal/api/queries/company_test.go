package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/observe"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// pinned is the clock these answers run on. Pinned because a lease countdown
// and a next-run projection are both measured against it.
var pinned = time.Date(2026, 8, 23, 16, 0, 0, 0, time.UTC)

// Nothing here is about which third-party apps the fixture names: the org block plus a
// per-seat identity is the shape these answers project, and every third-party app
// carries it identically.
const companyDoc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
      auth: {mode: api-key, api_key: "${K}"}
integrations:
  slack: {}
  gitlab:
    enabled: true
    url: https://gitlab.example.com
    signing_secret: "${GL}"
roles:
  - name: CEO
    handle: ceo
    llm: zulu
    integrations:
      slack:
        enabled: true
        bot_token: "${TOK}"
        signing_secret: "${SIGN}"
    schedules:
      - name: standup
        cron: "0 9 * * 1-5"
        task: Post the standup
  - name: CTO
    handle: cto
    llm: zulu
`

func company(t *testing.T) *config.Company {
	t.Helper()
	cfg, err := config.ParseCompany([]byte(companyDoc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return cfg
}

// answer runs one question against a registry built from these sources.
func answer(t *testing.T, s queries.Sources, what string, params map[string]any) any {
	t.Helper()
	if s.Now == nil {
		s.Now = func() time.Time { return pinned }
	}
	r := queries.NewRegistry()
	queries.Register(r, s)
	data, err := r.Answer(everyGrant(t), what, params)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return data
}

// everyGrant is a context carrying a credential that may ask anything.
//
// EVERY CASE HERE IS ABOUT AN ANSWER rather than about authority, so they all
// ask as a credential holding the ten and this says it once. The cases that
// ARE about authority build their own principal and name the grant they hold,
// which is the only place a test should be spelling one out.
func everyGrant(t *testing.T) context.Context {
	t.Helper()
	return iam.WithPrincipal(t.Context(), iam.Principal{
		ID: uuid.New(), Login: "token:test", Kind: iam.KindMachine,
		Stage: iam.StageActive, Grants: iam.AllGrants,
	})
}

// asMap round-trips an answer through JSON, which is what a client sees.
func asMap(t *testing.T, data any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	return out
}

// --- schedules -------------------------------------------------------------

func TestSchedulesProjectsWhatIsConfigured(t *testing.T) {
	t.Parallel()
	// COMPUTED from the org rather than stored, so a schedule an operator
	// just added shows immediately rather than after its first fire.
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
	}, "schedules", nil))

	rows, _ := body["schedules"].([]any)
	if len(rows) != 1 {
		t.Fatalf("%d schedules, want the one the company declares: %v", len(rows), body)
	}
	row, _ := rows[0].(map[string]any)
	if row["name"] != "standup" || row["cron"] != "0 9 * * 1-5" {
		t.Errorf("row = %v", row)
	}
	if runners, _ := row["runners"].([]any); len(runners) != 1 || runners[0] != "ceo" {
		t.Errorf("runners = %v, want the seat that owns the schedule", row["runners"])
	}
	// The history is present and empty, not absent: a reader must be able
	// to tell "nothing has fired" from "this answer has no history half".
	if _, present := body["recent_runs"]; !present {
		t.Error("the answer carries no recent_runs key at all")
	}
	// THE ENGINE'S DEFAULT CAP, so a form for a new schedule reads what an
	// empty time limit means rather than keeping a copy of the constant.
	if got, want := body["default_timeout_seconds"], float64(org.DefaultScheduleTimeout/time.Second); got != want {
		t.Errorf("default_timeout_seconds = %v, want the engine's %v", got, want)
	}
	if row["timeout_default"] != true {
		t.Errorf("a schedule with no cap of its own says timeout_default = %v, want true", row["timeout_default"])
	}
}

// A SCHEDULE THAT NAMES NO ZONE IS DESCRIBED ON THE COMPANY'S CLOCK, the one it
// fires on (ADR-0018) — the zone beside it and the next run worked out in it
// both. A row that said UTC while the tick fired on Tokyo would be a screen
// promising a standup nine hours from when it arrives.
func TestAZonelessScheduleIsDescribedOnTheCompanysClock(t *testing.T) {
	t.Parallel()
	cfg, err := config.ParseCompany([]byte(companyDoc + "timezone: Asia/Tokyo\n"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
	}, "schedules", nil))
	rows, _ := body["schedules"].([]any)
	if len(rows) != 1 {
		t.Fatalf("%d schedules, want one: %v", len(rows), body)
	}
	row, _ := rows[0].(map[string]any)
	if row["timezone"] != "Asia/Tokyo" {
		t.Errorf("the schedule is described in %v, want the company's clock Asia/Tokyo",
			row["timezone"])
	}
	// Sunday 23 August 16:00 UTC; the next weekday 09:00 in Tokyo (UTC+9)
	// is Monday the 24th at 00:00 UTC — not 09:00 UTC.
	if want := "2026-08-24T00:00:00Z"; row["next_run"] != want {
		t.Errorf("next run = %v, want %s — 09:00 on the company's clock", row["next_run"], want)
	}
}

// --- integrations ----------------------------------------------------------

func TestIntegrationsSaysHowEachSurfaceIsWired(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	byKind := map[string]map[string]any{}
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		byKind[entry["key"].(string)] = entry
	}
	for _, kind := range []string{"gitlab", "slack"} {
		if _, present := byKind[kind]; !present {
			t.Errorf("%s is configured and absent from the answer", kind)
		}
	}
	if _, present := byKind["jira"]; present {
		t.Error("an integration the company does not configure was reported")
	}
	// LISTED rather than counted: "which seats reach Slack" is the
	// question that follows "how many", and the answer is already in the
	// config. By HANDLE, which a reader can follow to the seat — a name is
	// prose two seats may share.
	seats, _ := byKind["slack"]["seats"].([]any)
	if len(seats) != 1 || seats[0] != "ceo" {
		t.Errorf("slack seats = %v, want the one seat with an app of its own",
			byKind["slack"]["seats"])
	}
}

func TestAMissingSecretIsReportedAsFalseNotAsAbsent(t *testing.T) {
	t.Parallel()
	// THREE-VALUED, and the third value is the point: null means this
	// surface uses no secret at all, false means a route is refusing every
	// delivery, and only an operator can tell those apart.
	cfg := company(t)
	cfg.Integrations.GitLab.SigningSecret = ""
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		if entry["key"] != "gitlab" {
			continue
		}
		present, ok := entry["secret_present"]
		if !ok {
			t.Fatal("the answer omits secret_present entirely")
		}
		if present != false {
			t.Fatalf("secret_present = %v, want false — the route is refusing "+
				"every delivery and that is not the same as using no secret", present)
		}
		return
	}
	t.Fatal("gitlab was not in the answer")
}

func TestASurfaceWithNoSecretReportsNull(t *testing.T) {
	t.Parallel()
	// Forge's app id is the JWT AUDIENCE, in every manifest the operator
	// installs, so the relay has no secret of its own at all. Reporting it as
	// a secret that is present would invite an operator to go looking for
	// the one they had not set.
	cfg := company(t)
	// SET DIRECTLY rather than parsed, because the assertion is about the
	// FIELD: the row is built from it, and it has to answer null however
	// the field got there.
	cfg.Integrations.ForgeAppID = "app-123"
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
	}, "integrations", nil))

	want := map[string]bool{"forge": false}
	rows, _ := body["integrations"].([]any)
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		kind, _ := entry["key"].(string)
		if _, wanted := want[kind]; !wanted {
			continue
		}
		want[kind] = true
		value, present := entry["secret_present"]
		if !present {
			t.Fatalf("%s OMITS secret_present, so \"uses no secret\" and "+
				"\"this build forgot to say\" are one answer", kind)
		}
		if value != nil {
			t.Fatalf("%s secret_present = %v, want null for a surface with no secret",
				kind, value)
		}
	}
	for kind, seen := range want {
		if !seen {
			t.Fatalf("%s was not in the answer", kind)
		}
	}
}

// --- fleet -----------------------------------------------------------------

func TestFleetReadsTheLeaseTable(t *testing.T) {
	t.Parallel()
	// /health answers about the node that served it, so behind a load
	// balancer a refresh tells a different story each time. The lease
	// table is the one place that knows which node holds what.
	backend := queries.StillLeases()
	claim := func(resource, owner string, meta map[string]any) {
		t.Helper()
		if _, _, err := backend.TryAcquire(t.Context(), resource, coord.AcquireOptions{
			Owner: owner, TTL: time.Minute, Meta: meta,
		}); err != nil {
			t.Fatal(err)
		}
	}
	claim(coord.NodeResource("node-a"), "node-a:1", map[string]any{
		"roles": []any{"seats", "workers"}, "labels": map[string]any{"zone": "eu"},
	})
	cfg := company(t)
	claim(seatLease(t, cfg, "ceo"), "node-a:1", nil)
	claim(coord.WorkerResource("scheduler"), "node-a:1", nil)

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, NodeID: "node-a",
		Company: companySource(t, cfg),
	}, "fleet", nil))

	nodes, _ := body["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("%d nodes, want 1: %v", len(nodes), body)
	}
	node, _ := nodes[0].(map[string]any)
	if node["id"] != "node-a" {
		t.Errorf("node = %v", node)
	}
	if node["seats"] != float64(1) {
		t.Errorf("the node holds %v seats, want 1", node["seats"])
	}
	if labels, _ := node["labels"].(map[string]any); labels["zone"] != "eu" {
		t.Errorf("labels = %v, want what the presence lease carries", node["labels"])
	}
	seats, _ := body["seats"].([]any)
	if len(seats) != 1 {
		t.Fatalf("%d seats, want 1", len(seats))
	}
	// Since when the node has held it — the lease's tenure start, which
	// is what "node-a · since 08:02" renders from.
	held, err := backend.Get(t.Context(), seatLease(t, cfg, "ceo"))
	if err != nil || held == nil {
		t.Fatalf("Get = (%v, %v)", held, err)
	}
	seat, _ := seats[0].(map[string]any)
	if want := held.AcquiredAt.Format(time.RFC3339Nano); seat["acquired_at"] != want {
		t.Errorf("acquired_at = %v, want the lease's tenure start %s", seat["acquired_at"], want)
	}
	if duties, _ := body["duties"].([]any); len(duties) != 1 {
		t.Errorf("%d duties, want 1", len(duties))
	}
	if body["this_node"] != "node-a" {
		t.Errorf("this_node = %v", body["this_node"])
	}
}

// EVERY ROW'S TIME LEFT IS THE STORE'S READING, whatever this node's clock says:
// the lease table's clock stands ninety seconds behind this node's, so each
// one-minute lease is past its deadline here, and each node, seat and duty row
// still has its minute (the coord package doc, "A lease a read hands out is the
// store's word"). A store whose clock cannot be read leaves every countdown out,
// never at 0, and keeps the rows.
//
// Mutation: hold a deadline against this node's clock in fleet, and every row
// reads 0; give an unreadable clock's rows 0, and they read it.
func TestEveryFleetRowsTimeLeftIsTheStoresReading(t *testing.T) {
	t.Parallel()
	behind := time.Now().Add(-90 * time.Second)
	backend := &coordmemory.Backend{Clock: func() time.Time { return behind }}
	cfg := company(t)
	for _, resource := range []string{coord.NodeResource("node-a"), seatLease(t, cfg, "ceo"),
		coord.WorkerResource("scheduler")} {
		if _, _, err := backend.TryAcquire(t.Context(), resource, coord.AcquireOptions{
			Owner: "node-a:1", TTL: time.Minute,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		coord coord.Backend
		want  any
	}{
		"read on the store's clock":          {coord: backend, want: float64(60)},
		"a store whose clock cannot be read": {coord: clocklessCoord{backend}},
	} {
		body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: tc.coord, NodeID: "node-a",
			Company: companySource(t, cfg), Now: time.Now}, "fleet", nil))
		for _, list := range []string{"nodes", "seats", "duties"} {
			rows, _ := body[list].([]any)
			if len(rows) != 1 {
				t.Fatalf("%s: %d %s, want 1: %v", name, len(rows), list, body)
			}
			got, present := rows[0].(map[string]any)["expires_in"]
			if present != (tc.want != nil) || got != tc.want {
				t.Errorf("%s: the %s row's expires_in is %v (present %v), want %v", name, list, got,
					present, tc.want)
			}
		}
	}
}

// clocklessCoord is a lease table whose listings answer and whose clock does
// not: a store blip between two of one answer's reads.
type clocklessCoord struct{ coord.Backend }

func (clocklessCoord) Now(context.Context, coord.Class) (time.Time, error) {
	return time.Time{}, coord.ErrUnavailable
}

// EACH NODE ROW SAYS WHAT ITS BROKER IS, off the node's own presence: a member,
// a leaf or a client — and `unknown` for a presence that does not say or names
// a kind this build does not know. Never an empty cell, and never a guess
// from the roles, which no longer imply it: a capacity seal counts an unknown
// as a member, and the Nodes screen marks it for that reason.
func TestFleetSaysWhatEachNodesBrokerIs(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	for id, meta := range map[string]map[string]any{
		"node-a":   {"roles": []any{"data", "seats"}, "broker": "member"},
		"sat-1":    {"roles": []any{"seats"}, "broker": "leaf"},
		"ext-1":    {"roles": []any{"data"}, "broker": "client"},
		"unk-1":    {"roles": []any{"data", "seats"}},
		"newer-1":  {"roles": []any{"seats"}, "broker": "observer"},
		"noroles1": nil,
	} {
		if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(id), coord.AcquireOptions{
			Owner: id + ":1", TTL: time.Minute, Meta: meta,
		}); err != nil {
			t.Fatal(err)
		}
	}
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, NodeID: "node-a",
		Company: companySource(t, cfg),
	}, "fleet", nil))
	got := map[string]any{}
	nodes, _ := body["nodes"].([]any)
	for _, n := range nodes {
		row, _ := n.(map[string]any)
		got[row["id"].(string)] = row["broker"]
	}
	want := map[string]any{"node-a": "member", "sat-1": "leaf", "ext-1": "client",
		"unk-1": "unknown", "newer-1": "unknown", "noroles1": "unknown"}
	for id, kind := range want {
		if got[id] != kind {
			t.Errorf("%s's row says broker %v, want %v (rows: %v)", id, got[id], kind, got)
		}
	}
}

func TestFleetNamesTheSeatsNoNodeCanRun(t *testing.T) {
	t.Parallel()
	// A seat pinned to a label no node carries is not "unclaimed yet", it
	// is unclaimable — and it stays that way until somebody changes the
	// config or starts a node that matches. A list of leases cannot say
	// that, because the seat has no lease to appear in.
	backend := queries.StillLeases()
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("node-a"),
		coord.AcquireOptions{Owner: "node-a:1", TTL: time.Minute, Meta: map[string]any{
			"roles": []any{"seats"}, "labels": map[string]any{"zone": "eu"},
		}}); err != nil {
		t.Fatal(err)
	}
	cfg := company(t)
	cfg.Roles[1].Placement = &config.RolePlacement{Labels: map[string]string{"zone": "us"}}

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, NodeID: "node-a",
		Company: companySource(t, cfg),
	}, "fleet", nil))

	unplaceable, _ := body["unplaceable"].([]any)
	if len(unplaceable) != 1 {
		t.Fatalf("unplaceable = %v, want the seat pinned to a zone no node has", unplaceable)
	}
	entry, _ := unplaceable[0].(map[string]any)
	if entry["handle"] != "cto" {
		t.Errorf("unplaceable = %v", entry)
	}
	// The constraint is the whole diagnosis, so it crosses the wire in the
	// shape the dashboard declares (protocol/types.ts, FleetPlacement): lower
	// case keys, and no key for a half the seat does not constrain.
	want := map[string]any{"labels": map[string]any{"zone": "us"}}
	if !reflect.DeepEqual(entry["placement"], want) {
		t.Errorf("unplaceable placement = %#v, want %#v", entry["placement"], want)
	}
}

func TestFleetNamesTheRolesNobodyIsRunning(t *testing.T) {
	t.Parallel()
	// A company whose workers role is unmanned still answers webhooks and
	// still runs turns; what it stops doing is every scheduled and
	// background duty, with no error anywhere. That silence is the whole
	// reason this is a field.
	backend := queries.StillLeases()
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("node-a"),
		coord.AcquireOptions{Owner: "node-a:1", TTL: time.Minute, Meta: map[string]any{
			"roles": []any{"seats"},
		}}); err != nil {
		t.Fatal(err)
	}
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, NodeID: "node-a",
		Company: companySource(t, cfg),
	}, "fleet", nil))

	unmanned, _ := body["unmanned_roles"].([]any)
	var names []string
	for _, role := range unmanned {
		names = append(names, role.(string))
	}
	// DATA IS NAMED TOO, and it is the gravest of the three: a fleet
	// whose only node runs seats holds no copy of the estate at all, so
	// every tracker and page tool on it fails.
	if want := []string{"data", "ingress", "workers"}; !slices.Equal(names, want) {
		t.Fatalf("unmanned = %v, want %v", names, want)
	}
}

// GIT IS UNMANNED ONLY WHERE THE COMPANY HOSTS CODE. A Gitlet node serves nothing
// for a company that does not set code.backend: gitlet, so a fleet whose nodes declare
// every other role is missing nothing — and the screen says so exactly as each
// node's own fleet_role_unmanned warning does, by the one rule both read
// (config.Company.NeedsRole).
//
// Mutation: list every role in the vocabulary no node runs, and the company
// hosting no code is told git is missing.
func TestFleetNamesGitletOnlyWhereCodeIsHosted(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("node-a"),
		coord.AcquireOptions{Owner: "node-a:1", TTL: time.Minute, Meta: map[string]any{
			"roles": []any{"data", "ingress", "seats", "workers"},
		}}); err != nil {
		t.Fatal(err)
	}
	for _, host := range []config.CodeBackend{config.CodeNone, config.CodeGitlet} {
		cfg := company(t)
		cfg.Code.Backend = host
		body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
			Coord: backend, NodeID: "node-a",
			Company: companySource(t, cfg),
		}, "fleet", nil))
		unmanned, _ := body["unmanned_roles"].([]any)
		var names []string
		for _, role := range unmanned {
			names = append(names, role.(string))
		}
		want := []string{}
		if host == config.CodeGitlet {
			want = []string{"gitlet"}
		}
		if !slices.Equal(names, want) {
			t.Errorf("code.backend %s: unmanned = %v, want %v", host, names, want)
		}
	}
}

// EVERY ANSWER SETTINGS DRAWS IS ADMIN'S.
//
// The rail's `guarded: true` on all five Admin destinations is presentation:
// only this registry refuses. `fleet` was once public, so an anonymous GET
// (`api.allow_anonymous_read`) read node ids, seat holders and lease epochs.
//
// The two here are the two this registry gates by these sources;
// Configuration's four are [TestTheConfigQueryIsAdmins] and Credentials is
// `/secrets`, a prefix guarded whole. Named rather than derived, because the
// screen-to-question mapping lives in each screen's `useQuery` call, across
// two languages; the registration check stops a name nothing registers
// passing as "gated".
func TestTheAdminWorkspacesAnswersAreAdmins(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord:   queries.StillLeases(),
		NodeID:  "node-a",
		Company: companySource(t, cfg),
	})
	for _, what := range []string{"fleet", "integrations"} {
		// REGISTERED AT ALL, first. A question this registry does not
		// hold answers ErrUnknown to everybody, which is not the same
		// fact and would make the assertion below vacuous.
		if !slices.Contains(r.Names(), what) {
			t.Errorf("%s is not registered, so this case asserts nothing about it", what)
			continue
		}
		// AND IT IS ADMIN'S. Both describe the DEPLOYMENT rather than the
		// company's work, so somebody who uses every app of the company
		// must not reach either.
		if got := r.PostureOf(what).Grant(); got != iam.GrantAdmin {
			t.Errorf("%s is an Admin answer the rail locks and requires %q, "+
				"which is not admin", what, got)
		}
		// AND SOMEBODY HOLDING EVERY APP IS ACTUALLY REFUSED, which is
		// what the declaration above is worth: asserting it alone would
		// pass on a registry that declared one and enforced nothing.
		narrow := iam.WithPrincipal(t.Context(), iam.Principal{
			ID: uuid.New(), Login: "token:reader", Kind: iam.KindMachine,
			Stage: iam.StageActive, Grants: iam.Apps,
		})
		if _, err := r.Answer(narrow, what, nil); !errors.Is(
			err, queries.ErrUnauthorized) {

			t.Errorf("%s answered %v to somebody holding every app, want an "+
				"authorization refusal", what, err)
		}
	}
}

// AN UNREACHABLE LEASE TABLE IS "ASK AGAIN", NOT "THE SERVER BROKE".
//
// The fleet question returned the coordination store's error as it came, so a
// store blip reached a client as `query_failed` and a 500: the code a screen
// gives up on, for a condition that clears in seconds. The reference promised
// a 503 the whole time. The coordination contract already says which failures
// are "could not reach the store", and that is the one the registry turns into
// ErrUnavailable.
func TestAnUnreachableLeaseTableIsUnavailableRatherThanFailed(t *testing.T) {
	t.Parallel()
	faulty := coordtest.NewFaulty(queries.StillLeases())
	faulty.Break(nil)
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: faulty, NodeID: "node-a"})

	_, err := r.Answer(everyGrant(t), "fleet", nil)
	if !errors.Is(err, queries.ErrUnavailable) {
		t.Fatalf("an unreachable lease table answered %v, want ErrUnavailable", err)
	}
	// The contract's own error survives underneath, for the log.
	if !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("the coordination error was replaced rather than wrapped: %v", err)
	}
}

// AND A COORDINATION FAILURE THAT IS NOT AN OUTAGE STAYS A FAILURE. A record
// the store returned and this build could not read will not read better in
// five seconds, and a Retry-After would send a screen round a loop.
func TestACoordinationFailureThatIsNotAnOutageIsNotRetried(t *testing.T) {
	t.Parallel()
	faulty := coordtest.NewFaulty(queries.StillLeases())
	faulty.Break(errors.New("lease record: unexpected end of JSON input"))
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: faulty})

	_, err := r.Answer(everyGrant(t), "fleet", nil)
	if err == nil {
		t.Fatal("a failed read answered successfully")
	}
	if errors.Is(err, queries.ErrUnavailable) {
		t.Errorf("a decode failure was reported as %v", queries.ErrUnavailable)
	}
}

func TestAQuestionWithNoSourceIsUnknownRatherThanEmpty(t *testing.T) {
	t.Parallel()
	// "Nothing here reads the lease table" and "the fleet is empty" are
	// different answers, and a dashboard that drew the second for the
	// first would report a company with no nodes that has several.
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil)})
	for _, what := range []string{
		"fleet", "schedules", "integrations", "executor_sessions",
		"config", "config_audit", "config_diff",
	} {
		if _, err := r.Answer(everyGrant(t), what, nil); err == nil {
			t.Errorf("%s answered from a registry with no source for it", what)
		}
	}
}

// --- the fleet's config columns --------------------------------------------

func TestFleetCarriesEachNodesConfigState(t *testing.T) {
	t.Parallel()
	// An epoch on its own is a number with nothing to compare it to, and a
	// node that STOPPED reporting is exactly the one an operator is
	// looking for — without the timestamp its stale row is
	// indistinguishable from one written a second ago.
	backend := queries.StillLeases()
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("node-a"),
		coord.AcquireOptions{Owner: "node-a:1", TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	plane := coordmemory.NewFleet()
	published, err := plane.Activate(t.Context(), coord.ActivationRequest{
		RevisionID: "rev-1", Payload: []byte("{}"), At: pinned, Origin: coord.RevisionOrigin{Author: "maya", AuthorKind: "operator", Source: "api", CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := plane.RecordApply(t.Context(), coord.NodeApply{
		NodeID: "node-a", Epoch: published.Epoch, RevisionID: "rev-1",
		Status: string(configplane.StatusOK), UpdatedAt: pinned,
	}); err != nil {
		t.Fatal(err)
	}

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, Plane: plane, NodeID: "node-a",
	}, "fleet", nil))

	if body["target_epoch"] != float64(published.Epoch) {
		t.Errorf("target_epoch = %v, want the activation pointer", body["target_epoch"])
	}
	nodes, _ := body["nodes"].([]any)
	node, _ := nodes[0].(map[string]any)
	if node["config_epoch"] != float64(published.Epoch) || node["config_status"] != "ok" {
		t.Errorf("config columns = %v", node)
	}
	reported, present := node["config_reported_at"]
	if !present {
		t.Fatal("the node's row omits config_reported_at, so a node that STOPPED " +
			"reporting is indistinguishable from one that reported a second ago")
	}
	if stamp, _ := reported.(string); stamp == "" {
		t.Errorf("config_reported_at = %v, want the stamp of its last report", reported)
	}
}

func TestAnUnreadableControlPlaneDoesNotBlankTheFleet(t *testing.T) {
	t.Parallel()
	// A fleet answer without the config column is still the answer to
	// "which node holds what", and refusing the whole view because one of
	// its columns is unreadable would blank the screen an operator opens
	// when nodes are dying.
	backend := queries.StillLeases()
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("node-a"),
		coord.AcquireOptions{Owner: "node-a:1", TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	// A plane that CANNOT be read, which is the case this covers: the
	// config column is unavailable while the lease view is fine.
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, Plane: brokenPlane{}, NodeID: "node-a",
	}, "fleet", nil))

	nodes, _ := body["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("the node list was lost with the config column: %v", body)
	}
	if body["target_epoch"] != float64(0) {
		t.Errorf("target_epoch = %v, want 0 when it cannot be read", body["target_epoch"])
	}
}

func TestAnUnreadableLeaseTableFailsTheFleetQuery(t *testing.T) {
	t.Parallel()
	// The other direction, and deliberately not symmetric: the lease table
	// IS the fleet. Answering an empty node list would report a company
	// with nothing running, which is the one thing this view must never
	// invent.
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord:  brokenCoord(errors.New("store down")),
		NodeID: "node-a",
	})
	if _, err := r.Answer(everyGrant(t), "fleet", nil); err == nil {
		t.Fatal("an unreadable lease table answered a fleet")
	}
}

// brokenCoord is a lease table that cannot be read.
func brokenCoord(err error) coord.Backend {
	faulty := coordtest.NewFaulty(queries.StillLeases())
	faulty.Break(err)
	return faulty
}

func TestASeatOnAnIngressOnlyNodeIsStillUnplaceable(t *testing.T) {
	t.Parallel()
	// The placement selector and the node's ROLE are different
	// constraints. A company whose only label-matching node is
	// ingress-only has a seat nothing will ever claim — and a check that
	// looked at labels alone would report it as merely unclaimed.
	backend := queries.StillLeases()
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("edge"),
		coord.AcquireOptions{Owner: "edge:1", TTL: time.Minute, Meta: map[string]any{
			"roles": []any{"ingress"}, "labels": map[string]any{"zone": "eu"},
		}}); err != nil {
		t.Fatal(err)
	}
	cfg := company(t)
	cfg.Roles[1].Placement = &config.RolePlacement{Labels: map[string]string{"zone": "eu"}}

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, NodeID: "edge",
		Company: companySource(t, cfg),
	}, "fleet", nil))

	unplaceable, _ := body["unplaceable"].([]any)
	if len(unplaceable) != 2 {
		t.Fatalf("unplaceable = %v, want both seats — the only node that matches "+
			"the label does not run seats", unplaceable)
	}
}

func TestASeatOnlyAWithdrawnNodeMatchesIsUnplaceable(t *testing.T) {
	t.Parallel()
	// A node that cannot serve its seats gives them all back and says so on
	// its presence row; its lease stays live. Every seat host stops counting
	// it as a home, and this view must reach the same verdict, or the seat
	// the hosts report unserved reads here as a moment rather than a fault.
	backend := queries.StillLeases()
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("node-a"),
		coord.AcquireOptions{Owner: "node-a:1", TTL: time.Minute, Meta: map[string]any{
			"roles": []any{"seats"}, "labels": map[string]any{"zone": "eu"},
			placement.WithdrawnKey: true,
		}}); err != nil {
		t.Fatal(err)
	}
	cfg := company(t)
	cfg.Roles[1].Placement = &config.RolePlacement{Labels: map[string]string{"zone": "eu"}}

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, NodeID: "node-a",
		Company: companySource(t, cfg),
	}, "fleet", nil))

	unplaceable, _ := body["unplaceable"].([]any)
	if len(unplaceable) != 2 {
		t.Fatalf("unplaceable = %v, want both seats — the only node that matches "+
			"has withdrawn from placement", unplaceable)
	}
}

func TestASeatThatIsHeldIsNotReportedUnplaceable(t *testing.T) {
	t.Parallel()
	// The case that makes the claimed check load-bearing: an operator
	// NARROWS a placement while the seat is still held by the node that
	// took it under the old one. The seat is placed — it is running right
	// now — and reporting it as unplaceable would send somebody looking
	// for a fault that does not exist.
	backend := queries.StillLeases()
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("node-a"),
		coord.AcquireOptions{Owner: "node-a:1", TTL: time.Minute, Meta: map[string]any{
			"roles": []any{"seats"}, "labels": map[string]any{"zone": "eu"},
		}}); err != nil {
		t.Fatal(err)
	}
	cfg := company(t)
	if _, _, err := backend.TryAcquire(t.Context(), seatLease(t, cfg, "cto"),
		coord.AcquireOptions{Owner: "node-a:1", TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	cfg.Roles[1].Placement = &config.RolePlacement{Labels: map[string]string{"zone": "us"}}

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, NodeID: "node-a",
		Company: companySource(t, cfg),
	}, "fleet", nil))

	for _, entry := range body["unplaceable"].([]any) {
		row, _ := entry.(map[string]any)
		if row["handle"] == "cto" {
			t.Fatalf("a seat that is HELD right now was reported unplaceable: %v", row)
		}
	}
}

// A NODE'S LIVE STATE REACHES ITS PEERS on the presence heartbeat, which is
// what makes the fleet view answer "where is the work" from any node rather
// than only from the one that served the request.
func TestFleetCarriesEachNodesOwnLiveStatus(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	claim := func(resource, owner string, meta map[string]any) {
		t.Helper()
		if _, _, err := backend.TryAcquire(t.Context(), resource, coord.AcquireOptions{
			Owner: owner, TTL: time.Minute, Meta: meta,
		}); err != nil {
			t.Fatal(err)
		}
	}
	claim(coord.NodeResource("node-a"), "node-a:1", map[string]any{
		"roles": []any{"seats"},
		coord.StatusKey: coord.NodeStatus{
			InFlight: 4, Posture: "shed",
		}.Meta(),
	})
	// A peer whose beat carried no status: its status hook did not answer
	// within its share of the beat, so the heartbeat published the
	// placement half alone.
	claim(coord.NodeResource("node-b"), "node-b:1", map[string]any{
		"roles": []any{"ingress"},
	})

	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, NodeID: "node-a",
		Company: companySource(t, cfg),
	}, "fleet", nil))

	nodes, _ := body["nodes"].([]any)
	if len(nodes) != 2 {
		t.Fatalf("%d nodes, want 2: %v", len(nodes), body)
	}
	a, _ := nodes[0].(map[string]any)
	if a["in_flight"] != float64(4) || a["posture"] != "shed" {
		t.Errorf("node-a = %v", a)
	}
	if a["draining"] != false {
		t.Errorf("node-a draining = %v, want an explicit false", a["draining"])
	}

	// ABSENT IS NOT ZERO. A confident 0 would draw an idle row for a
	// process that is simply not saying, which is the one thing this
	// surface must never do.
	b, _ := nodes[1].(map[string]any)
	if _, present := b["in_flight"]; present {
		t.Errorf("a node that published no status reported %v in flight", b["in_flight"])
	}
	if _, present := b["posture"]; present {
		t.Errorf("a node that published no status reported a posture: %v", b)
	}
}

// unreadRecords are the fleet's status records where the store does not answer
// for them.
type unreadRecords struct{ queries.NodeStatusReader }

func (unreadRecords) NodeStatusRecords(context.Context, coord.NodeStatusRead) ([]coord.NodeStatusRecord, error) {
	return nil, errors.New("the store did not answer")
}

// claimNode has the node id hold its presence as owner, running seats.
func claimNode(t *testing.T, backend coord.Backend, id, owner string) {
	t.Helper()
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(id), coord.AcquireOptions{
		Owner: owner, TTL: time.Minute, Meta: map[string]any{"roles": []any{"seats"}},
	}); err != nil {
		t.Fatal(err)
	}
}

// WHAT A MACHINE IS DOING IS ITS NODE'S WORD, under the presence it holds now: a
// record its last incarnation wrote is not this one's, a node with none is not
// saying, and records that cannot be read cost the rows their machines alone.
//
// Mutation: count a record at any epoch, send a node not saying as null, or
// fail the answer with the records, and this is red.
func TestFleetCarriesWhatEachNodesMachineIsDoing(t *testing.T) {
	t.Parallel()
	backend, records := queries.StillLeases(), coordmemory.NewFleet()
	for _, id := range []string{"node-a", "node-b", "node-c"} {
		claimNode(t, backend, id, id+":1")
	}
	first := epochs(t, backend)
	for _, id := range []string{"node-a", "node-b"} {
		if err := coordtest.PutNodeStatus(t.Context(), records, coord.NodeStatusRecord{Node: id, Epoch: first[id],
			At: pinned, Machine: &machine.Reading{At: pinned, CPU: &machine.CPU{Cores: 8, Used: new(2.0)}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if gone, err := backend.Release(t.Context(), coord.NodeResource("node-b"), "node-b:1", first["node-b"]); err != nil || !gone {
		t.Fatalf("premise: node-b gave up its presence: %v, %v", gone, err)
	}
	claimNode(t, backend, "node-b", "node-b:2")
	if again := epochs(t, backend); again["node-b"] == first["node-b"] {
		t.Fatalf("premise: a restarted node-b holds its presence at epoch %d again", first["node-b"])
	}

	says := func(from queries.NodeStatusReader) map[string]any {
		body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
			Coord: backend, NodeStatuses: from, NodeID: "node-a"}, "fleet", nil))
		out := map[string]any{}
		for _, n := range body["nodes"].([]any) {
			node, _ := n.(map[string]any)
			reading, said := node["machine"]
			if !said {
				reading = "not saying"
			}
			out[node["id"].(string)] = reading
		}
		return out
	}
	busy := map[string]any{"at": "2026-08-23T16:00:00Z",
		"cpu": map[string]any{"cores": 8.0, "limited": false, "used": 2.0}}
	if got, want := says(records), map[string]any{"node-a": busy, "node-b": "not saying",
		"node-c": "not saying"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the machines are %v, want %v", got, want)
	}
	if got, want := says(unreadRecords{records}), map[string]any{"node-a": "not saying", "node-b": "not saying",
		"node-c": "not saying"}; !reflect.DeepEqual(got, want) {
		t.Errorf("with the records unread the machines are %v, want every node, none saying", got)
	}
}

// WHAT THE BOXES ON KUBERNETES USE IS THE FLEET'S AND NO NODE'S, so it is beside the
// rows, as the live node that counts them read it last: of two that say it while their
// duty moves, the newer. A fleet where none does says nothing of them.
//
// Mutation: take the older, count one a node's last incarnation wrote, or send null
// where there is none, and this is red.
func TestFleetCarriesWhatTheBoxesOnKubernetesUse(t *testing.T) {
	t.Parallel()
	backend, records := queries.StillLeases(), coordmemory.NewFleet()
	for _, id := range []string{"node-a", "node-b", "node-c"} {
		claimNode(t, backend, id, id+":1")
	}
	left := epochs(t, backend)["node-c"]
	if gone, err := backend.Release(t.Context(), coord.NodeResource("node-c"), "node-c:1", left); err != nil || !gone {
		t.Fatalf("premise: node-c gave up its presence: %v, %v", gone, err)
	}
	claimNode(t, backend, "node-c", "node-c:2")
	held := epochs(t, backend)
	count := func(node string, epoch int64, after time.Duration, runs int) {
		t.Helper()
		if err := coordtest.PutNodeStatus(t.Context(), records, coord.NodeStatusRecord{Node: node, Epoch: epoch,
			At: pinned, BoxPods: &coord.BoxPods{At: pinned.Add(after), Runs: runs,
				Quota: &coord.BoxQuota{Pods: &coord.QuotaTaken{Used: float64(runs), Hard: 8}}}}); err != nil {
			t.Fatal(err)
		}
	}
	says := func(from queries.NodeStatusReader) any {
		body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
			Coord: backend, NodeStatuses: from, NodeID: "node-a"}, "fleet", nil))
		if rows := body["nodes"].([]any); len(rows) != 3 {
			t.Fatalf("the answer has %d nodes, want every one", len(rows))
		}
		pods, said := body["box_pods"]
		if !said {
			return "nothing"
		}
		return pods
	}
	if got := says(records); got != "nothing" {
		t.Errorf("a fleet counting no boxes on Kubernetes says %v of them, want nothing", got)
	}
	count("node-a", held["node-a"], 15*time.Second, 3)
	count("node-b", held["node-b"], 0, 2)
	count("node-c", left, time.Minute, 9)
	want := map[string]any{"at": "2026-08-23T16:00:15Z", "runs": 3.0, "checks": 0.0, "questions": 0.0, "measured": 0.0,
		"quota": map[string]any{"pods": map[string]any{"used": 3.0, "hard": 8.0}}}
	if got := says(records); !reflect.DeepEqual(got, want) {
		t.Errorf("the boxes on Kubernetes are %v,\nwant the newer reading of the two: %v", got, want)
	}
	if got := says(unreadRecords{records}); got != "nothing" {
		t.Errorf("with the records unread the answer says %v, want nothing", got)
	}
}

// WHAT A SEAT'S RUNS OF LATE USED IS ON ITS ROW, those of the last week: the most any
// used, and the average of those that have one. A figure read of none of them is
// absent, never zero. A seat with none in the week says nothing, and records that
// cannot be read cost the rows this alone.
//
// Mutation: count a run of any age, average over the runs with no average too, or send
// a figure nobody read, and this is red.
func TestFleetCarriesWhatEachSeatsLastRunsUsed(t *testing.T) {
	t.Parallel()
	backend, records := queries.StillLeases(), coordmemory.NewFleet()
	busy, unread, quiet, fresh := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, seat := range []uuid.UUID{busy, unread, quiet, fresh} {
		if _, _, err := backend.TryAcquire(t.Context(), coord.SeatResource(seat),
			coord.AcquireOptions{Owner: "node-a:1", TTL: time.Minute}); err != nil {
			t.Fatal(err)
		}
	}
	for seat, runs := range map[uuid.UUID][]coord.BoxUse{
		busy: {{CPUMillicores: 9000, MemoryMiB: 9000, At: pinned.Add(-8 * 24 * time.Hour)},
			{CPUMillicores: 3900, CPUAverageMillicores: 1200, MemoryMiB: 512, At: pinned.Add(-time.Hour)},
			{CPUMillicores: 500, CPUAverageMillicores: 400, MemoryMiB: 3072, At: pinned.Add(-time.Minute)},
			{MemoryMiB: 64, At: pinned}},
		unread: {{MemoryMiB: 64, At: pinned}},
		quiet:  {{CPUMillicores: 9000, MemoryMiB: 9000, At: pinned.Add(-8 * 24 * time.Hour)}},
	} {
		if err := records.PutSeatBoxUse(t.Context(), coord.SeatBoxUse{Seat: seat, Boxes: runs}); err != nil {
			t.Fatal(err)
		}
	}
	says := func(uses queries.SeatUseLister) map[string]any {
		body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: backend,
			SeatUses: uses, NodeID: "node-a", Now: func() time.Time { return pinned }}, "fleet", nil))
		out := map[string]any{}
		for _, s := range body["seats"].([]any) {
			seat, _ := s.(map[string]any)
			used, said := seat["last_runs"]
			if !said {
				used = "not saying"
			}
			out[seat["handle"].(string)] = used
		}
		return out
	}
	want := map[string]any{quiet.String(): "not saying", fresh.String(): "not saying",
		unread.String(): map[string]any{"count": 1.0, "most_memory_bytes": 64.0 * (1 << 20)},
		busy.String(): map[string]any{"count": 3.0, "cores": 0.8, "most_cores": 3.9,
			"most_memory_bytes": 3072.0 * (1 << 20)}}
	if got := says(records); !reflect.DeepEqual(got, want) {
		t.Errorf("the seats' last runs are %v, want %v", got, want)
	}
	want[busy.String()], want[unread.String()] = "not saying", "not saying"
	if got := says(unreadUses{}); !reflect.DeepEqual(got, want) {
		t.Errorf("with the records unread the seats say %v, want every seat, none saying", got)
	}
}

// unreadUses are the seats' box uses where the store does not answer for them.
type unreadUses struct{}

func (unreadUses) ListSeatBoxUses(context.Context) ([]coord.SeatBoxUse, error) {
	return nil, errors.New("the store did not answer")
}

// CONFIGURED IS NOT ROUTED, and the answer says which.
//
// A third-party app's webhook route verifies and stores deliveries as soon as its
// config block is present; whether one then wakes a seat needs a parser, and
// this build has parsers for three of the seven. Without this field the two
// render identically — configured, secret present, deliveries arriving — so
// a tracker ingesting hundreds of events that reach nobody looks exactly like
// one that works.
func TestIntegrationsTellsRoutedFromMerelyConfigured(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
		// The engine names gitlab and nothing else, so slack is the
		// configured-but-unrouted side of the comparison.
		Routed: func(context.Context) []string { return []string{"gitlab"} },
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	byKind := map[string]map[string]any{}
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		byKind[entry["key"].(string)] = entry
	}
	if got := byKind["gitlab"]["routes"]; got != true {
		t.Errorf("gitlab routes = %v, want true", got)
	}
	if got := byKind["slack"]["routes"]; got != false {
		t.Errorf("slack routes = %v, want false — a surface the engine "+
			"registered no parser for ingests and wakes nobody, and that is "+
			"the whole point of the field", got)
	}
}

// CONFIGURED IS NOT RESOLVED EITHER, and the answer says which.
//
// A secret lives in the config as a ${VAR}. secret_present says an operator
// wrote one down; only this process knows what it resolved to. The gap is
// the failure that hides everywhere else: an unset variable renders as a
// secret present, the third-party app's settings page shows a healthy hook, and the
// route answers 503 to every delivery with nothing naming the variable.
func TestIntegrationsTellsAResolvedSecretFromAConfiguredOne(t *testing.T) {
	t.Parallel()
	// Its own document rather than the shared fixture: the comparison needs
	// two secret-bearing surfaces, one resolved and one not.
	cfg, err := config.ParseCompany([]byte(`
name: Acme
integrations:
  gitlab: {enabled: true, url: https://gitlab.example.com, signing_secret: "${GL}"}
  jira: {url: https://jira.example.com, token: t, webhook_secret: "${JR}"}
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
		// The engine resolved gitlab's secret and not jira's — which is
		// exactly what an unset ${VAR} on one of them looks like.
		Verifiable: func(context.Context) []string { return []string{"gitlab"} },
	}, "integrations", nil))

	byKind := map[string]map[string]any{}
	rows, _ := body["integrations"].([]any)
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		byKind[entry["key"].(string)] = entry
	}
	if got := byKind["gitlab"]["secret_usable"]; got != true {
		t.Errorf("gitlab secret_usable = %v, want true", got)
	}
	if got := byKind["jira"]["secret_present"]; got != true {
		t.Errorf("jira secret_present = %v — the fixture must configure one, "+
			"or the comparison below proves nothing", got)
	}
	if got := byKind["jira"]["secret_usable"]; got != false {
		t.Errorf("jira secret_usable = %v, want false — its secret is written "+
			"down and this process could not resolve it, which is a route "+
			"refusing every delivery", got)
	}
}

// AND A NODE THAT HAS RESOLVED NOTHING YET DOES NOT GUESS.
func TestANodeThatCannotSayWhatResolvedAnswersNull(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
		// No Verifiable: the shape of a node whose engine has not started
		// its notification service yet.
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		usable, present := entry["secret_usable"]
		if !present {
			t.Fatalf("%v omits secret_usable entirely; null and absent are "+
				"different to a client", entry["key"])
		}
		if usable != nil {
			t.Fatalf("%v secret_usable = %v, want null — this process cannot "+
				"resolve anything, which is not a claim that the secret failed",
				entry["key"], usable)
		}
	}
}

// NOT KNOWING IS NOT KNOWING NOTHING.
//
// A node whose notification service has not started cannot say which parsers
// registered, so it answers null rather than false. Reporting false would tell
// an operator their integrations are broken over a window that closes on its
// own.
func TestANodeThatCannotSayWhatRoutesAnswersNull(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
		// No Routed: nothing has registered a parser yet.
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		routes, present := entry["routes"]
		if !present {
			t.Fatalf("%v omits routes entirely; null and absent are different "+
				"to a client, and this must be null", entry["key"])
		}
		if routes != nil {
			t.Fatalf("%v routes = %v, want null — this process cannot see an "+
				"engine, which is not the same as nothing routing",
				entry["key"], routes)
		}
	}
}

// AN ENGINE THAT ROUTES NOTHING SAYS SO, rather than reading as unknown.
//
// The empty-but-not-nil case: notifications started and no third-party app registered.
// That is a real measurement and must not collapse into "cannot say".
func TestAnEngineRoutingNothingIsNotUnknown(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
		Routed:  func(context.Context) []string { return []string{} },
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		if got := entry["routes"]; got != false {
			t.Fatalf("%v routes = %v, want false — the engine answered, and "+
				"its answer was that nothing routes", entry["key"], got)
		}
	}
}

// THE ROOM READS WHAT THIS ANSWER SENDS.
//
// This reads the FIELD NAMES out of the client's own declarations (the row,
// the answer, the reconcile report and its findings, in
// `contract/integrations.ts`) and holds the answer to each in both directions
// ([holdShape]); each side was otherwise checked only against its own idea of
// the other.
//
// It reads the SOURCE, never build output, and a missing declaration is FATAL:
// a skip here once certified nothing while reporting a pass ([rooms_test.go]
// records the same bug). Interfaces are found by NAME through
// [clientsource.Interface], by TYPE rather than access sites.
func TestTheIntegrationsRoomReadsWhatThisAnswerSends(t *testing.T) {
	t.Parallel()

	// EVERY third-party app, because the per-integration detail fields (url,
	// seats) only appear on the rows that have them: a fixture missing one
	// reports its field as a mismatch that is really a gap in the fixture.
	// And ONE RECONCILE REPORT whose finding carries everything a finding can
	// — a remedy and a list of subjects are both conditional — because the
	// report and its findings are shapes the room reads too.
	cfg := company(t)
	cfg.Integrations.Jira = &config.Jira{
		URL: "https://jira.example.com", Token: "t", WebhookSecret: "jr",
	}
	// AND A CONNECTION TO A MODULE'S PRODUCT, the one row that names all three: its module,
	// the product and its title.
	suite, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.InstalledSuite +
		"integrations: {suite: {}, suite_ads: {base: suite}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Modules, cfg.Integrations.Connections = suite.Modules, suite.Integrations.Connections
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Suite()}); err != nil {
		t.Fatal(err)
	}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
		Routed:  func(context.Context) []string { return []string{"gitlab"} },
		Reconciles: func(context.Context) []integration.State {
			return []integration.State{{
				Kind: integration.KindGitLab,
				Report: integration.Report{
					Phase: integration.PhaseDegraded, Actor: integration.ActorAdmin,
					Detail:    "2 seats need maintainer on api-gateway",
					ActionURL: "https://gitlab.example.com/api-gateway/-/settings",
				},
				Findings: []integration.Finding{{
					// An agent's own, so `seat` is sent.
					Kind: integration.FindingGrantShort, Subject: "ceo", Seat: true,
					Detail:    "2 seats need maintainer on api-gateway",
					Remedy:    "grant maintainer on api-gateway",
					ActionURL: "https://gitlab.example.com/api-gateway/-/project_members",
					Subjects:  []string{"ceo", "cto"},
					// A list its record cut, so `subjects_omitted` is sent.
					SubjectsOmitted: 3,
				}, {
					// The one kind with a date, so `expires_at` is sent, and
					// an advisory, so it carries the lead the notes list sets.
					Kind:      integration.FindingCredentialExpiring,
					Subject:   "integrations.gitlab.provisioning.admin_token",
					Title:     "Admin token expires soon",
					Detail:    "the group Owner token expires on 2026-10-01",
					ExpiresAt: pinned.Add(5 * 24 * time.Hour),
				}},
				// A record cut to fit, so every count of what it left out is sent.
				FindingsRecord: integration.FindingsRecord{Omitted: 2, SeatOmitted: 1, WordsOmitted: 3},
				Outcome:        integration.OutcomeBlocked,
				Attempts:       2,
				LastError:      "403 from /projects/api-gateway/members",
				LastAttemptAt:  pinned.Add(-time.Minute),
				NextAttemptAt:  pinned.Add(time.Minute),
			}}
		},
	}, "integrations", nil))

	rows := rowsOf(t, body["integrations"])
	holdShape(t, "IntegrationsAnswer", []map[string]any{body}, false)
	// OPEN, because the interface is: a row's per-surface detail (`url`,
	// `seats`, `org_id`, …) rides its index signature, and which of them a
	// row carries depends on the surface.
	holdShape(t, "IntegrationRow", rows, true)

	var reports, findings []map[string]any
	for _, row := range rows {
		if report, ok := row["reconcile"].(map[string]any); ok {
			reports = append(reports, report)
			findings = append(findings, rowsOf(t, report["findings"])...)
		}
	}
	holdShape(t, "ReconcileStatus", reports, false)
	holdShape(t, "ReconcileFinding", findings, false)
	// AND THE ROLL-UP, one per tool, which is what a card's header draws.
	holdShape(t, "IntegrationTool", rowsOf(t, body["tools"]), false)
}

// EVERY TOOL IS ROLLED UP BY THE ENGINE, from the rows beside it.
//
// The answer carries one roll-up per catalogue tool whether or not the company
// configured it, so a screen never invents a state for a missing one; and the
// roll-up is taken from the same values the rows carry, so the header of a card
// cannot disagree with the row it names. Slack is the case that needs the
// build's own answer about which surfaces a pass converges: without it an
// unreported Slack would read "connecting" for as long as it was configured.
func TestTheIntegrationsAnswerRollsEveryToolUp(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	cfg.Integrations.SSH = &config.SSH{Enabled: true}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
		Converges: func(kind integration.Kind) bool {
			return kind != integration.KindSlack
		},
		Reconciles: func(context.Context) []integration.State {
			return []integration.State{{
				Kind:   integration.KindGitLab,
				Report: integration.Report{Phase: integration.PhaseReady},
				Findings: []integration.Finding{{
					Kind:      integration.FindingCredentialExpiring,
					Detail:    "the group Owner token expires on 2026-10-01",
					ExpiresAt: pinned.Add(5 * 24 * time.Hour),
				}},
				Outcome: integration.OutcomeSettled,
			}}
		},
	}, "integrations", nil))

	tools := map[string]map[string]any{}
	var order []string
	for _, tool := range rowsOf(t, body["tools"]) {
		key, _ := tool["key"].(string)
		tools[key] = tool
		order = append(order, key)
	}
	var want []string
	for _, tool := range integration.Tools {
		want = append(want, tool.Key)
	}
	if !slices.Equal(order, want) {
		t.Fatalf("the answer rolls up %v, want every catalogue tool in order %v", order, want)
	}
	for key, state := range map[string]string{
		// Ready, and a credential about to lapse: a person's deadline.
		"gitlab": "attention",
		// Configured, and no pass converges it: judged on its ingress,
		// which nothing here says is broken.
		"slack": "connected",
		// Configured, a pass converges it, and it has not reported yet.
		"ssh": "not_connected",
		// Nothing configured.
		"aws": "not_in_use",
	} {
		if got := tools[key]["state"]; got != state {
			t.Errorf("%s rolled up as %v, want %s (%v)", key, got, state, tools[key])
		}
	}
	if got := tools["gitlab"]["label"]; got != "Credential expiring" {
		t.Errorf("gitlab's label = %v, want the expiry named", got)
	}
}

// A CONNECTION TO A MODULE'S PRODUCT says which, and is called what the product is.
func TestIntegrationsNamesTheProductAConnectionIsTo(t *testing.T) {
	t.Parallel()
	cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.InstalledSuite +
		"integrations: {suite: {}, suite_ads: {base: suite}, ads_eu: {base: suite, product: suite_mail}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Suite()}); err != nil {
		t.Fatal(err)
	}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, cfg)}, "integrations", nil))
	got := map[string]string{}
	for _, row := range rowsOf(t, body["integrations"]) {
		got[row["key"].(string)] = fmt.Sprint(row["module"], " ", row["product"], " ", row["title"])
	}
	if want := map[string]string{
		"suite": "suite <nil> Acme Suite", "suite_ads": "suite suite_ads Acme Ads", "ads_eu": "suite suite_mail Acme Mail",
	}; !maps.Equal(got, want) {
		t.Errorf("the rows are %v, want %v", got, want)
	}
}

// A MODULE STANDS IN THE LIST BESIDE WHAT THE ENGINE HAS ITSELF: each
// connection as a row, and each installed module as a tool, connected or not.
// One whose package this node has not read is there by its name, and nothing is
// said of where its deliveries go.
func TestIntegrationsListsTheCompanysModules(t *testing.T) {
	t.Parallel()
	other := strings.ReplaceAll(moduletest.Digest, "1", "2")
	cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed +
		`  unread: {source: ghcr.io/acme/unread, version: 1.0.0, digest: "` + other + `"}` +
		"\nintegrations: {desk_eu: {module: desk}, unread: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Desk}); err == nil {
		t.Fatal("a package no node has was read")
	}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company:    companySource(t, cfg),
		Routed:     func(context.Context) []string { return []string{"desk_eu"} },
		Verifiable: func(context.Context) []string { return []string{"desk_eu"} },
		Converges:  func(kind integration.Kind) bool { return kind == "desk_eu" },
		Reconciles: func(context.Context) []integration.State {
			return []integration.State{{Kind: "desk_eu", Module: "desk", Endpoint: "https://crewlet.example.com",
				Report: integration.Report{Phase: integration.PhaseReady}, Outcome: integration.OutcomeSettled}}
		},
	}, "integrations", nil))

	rows := map[string]map[string]any{}
	for _, row := range rowsOf(t, body["integrations"]) {
		rows[row["key"].(string)] = row
	}
	if len(rows) != 2 {
		t.Fatalf("the rows are %v, want one for each connection and none for a module nobody connected", rows)
	}
	for key, want := range map[string]any{
		"module": "desk", "title": "Acme Desk", "version": "1.0.0", "inbound_path": "/webhooks/desk_eu", "routes": true,
		"secret_present": true, "secret_usable": true,
	} {
		if got := rows["desk_eu"][key]; got != want {
			t.Errorf("the connection's %s is %v, want %v", key, got, want)
		}
	}
	for key, want := range map[string]any{"module": "unread", "title": nil, "inbound_path": nil, "routes": nil} {
		if got := rows["unread"][key]; got != want {
			t.Errorf("the unread module's %s is %v, want %v", key, got, want)
		}
	}
	tools := map[string]string{}
	for _, tool := range rowsOf(t, body["tools"])[len(integration.Tools):] {
		tools[tool["key"].(string)] = fmt.Sprint(tool["state"])
	}
	if want := map[string]string{
		"desk": "not_in_use", "desk_eu": "connected", "unread": "connected",
	}; !maps.Equal(tools, want) {
		t.Errorf("the modules roll up as %v, want %v", tools, want)
	}
}

// A MODULE'S SECRET IS SAID AS EVERY OTHER'S IS: one the document holds is
// present once it is written there, whether or not it resolved, and one the
// engine makes is present once the node holds it.
func TestAModulesDeliverySecretIsSaidWhereItStands(t *testing.T) {
	t.Parallel()
	inDocument := strings.NewReplacer(
		"    signing_secret: {secret: true, make: token}\n", "",
		`secret: "{company.signing_secret}"`, `secret: "{company.key}"`).Replace(moduletest.Desk)
	besideAgents := strings.NewReplacer(
		"webhook:\n  steps:\n", "webhook:\n  address: [agent, company]\n  steps:\n   agent: [Add its address.]\n   company:\n",
		`secret: "{company.key}"`, `secret: {agent: "{agent.token}", company: "{company.key}"}`).Replace(inDocument)
	for name, c := range map[string]struct {
		file, settings  string
		verifiable      []string
		present, usable any
	}{
		"made, and held":             {moduletest.Desk, "{}", []string{"desk"}, true, true},
		"made, and not held":         {moduletest.Desk, "{}", []string{}, false, false},
		"made, and nobody can say":   {moduletest.Desk, "{}", nil, nil, nil},
		"written, and resolved":      {inDocument, `{key: "${DESK_KEY}"}`, []string{"desk"}, true, true},
		"written, and unset":         {inDocument, `{key: "${DESK_KEY}"}`, []string{}, true, false},
		"asked for, and not written": {inDocument, "{}", []string{}, false, false},
		"of no use":                  {moduletest.Silent(), "{}", []string{}, nil, nil},
		"beside each agent's own":    {besideAgents, "{}", []string{"desk"}, true, true},
	} {
		cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed +
			"integrations: {desk: {settings: " + c.settings + "}}\n"))
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: c.file}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		row := rowsOf(t, asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
			Company: companySource(t, cfg), Verifiable: func(context.Context) []string { return c.verifiable },
		}, "integrations", nil))["integrations"])[0]
		if row["secret_present"] != c.present || row["secret_usable"] != c.usable {
			t.Errorf("a secret %s: present %v, usable %v; want %v and %v", name,
				row["secret_present"], row["secret_usable"], c.present, c.usable)
		}
	}
}

// rowsOf is a JSON array of objects, as a client decodes it.
func rowsOf(t *testing.T, value any) []map[string]any {
	t.Helper()
	list, ok := value.([]any)
	if !ok {
		t.Fatalf("%v is not a list", value)
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		row, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("%v is not an object", item)
		}
		out = append(out, row)
	}
	return out
}

// holdShape holds rows an answer sent against one interface the client
// declares for them, in both directions.
//
// A DECLARED member is one some row carries, FAILING rather than logged: a
// member no row carries reads as undefined in every screen that trusts the
// type. A REQUIRED member is on every row, since the interface describes each
// element rather than the set. A key the answer sends is a declared member,
// unless the interface is `open` (an index signature for keys that vary by
// row), because no screen can read a field no declaration names.
//
// The fixture must exercise every branch that adds an optional key, or a
// fixture gap reads as drift.
func holdShape(t *testing.T, iface string, rows []map[string]any, open bool) {
	t.Helper()
	if len(rows) == 0 {
		t.Fatalf("the answer carried no %s, so this proves nothing about it", iface)
	}
	declared := declaredFields(t, iface)
	sent := map[string]bool{}
	for _, row := range rows {
		for field := range row {
			sent[field] = true
		}
	}
	for _, field := range slices.Sorted(maps.Keys(declared)) {
		if !sent[field] {
			t.Errorf("%s declares %s and no row the answer sent carries it — every "+
				"screen that trusts the type reads it as undefined", iface, field)
			continue
		}
		if !declared[field] {
			continue
		}
		for _, row := range rows {
			if _, ok := row[field]; !ok {
				t.Errorf("%s declares %s as REQUIRED and a row does not send it: %v",
					iface, field, row)
			}
		}
	}
	if open {
		return
	}
	for _, field := range slices.Sorted(maps.Keys(sent)) {
		if _, ok := declared[field]; !ok {
			t.Errorf("the answer sends %s on a %s and the client does not declare it, "+
				"so no screen can read it without first finding out it exists", field, iface)
		}
	}
}

// declaredFields returns the members of one TypeScript interface, mapped to
// whether the client declares them REQUIRED (no `?`).
//
// The interface rather than a sweep of access sites: an interface states the
// contract once, where a `row.x` / `r.x` / destructured-`x` sweep states it as
// many times as the room has spellings and silently covers only the spellings
// it guessed. READ BY ITS SYNTAX: the reader this replaced took a field to be
// a line at exactly two spaces of indent inside a `}` at column zero, so a
// member whose type wrapped, or an interface a formatter laid out differently,
// read as fewer fields than it has. An index signature (`[key: string]:
// unknown`) names no field anybody reads by name, and is not one.
func declaredFields(t *testing.T, iface string) map[string]bool {
	t.Helper()
	members, err := clientsource.Interface(clientsource.Tree(t), iface)
	if err != nil {
		t.Fatalf("%v — this gate cannot run without the client's declaration, "+
			"and skipping would certify nothing while reporting a pass", err)
	}
	out := map[string]bool{}
	for _, m := range members {
		out[m.Name] = !m.Optional
	}
	if len(out) == 0 {
		t.Fatalf("interface %s declares no fields, so this gate asserts about nothing", iface)
	}
	return out
}

// brokenPlane is a config plane that answers nothing, for the case where the
// fleet view has to survive one of its columns being unreadable.
type brokenPlane struct{}

func (brokenPlane) Body(context.Context, coord.Activation) (json.RawMessage, bool, error) {
	return nil, false, errUnreadablePlane
}

func (brokenPlane) BodyCrossing(coord.Activation) time.Duration { return 0 }

func (brokenPlane) Activate(context.Context, coord.ActivationRequest) (coord.Activation, error) {
	return coord.Activation{}, errUnreadablePlane
}

func (brokenPlane) Target(context.Context) (coord.Activation, bool, error) {
	return coord.Activation{}, false, errUnreadablePlane
}

func (brokenPlane) RecordApply(context.Context, coord.NodeApply) error { return errUnreadablePlane }

func (brokenPlane) Fleet(context.Context) ([]coord.NodeApply, error) { return nil, errUnreadablePlane }

var errUnreadablePlane = errors.New("the coordination plane is unreachable")

// THE THREE NUMBERS ANSWER ONE QUESTION TOGETHER. "128 arrived" alone cannot
// tell a working integration from one whose every delivery reaches nobody;
// "128 arrived, 30 the routing gate dropped, 2 merges" can.
func TestIntegrationsCountsWhatBecameOfTheDeliveries(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	now := time.Now().UTC().Add(-time.Hour)
	write := func(id, kind, source string) {
		t.Helper()
		if err := log.Append(t.Context(), store.EventRecord{
			ID: id, Type: kind, Time: now, Source: "engine",
			Category: "notification", Summary: kind,
			Tags: map[string]string{"notification_source": source},
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	// Two inbound deliveries on the edge's own category, GitLab's…
	for i := range 2 {
		if err := log.Append(t.Context(), store.EventRecord{
			ID: "w" + strconv.Itoa(i), Type: "webhook:push", Time: now,
			Source: "gitlab", Category: "webhook", Tags: map[string]string{"route": "gitlab"}, Summary: "push",
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	// …and what became of them, on the engine's.
	write("s1", "notification_skipped", "gitlab")
	write("s2", "notification_skipped", "gitlab")
	write("c1", "notifications_coalesced", "slack")

	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg), Events: fleetOf(log),
	}, "integrations", nil))
	rows, _ := body["integrations"].([]any)
	byKind := map[string]map[string]any{}
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		byKind[entry["key"].(string)] = entry
	}
	if got := byKind["gitlab"]["skipped"]; got != float64(2) {
		t.Errorf("gitlab skipped = %v, want 2", got)
	}
	if got := byKind["gitlab"]["coalesced"]; got != float64(0) {
		t.Errorf("gitlab coalesced = %v, want 0", got)
	}
	if got := byKind["slack"]["coalesced"]; got != float64(1) {
		t.Errorf("slack coalesced = %v, want 1", got)
	}
	// The inbound count is unchanged and still comes from the edge's rows.
	if got := byKind["gitlab"]["inbound"]; got != float64(2) {
		t.Errorf("gitlab inbound = %v, want 2", got)
	}
}

// appendDelivery files one delivery's record exactly as a node's publish
// listener does — through observe.Record, the one rule for what a delivery row
// is — so these cases count the rows production writes rather than rows a
// fixture imagined.
func appendDelivery(t *testing.T, log *store.EventLog, source string, d types.InboundDelivery,
	at time.Time) {

	t.Helper()
	ev := events.New(d, events.TraceContext{})
	ev.Source, ev.Timestamp = source, at
	row, ok := observe.Record(ev)
	if !ok {
		t.Fatalf("a %s delivery's record is not filed as a row", source)
	}
	if err := log.Append(t.Context(), row); err != nil {
		t.Fatalf("append %s delivery: %v", source, err)
	}
}

// A RELAYED DELIVERY COUNTS AT THE INGRESS IT ARRIVED AT, and only there.
//
// The Forge relay hands Jira and Confluence events on under its own token and
// files them under the product they belong to, so counted by source the relay's
// row read 0 and "never" on every Cloud tenant whose relay carried everything.
// Counted under BOTH, the Atlassian card — which sums its surfaces — would
// count each relayed event twice.
//
// Mutation: count by source alone, and forge reads 0; count by route AND
// source, and the three surfaces sum to more deliveries than arrived.
func TestARelayedDeliveryCountsAtItsIngressOnce(t *testing.T) {
	t.Parallel()
	log := openStore(t).Events()
	at := time.Now().UTC().Add(-time.Hour)
	appendDelivery(t, log, "jira", types.InboundDelivery{
		Label: "forge:avi:jira:created:issue", Route: "forge", Text: "issue created",
	}, at)
	appendDelivery(t, log, "confluence", types.InboundDelivery{
		Label: "forge:avi:confluence:created:page", Route: "forge", Text: "page created",
	}, at.Add(time.Second))
	appendDelivery(t, log, "jira", types.InboundDelivery{
		Label: "webhook:jira:issue_updated", Route: "jira", Text: "issue updated",
	}, at.Add(2*time.Second))
	cfg := company(t)
	cfg.Integrations.ForgeAppID = "app-123"
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg), Events: fleetOf(log),
	}, "integrations", nil))
	rows := surfacesOf(t, body)
	if got := rows["forge"]["inbound"]; got != float64(2) {
		t.Errorf("forge inbound = %v, want the 2 deliveries the relay carried", got)
	}
	if rows["forge"]["last_at"] == nil {
		t.Error("forge last_at is null over two relayed deliveries")
	}
	var total float64
	for _, row := range rows {
		if n, ok := row["inbound"].(float64); ok {
			total += n
		}
	}
	// jira is not configured here, so its direct row is counted under a
	// surface the answer has no row for: the configured
	// rows hold exactly the relay's two.
	if total != 2 {
		t.Errorf("the rows sum to %v deliveries, want 2 — a relayed delivery counted at "+
			"its ingress and nowhere else", total)
	}
}

// AND THEY ARE COUNTED AT ONE INSTANT. The deliveries and what became of them
// are two fleet reads, and each read the fleet's clock for itself, so the
// outcomes were floored a whole scatter later than the deliveries beside them:
// a delivery and its outcome at the edge of the history were one counted and
// one not, in one row. The fleet's clock here steps two seconds on every
// reading, and both rows sit a second above the horizon under the first.
//
// Mutation: drop `At` from the outcome count in countOutcomes and the skipped
// delivery is counted as arriving and not as skipped.
func TestIntegrationOutcomesAreCountedAtTheDeliveriesInstant(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	first := time.Now().UTC().Add(-time.Hour)
	var readings atomic.Int64
	fleet := eventfan.Solo("node-a", log, fleettime.New(nil, nil))
	fleet.FleetTime = fleettime.New(func() time.Time {
		return first.Add(time.Duration(readings.Add(1)-1) * 2 * time.Second)
	}, nil)
	edge := first.Add(-store.EventHistory).Add(time.Second)
	for _, r := range []store.EventRecord{
		{ID: "w0", Type: "webhook:push", Source: "gitlab", Category: "webhook", Tags: map[string]string{"route": "gitlab"}, Summary: "push"},
		{ID: "s0", Type: "notification_skipped", Source: "engine", Category: "notification",
			Summary: "skipped", Tags: map[string]string{"notification_source": "gitlab"}},
	} {
		r.Time = edge
		if err := log.Append(t.Context(), r); err != nil {
			t.Fatalf("append %s: %v", r.ID, err)
		}
	}

	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg), Events: fleet,
	}, "integrations", nil))
	rows, _ := body["integrations"].([]any)
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		if entry["key"] != "gitlab" {
			continue
		}
		if entry["inbound"] != float64(1) || entry["skipped"] != float64(1) {
			t.Errorf("gitlab inbound %v, skipped %v — want the delivery and its outcome "+
				"both counted, at the one instant the row was read at", entry["inbound"], entry["skipped"])
		}
		return
	}
	t.Fatalf("no gitlab row in %v", rows)
}

// surfacesOf reads an integrations answer's rows, keyed by surface — beside the
// body they came in, which carries the window they were counted over.
func surfacesOf(t *testing.T, body map[string]any) map[string]map[string]any {
	t.Helper()
	rows, _ := body["integrations"].([]any)
	out := map[string]map[string]any{}
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		key, _ := entry["key"].(string)
		out[key] = entry
	}
	return out
}

// appendOutcome writes one notification outcome for a third-party app.
func appendOutcome(t *testing.T, log *store.EventLog, id, kind, app string, at time.Time) {
	t.Helper()
	if err := log.Append(t.Context(), outcomeEvent(id, kind, app, at)); err != nil {
		t.Fatalf("append %s: %v", id, err)
	}
}

// outcomeEvent is one notification outcome of kind, for app, at at.
func outcomeEvent(id, kind, app string, at time.Time) store.EventRecord {
	return store.EventRecord{
		ID: id, Type: kind, Source: "engine", Category: "notification", Time: at,
		Summary: kind, Tags: map[string]string{"notification_source": app},
	}
}

// THE OUTCOMES ARE COUNTED OVER THE INBOUND WINDOW, EXACTLY, however many more
// outcome events there are than deliveries. A page of the newest 400 events
// spans a shorter stretch than the deliveries beside `inbound`. Here two
// deliveries, the oldest three weeks back, sit beside 400 merges and six
// drops. The window is the whole history: from the floor under the instant the
// answer was read, inclusive, to that instant. Drops at or before the oldest
// delivery count, as does the one at the floor; the one under it and the one
// at the instant do not; all 400 merges do.
//
// Mutation: count outcomes from a page of events and a merge falls off; start
// at the oldest delivery and earlier drops are lost; drop the top edge and the
// drop at the instant counts.
func TestIntegrationOutcomesOutnumberingDeliveriesCoverTheInboundWindow(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	fleet := eventfan.Solo("node-a", log, fleettime.New(func() time.Time { return at }, nil))
	oldest := at.Add(-21 * 24 * time.Hour)

	// The third is written at the instant the answer is read, which is past
	// the window's top: it is no more an arrival than the drop beside it.
	for i, when := range []time.Time{oldest, at.Add(-2 * time.Hour), at} {
		if err := log.Append(t.Context(), store.EventRecord{
			ID: fmt.Sprintf("w%d", i), Type: "webhook:push", Source: "gitlab", Category: "webhook", Tags: map[string]string{"route": "gitlab"},
			Summary: "push", Time: when,
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	floor := at.Add(-store.EventHistory)
	appendOutcome(t, log, "at-oldest", "notification_skipped", "gitlab", oldest)
	appendOutcome(t, log, "before-oldest", "notification_skipped", "gitlab", oldest.Add(-time.Second))
	appendOutcome(t, log, "at-floor", "notification_skipped", "gitlab", floor)
	appendOutcome(t, log, "under-floor", "notification_skipped", "gitlab", floor.Add(-time.Microsecond))
	appendOutcome(t, log, "inside", "notification_skipped", "gitlab", at.Add(-3*time.Hour))
	appendOutcome(t, log, "at-instant", "notification_skipped", "gitlab", at)
	merges := make([]store.EventRecord, 0, queries.MaxEventPage)
	for i := range queries.MaxEventPage {
		merges = append(merges, outcomeEvent(fmt.Sprintf("merge-%03d", i), "notifications_coalesced",
			"slack", at.Add(-time.Hour).Add(time.Duration(i)*time.Millisecond)))
	}
	storetest.WriteEvents(t, log, merges)

	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg), Events: fleet,
	}, "integrations", nil))
	if got, want := body["traffic_since"], floor.Format(time.RFC3339Nano); got != want {
		t.Errorf("traffic_since = %v, want the history floor, %s — the page held every delivery", got, want)
	}
	rows := surfacesOf(t, body)
	if got := rows["gitlab"]["inbound"]; got != float64(2) {
		t.Errorf("gitlab inbound = %v, want the two deliveries before the instant read", got)
	}
	if got, want := rows["gitlab"]["last_at"], at.Add(-2*time.Hour).Format(time.RFC3339Nano); got != want {
		t.Errorf("gitlab last_at = %v, want the newest delivery in the window, %s", got, want)
	}
	if got := rows["gitlab"]["skipped"]; got != float64(4) {
		t.Errorf("gitlab skipped = %v, want 4 — the drops at and before the oldest delivery, "+
			"at the floor and inside the window, and neither the one under the floor nor the "+
			"one at the instant", got)
	}
	if got := rows["slack"]["coalesced"]; got != float64(queries.MaxEventPage) {
		t.Errorf("slack coalesced = %v, want all %d merges in the window", got, queries.MaxEventPage)
	}
}

// NO DELIVERY IS A COUNT OVER THE WHOLE HISTORY, and so are the outcomes beside
// it.
//
// An empty page with nothing past it is not "no window": it is a count of zero
// over exactly the month, and the month's drops and merges are counted beside
// it: treated as an empty window, a surface that received nothing read
// "Dropped 0" over a month of drops. `traffic_since` names the floor under the instant the answer was
// read, to the microsecond.
//
// Mutation: name no window when the page is empty, and every drop and merge is
// zero beside a null `traffic_since`.
func TestNoDeliveryCountsTheOutcomesOfTheWholeHistory(t *testing.T) {
	t.Parallel()
	log := openStore(t).Events()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	fleet := eventfan.Solo("node-a", log, fleettime.New(func() time.Time { return at }, nil))
	floor := at.Add(-store.EventHistory)
	appendOutcome(t, log, "drop-1", "notification_skipped", "slack", floor.Add(time.Hour))
	appendOutcome(t, log, "drop-2", "notification_skipped", "slack", at.Add(-time.Hour))
	appendOutcome(t, log, "drop-old", "notification_skipped", "slack", floor.Add(-time.Second))
	appendOutcome(t, log, "merge", "notifications_coalesced", "slack", at.Add(-time.Hour))

	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg), Events: fleet,
	}, "integrations", nil))
	if body["traffic_known"] != true {
		t.Fatalf("traffic_known = %v, want an empty page reported as measured", body["traffic_known"])
	}
	if got, want := body["traffic_since"], floor.Format(time.RFC3339Nano); got != want {
		t.Errorf("traffic_since = %v, want the history floor, %s", got, want)
	}
	rows := surfacesOf(t, body)
	slack := rows["slack"]
	if slack["skipped"] != float64(2) || slack["coalesced"] != float64(1) {
		t.Errorf("slack skipped %v, coalesced %v — want the month's two drops and its "+
			"merge, never the drop under the floor", slack["skipped"], slack["coalesced"])
	}
	if got := rows["gitlab"]["skipped"]; got != float64(0) {
		t.Errorf("gitlab skipped = %v, want 0 — a measured zero over the month", got)
	}
}

// A CAPPED PAGE OF DELIVERIES NAMES THE WINDOW IT HOLDS EVERY DELIVERY OF, and
// the outcomes are counted over exactly that window.
//
// One delivery more than the page holds, a second apart: the page's oldest
// delivery may share its instant with one past the cut, so the window starts a
// microsecond after it; a drop at that instant is not counted, one a
// microsecond later is. `traffic_since` names the edge to the store's own
// resolution, since a second-truncated one would name a wider window.
//
// Mutation: count from the history floor and the drops at and under the page's
// oldest delivery count; start the window AT that delivery and its drop does.
func TestACappedDeliveryPageNamesTheWindowItsOutcomesAreCountedOver(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	fleet := eventfan.Solo("node-a", log, fleettime.New(func() time.Time { return at }, nil))

	newest := at.Add(-time.Minute)
	deliveries := make([]store.EventRecord, 0, queries.MaxEventPage+1)
	for i := range queries.MaxEventPage + 1 {
		deliveries = append(deliveries, store.EventRecord{
			ID: fmt.Sprintf("w%03d", i), Type: "webhook:push", Source: "gitlab", Category: "webhook", Tags: map[string]string{"route": "gitlab"},
			Summary: "push", Time: newest.Add(-time.Duration(i) * time.Second),
		})
	}
	storetest.WriteEvents(t, log, deliveries)
	// The oldest delivery the page holds is the 400th newest.
	edge := newest.Add(-time.Duration(queries.MaxEventPage-1) * time.Second)
	appendOutcome(t, log, "at-edge", "notification_skipped", "gitlab", edge)
	appendOutcome(t, log, "under-edge", "notification_skipped", "gitlab", edge.Add(-time.Second))
	appendOutcome(t, log, "past-edge", "notification_skipped", "gitlab", edge.Add(time.Microsecond))

	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg), Events: fleet,
	}, "integrations", nil))
	if got, want := body["traffic_since"], edge.Add(time.Microsecond).Format(time.RFC3339Nano); got != want {
		t.Errorf("traffic_since = %v, want a microsecond past the page's oldest delivery, %s", got, want)
	}
	rows := surfacesOf(t, body)
	if got := rows["gitlab"]["inbound"]; got != float64(queries.MaxEventPage-1) {
		t.Errorf("gitlab inbound = %v, want %d — the page's deliveries after its oldest instant",
			got, queries.MaxEventPage-1)
	}
	if got := rows["gitlab"]["skipped"]; got != float64(1) {
		t.Errorf("gitlab skipped = %v, want 1 — the drop inside the window, and neither "+
			"the one at the page's oldest instant nor the one under it", got)
	}
}

// THE NEWEST DELIVERY LIES INSIDE THE WINDOW IT IS COUNTED IN, to the
// microsecond.
//
// `last_at` is the newest delivery in the window `traffic_since` names, whose
// edge has the store's own resolution, so `last_at` must too: cut to the second
// it reads before the window holding it when they share a second. Here a capped
// page's every delivery lies inside one second: the window starts a
// microsecond past the oldest, the newest is a few hundred microseconds later.
//
// Mutation: write `last_at` to the second, and it reads before `traffic_since`.
func TestTheNewestDeliveryIsNeverBeforeItsWindow(t *testing.T) {
	t.Parallel()
	log := openStore(t).Events()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	fleet := eventfan.Solo("node-a", log, fleettime.New(func() time.Time { return at }, nil))
	second := at.Add(-time.Minute)
	var newest time.Time
	deliveries := make([]store.EventRecord, 0, queries.MaxEventPage+1)
	for i := range queries.MaxEventPage + 1 {
		newest = second.Add(time.Duration(i+1) * time.Microsecond)
		deliveries = append(deliveries, store.EventRecord{
			ID: fmt.Sprintf("w%03d", i), Type: "webhook:push", Source: "gitlab", Category: "webhook", Tags: map[string]string{"route": "gitlab"},
			Summary: "push", Time: newest,
		})
	}
	storetest.WriteEvents(t, log, deliveries)

	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg), Events: fleet,
	}, "integrations", nil))
	raw, _ := body["traffic_since"].(string)
	since, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatalf("traffic_since %v: %v", body["traffic_since"], err)
	}
	if since.Truncate(time.Second) != second {
		t.Fatalf("traffic_since = %s, want an edge inside the deliveries' one second", raw)
	}
	gitlab := surfacesOf(t, body)["gitlab"]
	if got, want := gitlab["last_at"], newest.Format(time.RFC3339Nano); got != want {
		t.Errorf("gitlab last_at = %v, want the newest delivery to the microsecond, %s", got, want)
	}
	if rawLast, _ := gitlab["last_at"].(string); rawLast != "" {
		if last, err := time.Parse(time.RFC3339Nano, rawLast); err != nil || last.Before(since) {
			t.Errorf("gitlab last_at %s reads before traffic_since %s (%v) — the newest "+
				"delivery outside the window holding it", rawLast, raw, err)
		}
	}
}

// NULL, NOT ZERO, when nothing was counted. An answer with no event log to
// read cannot say how many deliveries were dropped, and reporting 0 would tell
// an operator every one of them woke a seat.
func TestUncountedOutcomesAreNullRatherThanZero(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
	}, "integrations", nil))
	rows, _ := body["integrations"].([]any)
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		for _, field := range []string{"skipped", "coalesced"} {
			if entry[field] != nil {
				t.Errorf("%s %s = %v, want null with no event log to read",
					entry["key"], field, entry[field])
			}
		}
	}
}

// AN UNREADABLE EVENT LOG REPORTS NULL, NOT ZERO: the same rule as an answer
// with no log to read at all, and for the same reason. A zero that means
// "could not tell" is the number an operator would act on.
//
// A closed store fails the FIRST read, the deliveries' listing, so this covers
// the outer guard; [TestAnUncountableOutcomeIsNullBesideItsDeliveries] covers
// the outcome count failing on its own.
func TestAnUnreadableEventLogReportsNullOutcomes(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	// A closed store: every listing fails from here on.
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg), Events: fleetOf(log),
	}, "integrations", nil))
	rows, _ := body["integrations"].([]any)
	if len(rows) == 0 {
		t.Fatal("no integrations answered")
	}
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		for _, field := range []string{"skipped", "coalesced"} {
			if entry[field] != nil {
				t.Errorf("%s %s = %v, want null when the listing failed",
					entry["key"], field, entry[field])
			}
		}
	}
}

// uncountableOutcomes is the fleet's history whose outcome count fails while
// its listings answer — a peer's broker gone between the two reads, a store
// error on the second statement.
type uncountableOutcomes struct{ *eventfan.Fleet }

func (uncountableOutcomes) NotificationOutcomes(context.Context, store.OutcomeQuery) (
	store.NotificationOutcomes, eventfan.Coverage, error,
) {
	return store.NotificationOutcomes{}, eventfan.Coverage{}, errors.New("the count failed")
}

// AN OUTCOME COUNT THAT FAILS ON ITS OWN IS NULL, beside deliveries that were
// counted: the deliveries are a measurement and are reported as one, and the
// outcomes are not, so a row says "12 arrived, and this node cannot say what
// became of them" rather than "12 arrived and every one woke a seat".
//
// Mutation: leave the outcome maps as they were initialised when the count
// fails, and both read 0.
func TestAnUncountableOutcomeIsNullBesideItsDeliveries(t *testing.T) {
	t.Parallel()
	log := openStore(t).Events()
	if err := log.Append(t.Context(), store.EventRecord{
		ID: "w0", Type: "webhook:push", Source: "gitlab", Category: "webhook", Tags: map[string]string{"route": "gitlab"},
		Summary: "push", Time: time.Now().UTC().Add(-time.Hour),
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
		Events:  uncountableOutcomes{fleetOf(log)},
	}, "integrations", nil))
	if body["traffic_known"] != true {
		t.Fatalf("traffic_known = %v, want the deliveries reported as measured", body["traffic_known"])
	}
	gitlab := surfacesOf(t, body)["gitlab"]
	if gitlab["inbound"] != float64(1) {
		t.Errorf("gitlab inbound = %v, want the delivery counted", gitlab["inbound"])
	}
	for _, field := range []string{"skipped", "coalesced"} {
		if got, present := gitlab[field]; !present || got != nil {
			t.Errorf("gitlab %s = %v, want null when the count failed", field, got)
		}
	}
}

// THE THREE-VALUED RECONCILE FIELD, and the third value is the one that took
// a subsystem to be able to say at all.
//
// A node that could not read the fleet's rows has no findings to report, and
// rendering that as "no surface has been reconciled" would put an alarming
// claim on a screen over a store that was briefly unreachable. So null is
// "cannot say", an absent entry is "the loop has not reached this surface
// yet", and a present one is a real finding.
func TestIntegrationsCarriesWhatTheReconcileLoopFound(t *testing.T) {
	t.Parallel()
	cfg := company(t)

	t.Run("cannot say", func(t *testing.T) {
		t.Parallel()
		rows := integrationRows(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
			Company: companySource(t, cfg),
		})
		for kind, row := range rows {
			if got, present := row["reconcile"]; !present || got != nil {
				t.Errorf("%s reconcile = %v, want null with no loop "+
					"findings to read", kind, got)
			}
		}
	})

	t.Run("a finding", func(t *testing.T) {
		t.Parallel()
		rows := integrationRows(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
			Company: companySource(t, cfg),
			Reconciles: func(context.Context) []integration.State {
				return []integration.State{{
					Kind: integration.KindGitLab,
					Report: integration.Report{
						Phase: integration.PhaseDegraded, Actor: integration.ActorAdmin,
						Detail:    "ceo needs maintainer on api-gateway",
						ActionURL: "https://gitlab.example.com/api-gateway/-/settings",
					},
					Findings: []integration.Finding{
						{Kind: integration.FindingGrantShort, Subject: "ceo"},
						{Kind: integration.FindingGrantExcess, Subject: "cto"},
					},
					Outcome:  integration.OutcomeBlocked,
					Attempts: 2,
				}}
			},
		})

		got, _ := rows["gitlab"]["reconcile"].(map[string]any)
		if got == nil {
			t.Fatalf("gitlab carries no reconcile status: %v", rows["gitlab"]["reconcile"])
		}
		if got["phase"] != "degraded" || got["actor"] != "admin" {
			t.Errorf("phase/actor = %v/%v, want degraded/admin", got["phase"], got["actor"])
		}
		if got["detail"] != "ceo needs maintainer on api-gateway" {
			t.Errorf("detail = %v", got["detail"])
		}
		// THE FINDINGS TRAVEL TOO, and not only the one the report
		// promoted: the report says what to do next and the findings say
		// what is actually wrong, and an operator who fixes the first
		// should not wait a full pass to learn there was a second.
		findings, _ := got["findings"].([]any)
		if len(findings) != 2 {
			t.Fatalf("carried %d findings, want both", len(findings))
		}
		// AND EACH CARRIES ITS OWN VERDICT, which is what stops a reader
		// keeping a second copy of the closed set.
		//
		// These two findings are the discriminating pair: grant_short is a
		// real problem owed by an admin, grant_excess is an ADVISORY on a
		// working integration — same subject shape, same wire shape, and
		// nothing but the kind string to tell them apart until now. The
		// dashboard guessed, treating any finding naming an agent as that
		// agent not working, so one spare permission badged a healthy agent
		// amber underneath a card reading Connected.
		verdicts := map[string][2]string{}
		for _, raw := range findings {
			f, _ := raw.(map[string]any)
			kind, _ := f["kind"].(string)
			phase, _ := f["phase"].(string)
			actor, _ := f["actor"].(string)
			verdicts[kind] = [2]string{phase, actor}
		}
		if got := verdicts["grant_short"]; got != [2]string{"degraded", "admin"} {
			t.Errorf("grant_short verdict = %v, want degraded/admin", got)
		}
		if got := verdicts["grant_excess"]; got != [2]string{"ready", "admin"} {
			t.Errorf("grant_excess verdict = %v, want ready/admin — an advisory "+
				"that reads as a fault reports a working agent as broken", got)
		}
		// A surface the loop has not reached is absent rather than
		// asserted, which is not the same as the process being unable to
		// say: the field is null either way, and only the presence of
		// OTHER rows' answers tells them apart.
		if got := rows["slack"]["reconcile"]; got != nil {
			t.Errorf("slack reconcile = %v, want null until the loop reaches it", got)
		}
	})
}

// integrationRows answers the question and indexes the rows by surface.
func integrationRows(t *testing.T, sources queries.Sources) map[string]map[string]any {
	t.Helper()
	body := asMap(t, answer(t, sources, "integrations", nil))
	rows, _ := body["integrations"].([]any)
	out := map[string]map[string]any{}
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		out[entry["key"].(string)] = entry
	}
	return out
}

// A SEAT IN A UNIT IS A SEAT.
//
// Top-level `roles:` is the seats in NO unit, and a company of any size puts
// its agents in units; listing only the top level reported no per-seat app and
// a zero secret_present count for a company running seven.
//
// The walk is the COMPANY'S OWN ORG, because a stored revision carries no
// `roles:` or `units:` at all. What a seat carries is on the seat.
func TestSeatsInUnitsAreReported(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
integrations:
  slack:
    typing_status: addressed
units:
  - name: Engineering
    roles:
      - name: SWE
        handle: swe
        llm: zulu
        integrations:
          slack:
            enabled: true
            bot_token: "${SLACK_BOT_TOKEN_SWE}"
            signing_secret: "${SLACK_SIGNING_SECRET_SWE}"
    children:
      - name: Platform
        roles:
          - name: SRE
            handle: sre
            llm: zulu
            integrations:
              slack:
                enabled: true
                bot_token: "${SLACK_BOT_TOKEN_SRE}"
`
	cfg, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	byKind := map[string]map[string]any{}
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		byKind[entry["key"].(string)] = entry
	}

	// A seat one unit deep and a seat two deep, both carrying their own
	// identity, and neither at the top level.
	seats, _ := byKind["slack"]["seats"].([]any)
	if len(seats) != 2 {
		t.Fatalf("slack seats = %v, want the two seats in units", seats)
	}
	if seats[0] != "sre" || seats[1] != "swe" {
		t.Errorf("slack seats = %v, want their handles, sorted", seats)
	}

	// And the Slack count, which decides whether the row claims a secret at
	// all, sees the one seat that carries a signing secret.
	if present := byKind["slack"]["secret_present"]; present != true {
		t.Errorf("slack secret_present = %v, want true: one seat in a unit "+
			"carries a signing secret", present)
	}
}

// A SURFACE'S REGISTRATION IS COMPARED WITH THE ADDRESS IN FORCE.
//
// A deployment's external address moves, and a registration made against the
// old one keeps pointing somewhere that no longer answers. Where a pass registers the
// hook the next tick moves it; where nothing does, only a person can, and
// this is the only thing that can tell them.
func TestAMovedWebhookBaseIsReportedPerSurface(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	// SLACK IS THE SURFACE THIS IS FOR: its Request URL is a field a person
	// typed at the third-party app, so nothing converges it and the
	// comparison is the only thing that can say the address moved.
	cfg.Integrations.Slack = &config.Slack{}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company:     companySource(t, cfg),
		WebhookBase: func() string { return "https://now.example.com" },
		Reconciles: func(context.Context) []integration.State {
			return []integration.State{
				{Kind: integration.KindSlack, Endpoint: "https://old.example.com"},
				{Kind: integration.KindGitLab, Endpoint: "https://now.example.com"},
			}
		},
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	byKind := map[string]map[string]any{}
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		byKind[entry["key"].(string)] = entry
	}
	if got := byKind["slack"]["endpoint_current"]; got != false {
		t.Errorf("slack endpoint_current = %v, want false: it is registered elsewhere", got)
	}
	if got := byKind["slack"]["endpoint"]; got != "https://old.example.com" {
		t.Errorf("slack endpoint = %v, want the address it is registered at", got)
	}
	// AND THE ROW CARRYING ONLY THAT ADDRESS IS NOT A REPORT. It was written
	// by the setup write, not by a pass, and rendering it as one gave the
	// card an EMPTY phase as its status: Slack drew no state at all, on the
	// one surface whose moved address only a person can put right.
	if got := byKind["slack"]["reconcile"]; got != nil {
		t.Errorf("slack reconcile = %v, want null: no pass has reported on it", got)
	}
	if got := byKind["gitlab"]["endpoint_current"]; got != true {
		t.Errorf("gitlab endpoint_current = %v, want true", got)
	}
}

// AND A PROCESS THAT CANNOT READ THE ADDRESS SAYS NOTHING, rather than false.
//
// A node that cannot read the address cannot know what the current one is.
// Answering false there would report every registration as stale on the
// strength of a value this node never had, which is the same three-valued rule
// Routed, Verifiable and Reconciles already follow.
func TestAnUnknowableWebhookBaseLeavesTheAnswerNull(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	cfg.Integrations.Slack = &config.Slack{}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
		// WebhookBase deliberately unset: this process cannot say.
		Reconciles: func(context.Context) []integration.State {
			return []integration.State{
				{Kind: integration.KindSlack, Endpoint: "https://now.example.com"},
			}
		},
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		if entry["key"] != "slack" {
			continue
		}
		if got := entry["endpoint_current"]; got != nil {
			t.Errorf("endpoint_current = %v, want null: this process has no "+
				"resolution chain and cannot say what the address is", got)
		}
		if got := entry["endpoint"]; got != "https://now.example.com" {
			t.Errorf("endpoint = %v, want the recorded address regardless", got)
		}
		return
	}
	t.Fatal("no slack row")
}

// AND A SURFACE NOTHING HAS RECORDED AN ADDRESS FOR SAYS NOTHING.
//
// Null is "cannot say", which is what every row said before this existed and
// what a surface says before it is ever set up. Reported as false it would
// put an action-needed badge on every integration in a fresh company.
func TestAnUnrecordedEndpointIsNullRatherThanMoved(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
		Reconciles: func(context.Context) []integration.State {
			return []integration.State{{Kind: integration.KindGitLab}}
		},
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		if got := entry["endpoint_current"]; got != nil {
			t.Errorf("%v endpoint_current = %v, want null", entry["key"], got)
		}
	}
}

// EVERY SURFACE THE LOOP CAN REPORT ON HAS A ROW HERE.
//
// The answer is a hand-written ladder, one branch per vendor, and the loop
// writes a status row for every `integration.Kind`. When the two drift the
// symptom is silence: the reconcile records what it found and the one screen
// an operator watches has nowhere to draw it. Atlassian was exactly that — a
// registered pass, a status row, and no row on the card.
//
// DERIVED FROM integration.Kinds rather than from a list beside it, because a
// hardcoded list in the test is how this happened the first time: the guard
// that was supposed to catch a vendor shipping without its wiring carried its
// own copy of the vendors.
func TestEveryIntegrationKindCanBeReported(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	// Every block present, so each ladder branch is reachable. The values
	// only have to be non-nil: what is asserted is that a row appears.
	cfg.Integrations.Slack = &config.Slack{}
	cfg.Integrations.GitHub = &config.GitHub{Enabled: true}
	cfg.Integrations.GitLab = &config.GitLab{Enabled: true}
	cfg.Integrations.Jira = &config.Jira{}
	cfg.Integrations.Confluence = &config.Confluence{}
	cfg.Integrations.Atlassian = &config.Atlassian{OrgID: "acme"}
	cfg.Integrations.AWS = &config.AWS{Enabled: true}
	cfg.Integrations.GoogleCloud = &config.GoogleCloud{Enabled: true}
	cfg.Integrations.GoogleAnalytics = &config.GoogleAnalytics{Enabled: true}
	cfg.Integrations.AdMob = &config.AdMob{Enabled: true}
	cfg.Integrations.AdSense = &config.AdSense{Enabled: true}
	cfg.Integrations.GoogleAds = &config.GoogleAds{Enabled: true}
	cfg.Integrations.SearchConsole = &config.SearchConsole{Enabled: true}
	cfg.Integrations.GooglePlay = &config.GooglePlay{Enabled: true}
	cfg.Integrations.SSH = &config.SSH{Enabled: true}
	cfg.Integrations.MetaAds = &config.MetaAds{Enabled: true}
	cfg.Integrations.AppleAds = &config.AppleAds{Enabled: true}

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	seen := map[string]bool{}
	for _, row := range rows {
		if entry, ok := row.(map[string]any); ok {
			seen[entry["key"].(string)] = true
		}
	}
	for _, kind := range integration.Kinds {
		if !seen[string(kind)] {
			t.Errorf("%s is a surface the reconcile loop reports on, and the "+
				"integrations answer has no row for it", kind)
		}
	}
}

// APPLE ADS' CONNECTIONS SAY WHAT THEY REACH: a lone one the ad accounts the
// company narrows agents to, and one the list cannot be told apart for, or
// with no list, that it is open, never that it reaches no account.
//
// Mutation: answer a connection with neither its accounts nor open, and the
// page says it reaches no account yet.
func TestAppleAdsConnectionsSayWhatTheyReach(t *testing.T) {
	t.Parallel()
	one := map[string]config.AppleAdsConnection{"main": {ClientID: "SEARCHADS.one"}}
	two := map[string]config.AppleAdsConnection{"main": {ClientID: "SEARCHADS.one"}, "other": {ClientID: "SEARCHADS.two"}}
	for name, tc := range map[string]struct {
		block    config.AppleAds
		accounts []string
		open     bool
	}{
		"a lone one, narrowed": {config.AppleAds{Connections: one, AdAccounts: []string{"123", "456"}}, []string{"123", "456"}, false},
		"a lone one, open":     {config.AppleAds{Connections: one}, nil, true},
		"one of two, narrowed": {config.AppleAds{Connections: two, AdAccounts: []string{"123"}}, nil, true},
	} {
		cfg := company(t)
		cfg.Integrations.AppleAds = &tc.block
		body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
			Company: companySource(t, cfg)}, "integrations", nil))
		rows, _ := body["integrations"].([]any)
		var connections []any
		for _, row := range rows {
			if entry, _ := row.(map[string]any); entry["key"] == "apple_ads" {
				connections, _ = entry["connections"].([]any)
			}
		}
		if len(connections) != len(tc.block.Connections) {
			t.Fatalf("%s: connections = %v", name, connections)
		}
		got := connections[0].(map[string]any)
		var accounts []string
		for _, a := range got["accounts"].([]any) {
			accounts = append(accounts, a.(map[string]any)["account"].(string))
		}
		if got["identity"] != "SEARCHADS.one" || got["open"] != tc.open || !slices.Equal(accounts, tc.accounts) {
			t.Errorf("%s: %v, want accounts %v and open %v", name, got, tc.accounts, tc.open)
		}
		if held, ok := got["roles_held"].([]any); !ok || len(held) != 0 {
			t.Errorf("%s: roles held = %v, want none", name, got["roles_held"])
		}
	}
}

// THE ORGANIZATION IS NOT AN INBOUND SURFACE, AND ITS ROW MUST NOT PRETEND TO
// BE ONE. Atlassian is where an agent's ACCOUNT is created; Jira and
// Confluence carry the webhooks and parsers, and nothing is addressed to the
// organization.
//
// Its API key is a PROVISIONING credential, not a delivery-verification
// secret, so `secret_usable` and `routes` must be null ("not applicable", which
// the screen hides), never false, which the dashboard draws as "every delivery
// is refused" and "routes nowhere". AWS is the same.
func TestTheAtlassianOrganizationClaimsNoIngress(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	cfg.Integrations.Atlassian = &config.Atlassian{
		OrgID: "f1240761-c455-41b5-a7f5-4a64f9c6e729", APIKey: "${ATLASSIAN_API_KEY}",
	}
	cfg.Integrations.AWS = &config.AWS{Enabled: true}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
		// BOTH KNOWN, so a null here is this surface's own answer rather
		// than a process that could not say: with these nil every row
		// reports null and the test would pass over the old code too.
		Routed:     func(context.Context) []string { return []string{"jira"} },
		Verifiable: func(context.Context) []string { return []string{"jira"} },
	}, "integrations", nil))

	rows, _ := body["integrations"].([]any)
	for _, key := range []string{"atlassian", "aws"} {
		var org map[string]any
		for _, row := range rows {
			if entry, _ := row.(map[string]any); entry["key"] == key {
				org = entry
			}
		}
		if org == nil {
			t.Fatalf("%s has no row at all", key)
		}
		for _, field := range []string{"secret_present", "secret_usable", "routes"} {
			if got := org[field]; got != nil {
				t.Errorf("%s %s = %v, want null: it receives no delivery, so it has "+
					"none to verify and none to route", key, field, got)
			}
		}
		// AND IT ADVERTISES NO ADDRESS: `/webhooks/atlassian` is a route
		// webhooks.go does not register, so no address to check a settings
		// page against.
		if got := org["inbound_path"]; got != nil {
			t.Errorf("%s inbound_path = %v, want null: nothing is ever addressed to it, "+
				"and no such route is served", key, got)
		}
	}
}

// A HELD FORGE RELAY IS NOT SILENT: the row and the Atlassian card both say
// what holds it, in the route's words, field included. Mutation: drop the
// row's held field or the status's Held and a check goes red.
func TestAHeldForgeRelayNamesTheFieldThatClearsIt(t *testing.T) {
	t.Parallel()
	const why = "Forge relay events for Jira are refused until integrations.jira.cloud_id (with site_url) is set"
	cfg := company(t)
	cfg.Integrations.ForgeAppID = "ari:cloud:ecosystem::app/a1b2"
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company:   companySource(t, cfg),
		Converges: func(integration.Kind) bool { return false },
		Held: func(context.Context) map[string]string {
			return map[string]string{"forge": why}
		},
	}, "integrations", nil))
	if got := surfacesOf(t, body)["forge"]["held"]; got != why {
		t.Errorf("forge held = %v, want %q", got, why)
	}
	for _, tool := range rowsOf(t, body["tools"]) {
		if tool["key"] == "atlassian" {
			if tool["state"] != "attention" || tool["reason"] != why {
				t.Errorf("atlassian card = %v, want attention naming the field", tool)
			}
			return
		}
	}
	t.Fatal("no atlassian roll-up")
}

// A FORGE LOOKUP HOLD IS THE FLEET'S, NOT ONE NODE'S: a node that never looked
// the site up still shows it, from the Jira pass's finding in the shared
// status store, beside the static hold config names, each once. Mutation:
// read the hold only from this node's Held, or add a finding already named,
// and a check goes red.
func TestAForgeLookupHoldShowsOnANodeThatNeverAskedTheSite(t *testing.T) {
	t.Parallel()
	const (
		lookup = "Forge relay events for Jira are refused: the site's cloud id could not be read " +
			"from https://acme.atlassian.net/_edge/tenant_info (HTTP 502); check the site is " +
			"reachable, or set integrations.jira.cloud_id with site_url in place of url"
		static = "Forge relay events for Confluence are refused until " +
			"integrations.confluence.cloud_id (with site_url) is set"
	)
	finding := func(detail string) integration.Finding {
		return integration.Finding{Kind: integration.FindingIngressBlocked, Title: config.ForgeHoldTitle, Detail: detail}
	}
	cfg := company(t)
	cfg.Integrations.ForgeAppID = "ari:cloud:ecosystem::app/a1b2"
	for _, tc := range []struct {
		name  string
		local map[string]string
		want  string
	}{
		{"no hold of its own", map[string]string{}, lookup + "; " + static},
		{"the static hold of its own", map[string]string{"forge": static}, static + "; " + lookup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
				Company:   companySource(t, cfg),
				Converges: func(integration.Kind) bool { return true },
				Held:      func(context.Context) map[string]string { return tc.local },
				Reconciles: func(context.Context) []integration.State {
					return []integration.State{
						{Kind: integration.KindJira, Report: integration.Report{Phase: integration.PhaseReady},
							Findings: []integration.Finding{finding(lookup)}},
						{Kind: integration.KindConfluence, Report: integration.Report{Phase: integration.PhaseReady},
							Findings: []integration.Finding{finding(static)}},
					}
				},
			}, "integrations", nil))
			if got := surfacesOf(t, body)["forge"]["held"]; got != tc.want {
				t.Errorf("forge held = %v, want %q", got, tc.want)
			}
			for _, tool := range rowsOf(t, body["tools"]) {
				if tool["key"] == "atlassian" && tool["state"] != "attention" {
					t.Errorf("atlassian card = %v, want attention", tool)
				}
			}
		})
	}
}

// THE FORGE RELAY ROUTES AS THE PRODUCT IT RELAYS, and the row has to answer
// for that rather than for its own name.
//
// A Cloud event the Forge app relays is republished as `jira` or `confluence`
// and parsed by that product's parser, so no parser is registered under
// `forge`; asked about itself the relay would answer `routes: false` on every
// Cloud deployment.
func TestTheForgeRelayRoutesAsTheProductItRelays(t *testing.T) {
	t.Parallel()
	forgeRow := func(t *testing.T, routed []string) map[string]any {
		t.Helper()
		cfg := company(t)
		cfg.Integrations.ForgeAppID = "ari:cloud:ecosystem::app/a1b2"
		body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
			Company: companySource(t, cfg),
			Routed:  func(context.Context) []string { return routed },
		}, "integrations", nil))
		rows, _ := body["integrations"].([]any)
		for _, row := range rows {
			if entry, _ := row.(map[string]any); entry["key"] == "forge" {
				return entry
			}
		}
		t.Fatal("the Forge relay has no row at all")
		return nil
	}

	// The relay's own name is in nothing and never will be: this is the
	// answer the old code gave for every Cloud company.
	if got := forgeRow(t, []string{"jira", "confluence"})["routes"]; got != true {
		t.Errorf("forge routes = %v with both products parsed, want true: a "+
			"relayed event is published as the product it belongs to", got)
	}
	// ONE PRODUCT IS ENOUGH, because a relayed event is one or the other and
	// the finer answer is on those two rows, immediately below this one.
	if got := forgeRow(t, []string{"confluence"})["routes"]; got != true {
		t.Errorf("forge routes = %v with Confluence parsed, want true", got)
	}
	// AND FALSE IS STILL REACHABLE, which is what stops this being "null
	// anything awkward": with neither product parsed, a relayed delivery
	// really does reach nobody.
	if got := forgeRow(t, []string{"slack"})["routes"]; got != false {
		t.Errorf("forge routes = %v with neither product parsed, want false", got)
	}
}

// A ROW FOLLOWS THE BLOCK THAT MAKES A DELIVERY REACH A SEAT.
//
// The PARSER that turns a delivery into work for a seat is registered only
// where `integrations.github` is present and enabled, at boot
// ([Engine.startNotifications]) and on every apply ([Engine.reconcileGitHub]);
// without the block a seat app's delivery is verified at the webhook route and
// then dropped, so per-agent apps alone are no reason for an enabled row.
//
// A company with installed apps and no block is a surface that is off: its row
// has nothing enabled, which the dashboard draws as Paused. That is what a
// disconnect leaves behind, the sealed per-seat values staying.
func TestARowNeedsTheBlockThatRoutesItRatherThanALeftoverSecret(t *testing.T) {
	t.Parallel()
	rowFor := func(t *testing.T, cfg *config.Company, kind string) map[string]any {
		t.Helper()
		body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
			Company: companySource(t, cfg),
		}, "integrations", nil))
		rows, _ := body["integrations"].([]any)
		for _, row := range rows {
			entry, _ := row.(map[string]any)
			if entry["key"] == kind {
				return entry
			}
		}
		return nil
	}
	// firstAgent is where a per-seat app is hung, so each case below reads
	// as the one fact it is about.
	firstAgent := func(t *testing.T, cfg *config.Company) *config.Role {
		t.Helper()
		var found *config.Role
		eachAuthoredSeat(cfg, func(role *config.Role) {
			if found == nil && role.Seat().IsAgent() {
				found = role
			}
		})
		if found == nil {
			t.Fatal("the fixture has no agent seat")
		}
		return found
	}

	t.Run("github keeps its row while the block enables it", func(t *testing.T) {
		t.Parallel()
		// THE CLAUSE THE SEAT COUNTER EXISTS FOR: the org block carries no
		// webhook secret of its own, so the row's claim to a credential
		// comes from the agent's app alone.
		cfg := company(t)
		cfg.Integrations.GitHub = &config.GitHub{Enabled: true}
		firstAgent(t, cfg).Integrations.GitHub = &config.RoleGitHub{
			AppID: 7, AppSlug: "acme-ceo", InstallationID: 9,
			PrivateKey: "${CEO_PEM}", WebhookSecret: "${CEO_HOOK}",
		}
		row := rowFor(t, cfg, "github")
		if row == nil {
			t.Fatal("no github row: an installed agent app on an enabled " +
				"surface is receiving deliveries and is invisible")
		}
		if got := row["secret_present"]; got != true {
			t.Errorf("github secret_present = %v, want true: the agent's own "+
				"app carries the only signing secret", got)
		}
	})

	t.Run("an uninstalled app claims no credential", func(t *testing.T) {
		t.Parallel()
		// The app record and both sealed values survive a disconnect —
		// GitHub has no API to delete an app — and the installation does
		// not. Counted, the row claimed a surface receiving events over an
		// app that reaches nothing.
		cfg := company(t)
		cfg.Integrations.GitHub = &config.GitHub{Enabled: true}
		firstAgent(t, cfg).Integrations.GitHub = &config.RoleGitHub{
			AppID: 7, AppSlug: "acme-ceo",
			PrivateKey: "${CEO_PEM}", WebhookSecret: "${CEO_HOOK}",
		}
		if got := rowFor(t, cfg, "github")["secret_present"]; got != false {
			t.Errorf("github secret_present = %v, want false: the app is not "+
				"installed, so it sees no repository and receives nothing", got)
		}
	})

	t.Run("github loses its row when the block goes", func(t *testing.T) {
		t.Parallel()
		cfg := company(t)
		cfg.Integrations.GitHub = nil
		firstAgent(t, cfg).Integrations.GitHub = &config.RoleGitHub{
			AppID: 7, AppSlug: "acme-ceo", InstallationID: 9,
			PrivateKey: "${CEO_PEM}", WebhookSecret: "${CEO_HOOK}",
		}
		if row := rowFor(t, cfg, "github"); row != nil {
			t.Errorf("github row = %v with no org block: no parser is "+
				"registered, so every verified delivery is dropped and the "+
				"card renders the residue as Paused", row)
		}
	})

	t.Run("slack loses its row when the block goes", func(t *testing.T) {
		t.Parallel()
		// THE SAME SHAPE, and the one an operator hit. Slack's org block is
		// the transport marker: dropping it retires the transport and
		// unregisters the parser, so the seats' apps deliver to nobody.
		cfg := company(t)
		cfg.Integrations.Slack = nil
		firstAgent(t, cfg).Integrations.Slack = &config.RoleSlack{
			BotToken: "${SLACK_BOT_TOKEN_CEO}", SigningSecret: "${SLACK_SIGNING_SECRET_CEO}",
		}
		if row := rowFor(t, cfg, "slack"); row != nil {
			t.Errorf("slack row = %v after a disconnect dropped the block "+
				"and left the seats: the card renders it as Paused, which is "+
				"a word for a state somebody chose", row)
		}
	})
}

// ENABLED: FALSE MEANS AN OPERATOR SWITCHED IT OFF, on every surface.
//
// The dashboard draws a tool whose every row reports `enabled: false` as
// PAUSED, a claim about somebody's intent. An absent block (what a disconnect
// leaves) must not read as a paused one.
//
// Asserted over EVERY surface: reading `enabled: false` as intent is safe only
// if no arm anywhere emits it for another reason, and the next surface added
// is the one that would.
func TestAnEnabledFalseRowIsAlwaysADeliberatePause(t *testing.T) {
	t.Parallel()
	// EVERY BLOCK THIS BUILD CAN REPORT, each with whatever makes it
	// complete, and every seat carrying every per-seat app — which is the
	// shape a disconnect strands.
	cfg := company(t)
	cfg.Integrations.Slack = nil
	cfg.Integrations.GitHub = nil
	cfg.Integrations.GitLab = nil
	eachAuthoredSeat(cfg, func(role *config.Role) {
		if !role.Seat().IsAgent() {
			return
		}
		role.Integrations.Slack = &config.RoleSlack{
			BotToken: "${BOT}", SigningSecret: "${SIG}",
		}
		role.Integrations.GitHub = &config.RoleGitHub{
			AppID: 7, AppSlug: "acme-ceo", InstallationID: 9,
			PrivateKey: "${PEM}", WebhookSecret: "${HOOK}",
		}
	})
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg),
	}, "integrations", nil))
	rows, _ := body["integrations"].([]any)
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		if entry["enabled"] == false {
			t.Errorf("%v reports enabled: false with no block to say so, so "+
				"the dashboard draws residue as Paused", entry["key"])
		}
	}
}

// AN EPOCH IS A NUMBER AND NOT A REVISION, and the fleet view carried only
// the number.
//
// `coord.NodeApply.RevisionID` is stored precisely so a mid-transition read can
// name the revision a node is still on; without it a screen can say "two
// epochs behind" but not which revision, when it was activated, or what its
// activator wrote.
func TestTheFleetNamesTheRevisionAndNotJustTheEpoch(t *testing.T) {
	t.Parallel()
	pinned := time.Date(2026, 5, 4, 9, 30, 0, 0, time.UTC)
	backend := queries.StillLeases()
	for _, node := range []string{"node-a", "node-b"} {
		if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(node),
			coord.AcquireOptions{Owner: node + ":1", TTL: time.Minute}); err != nil {
			t.Fatal(err)
		}
	}
	plane := coordmemory.NewFleet()
	published, err := plane.Activate(t.Context(), coord.ActivationRequest{
		RevisionID: "rev-2", Payload: []byte("{}"), At: pinned,
		Summary: "raise the CTO's budget",
		Origin:  coord.RevisionOrigin{Author: "maya", AuthorKind: "operator", Source: "api", CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
	})
	if err != nil {
		t.Fatal(err)
	}
	// ONE NODE ON THE TARGET, one still on its predecessor — which is the
	// state the revision id exists to make visible.
	if err := plane.RecordApply(t.Context(), coord.NodeApply{
		NodeID: "node-a", Epoch: published.Epoch, RevisionID: "rev-2",
		Status: string(configplane.StatusOK), UpdatedAt: pinned,
	}); err != nil {
		t.Fatal(err)
	}
	if err := plane.RecordApply(t.Context(), coord.NodeApply{
		NodeID: "node-b", Epoch: published.Epoch - 1, RevisionID: "rev-1",
		Status: string(configplane.StatusOK), UpdatedAt: pinned,
	}); err != nil {
		t.Fatal(err)
	}

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, Plane: plane, NodeID: "node-a",
	}, "fleet", nil))

	byID := map[string]map[string]any{}
	for _, row := range rows(t, body["nodes"]) {
		byID[fmt.Sprint(row["id"])] = row
	}
	if got := byID["node-a"]["config_revision_id"]; got != "rev-2" {
		t.Errorf("node-a is on %v, want rev-2", got)
	}
	if got := byID["node-b"]["config_revision_id"]; got != "rev-1" {
		t.Errorf("node-b is on %v, want the predecessor it is still running", got)
	}

	// AND WHAT THE TARGET EPOCH STANDS FOR, beside the number every row is
	// compared against.
	activation, ok := body["activation"].(map[string]any)
	if !ok {
		t.Fatalf("activation = %#v, want the pointer's own record", body["activation"])
	}
	switch {
	case activation["revision_id"] != "rev-2":
		t.Errorf("activation names %v, want rev-2", activation["revision_id"])
	case activation["summary"] != "raise the CTO's budget":
		t.Errorf("activation summary = %v", activation["summary"])
	case activation["at"] == "" || activation["at"] == nil:
		t.Error("the activation carries no instant, so a screen cannot say when")
	}
	// ONE READ, so the two cannot disagree: an activation landing between
	// two reads would put "target 42" beside "revision r-41" and describe a
	// fleet that never existed.
	if body["target_epoch"] != activation["epoch"] {
		t.Errorf("target_epoch = %v and activation.epoch = %v — read twice, "+
			"they can describe different fleets", body["target_epoch"],
			activation["epoch"])
	}
}

// WHICH REVISION A NODE ATTEMPTED IS NOT WHICH ONE IT RUNS (#324): a node that
// refused the fleet's revision reports the failed attempt and keeps serving the
// one before it, and the view says both.
//
// NOR IS EITHER WHAT IT WOULD BOOT ON: the boot row moves only after an apply
// succeeds, so `config_boot_revision_id` (node-b) can differ from both. ABSENT
// from a node that boots on nothing (node-a). `config_applied_epoch` is the
// epoch each LAST APPLIED, ABSENT rather than 0 from node-c, which applied
// nothing.
//
// Mutations: answer config_boot_revision_id from Serving, or
// config_applied_epoch from Epoch, and node-b reads as what it runs or refused.
func TestTheFleetViewSaysWhichRevisionEachNodeServes(t *testing.T) {
	t.Parallel()
	pinned := time.Date(2026, 5, 4, 9, 30, 0, 0, time.UTC)
	backend := queries.StillLeases()
	for _, node := range []string{"node-a", "node-b", "node-c"} {
		if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(node),
			coord.AcquireOptions{Owner: node + ":1", TTL: time.Minute}); err != nil {
			t.Fatal(err)
		}
	}
	plane := coordmemory.NewFleet()
	// THE EPOCH node-b still runs: rev-1, activated before the fleet moved.
	before, err := plane.Activate(t.Context(), coord.ActivationRequest{
		RevisionID: "rev-1", Payload: []byte("{}"), At: pinned.Add(-time.Hour),
		Summary: "the company before", Origin: coord.RevisionOrigin{Author: "maya",
			AuthorKind: "operator", Source: "api", CreatedAt: pinned.Add(-time.Hour)},
	})
	if err != nil {
		t.Fatal(err)
	}
	published, err := plane.Activate(t.Context(), coord.ActivationRequest{
		RevisionID: "rev-2", Payload: []byte("{}"), At: pinned, Summary: "add a provider",
		Origin: coord.RevisionOrigin{Author: "maya", AuthorKind: "operator", Source: "api",
			CreatedAt: pinned},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []coord.NodeApply{
		{NodeID: "node-a", Epoch: published.Epoch, RevisionID: "rev-2",
			Applied: published.Epoch, Serving: "rev-2",
			Status: string(configplane.StatusOK), UpdatedAt: pinned},
		{NodeID: "node-b", Epoch: published.Epoch, RevisionID: "rev-2",
			Applied: before.Epoch, Serving: "rev-1",
			Boots: "rev-0", Status: string(configplane.StatusError),
			Error: "no profile for the provider", UpdatedAt: pinned},
		{NodeID: "node-c", Epoch: published.Epoch, RevisionID: "rev-2", Serving: "rev-1",
			Boots: "rev-1", Status: string(configplane.StatusError),
			Error: "no profile for the provider", UpdatedAt: pinned},
	} {
		if err := plane.RecordApply(t.Context(), record); err != nil {
			t.Fatal(err)
		}
	}

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, Plane: plane, NodeID: "node-a",
	}, "fleet", nil))
	byID := map[string]map[string]any{}
	for _, row := range rows(t, body["nodes"]) {
		byID[fmt.Sprint(row["id"])] = row
	}
	for node, want := range map[string]string{"node-a": "rev-2", "node-b": "rev-1",
		"node-c": "rev-1"} {
		if got := byID[node]["config_serving_revision_id"]; got != want {
			t.Errorf("%s serves %v, want %s", node, got, want)
		}
		if got := byID[node]["config_revision_id"]; got != "rev-2" {
			t.Errorf("%s attempted %v, want the fleet's rev-2", node, got)
		}
	}
	if got := byID["node-b"]["config_boot_revision_id"]; got != "rev-0" {
		t.Errorf("node-b boots on %v, want rev-0 — the revision its boot row still "+
			"names while it runs rev-1", got)
	}
	if got, named := byID["node-a"]["config_boot_revision_id"]; named {
		t.Errorf("node-a, which reported no boot revision, boots on %v", got)
	}
	for node, want := range map[string]int64{"node-a": published.Epoch,
		"node-b": before.Epoch} {
		if got := byID[node]["config_applied_epoch"]; got != float64(want) {
			t.Errorf("%s applied epoch %v, want %d", node, got, want)
		}
	}
	if got, named := byID["node-c"]["config_applied_epoch"]; named {
		t.Errorf("node-c, which has applied nothing, applied epoch %v", got)
	}
}

// A FLEET WITH NO ACTIVATION CARRIES NO ACTIVATION RECORD, rather than an
// object of empty strings: a screen given one would render a revision named ""
// activated at the zero time, which is a worse answer than none.
func TestAFleetWithNoActivationCarriesNoRecord(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("node-a"),
		coord.AcquireOptions{Owner: "node-a:1", TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, Plane: coordmemory.NewFleet(), NodeID: "node-a",
	}, "fleet", nil))
	if body["activation"] != nil {
		t.Errorf("activation = %#v on a fleet nobody has activated", body["activation"])
	}
	if body["target_epoch"] != float64(0) {
		t.Errorf("target_epoch = %v, want 0 so the client makes no comparison",
			body["target_epoch"])
	}
}

// HOW FAR A NODE'S OWN COPY HAS COME UP is a different question from its
// config epoch: a node can hold the current revision and still be hydrating
// the state it derives from the log, and only one of those makes its seats
// servable. The presence heartbeat has carried both counts since it existed
// and the fleet answer dropped them.
//
// ABSENT RATHER THAN ZERO for a node that published none, which is the rule
// `in_flight` already follows: a confident 0 of 0 reads as "ready" for a
// process that is simply not saying.
func TestTheFleetSaysHowFarANodesOwnCopyHasComeUp(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	claim := func(node string, meta map[string]any) {
		t.Helper()
		if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(node),
			coord.AcquireOptions{Owner: node + ":1", TTL: time.Minute, Meta: meta},
		); err != nil {
			t.Fatal(err)
		}
	}
	// UNDER THE STATUS KEY, which is where the presence heartbeat puts it
	// and where [coord.StatusFromMeta] looks.
	claim("node-a", map[string]any{coord.StatusKey: coord.NodeStatus{
		AppliersReady: 2, AppliersTotal: 3,
	}.Meta()})
	claim("node-b", map[string]any{coord.StatusKey: coord.NodeStatus{}.Meta()})

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, NodeID: "node-a",
	}, "fleet", nil))
	byID := map[string]map[string]any{}
	for _, row := range rows(t, body["nodes"]) {
		byID[fmt.Sprint(row["id"])] = row
	}
	if got := byID["node-a"]["appliers_ready"]; got != float64(2) {
		t.Errorf("node-a reports %v of its appliers ready, want 2", got)
	}
	if got := byID["node-a"]["appliers_total"]; got != float64(3) {
		t.Errorf("node-a reports a total of %v, want 3", got)
	}
	if _, present := byID["node-b"]["appliers_total"]; present {
		t.Error("a node that published no applier counts carries a total " +
			"anyway, so a screen draws 0 of 0 — which reads as ready")
	}
}

// EACH NODE'S ADMIN POSTURE IS VISIBLE, because a fleet that disagrees about it
// is legal and otherwise silent.
//
// `api.auth.admin` is applied per node, per request, and nothing is written
// when it changes, which makes `refuse` immediate and a fleet whose nodes
// disagree a LEGAL state (a rolling restart, or a deliberate admin node beside
// others). Invisible, a person's authority depends on which node a load
// balancer picks. A node serving no API names no posture rather than reading
// as one that refuses.
//
// Mutation: publish the field under another key, or always, and this goes red.
func TestTheFleetReportsEachNodesAdminPosture(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	claim := func(node string, status coord.NodeStatus) {
		t.Helper()
		if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(node),
			coord.AcquireOptions{
				Owner: node + ":1", TTL: time.Minute,
				Meta: map[string]any{coord.StatusKey: status.Meta()},
			},
		); err != nil {
			t.Fatal(err)
		}
	}
	claim("node-a", coord.NodeStatus{AdminPosture: iam.AdminServe})
	claim("node-b", coord.NodeStatus{AdminPosture: iam.AdminRefuse})
	// A node that serves no API declares none, and must not read as a
	// third opinion.
	claim("node-c", coord.NodeStatus{})

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, NodeID: "node-a",
	}, "fleet", nil))
	byID := map[string]map[string]any{}
	for _, row := range rows(t, body["nodes"]) {
		byID[fmt.Sprint(row["id"])] = row
	}
	for node, want := range map[string]iam.AdminPosture{
		"node-a": iam.AdminServe, "node-b": iam.AdminRefuse,
	} {
		if got := byID[node]["admin"]; got != string(want) {
			t.Errorf("%s reports its admin posture as %v, want %s", node, got, want)
		}
	}
	if _, present := byID["node-c"]["admin"]; present {
		t.Error("a node that serves no API carries an admin posture anyway, so " +
			"a worker binding no API reads as a node that refuses")
	}
}

// EACH NODE'S ROW SAYS WHAT IS FIRING ON IT, which is the one place a person
// reads every node's alarms at once: the health envelope names those of
// whichever node a load balancer sent the request to.
//
// The marks come off the node's own heartbeat, in its order (the
// longest-standing first) and each with when it was raised. A node that
// evaluated its table and found nothing carries an EMPTY list, and one with no
// table it has evaluated carries none at all — a blank drawn as "no alarms"
// would call a node healthy that cannot say.
//
// Mutation: publish the field whatever the node said, or drop its since, and
// this goes red.
func TestTheFleetSaysWhatIsFiringOnEachNode(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	claim := func(node string, status coord.NodeStatus) {
		t.Helper()
		if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(node),
			coord.AcquireOptions{
				Owner: node + ":1", TTL: time.Minute,
				Meta: map[string]any{coord.StatusKey: status.Meta()},
			},
		); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	claim("node-a", coord.NodeStatus{AlarmsEvaluated: true, Alarms: []coord.AlarmMark{
		{Kind: "backup_age", Since: since},
		{Kind: "apply_lag", Since: since.Add(2 * time.Minute)},
		{Kind: "a_newer_kind", Since: since.Add(3 * time.Minute)},
	}})
	claim("node-b", coord.NodeStatus{AlarmsEvaluated: true})
	claim("node-c", coord.NodeStatus{})

	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, NodeID: "node-a",
	}, "fleet", nil))
	byID := map[string]map[string]any{}
	for _, row := range rows(t, body["nodes"]) {
		byID[fmt.Sprint(row["id"])] = row
	}
	// EACH WITH ITS KIND'S WORDS for a person, and none for a kind this build
	// does not raise: a newer node's, partway through a roll.
	backupTitle, backupPerson, _ := statelog.PersonWords(statelog.KindBackupAge)
	lagTitle, lagPerson, _ := statelog.PersonWords(statelog.KindApplyLag)
	want := []any{
		map[string]any{"kind": "backup_age", "since": "2026-03-04T05:06:07Z",
			"title": backupTitle, "person": backupPerson},
		map[string]any{"kind": "apply_lag", "since": "2026-03-04T05:08:07Z",
			"title": lagTitle, "person": lagPerson},
		map[string]any{"kind": "a_newer_kind", "since": "2026-03-04T05:09:07Z"},
	}
	if got := byID["node-a"]["alarms"]; !reflect.DeepEqual(got, want) {
		t.Errorf("node-a reports its alarms as %#v, want %#v", got, want)
	}
	if got, present := byID["node-b"]["alarms"]; !present || !reflect.DeepEqual(got, []any{}) {
		t.Errorf("a node that found nothing firing reports %#v (present %v), want an empty list",
			got, present)
	}
	if got, present := byID["node-c"]["alarms"]; present {
		t.Errorf("a node with no evaluated table reports alarms %#v, so a node that cannot "+
			"say reads as one with nothing firing", got)
	}
}

// A NODE WITHOUT DATA'S ALARMS ARE ON ITS ROW, as a data node's are: it
// evaluates the kinds it measures on its own table, and this view, the
// notices and an operator reading the fleet see them only here.
//
// Mutation: show alarms only for a node that holds data, and this goes red.
func TestTheFleetViewShowsANodeWithoutDatasAlarms(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	since := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	status := coord.NodeStatus{AlarmsEvaluated: true, Alarms: []coord.AlarmMark{
		{Kind: string(statelog.KindObjectiveBurn), Since: since}}}
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("sat-1"), coord.AcquireOptions{
		Owner: "sat-1:1", TTL: time.Minute,
		Meta: map[string]any{"roles": []string{"seats"}, coord.StatusKey: status.Meta()},
	}); err != nil {
		t.Fatal(err)
	}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: backend, NodeID: "sat-1"}, "fleet", nil))
	var row map[string]any
	for _, r := range rows(t, body["nodes"]) {
		if r["id"] == "sat-1" {
			row = r
		}
	}
	marks, _ := row["alarms"].([]any)
	if len(marks) != 1 || marks[0].(map[string]any)["kind"] != string(statelog.KindObjectiveBurn) {
		t.Errorf("a seat-only node's row carries alarms %#v (row %v), want objective_burn", row["alarms"], row)
	}
}

// awayNodes is the nodes that take no work, or why nobody can say which.
type awayNodes struct {
	nodes []engine.AwayNode
	err   error
}

func (a awayNodes) Away(context.Context) ([]engine.AwayNode, error) { return a.nodes, a.err }

// THE FLEET SAYS WHICH NODES ARE AWAY, each as the dashboard declares it, and that nobody
// is, which is a list with nothing in it: a node that restarts holds no lease for a while,
// so without this it is one that vanished. FAILING TO READ THEM FAILS THE ANSWER, or
// a node on its way back reads as gone.
//
// Mutation: drop `away` where it is empty; answer a record nobody could read as an empty
// one; rename a field on one side.
func TestTheFleetSaysWhichNodesAreAway(t *testing.T) {
	t.Parallel()
	ask := func(away awayNodes) (any, error) {
		r := queries.NewRegistry()
		queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: queries.StillLeases(),
			NodeID: "node-a", Company: companySource(t, company(t)), FleetNodes: away})
		return r.Answer(everyGrant(t), "fleet", nil)
	}

	restarting := engine.AwayNode{Node: "node-b", Peer: "NrtCLpuY", Reason: coord.AwayRestart, State: coord.AwayWaiting,
		Mode: "seal", By: "ada", ByKind: iam.ActorHuman, OperatorID: "session:0f3c", Since: pinned,
		Waits: "node-c isn't running"}
	stopped := engine.AwayNode{Node: "node-c", Peer: "9iReXzcw", Reason: coord.AwayStop, State: coord.AwayDraining,
		Since: pinned, InFlight: 3}
	failed := engine.AwayNode{Node: "node-d", Peer: "bkCGheKT", Reason: coord.AwayRestart, State: coord.AwayFailed, Since: pinned,
		Failed: &engine.AwayFailure{Error: "no such key", Version: "v1.2.3", Tries: 2, Since: pinned, NextTry: pinned.Add(time.Minute)}}
	for _, nodes := range [][]engine.AwayNode{{}, {restarting, stopped, failed}} {
		said, err := ask(awayNodes{nodes: nodes})
		if err != nil {
			t.Fatal(err)
		}
		rows := rowsOf(t, asMap(t, said)["away"])
		if len(rows) != len(nodes) {
			t.Fatalf("the fleet says %v are away, want %d nodes", rows, len(nodes))
		}
		if len(rows) == 0 {
			continue
		}
		holdShape(t, "AwayNode", rows, false)
		holdShape(t, "AwayFailure", []map[string]any{asMap(t, rows[2]["failed"])}, true)
		if rows[0]["node"] != "node-b" || rows[0]["waits"] != "node-c isn't running" || rows[1]["in_flight"] != 3.0 {
			t.Errorf("the fleet says %v are away, want them as the engine says them, in its order", rows)
		}
	}

	if said, err := ask(awayNodes{err: errors.New("the store is down")}); err == nil {
		t.Errorf("a record nobody could read answered %v", said)
	}
}

// THE PAGE SCREEN READS WHAT THESE ANSWERS SEND, in both directions — every
// member `contract/pages.ts` declares is a key the engine sends, and every key
// it sends is declared, down to the rows inside the lists. A field renamed
// here without the client is a rail line that reads undefined.
func TestThePageScreenReadsWhatTheseAnswersSend(t *testing.T) {
	t.Parallel()
	f := newSpendFixture(t)
	at := time.Date(2026, 9, 24, 3, 0, 0, 0, time.UTC)
	f.reads("node-a", "2026-09-25", "lead", 1,
		usage.Read{PageID: readPage, Backend: "native", Via: "search", Count: 1, LastAt: at,
			LastTurnID: "run-a", LastWorkKey: "wk-1", LastQuery: "dhcp"},
		read("skill_loaded", 1, at, "run-a", ""))
	sources := f.sources()
	// A PLACE ON A TASK WHOSE KEY ANOTHER TASK CLAIMED FIRST, so the row
	// carries `key_collision` — the field a link needs to reach this task by
	// its id rather than open the claimant by the key.
	sources.Work = &stubWork{places: map[string]worklet.TurnPlace{
		"run-a": {TaskID: "t-1", Key: "ENG-412", KeyCollision: true,
			Title: "Retry PXE boot", Ordinal: 2}}}
	sources.Pages = &stubPages{detail: doclet.Detail{Page: doclet.Page{ID: readPage}, Skill: true}}
	// A BACKLINK TO EACH HOLDER OF ONE KEY, so a row carries `key_collision`
	// — the field the rail needs to open the duplicate by its id rather than
	// the claimant by the key — and a row without it says the flag is
	// optional.
	sources.Backlinks = stubBacklinks{links: search.Backlinks{
		Pages: []search.PageLink{{ID: "p-2", Container: "ENG", Title: "On-call"}},
		Tasks: []search.TaskLink{
			{ID: "t-0", Key: "ENG-412", Title: "Retry", Status: "todo",
				Via: []string{search.TaskLinkedPage}},
			{ID: "t-1", Key: "ENG-412", KeyCollision: true, Title: "Retry PXE boot",
				Status: "todo", Via: []string{search.TaskCitesPage}},
		},
		PagesTotal: 1, TasksTotal: 2,
	}}

	reads := asMap(t, askRaw(t, registryOver(t, sources), "page_reads", map[string]any{"page": readPage}))
	holdShape(t, "PageReadsAnswer", []map[string]any{reads}, false)
	readers := rowsOf(t, reads["readers"])
	holdShape(t, "PageReadRow", readers, false)
	var places []map[string]any
	for _, r := range readers {
		if place, ok := r["last_work_item"].(map[string]any); ok {
			places = append(places, place)
		}
	}
	holdShape(t, "TurnPlace", places, false)

	page := asMap(t, askRaw(t, registryOver(t, sources), "page", map[string]any{"id": readPage}))
	holdShape(t, "SkillLoad", rowsOf(t, page["skill_loaded_by"]), false)
	links := asMap(t, page["linked_from"])
	holdShape(t, "PageBacklinks", []map[string]any{links}, false)
	holdShape(t, "PageLink", rowsOf(t, links["pages"]), false)
	holdShape(t, "TaskLink", rowsOf(t, links["tasks"]), false)
}
