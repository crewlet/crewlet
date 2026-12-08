package setupapi_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
)

// placesCompany connects Google Play with two developer accounts and
// Cloudflare with its account named by a reference.
const placesCompany = `{
  "name": "Acme",
  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
  "roles": [{"name": "SRE Lead", "handle": "sre-lead", "llm": "zulu"}],
  "integrations": {
    "google_play": {"developer_accounts": ["5678901234567890123", "1111"], "apps": ["com.example.app"],
      "console_apps": {"com.example.app": "1111/4975123456789012345"}},
    "cloudflare": {"provisioning": {"account_id": "${CF_ACCOUNT}", "zones": ["example.com"]}}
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
	s.vault.values = map[string]string{"CF_ACCOUNT": "0123456789abcdef0123456789abcdef"}
	s.vault.mu.Unlock()

	code, play := placesOf(t, s, "google_play")
	if code != http.StatusOK || len(play) == 0 || play[0]["root"] != "home" || play[0]["place"] != nil {
		t.Fatalf("google_play places = %d %v, want 200 with the home first", code, play)
	}
	var lists []string
	for _, p := range play {
		if _, addressed := p["url"]; addressed {
			t.Errorf("a place answered its address %v; only a card carries one", p)
		}
		if p["place"] == "app_list" {
			lists = append(lists, p["which"].(string))
		}
	}
	if want := []string{"5678901234567890123", "1111"}; !slices.Equal(lists, want) {
		t.Errorf("app lists = %v, want one per developer account %v", lists, want)
	}
	i := slices.IndexFunc(play, func(p map[string]any) bool { return p["place"] == "internal_testing" })
	if i < 0 || play[i]["root"] != "app" || play[i]["which"] != "com.example.app" {
		t.Errorf("google_play places = %v, want the console app's internal testing by its package", play)
	}

	code, cf := placesOf(t, s, "cloudflare")
	i = slices.IndexFunc(cf, func(p map[string]any) bool { return p["place"] == "zone" })
	if code != http.StatusOK || i < 0 || cf[i]["which"] != "example.com" {
		t.Errorf("cloudflare places = %v, want the zone", cf)
	}
	var body struct {
		Values map[string][]string `json:"values"`
	}
	res := s.do(t, http.MethodGet, "/setup/integrations/cloudflare/places", "", nil)
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil ||
		!slices.Equal(body.Values["account_id"], []string{"0123456789abcdef0123456789abcdef"}) {
		t.Errorf("cloudflare values = %v (%v), want the resolved account", body.Values, err)
	}

	if code, _ := placesOf(t, s, "ssh"); code != http.StatusNotFound {
		t.Errorf("a kind with no vendor pages = %d, want 404", code)
	}

	narrow := newSurface(t)
	narrow.seedDocument(t, placesCompany)
	narrow.grants = slices.Clone(iam.Apps)
	if code, _ := placesOf(t, narrow, "google_play"); code != http.StatusForbidden {
		t.Errorf("a person holding every app and not admin = %d, want 403", code)
	}
}
