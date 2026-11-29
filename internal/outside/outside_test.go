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

// EVERY PLACE IS A CLOSED, CHECKABLE ADDRESS: each vendor is an integration
// this build serves, its home is offered with no value of the company's, and
// every place names only parameters with a grammar, at https on the vendor's
// own hosts. Mutation: give a place an http address, a host off the list, or
// a parameter with no grammar, and this fails.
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

// A PLACE'S VALUES ARE THE COMPANY'S AND NOTHING ELSE: a pick is matched
// against the config's values and never written into an address, and a
// value outside its grammar builds nothing, even from the config. Mutation:
// write the pick into the address, or drop a grammar check, and this fails.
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

// AN ADDRESS OFF THE VENDOR'S HOSTS IS NEVER BUILT, and [outside.Allowed]
// holds a card's address to the same hosts. Mutation: drop the host check
// from the build or from Allowed, and this fails.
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

// AN ATLAS-HELD VALUE IS KEYED BY THE COMPANY'S OWN ACCOUNT: an Expo
// project's builds open only for a project whose atlas key is under the
// configured account. Mutation: build the key from anything but the config's
// account, and this fails.
func TestAnAtlasValueIsKeyedByTheCompanysAccount(t *testing.T) {
	t.Parallel()
	expo := vendor(t, "expo")
	values := expo.Values(company(), nil)
	if key, ok := expo.AtlasKey("project", values, "mobile"); !ok || key != "expo.dev/acme/mobile" {
		t.Errorf("AtlasKey = %q, %v", key, ok)
	}
	if _, ok := expo.AtlasKey("project", outside.Values{}, "mobile"); ok {
		t.Error("a key was made with no configured account")
	}
	if _, ok := expo.AtlasKey("project", values, "../x"); ok {
		t.Error("a key was made for a project outside its grammar")
	}
	if _, ok := expo.AtlasKey("account_name", values, "acme"); ok {
		t.Error("a config value was read from the atlas")
	}
}
