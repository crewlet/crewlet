package outside_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/outside"
)

// A STEP'S LINK OPENS THE COMPANY'S OWN PAGE, however the step spells it: a
// root's declared query is gained, a page a root and path cover opens itself,
// the default Datadog site opens the company's, and a `{param}` the step still
// holds takes the company's value. Mutation: match by exact string, drop the
// query, keep the step's host, or open only declared pages, and this fails.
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
			"https://cloud.digitalocean.com/account/api/tokens/new"},
		{"gitlab", outside.GitLabLegacyToken, outside.Values{}, outside.GitLabLegacyToken},
		{"github", "https://github.com/acme/web/settings/hooks", outside.Values{"host": {"github.com"},
			"org": {"acme"}, "repo": {"acme/web"}}, "https://github.com/acme/web/settings/hooks"},
		{"google_cloud", "https://console.cloud.google.com/iam-admin/workload-identity-pools/x",
			outside.Values{"project": {"acme-crewlet-id"}},
			"https://console.cloud.google.com/iam-admin/workload-identity-pools/x?project=acme-crewlet-id"},
		{"datadog", outside.DatadogAPIKeysURL, outside.Values{"site": {"us5.datadoghq.com"}},
			"https://us5.datadoghq.com/organization-settings/api-keys"},
		{"atlassian", outside.AtlassianAPIKeysURL, outside.Values{"org_id": {"abc-123"}},
			"https://admin.atlassian.com/o/abc-123/api-keys"},
		{"google_play", outside.PlayUsersURL, outside.Values{}, outside.PlayUsersURL},
		{"cloudflare", outside.CloudflareAPITokensURL, outside.Values{}, outside.CloudflareAPITokensURL},
		{"google_cloud", outside.GoogleCloudNewProjectURL, outside.Values{}, outside.GoogleCloudNewProjectURL},
		{"github", "https://github.com/acme/web/raw/main/x", outside.Values{"host": {"github.com"},
			"org": {"acme"}, "repo": {"acme/web"}}, "https://github.com/acme/web"},
	}
	for _, c := range cases {
		v, _ := outside.BuiltIn().Vendor(c.kind)
		got, ok := v.Parse(c.address, c.values)
		if !ok || got.URL != c.want || !v.Allows(got.URL, nil) {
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
	atlassian, _ := outside.BuiltIn().Vendor("atlassian")
	acme := outside.Values{"org_id": {"abc-123"}}
	if got, ok := atlassian.Parse("https://admin.atlassian.com/o/evil/api-keys", acme); !ok ||
		got.URL != outside.AtlassianAdminURL {
		t.Errorf("another organization's page = %q, %v, want the vendor's home", got.URL, ok)
	}
	for _, address := range []string{
		"https://admin.atlassian.com.evil.example/o/abc-123/api-keys",
		"http://admin.atlassian.com/o/abc-123/api-keys",
		"https://admin.atlassian.com/o/abc-123/api-keys#top",
		"https://user@admin.atlassian.com/o/abc-123",
		"https://admin.atlassian.com/?next=https://evil.example",
	} {
		if got, ok := atlassian.Parse(address, acme); ok {
			t.Errorf("%s opened %q, want nothing", address, got.URL)
		}
	}
	cloud, _ := outside.BuiltIn().Vendor("google_cloud")
	if got, ok := cloud.Parse(outside.GoogleCloudCredentialURL+"?project=other-project",
		outside.Values{"project": {"acme-crewlet-id"}}); ok || strings.Contains(got.URL, "other-project") {
		t.Errorf("another project's credentials = %q, %v, want nothing", got.URL, ok)
	}
}
