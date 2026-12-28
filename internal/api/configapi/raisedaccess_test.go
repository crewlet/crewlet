package configapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/configapi"
)

// accessDoc is leadDoc with Meta Ads Manager connected and the Platform team on it: the
// SRE at operate, the Staff Engineer at read, the Toolsmith off.
func accessDoc() string {
	doc := strings.Replace(leadDoc, "mcp_servers:\n", `integrations:
  meta_ads: {enabled: true, app_id: "1", app_secret: "${META_APP_SECRET}", read_token: "${META_READ_TOKEN}", operate_token: "${META_OPERATE_TOKEN}"}
mcp_servers:
`, 1)
	on := func(doc, handle, indent, block string) string {
		return strings.Replace(doc, "handle: "+handle+"\n",
			"handle: "+handle+"\n"+indent+"integrations: {meta_ads: "+block+"}\n", 1)
	}
	doc = on(doc, "sre", "            ", "{enabled: true, level: operate, ad_accounts: [act_1]}")
	doc = on(doc, "staff-eng", "            ", "{enabled: true, level: read, ad_accounts: [act_1]}")
	return on(doc, "toolsmith", "                ", "{enabled: false, level: read, ad_accounts: [act_1]}")
}

func accessSurface(t *testing.T) *surface {
	t.Helper()
	s := newSurface(t)
	s.seed(t, accessDoc())
	return s
}

// adsAt sets a seat entity's Meta Ads Manager block.
func adsAt(on bool, level string) func(map[string]any) {
	return func(seat map[string]any) {
		seat["integrations"] = map[string]any{"meta_ads": map[string]any{"enabled": on,
			"level": level, "ad_accounts": []any{"act_1"}}}
	}
}

// inTeam is an edit of one seat of a unit entity.
func inTeam(t *testing.T, handle string, edit func(map[string]any)) func(map[string]any) {
	t.Helper()
	return func(unit map[string]any) {
		for _, seat := range rolesOf(unit) {
			if s, _ := seat.(map[string]any); str(s["handle"]) == handle {
				edit(s)
				return
			}
		}
		t.Fatalf("the unit holds no %s", handle)
	}
}

// raisedParts is a refusal's `raises` parts, as `<seat> <value>: <detail>`.
func raisedParts(t *testing.T, res *httptest.ResponseRecorder) []string {
	t.Helper()
	refusedParts(t, res)
	list, _ := decode(t, res)["refused"].([]any)
	var out []string
	for _, item := range list {
		if r, _ := item.(map[string]any); str(r["why"]) == "raises" {
			out = append(out, str(r["id"])+" "+str(r["value"])+": "+str(r["detail"]))
		}
	}
	return out
}

// RAISING AN AGENT'S ACCESS IS AN ADMINISTRATOR'S ON EVERY ROUTE A LEAD WRITES,
// as it is on the integration's Agents tab: the seat, the unit holding it, a
// seat the unit gains, one under another handle, the whole document, a patch of
// it and a check of any. The refusal names the agent, the integration and what
// would be raised, and nothing is stored.
//
// Mutation: leave OrgDiff.Raised out of admit, and every write lands.
func TestALeadRaisesNoAgentsAccessOnAnyRoute(t *testing.T) {
	t.Parallel()
	const (
		on    = " integrations.meta_ads.enabled: Meta Ads Manager would be turned on"
		added = " integrations.meta_ads.enabled: Meta Ads Manager would be on for a new agent, which an agent under another handle also is"
		up    = "staff-eng integrations.meta_ads.level: its Meta Ads Manager level would be operate, was read"
	)
	raisedDoc := strings.Replace(accessDoc(), "level: read, ad_accounts: [act_1]}}\n            llm: zulu\n            mcp_env",
		"level: operate, ad_accounts: [act_1]}}\n            llm: zulu\n            mcp_env", 1)
	if raisedDoc == accessDoc() {
		t.Fatal("the raised document is the seeded one, so its case holds nothing")
	}
	entity := func(kind, id string, edit func(map[string]any)) func(*testing.T, *surface, string) *httptest.ResponseRecorder {
		return func(t *testing.T, s *surface, query string) *httptest.ResponseRecorder {
			t.Helper()
			return putEntityAs(t, s, platformLead(), kind, id, edit, query)
		}
	}
	document := func(method string) func(*testing.T, *surface, string) *httptest.ResponseRecorder {
		return func(t *testing.T, s *surface, query string) *httptest.ResponseRecorder {
			t.Helper()
			body := companyJSON(t, raisedDoc)
			if method == http.MethodPatch {
				var company map[string]any
				if err := json.Unmarshal(body, &company); err != nil {
					t.Fatal(err)
				}
				body, _ = json.Marshal(map[string]any{"units": company["units"]})
			}
			return doAs(t, s, platformLead(), method, "/config"+query, string(body),
				map[string]string{"X-Summary": "raise"})
		}
	}
	for _, tc := range []struct {
		name  string
		write func(*testing.T, *surface, string) *httptest.ResponseRecorder
		want  string
	}{
		{"the seat, turned on", entity(configapi.EntityRoles, "toolsmith", adsAt(true, "read")), "toolsmith" + on},
		{"the seat, raised", entity(configapi.EntityRoles, "staff-eng", adsAt(true, "operate")), up},
		{"the unit", entity(configapi.EntityUnits, "platform", inTeam(t, "staff-eng", adsAt(true, "operate"))), up},
		{"a seat added", entity(configapi.EntityUnits, "platform", func(unit map[string]any) {
			seat := map[string]any{"name": "New", "handle": "new-eng", "llm": "zulu"}
			adsAt(true, "read")(seat)
			unit["roles"] = append(rolesOf(unit), seat)
		}), "new-eng" + added},
		{"another handle", entity(configapi.EntityUnits, "platform", inTeam(t, "sre", func(seat map[string]any) {
			seat["handle"] = "reliability"
		})), "reliability" + added},
		{"the document", document(http.MethodPut), up},
		{"a patch", document(http.MethodPatch), up},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := accessSurface(t)
			before := activeRevision(t, s)
			for _, query := range []string{"?dry_run=true", ""} {
				if got := raisedParts(t, tc.write(t, s, query)); !slices.Equal(got, []string{tc.want}) {
					t.Errorf("%q refused %v, want %q", query, got, tc.want)
				}
			}
			if after := activeRevision(t, s); after != before {
				t.Errorf("a refused write moved the active revision to %s", after)
			}
		})
	}
}

// A REVERT THAT WOULD PUT AN INTEGRATION BACK ON IS A RAISE TOO: an
// administrator turned it off, and the lead reverts that.
func TestALeadsRevertPutsNoIntegrationBackOn(t *testing.T) {
	t.Parallel()
	s := accessSurface(t)
	on := activeRevision(t, s)
	if res := putEntityAs(t, s, adminPerson(), configapi.EntityRoles, "sre", adsAt(false, "operate"),
		""); res.Code != http.StatusCreated {
		t.Fatalf("an administrator turning it off = %d: %s", res.Code, res.Body)
	}
	got := raisedParts(t, doAs(t, s, platformLead(), http.MethodPost, "/config/revisions/"+on+"/revert", "", nil))
	if want := []string{"sre integrations.meta_ads.enabled: Meta Ads Manager would be turned on"}; !slices.Equal(got, want) {
		t.Errorf("refused %v, want %v", got, want)
	}
}

// WHAT STAYS THE LEAD'S: saving anything else of an agent an administrator gave
// access, the same of a unit where one of its agents changes, turning an
// integration off, lowering it, removing the block, moving the agent between
// the lead's teams and adding an agent that is on nowhere. And an administrator
// raises, as before.
//
// Mutation: list a seat whose block did not change, or judge a lowered level as
// a raise, and a case here is refused.
func TestALeadStillEditsAndLowersAnAgentsAccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind, id string
		edit           func(map[string]any)
	}{
		{"the agent's goal", configapi.EntityRoles, "sre", func(e map[string]any) { e["goal"] = "keep it up" }},
		{"one agent of the unit", configapi.EntityUnits, "platform",
			inTeam(t, "sre", func(e map[string]any) { e["goal"] = "keep it up" })},
		{"off", configapi.EntityRoles, "sre", adsAt(false, "operate")},
		{"lowered", configapi.EntityRoles, "sre", adsAt(true, "read")},
		{"the block removed", configapi.EntityRoles, "sre", func(e map[string]any) { delete(e, "integrations") }},
		{"moved to the team below", configapi.EntityUnits, "platform", func(unit map[string]any) {
			roles, sre := takeSeat(t, rolesOf(unit), "sre")
			unit["roles"] = roles
			tooling := childOf(t, unit, "tooling")
			tooling["roles"] = append(rolesOf(tooling), sre)
		}},
		{"an agent added with no integration", configapi.EntityUnits, "platform", func(unit map[string]any) {
			unit["roles"] = append(rolesOf(unit), map[string]any{"name": "New", "handle": "new-eng", "llm": "zulu"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := accessSurface(t)
			if res := putEntityAs(t, s, platformLead(), tc.kind, tc.id, tc.edit, ""); res.Code != http.StatusCreated {
				t.Errorf("a lead's save = %d: %s", res.Code, res.Body)
			}
		})
	}
	s := accessSurface(t)
	if res := putEntityAs(t, s, adminPerson(), configapi.EntityRoles, "toolsmith", adsAt(true, "operate"),
		""); res.Code != http.StatusCreated {
		t.Errorf("an administrator turning it on = %d: %s", res.Code, res.Body)
	}
}
