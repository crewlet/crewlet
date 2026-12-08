package appstoreconnect

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// THE PROBE'S READS TELL EVERY ROLE APART, from the operation table's roles
// alone: a table change that makes two roles answer alike fails here before a
// key is ever read as the wrong one.
func TestTheRoleProbeTellsEveryRoleApart(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, role := range probeRoles {
		answers := make([]probeAnswer, len(probes))
		key := ""
		for i, pr := range probes {
			op, ok := Catalog().Operation(pr.op)
			if !ok || op.Method != "GET" {
				t.Fatalf("probe %s is not a read of the table", pr.op)
			}
			answers[i] = probeAnswer{op: pr.op, known: true, may: growth.Permits(op, []string{role})}
			if answers[i].may {
				key += "1"
			} else {
				key += "0"
			}
		}
		if other, dup := seen[key]; dup {
			t.Fatalf("%s and %s answer the probe alike", role, other)
		}
		seen[key] = role
		if got := rolesOf(answers); len(got) != 1 || got[0] != role {
			t.Fatalf("rolesOf(%s's answers) = %v", role, got)
		}
	}
	alive, _ := Catalog().Operation(aliveOp)
	for _, role := range probeRoles {
		if !growth.Permits(alive, []string{role}) {
			t.Fatalf("%s may not make the alive read, so a narrow key would read as a dead one", role)
		}
	}
}

func testKey(t *testing.T) string {
	t.Helper()
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(priv)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// signRig is a product whose company connects team main and holds no key,
// and whose seat growth is signed as signer says.
func signRig(t *testing.T, signer seataccess.Signer, err error) *Product {
	t.Helper()
	sealed := testKey(t)
	on := true
	company := &config.Company{
		Integrations: config.Integrations{AppStoreConnect: &config.AppStoreConnect{Enabled: true,
			Connections: map[string]config.AppStoreConnectTeam{"main": {IssuerID: "57246542-96fe-1a63-e053-0824d011072a"}}}},
		Roles: []config.Role{{Name: "Growth", Handle: "growth", Integrations: config.RoleIntegrations{
			AppStoreConnect: &config.RoleAppStoreConnect{Enabled: &on, Apps: []string{"111"}}}}},
	}
	return New(Deps{
		Company: func() *config.Company { return company },
		Resolve: func(string) string { return sealed },
		Identity: func(context.Context, string) (seataccess.Signer, error) {
			return signer, err
		},
	})
}

func own(role, team string) seataccess.Signer {
	return ownChecked(role, team, seataccess.IdentityReady)
}

func ownChecked(role, team string, status seataccess.IdentityStatus) seataccess.Signer {
	return seataccess.Signer{Own: true, Record: &seataccess.IdentityRecord{ID: "TESTKEY001",
		Credential: &seataccess.Credential{Variable: "APP_STORE_CONNECT_KEY_GROWTH"},
		Check:      &seataccess.IdentityCheck{Status: status, Role: role, Team: team}}}
}

// WHO SIGNS EACH CALL (ADR-0179): the seat's own verified key, for whatever
// its role may make, and nothing else: a call its role may not make, an act
// only Admin may make, a seat with no key, a key Apple refused and a key of a
// team the company no longer connects are each refused before Apple is asked,
// in words naming what to do. Crewlet holds no key of the company's to fall to.
//
// Mutation: let keyOf answer a key whose check failed, or let sign pass a call
// its role may not make, and an agent's call reaches Apple unsigned by a
// working key of its own.
func TestASeatsCallsGoAsItsOwnKeyOrAreRefused(t *testing.T) {
	t.Parallel()
	op := func(id string, class growth.Class) made {
		o, _ := Catalog().Operation(id)
		return made{op: o, class: class}
	}
	for _, c := range []struct {
		name   string
		signer seataccess.Signer
		err    error
		level  growth.Level
		m      made
		said   string
	}{
		{"own key, a read its role makes", own("Marketing", "main"), nil, growth.LevelRead,
			op("apps_customerReviews_getToManyRelated", growth.ClassRead), ""},
		{"own key, a change its role makes", own("App Manager", "main"), nil, growth.LevelOperate,
			op("builds_updateInstance", growth.ClassOperate), ""},
		{"own key, a read no fitting role makes", own("Marketing", "main"), nil, growth.LevelRead,
			op("financeReports_getCollection", growth.ClassRead), "never holds"},
		{"own key, a change its role may not make", own("Marketing", "main"), nil, growth.LevelOperate,
			op("builds_updateInstance", growth.ClassOperate), "App Manager"},
		{"an act only Admin may make", own("App Manager", "main"), nil, growth.LevelAdminister,
			op("alternativeDistributionDomains_createInstance", growth.ClassAdmin), "holds no Admin key"},
		{"no key of its own", seataccess.Signer{Own: true}, nil, growth.LevelRead,
			op("apps_customerReviews_getToManyRelated", growth.ClassRead), "Set up identity"},
		{"a key Apple refused", ownChecked("Marketing", "main", seataccess.IdentityRefused), nil, growth.LevelRead,
			op("apps_customerReviews_getToManyRelated", growth.ClassRead), "Set up identity"},
		{"a key of a team no longer connected", own("Marketing", "other"), nil, growth.LevelRead,
			op("apps_customerReviews_getToManyRelated", growth.ClassRead), "no longer connects"},
		{"the ledger unread", seataccess.Signer{}, errors.New("coord: unavailable"), growth.LevelRead,
			op("apps_customerReviews_getToManyRelated", growth.ClassRead), "could not read"},
	} {
		p := signRig(t, c.signer, c.err)
		m := c.m
		key, err := p.keyOf(t.Context(), "growth")
		if err == nil {
			m.key, m.team = key, key.team
			err = sign(&m, c.level)
		}
		var r *growth.Refusal
		switch {
		case c.said == "" && err != nil:
			t.Errorf("%s: refused %v, want signed with its own key", c.name, err)
		case c.said == "":
			if m.key.client == nil || m.team == nil || m.team.id != "main" {
				t.Errorf("%s: signed with %+v", c.name, m.key)
			}
		case !errors.As(err, &r) || !strings.Contains(r.Error(), c.said):
			t.Errorf("%s: answered %v, want a refusal saying %q", c.name, err, c.said)
		}
	}
}

// TestEachRoleProbeHoldsApplesRoles pins each role probe to the roles Apple
// publishes for it, so a table edit that would misread a key fails here.
// Sources: developer.apple.com/support/roles (the task matrix, quoted per
// probe), the API's background-assets and analytics pages; Access to Reports
// is a key's role the matrix omits, which the analytics page names.
func TestEachRoleProbeHoldsApplesRoles(t *testing.T) {
	t.Parallel()
	documented := map[string][]string{
		// "Manage webhooks".
		"apps_webhooks_getToManyRelated": {RoleAccountHolder, RoleAdmin, RoleAppManager},
		// "one of the following user roles: ADMIN, APP MANAGER, DEVELOPER".
		"apps_backgroundAssets_getToManyRelated": {RoleAccountHolder, RoleAdmin, RoleAppManager, RoleDeveloper},
		// "View app accessibility support".
		"apps_accessibilityDeclarations_getToManyRelated": {RoleAccountHolder, RoleAdmin, RoleAppManager,
			RoleDeveloper, RoleMarketing},
		// "View app analytics"; the API's "ADMIN, SALES AND REPORTS, FINANCE".
		"apps_analyticsReportRequests_getToManyRelated": {RoleAccountHolder, RoleAdmin, RoleFinance, RoleSales,
			RoleAccessToReports},
		// "View payments and financial reports".
		"financeReports_getCollection": {RoleAccountHolder, RoleAdmin, RoleFinance},
		// "View crash and energy logs in Xcode Organizer": every role of the matrix.
		"apps_perfPowerMetrics_getToManyRelated": {RoleAccountHolder, RoleAdmin, RoleAppManager, RoleDeveloper,
			RoleFinance, RoleMarketing, RoleSales, RoleCustomerSupport},
	}
	if len(documented) != len(probes) {
		t.Fatalf("%d probes, %d with Apple's roles pinned", len(probes), len(documented))
	}
	for _, pr := range probes {
		id := pr.op
		want, ok := documented[id]
		if !ok {
			t.Fatalf("probe %s has no roles Apple publishes pinned here", id)
		}
		op, _ := Catalog().Operation(id)
		got := slices.Sorted(slices.Values(op.Roles))
		if !slices.Equal(got, slices.Sorted(slices.Values(want))) {
			t.Errorf("%s: the table gives %v, Apple %v", id, got, want)
		}
	}
}

// EVERY PROBE IS A REQUEST ITS READ TAKES, from Apple's document: limit only
// where the read pages, its answer's media type, and each required parameter
// filled from a value the check holds. Only finance reports wait for the
// vendor number; a new probe needing a value the check never holds fails here.
//
// Mutation: send limit to every probe, or leave Accept to JSON, and Apple
// refuses the request before it reads the role.
func TestEveryProbeIsARequestItsReadTakes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)
	for _, pr := range probes {
		shape := readShapes()[pr.op]
		req, missing := probeRequest(pr.op, "111", probeValues("85012345", now))
		if missing != "" {
			t.Fatalf("%s cannot be made: no %s", pr.op, missing)
		}
		if req.Query.Has("limit") != shape.limit || req.Accept != shape.accept {
			t.Errorf("%s: limit %v and Accept %q, its read takes limit %v and answers %q", pr.op,
				req.Query.Has("limit"), req.Accept, shape.limit, shape.accept)
		}
		for _, name := range shape.required {
			if req.Query.Get(name) == "" {
				t.Errorf("%s leaves its required %s out", pr.op, name)
			}
		}
		if strings.Contains(req.Path, "{") {
			t.Errorf("%s: path %s keeps a template", pr.op, req.Path)
		}
		_, missing = probeRequest(pr.op, "111", probeValues("", now))
		if wantMissing := pr.op == "financeReports_getCollection"; (missing != "") != wantMissing {
			t.Errorf("%s without a vendor number: missing %q", pr.op, missing)
		}
	}
	if got := probeValues("", now).Get("filter[reportDate]"); got != "2026-01" {
		t.Errorf("the finance probe reads fiscal month %s on March 31, want the month before last, 2026-01", got)
	}
}

// AN ANSWER ABOUT THE REQUEST'S SHAPE SAYS NOTHING OF THE ROLE: the answers
// Apple gave an App Manager key's malformed probes (limit on a to-one read,
// JSON asked of finance reports and metrics) leave App Manager among the
// roles, never none.
//
// Mutation: count a 400 or a 406 as a read the role may make, and these
// answers fit no role.
func TestAShapeRefusalSaysNothingOfTheRole(t *testing.T) {
	t.Parallel()
	var answers []probeAnswer
	for _, live := range []struct {
		op     string
		status int
		code   string
	}{
		{"apps_appPriceSchedule_getToOneRelated", 400, "PARAMETER_ERROR.ILLEGAL"},
		{"apps_backgroundAssets_getToManyRelated", 200, ""},
		{"apps_analyticsReportRequests_getToManyRelated", 403, "FORBIDDEN_ERROR"},
		{"financeReports_getCollection", 406, "NOT_ACCEPTABLE"},
		{"apps_perfPowerMetrics_getToManyRelated", 406, "NOT_ACCEPTABLE"},
	} {
		var err error
		if live.status >= 400 {
			err = &APIError{Status: live.status, Code: live.code}
		}
		a, fault := heard(probeAnswer{op: live.op}, Response{Status: live.status}, err)
		if fault != nil {
			t.Fatalf("%s: Apple's answer read as a fault: %v", live.op, fault)
		}
		if shape := live.status == 400 || live.status == 406; shape && a.known {
			t.Fatalf("%s: %d %s counted as a role answer", live.op, live.status, live.code)
		}
		answers = append(answers, a)
	}
	if got := rolesOf(answers); !slices.Contains(got, RoleAppManager) {
		t.Fatalf("an App Manager key's answers leave %v", got)
	}
	for _, c := range []struct {
		err   APIError
		shape bool
	}{
		{APIError{Status: 400, Code: "PARAMETER_ERROR.ILLEGAL"}, true},
		{APIError{Status: 400, Code: "PARAMETER_ERROR.REQUIRED"}, true},
		{APIError{Status: 406, Code: "NOT_ACCEPTABLE"}, true},
		{APIError{Status: 415}, true},
		{APIError{Status: 422}, true},
		{APIError{Status: 403, Code: "FORBIDDEN_ERROR"}, false},
		{APIError{Status: 404, Code: "NOT_FOUND"}, false},
		{APIError{Status: 409, Code: "ENTITY_ERROR"}, false},
	} {
		if got := c.err.RequestShape(); got != c.shape {
			t.Errorf("%d %s: RequestShape %v", c.err.Status, c.err.Code, got)
		}
	}
}
