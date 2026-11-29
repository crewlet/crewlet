package outside_test

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/outside"
)

// EVERY PLACE IS A CLOSED ADDRESS: a served integration, a home needing no
// company value, a grammar per parameter, https on the vendor's hosts.
// Mutation: an http place, a host off the list or an ungrammared parameter.
func TestEveryPlaceIsAClosedAddressOnTheVendorsHosts(t *testing.T) {
	t.Parallel()
	for _, v := range outside.Vendors() {
		if !slices.ContainsFunc(integration.Tools, func(tool integration.Tool) bool { return tool.Key == v.Kind }) {
			t.Errorf("%s is not an integration this build serves", v.Kind)
		}
		if _, err := v.Build(v.Home().ID, v.Values(nil, nil), ""); err != nil || v.Home().ID != "home" {
			t.Errorf("%s's home %q is not offered with no company value: %v", v.Kind, v.Home().ID, err)
		}
		seen := map[string]bool{}
		for _, p := range v.Places {
			if seen[p.ID] || len(p.Label) == 0 {
				t.Errorf("%s %s is named twice or has no label", v.Kind, p.ID)
			}
			seen[p.ID] = true
			for _, param := range outside.ParamsOf(p) {
				if g, ok := v.Params[param]; !ok || (g.Pattern == nil && len(g.Hosts) == 0) {
					t.Errorf("%s %s takes %s, which declares no grammar", v.Kind, p.ID, param)
				}
			}
			if p.Which != "" && !slices.Contains(outside.ParamsOf(p), p.Which) {
				t.Errorf("%s %s picks %s, which its address does not take", v.Kind, p.ID, p.Which)
			}
			if !strings.HasPrefix(p.URL, "https://") {
				t.Errorf("%s %s is %s, not https", v.Kind, p.ID, p.URL)
			}
			if u, err := url.Parse(p.URL); err == nil && !strings.Contains(u.Host, "{") &&
				!slices.Contains(v.Hosts, u.Host) {
				t.Errorf("%s %s opens %s, off the vendor's hosts %v", v.Kind, p.ID, u.Host, v.Hosts)
			}
		}
	}
}

// company is a company connecting Google Play, Cloudflare, Expo and Datadog.
func company() *config.Company {
	return &config.Company{Integrations: config.Integrations{
		GooglePlay: &config.GooglePlay{Enabled: true, DeveloperAccounts: []string{"5678901234567890123", "1111"},
			Apps: []string{"com.example.app"}},
		Cloudflare: &config.Cloudflare{Provisioning: &config.CloudflareProvisioning{
			AccountID: "0123456789abcdef0123456789abcdef", Zones: []string{"example.com"}}},
		Expo:    &config.Expo{Provisioning: &config.ExpoProvisioning{AccountName: "acme"}},
		Datadog: &config.Datadog{Provisioning: &config.DatadogProvisioning{Site: "datadoghq.eu"}},
	}}
}

func vendor(t *testing.T, kind string) outside.Vendor {
	t.Helper()
	v, ok := outside.VendorOf(kind)
	if !ok {
		t.Fatalf("no vendor %s", kind)
	}
	return v
}

// A PLACE'S VALUES ARE THE COMPANY'S: a pick is only matched against them, and
// a value outside its grammar builds nothing, even from the config.
// Mutation: write the pick into the address, or drop a grammar check.
func TestAPlacesValuesAreOnlyTheCompanys(t *testing.T) {
	t.Parallel()
	c := company()
	play := vendor(t, "google_play")
	values := play.Values(c, nil)
	got, err := play.Build("app_list", values, "5678901234567890123")
	if err != nil || got.URL != "https://play.google.com/console/developers/5678901234567890123/app-list" {
		t.Fatalf("app_list = %+v, %v", got, err)
	}
	for _, pick := range []string{"9999", "../../evil", "5678901234567890123/../x"} {
		if l, err := play.Build("app_list", values, pick); !errors.Is(err, outside.ErrNotOne) {
			t.Errorf("a pick of %q built %+v (%v), want it refused as not the company's", pick, l, err)
		}
	}
	if _, err := play.Build("app_list", values, ""); !errors.Is(err, outside.ErrAmbiguous) {
		t.Errorf("two developer accounts and no pick built a place (%v), want the choice asked", err)
	}
	evil := outside.Values{"developer_account": {"1/../../x?y=1"}}
	if l, err := play.Build("app_list", evil, ""); !errors.Is(err, outside.ErrRefused) {
		t.Errorf("a config value outside the grammar built %+v (%v)", l, err)
	}
	if _, err := play.Build("app_list", outside.Values{}, ""); !errors.Is(err, outside.ErrNoValue) {
		t.Errorf("no developer account built a place (%v)", err)
	}
	zone, err := vendor(t, "cloudflare").Build("zone", vendor(t, "cloudflare").Values(c, nil), "EXAMPLE.com")
	if err != nil || zone.URL != "https://dash.cloudflare.com/0123456789abcdef0123456789abcdef/example.com" ||
		zone.Label[1] != "example.com" {
		t.Errorf("zone = %+v, %v; want the config's spelling in the address and the label", zone, err)
	}
	dd := vendor(t, "datadog")
	monitors, err := dd.Build("monitors", dd.Values(c, nil), "")
	if err != nil || monitors.URL != "https://app.datadoghq.eu/monitors/manage" {
		t.Errorf("monitors = %+v, %v; want the company's own site", monitors, err)
	}
	if home, err := dd.Build("home", dd.Values(nil, nil), ""); err != nil || home.Host != outside.DatadogAppHost {
		t.Errorf("datadog home with no company = %+v, %v; want the default site", home, err)
	}
}

// AN ADDRESS OFF THE VENDOR'S HOSTS IS NEVER BUILT, nor [outside.Allowed].
// Mutation: drop the host check from the build or from Allowed.
func TestAnAddressOffTheVendorsHostsIsRefused(t *testing.T) {
	t.Parallel()
	v := outside.Vendor{Kind: "datadog", Hosts: []string{"app.datadoghq.com"},
		Params: map[string]outside.Param{"site": {Hosts: []string{"evil.example"}}},
		Places: []outside.Place{{ID: "home", Label: []string{"x"}, URL: "https://{site}/"}}}
	if l, err := v.Build("home", outside.Values{"site": {"evil.example"}}, ""); !errors.Is(err, outside.ErrRefused) {
		t.Errorf("built %+v (%v), want refused", l, err)
	}
	for address, want := range map[string]bool{
		"https://play.google.com/console":       true,
		"http://play.google.com/console":        false,
		"https://play.google.com.evil.example/": false,
		"https://user@play.google.com/console":  false,
		"https://evil.example/play.google.com":  false,
		"javascript:alert(1)//play.google.com":  false,
		"https://play.google.com:8443/console":  false,
		"https://console.cloud.google.com/":     false,
	} {
		if got := outside.Allowed("google_play", address); got != want {
			t.Errorf("Allowed(google_play, %s) = %v, want %v", address, got, want)
		}
	}
}

// AN ATLAS-HELD VALUE IS READ FROM AN ENTRY UNDER THE COMPANY'S OWN ACCOUNT, as
// the entry spells it. Mutation: read it under any other prefix.
func TestAnAtlasValueIsReadUnderTheCompanysAccount(t *testing.T) {
	t.Parallel()
	expo := vendor(t, "expo")
	values := expo.Values(company(), nil)
	for key, want := range map[string]string{
		"expo.dev/acme/mobile#android": "mobile",
		"expo.dev/ACME/mobile#ios":     "mobile",
		"expo.dev/acme/mobile":         "mobile",
		"expo.dev/other/mobile#ios":    "",
		"expo.dev/acme/../x#ios":       "",
		"expo.dev/acme/":               "",
	} {
		got, ok := expo.AtlasValue("project", values, key)
		if (want == "") == ok || got != want && ok {
			t.Errorf("AtlasValue(%s) = %q, %v; want %q", key, got, ok, want)
		}
	}
	if _, ok := expo.AtlasValue("project", outside.Values{}, "expo.dev/acme/mobile#ios"); ok {
		t.Error("a value was read with no configured account")
	}
	if _, ok := expo.AtlasValue("account_name", values, "expo.dev/acme/mobile"); ok {
		t.Error("a config value was read from the atlas")
	}
}

// A DATADOG PLACE OPENS ONLY AT THE COMPANY'S OWN SITE, spelled as Datadog's
// client reads it; the default site is the home's alone. Mutation: default
// a company's site, or keep its case.
func TestADatadogPlaceOpensOnlyAtTheCompanysSite(t *testing.T) {
	t.Parallel()
	dd := vendor(t, "datadog")
	mixed := &config.Company{Integrations: config.Integrations{Datadog: &config.Datadog{
		Provisioning: &config.DatadogProvisioning{Site: "Datadoghq.EU"}}}}
	if l, err := dd.Build("monitors", dd.Values(mixed, nil), ""); err != nil || l.Host != "app.datadoghq.eu" {
		t.Errorf("a mixed-case site built %+v (%v)", l, err)
	}
	unset := &config.Company{Integrations: config.Integrations{Datadog: &config.Datadog{}}}
	if l, err := dd.Build("monitors", dd.Values(unset, nil), ""); !errors.Is(err, outside.ErrNoValue) {
		t.Errorf("no site built %+v (%v), want no value", l, err)
	}
	unresolved := &config.Company{Integrations: config.Integrations{Datadog: &config.Datadog{
		Provisioning: &config.DatadogProvisioning{Site: "${DD_SITE}"}}}}
	if l, err := dd.Build("monitors", dd.Values(unresolved, func(string) string { return "" }), ""); err == nil {
		t.Errorf("an unresolved site built %+v", l)
	}
}
