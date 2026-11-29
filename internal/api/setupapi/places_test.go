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
    "google_play": {"developer_accounts": ["5678901234567890123", "1111"], "apps": ["com.example.app"]},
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

// AN INTEGRATION'S VENDOR PAGES ARE BUILT FROM THE COMPANY'S OWN CONFIG, a
// reference resolved as a form's link is, one place per value the company
// holds and the vendor's home first; and only for a person who may read the
// integration's setup. Mutation: answer a place for a value the config does
// not hold, skip the reference's resolution, or mount the route under a verb
// a non-administrator holds, and this fails.
func TestAnIntegrationsVendorPagesAreTheCompanysOwn(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, placesCompany)
	s.vault.mu.Lock()
	s.vault.values = map[string]string{"CF_ACCOUNT": "0123456789abcdef0123456789abcdef"}
	s.vault.mu.Unlock()

	code, play := placesOf(t, s, "google_play")
	if code != http.StatusOK || len(play) == 0 || play[0]["place"] != "home" {
		t.Fatalf("google_play places = %d %v, want 200 with the home first", code, play)
	}
	var lists []string
	for _, p := range play {
		if p["place"] == "app_list" {
			lists = append(lists, p["url"].(string))
		}
	}
	want := []string{"https://play.google.com/console/developers/5678901234567890123/app-list",
		"https://play.google.com/console/developers/1111/app-list"}
	if !slices.Equal(lists, want) {
		t.Errorf("app lists = %v, want one per developer account %v", lists, want)
	}

	_, cf := placesOf(t, s, "cloudflare")
	i := slices.IndexFunc(cf, func(p map[string]any) bool { return p["place"] == "zone" })
	if i < 0 || cf[i]["url"] != "https://dash.cloudflare.com/0123456789abcdef0123456789abcdef/example.com" ||
		cf[i]["which"] != "example.com" {
		t.Errorf("cloudflare places = %v, want the zone at the resolved account", cf)
	}

	if code, _ := placesOf(t, s, "mattermost"); code != http.StatusNotFound {
		t.Errorf("a kind with no vendor pages = %d, want 404", code)
	}

	narrow := newSurface(t)
	narrow.seedDocument(t, placesCompany)
	narrow.grants = slices.Clone(iam.Apps)
	if code, _ := placesOf(t, narrow, "google_play"); code != http.StatusForbidden {
		t.Errorf("a person holding every app and not admin = %d, want 403", code)
	}
}
