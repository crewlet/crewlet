package setupapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/connection"
)

// placesCompany connects Google Cloud, whose agents work in two projects beside
// the identity project, and an Atlassian organization whose id is a reference.
const placesCompany = `{
  "name": "Acme",
  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
  "roles": [{"name": "SRE Lead", "handle": "sre-lead", "llm": "zulu",
    "integrations": {"google_cloud": {"enabled": true, "level": "viewer", "projects": ["acme-web", "acme-data"]}}}],
  "integrations": {
    "google_cloud": {"enabled": true, "provisioning": {"identity_project": "acme-crewlet-id",
      "provider": "projects/123456789012/locations/global/workloadIdentityPools/crewlet/providers/crewlet-engine",
      "federation_key": "${GOOGLE_CLOUD_FEDERATION_KEY}"}},
    "atlassian": {"org_id": "${ORG_ID}", "api_key": "${ORG_KEY}"}
  }
}`

// placesOf is the places route's answer for kind.
func placesOf(t *testing.T, s *surface, kind string) (int, []map[string]any) {
	t.Helper()
	res := s.do(t, http.MethodGet, "/setup/integrations/"+kind+"/places", "", nil)
	var body struct {
		Places []map[string]any `json:"places"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &body)
	return res.Code, body.Places
}

// VENDOR PAGES ARE BUILT FROM THE COMPANY'S CONFIG, references resolved, one per
// value, home first, each shortcut with its root, for a setup reader only. Mutation: skip the resolution,
// build a value the config lacks, or mount the route under a wider verb.
func TestAnIntegrationsVendorPagesAreTheCompanysOwn(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, placesCompany)
	s.vault.mu.Lock()
	s.vault.values = map[string]string{"ORG_ID": "0f3a6c1e-0000-4000-8000-00000000c0de"}
	s.vault.mu.Unlock()

	code, cloud := placesOf(t, s, "google_cloud")
	if code != http.StatusOK || len(cloud) == 0 || cloud[0]["root"] != "home" || cloud[0]["place"] != nil {
		t.Fatalf("google_cloud places = %d %v, want 200 with the home first", code, cloud)
	}
	var quotas []string
	for _, p := range cloud {
		if _, addressed := p["url"]; addressed {
			t.Errorf("a place answered its address %v; only a card carries one", p)
		}
		if p["place"] == "quotas" {
			quotas = append(quotas, p["which"].(string))
			if p["root"] != "console" {
				t.Errorf("the quotas shortcut answered %v, want it under its root", p)
			}
		}
	}
	if want := []string{"acme-crewlet-id", "acme-web", "acme-data"}; !slices.Equal(quotas, want) {
		t.Errorf("quotas pages = %v, want one per project %v", quotas, want)
	}

	code, admin := placesOf(t, s, "atlassian")
	if code != http.StatusOK || !slices.ContainsFunc(admin, func(p map[string]any) bool { return p["place"] == "api_keys" }) {
		t.Errorf("atlassian places = %v, want the organization's API keys", admin)
	}
	var body struct {
		Values map[string][]string `json:"values"`
	}
	res := s.do(t, http.MethodGet, "/setup/integrations/atlassian/places", "", nil)
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil ||
		!slices.Equal(body.Values["org_id"], []string{"0f3a6c1e-0000-4000-8000-00000000c0de"}) {
		t.Errorf("atlassian values = %v (%v), want the resolved organization", body.Values, err)
	}

	if code, _ := placesOf(t, s, "ssh"); code != http.StatusNotFound {
		t.Errorf("a kind with no vendor pages = %d, want 404", code)
	}

	narrow := newSurface(t)
	narrow.seedDocument(t, placesCompany)
	narrow.grants = slices.Clone(iam.Apps)
	if code, _ := placesOf(t, narrow, "google_cloud"); code != http.StatusForbidden {
		t.Errorf("a person holding every app and not admin = %d, want 403", code)
	}
}

// A CONNECTION'S PAGES ARE ITS MODULE'S, filled from its settings and from what it has on
// the atlas, and one page's values are listed to a bound while the answer has them all.
// An atlas that can't be read is said, never answered as a company that has nothing.
// Mutation: drop the bound, or answer without the atlas.
func TestAConnectionsPagesAreItsModules(t *testing.T) {
	t.Parallel()
	s := staffedBy(t, pagedDigest, "true")
	s.onAtlas = connection.OnAtlas{}
	for i := range 40 {
		s.onAtlas[atlas.KindService] = append(s.onAtlas[atlas.KindService], fmt.Sprintf("queue-%02d", i))
	}
	res := s.do(t, http.MethodGet, "/setup/integrations/desk/places", "", nil)
	var body struct {
		Values map[string][]string `json:"values"`
		Places []struct {
			Place, Root, Which string
			Label              []string
		} `json:"places"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || res.Code != http.StatusOK {
		t.Fatalf("the desk's places = %d %s, %v", res.Code, res.Body, err)
	}
	if len(body.Values["args.queue"]) != 40 || !slices.Equal(body.Values["company.plan.page"], []string{"api"}) ||
		body.Values["company.country"] != nil {
		t.Errorf("the values are %q", body.Values)
	}
	var got []string
	for _, p := range body.Places {
		got = append(got, p.Root)
	}
	if want := slices.Concat([]string{"home", "plan"}, slices.Repeat([]string{"queue"}, 25)); !slices.Equal(got, want) {
		t.Errorf("the places are %q, want %q", got, want)
	}
	if q := body.Places[2]; q.Which != "queue-00" || !slices.Equal(q.Label, []string{"Acme Desk", "queue-00"}) {
		t.Errorf("a queue's page is %+v", q)
	}
	if strings.Contains(res.Body.String(), "app.desk.example.com") {
		t.Error("a place answered its address; only a card carries one")
	}

	s.atlasDown = true
	if code, _ := placesOf(t, s, "desk"); code != http.StatusServiceUnavailable {
		t.Errorf("with the atlas unread the places = %d, want 503", code)
	}
	if code, _ := placesOf(t, staffed(t, "true"), "desk"); code != http.StatusNotFound {
		t.Errorf("a module that names no page = %d, want 404", code)
	}
}
