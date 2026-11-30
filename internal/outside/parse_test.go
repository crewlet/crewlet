package outside_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/outside"
)

// A STEP'S LINK OPENS THE COMPANY'S OWN PAGE, however the step spells it: a
// page whose place declares a query gains it, a deeper page opens the place
// above it, the default Datadog site opens the company's, and a `{param}` the
// step still holds takes the company's value. Mutation: match by exact string,
// drop the query, or keep the step's host, and this fails.
func TestAStepsLinkOpensTheCompanysOwnPage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind, address string
		values        outside.Values
		want          string
	}{
		{"google_cloud", outside.GoogleCloudCredentialURL, outside.Values{"project": {"acme-crewlet-id"}},
			"https://console.cloud.google.com/apis/credentials?project=acme-crewlet-id"},
		{"digitalocean", "https://cloud.digitalocean.com/account/api/tokens/new", outside.Values{},
			"https://cloud.digitalocean.com/account/api/tokens"},
		{"gitlab", outside.GitLabLegacyToken, outside.Values{},
			"https://gitlab.com/-/user_settings/personal_access_tokens"},
		{"datadog", outside.DatadogAPIKeysURL, outside.Values{"site": {"us5.datadoghq.com"}},
			"https://us5.datadoghq.com/organization-settings/api-keys"},
		{"expo", outside.ExpoAccessTokensURL, outside.Values{"account_name": {"acme"}},
			"https://expo.dev/accounts/acme/settings/access-tokens"},
		{"google_play", outside.PlayUsersURL, outside.Values{}, outside.PlayUsersURL},
		{"cloudflare", outside.CloudflareAPITokensURL, outside.Values{}, outside.CloudflareAPITokensURL},
		{"google_cloud", outside.GoogleCloudNewProjectURL, outside.Values{}, outside.GoogleCloudConsoleURL},
	}
	for _, c := range cases {
		v, _ := outside.VendorOf(c.kind)
		got, ok := v.Parse(c.address, c.values)
		if !ok || got.URL != c.want || !outside.Allowed(c.kind, got.URL) {
			t.Errorf("%s %s = %q, %v, want %s", c.kind, c.address, got.URL, ok, c.want)
		}
	}
}

// AN ADDRESS NEVER OPENS WHAT THE COMPANY DOES NOT HOLD: a value that is not
// the company's opens the page above it, and an address off the vendor's
// hosts, over http, with a fragment or with a query its page does not declare
// opens nothing. Mutation: build the page from the address, or match a host
// by suffix, and this fails.
func TestAnAddressNeverOpensWhatTheCompanyDoesNotHold(t *testing.T) {
	t.Parallel()
	expo, _ := outside.VendorOf("expo")
	acme := outside.Values{"account_name": {"acme"}}
	if got, ok := expo.Parse("https://expo.dev/accounts/evil/settings/access-tokens", acme); !ok ||
		got.URL != outside.ExpoDashboardURL {
		t.Errorf("another account's page = %q, %v, want the vendor's home", got.URL, ok)
	}
	for _, address := range []string{
		"https://expo.dev.evil.example/accounts/acme/settings/access-tokens",
		"http://expo.dev/accounts/acme/settings/access-tokens",
		"https://expo.dev/accounts/acme/settings/access-tokens#top",
		"https://user@expo.dev/accounts/acme",
		"https://expo.dev/?next=https://evil.example",
	} {
		if got, ok := expo.Parse(address, acme); ok {
			t.Errorf("%s opened %q, want nothing", address, got.URL)
		}
	}
	cloud, _ := outside.VendorOf("google_cloud")
	if got, ok := cloud.Parse(outside.GoogleCloudCredentialURL+"?project=other-project",
		outside.Values{"project": {"acme-crewlet-id"}}); ok || strings.Contains(got.URL, "other-project") {
		t.Errorf("another project's credentials = %q, %v, want nothing", got.URL, ok)
	}
}
