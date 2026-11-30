package outside_test

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/outside"
)

// EVERY ROOT AND SHORTCUT IS A CLOSED ADDRESS: a served integration, a home
// needing no company value unless the vendor's host is the company's own, a
// grammar per parameter, https on the vendor's hosts, and no shortcut under a
// tail its vendor refuses. Mutation: an http root, a host off the list, an
// ungrammared parameter or a shortcut on a missing root.
func TestEveryRootAndShortcutIsAClosedAddress(t *testing.T) {
	t.Parallel()
	for _, v := range outside.Vendors() {
		if !slices.ContainsFunc(integration.Tools, func(tool integration.Tool) bool {
			return tool.Key == v.Kind || slices.ContainsFunc(tool.Surfaces, func(s integration.ToolSurface) bool {
				return s.Key == v.Kind
			})
		}) {
			t.Errorf("%s is not an integration this build serves", v.Kind)
		}
		if v.Home().ID != "home" || v.Home().Tail {
			t.Errorf("%s's first root is %q; want home, which takes no path", v.Kind, v.Home().ID)
		}
		if _, err := v.Resolve(outside.Target{Root: "home"}, v.Values(nil, nil)); err != nil && len(v.Hosts) > 0 {
			t.Errorf("%s's home is not offered with no company value: %v", v.Kind, err)
		}
		seen := map[string]bool{}
		for _, r := range v.Roots {
			if seen[r.ID] || len(r.Label) == 0 {
				t.Errorf("%s root %s is named twice or has no label", v.Kind, r.ID)
			}
			seen[r.ID] = true
			for _, param := range outside.ParamsOf(r) {
				if g, ok := v.Params[param]; !ok || (g.Pattern == nil && len(g.Hosts) == 0) {
					t.Errorf("%s %s takes %s, which declares no grammar", v.Kind, r.ID, param)
				}
			}
			if r.Which != "" && !slices.Contains(outside.ParamsOf(r), r.Which) {
				t.Errorf("%s %s picks %s, which its address does not take", v.Kind, r.ID, r.Which)
			}
			if !strings.HasPrefix(r.URL, "https://") {
				t.Errorf("%s %s is %s, not https", v.Kind, r.ID, r.URL)
			}
			if u, err := url.Parse(r.URL); err == nil && !strings.Contains(u.Host, "{") &&
				!slices.Contains(v.Hosts, u.Host) {
				t.Errorf("%s %s opens %s, off the vendor's hosts %v", v.Kind, r.ID, u.Host, v.Hosts)
			}
		}
		places := map[string]bool{}
		for _, p := range v.Places {
			if _, ok := v.Root(p.Root); !ok || places[p.ID] || len(p.Label) == 0 {
				t.Errorf("%s shortcut %s is under no root, named twice or has no label", v.Kind, p.ID)
			}
			places[p.ID] = true
			if path, _, _ := strings.Cut(p.Tail, "?"); path != "" && (v.Denied(path) || outside.CheckPath(path) != nil) {
				t.Errorf("%s shortcut %s's tail %q is one a path may not be", v.Kind, p.ID, p.Tail)
			}
		}
	}
}

// company is a company connecting GitHub, Google Play, Cloudflare, Expo and
// Datadog.
func company() *config.Company {
	return &config.Company{Integrations: config.Integrations{
		GitHub: &config.GitHub{Provisioning: &config.GitHubProvisioning{Org: "acme", Repos: []string{"acme/web"}}},
		GooglePlay: &config.GooglePlay{Enabled: true, DeveloperAccounts: []string{"5678901234567890123", "1111"},
			Apps:        []string{"com.acme.mobile"},
			ConsoleApps: map[string]string{"com.acme.mobile": "5678901234567890123/4975123456789012345"}},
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

// A PAGE'S VALUES ARE THE COMPANY'S: a pick is only matched against them, and
// a value outside its grammar builds nothing, even from the config.
// Mutation: write the pick into the address, or drop a grammar check.
func TestAPagesValuesAreOnlyTheCompanys(t *testing.T) {
	t.Parallel()
	c := company()
	play := vendor(t, "google_play")
	values := play.Values(c, nil)
	got, err := play.Resolve(outside.Target{Place: "app_list", Which: "5678901234567890123"}, values)
	if err != nil || got.URL != "https://play.google.com/console/developers/5678901234567890123/app-list" {
		t.Fatalf("app_list = %+v, %v", got, err)
	}
	for _, pick := range []string{"9999", "../../evil", "5678901234567890123/../x"} {
		if l, err := play.Resolve(outside.Target{Place: "app_list", Which: pick}, values); !errors.Is(err, outside.ErrNotOne) {
			t.Errorf("a pick of %q built %+v (%v), want it refused as not the company's", pick, l, err)
		}
	}
	if _, err := play.Resolve(outside.Target{Place: "app_list"}, values); !errors.Is(err, outside.ErrAmbiguous) {
		t.Errorf("two developer accounts and no pick built a page (%v), want the choice asked", err)
	}
	evil := outside.Values{"developer_account": {"1/../../x?y=1"}}
	if l, err := play.Resolve(outside.Target{Place: "app_list"}, evil); !errors.Is(err, outside.ErrRefused) {
		t.Errorf("a config value outside the grammar built %+v (%v)", l, err)
	}
	if _, err := play.Resolve(outside.Target{Place: "app_list"}, outside.Values{}); !errors.Is(err, outside.ErrNoValue) {
		t.Errorf("no developer account built a page (%v)", err)
	}
	cf := vendor(t, "cloudflare")
	zone, err := cf.Resolve(outside.Target{Place: "zone", Which: "EXAMPLE.com"}, cf.Values(c, nil))
	if err != nil || zone.URL != "https://dash.cloudflare.com/0123456789abcdef0123456789abcdef/example.com" ||
		zone.Label[1] != "example.com" {
		t.Errorf("zone = %+v, %v; want the config's spelling in the address and the label", zone, err)
	}
	dd := vendor(t, "datadog")
	monitors, err := dd.Resolve(outside.Target{Place: "monitors"}, dd.Values(c, nil))
	if err != nil || monitors.URL != "https://app.datadoghq.eu/monitors/manage" {
		t.Errorf("monitors = %+v, %v; want the company's own site", monitors, err)
	}
	if home, err := dd.Resolve(outside.Target{Root: "home"}, dd.Values(nil, nil)); err != nil ||
		home.Host != outside.DatadogAppHost {
		t.Errorf("datadog home with no company = %+v, %v; want the default site", home, err)
	}
}

// A COMPOSED PAGE IS ITS ROOT'S WORDS AND ITS PATH, and a path equal to a
// shortcut's tail reads in that shortcut's words. Mutation: label a composed
// page with words a caller gave, or never match a shortcut.
func TestAComposedPageIsLabelledFromItsRootAndPath(t *testing.T) {
	t.Parallel()
	gh := vendor(t, "github")
	values := gh.Values(company(), nil)
	got, err := gh.Resolve(outside.Target{Root: "repo", Which: "acme/web", Path: "settings/variables/actions/new"}, values)
	if err != nil || got.URL != "https://github.com/acme/web/settings/variables/actions/new" || !got.Declared ||
		got.Place != "repo_new_variable" ||
		strings.Join(got.Label, " › ") != "GitHub › acme/web › Settings › Secrets and variables › Actions › New variable" {
		t.Fatalf("new variable = %+v, %v; want the shortcut's words", got, err)
	}
	got, err = gh.Resolve(outside.Target{Root: "repo", Which: "acme/web", Path: "settings/hooks"}, values)
	if err != nil || got.URL != "https://github.com/acme/web/settings/hooks" || got.Declared || got.Place != "" ||
		got.Path != "settings/hooks" || strings.Join(got.Label, " › ") != "GitHub › acme/web › settings › hooks" {
		t.Fatalf("composed = %+v, %v; want the root's words then the path", got, err)
	}
	gc := vendor(t, "google_cloud")
	project := outside.Values{"project": {"acme-prod"}}
	got, err = gc.Resolve(outside.Target{Root: "console", Path: "apis/library/androidpublisher.googleapis.com"}, project)
	if err != nil || got.URL !=
		"https://console.cloud.google.com/apis/library/androidpublisher.googleapis.com?project=acme-prod" {
		t.Errorf("api page = %+v, %v; want the path before the declared query", got, err)
	}
}

// A PATH CANNOT LEAVE THE COMPANY'S ROOT: no traversal, escape, host, query,
// fragment, credential shape, or more than the grammar's segments and bytes,
// and no path on a root that takes none. Mutation: drop any one rule of
// [outside.CheckPath].
func TestAPathCannotLeaveTheCompanysRoot(t *testing.T) {
	t.Parallel()
	gh := vendor(t, "github")
	values := gh.Values(company(), nil)
	for _, path := range []string{
		"..", "settings/../../evil", "./x", "%2e%2e/evil", "settings%2Fx", "@evil.example", "evil.example:443",
		"settings?next=https://evil.example", "settings#x", `settings\x`, "a;b", "a b", "/",
		"a/b/c/d/e/f/g/h/i", strings.Repeat("a", 161),
		"settings/ghp_0123456789abcdefghijklmnopqrstuvwxyzAB",
	} {
		if l, err := gh.Resolve(outside.Target{Root: "repo", Which: "acme/web", Path: path}, values); err == nil &&
			path != "/" {
			t.Errorf("path %q built %s", path, l.URL)
		} else if err == nil && l.URL != "https://github.com/acme/web" {
			t.Errorf("path %q built %s, want the root itself", path, l.URL)
		}
	}
	if l, err := gh.Resolve(outside.Target{Root: "repo", Which: "evil/x", Path: "settings"}, values); !errors.Is(err, outside.ErrNotOne) {
		t.Errorf("an owner the company does not hold built %+v (%v)", l, err)
	}
	if l, err := gh.Resolve(outside.Target{Root: "home", Path: "evil/x"}, values); !errors.Is(err, outside.ErrPath) {
		t.Errorf("a path under the bare host built %+v (%v); home takes none", l, err)
	}
	play := vendor(t, "google_play")
	if l, err := play.Resolve(outside.Target{Root: "listing", Path: "reviews"}, play.Values(company(), nil)); !errors.Is(err, outside.ErrPath) {
		t.Errorf("a path on a root whose pages need a query built %+v (%v)", l, err)
	}
}

// A MODEL NEVER SUPPLIES A QUERY: a root's query takes only bound values, and
// a path carrying one is refused. Mutation: let a root's query hold a literal
// a caller could reach, or pass `?` through the path.
func TestAModelNeverSuppliesAQuery(t *testing.T) {
	t.Parallel()
	for _, v := range outside.Vendors() {
		for _, r := range v.Roots {
			_, query, ok := strings.Cut(r.URL, "?")
			if !ok {
				continue
			}
			for _, pair := range strings.Split(query, "&") {
				if _, value, _ := strings.Cut(pair, "="); !regexp.MustCompile(`^\{[a-z_]+\}$`).MatchString(value) {
					t.Errorf("%s %s's query %q is not one bound value", v.Kind, r.ID, pair)
				}
			}
		}
		for _, r := range v.Roots {
			if !r.Tail {
				continue
			}
			if l, err := v.Resolve(outside.Target{Root: r.ID, Path: "x?redirect=https://evil.example"},
				outside.Values{}); err == nil || !errors.Is(err, outside.ErrPath) && strings.Contains(l.URL, "evil") {
				t.Errorf("%s %s took a query from a path: %+v (%v)", v.Kind, r.ID, l, err)
			}
		}
	}
}

// EVERY VENDOR REFUSES ITS SIGN-IN AND DOWNLOAD PATHS, under every root that
// takes a path. Mutation: drop a vendor's deny list or match it only at
// the root.
func TestEveryVendorRefusesItsSignInAndDownloadPaths(t *testing.T) {
	t.Parallel()
	values := map[string]outside.Values{}
	for _, v := range outside.Vendors() {
		values[v.Kind] = v.Values(company(), nil)
	}
	values["github"]["app"] = []string{"acme-release"}
	values["github"]["installation"] = []string{"12345"}
	values["google_cloud"] = outside.Values{"project": {"acme-prod"}}
	values["aws"] = outside.Values{"region": {"eu-west-1"}}
	values["mattermost"] = outside.Values{"host": {"chat.example.com"}}
	values["jira"] = outside.Values{"site": {"acme.atlassian.net"}}
	values["confluence"] = outside.Values{"site": {"acme.atlassian.net"}}
	values["meta_ads"] = outside.Values{"app_id": {"1234"}}
	values["atlassian"] = outside.Values{"org_id": {"abc-123"}}
	want := map[string][]string{
		"github": {"login", "logout", "session", "sessions", "signup", "join", "oauth", "authorize",
			"apps/*/installations", "settings/apps/new", "raw", "archive", "zipball", "tarball",
			"releases/download", "suites/*/logs", "attachments"},
		"google_play":  {"signup", "api-access/consent"},
		"google_cloud": {"apis/credentials/oauthclient", "iam-admin/serviceaccounts/*/keys"},
		"cloudflare":   {"sign-up", "login", "oauth"},
		"datadog":      {"account/login", "oauth2", "logout"},
		"expo":         {"login", "signup", "oauth"},
	}
	for _, v := range outside.Vendors() {
		for _, d := range want[v.Kind] {
			if !slices.Contains(v.Deny, d) {
				t.Errorf("%s does not refuse %s", v.Kind, d)
			}
		}
		for _, d := range v.Deny {
			path := strings.ReplaceAll(d, "*", "x")
			for _, r := range v.Roots {
				if !r.Tail {
					continue
				}
				which := ""
				if r.Which != "" && len(values[v.Kind][r.Which]) > 0 {
					which = values[v.Kind][r.Which][0]
				}
				for _, p := range []string{path, path + "/more", strings.ToUpper(path)} {
					if l, err := v.Resolve(outside.Target{Root: r.ID, Which: which, Path: p}, values[v.Kind]); err == nil {
						t.Errorf("%s %s opened %s", v.Kind, r.ID, l.URL)
					}
				}
			}
		}
	}
}

// AN ADDRESS OFF THE VENDOR'S HOSTS IS NEVER BUILT, nor [outside.Allowed], and
// a configured host is allowed for that company alone. Mutation: drop the host
// check from the build or from Allowed.
func TestAnAddressOffTheVendorsHostsIsRefused(t *testing.T) {
	t.Parallel()
	v := outside.Vendor{Kind: "datadog", Hosts: []string{"app.datadoghq.com"},
		Params: map[string]outside.Param{"site": {Hosts: []string{"evil.example"}}},
		Roots:  []outside.Root{{ID: "home", Label: []string{"x"}, URL: "https://{site}/"}}}
	if l, err := v.Resolve(outside.Target{Root: "home"}, outside.Values{"site": {"evil.example"}}); !errors.Is(err, outside.ErrRefused) {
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
	own := outside.Values{"host": {"chat.example.com"}}
	if !outside.AllowedFor("mattermost", "https://chat.example.com/", own) ||
		outside.Allowed("mattermost", "https://chat.example.com/") {
		t.Error("a configured host is not allowed for its company alone")
	}
}

// A GITHUB ENTERPRISE SERVER'S PAGES OPEN AT ITS OWN HOST, and github.com's
// at github.com. Mutation: hard-code github.com in a root.
func TestASelfHostedCodeHostOpensAtItsOwnHost(t *testing.T) {
	t.Parallel()
	gh := vendor(t, "github")
	c := company()
	c.Integrations.GitHub.URL = "https://github.example.com"
	got, err := gh.Resolve(outside.Target{Place: "repo_settings", Which: "acme/web"}, gh.Values(c, nil))
	if err != nil || got.URL != "https://github.example.com/acme/web/settings" {
		t.Errorf("self-hosted = %+v, %v", got, err)
	}
	c.Integrations.GitHub.URL = "http://github.example.com"
	if l, err := gh.Resolve(outside.Target{Place: "repo_settings", Which: "acme/web"}, gh.Values(c, nil)); err == nil {
		t.Errorf("a plain http base built %+v", l)
	}
}

// A PLAY CONSOLE APP IS ITS PACKAGE BESIDE ITS TWO NUMBERS, under a developer
// account the company names. Mutation: pair by position across lists that
// differ, or accept an account the company does not hold.
func TestAPlayConsoleAppIsItsPackageBesideItsNumbers(t *testing.T) {
	t.Parallel()
	play := vendor(t, "google_play")
	c := company()
	c.Integrations.GooglePlay.ConsoleApps["com.acme.other"] = "999/1"
	values := play.Values(c, nil)
	got, err := play.Resolve(outside.Target{Root: "app", Which: "com.acme.mobile", Path: "tracks/internal-testing"}, values)
	if err != nil || got.URL !=
		"https://play.google.com/console/developers/5678901234567890123/app/4975123456789012345/tracks/internal-testing" ||
		strings.Join(got.Label, " › ") != "Play Console › com.acme.mobile › Test and release › Internal testing" {
		t.Fatalf("internal testing = %+v, %v", got, err)
	}
	if l, err := play.Resolve(outside.Target{Root: "app", Which: "com.acme.other"}, values); err == nil {
		t.Errorf("an app under an account the company does not name built %+v", l)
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
	gh := vendor(t, "github")
	ghValues := gh.Values(company(), nil)
	for key, want := range map[string]string{
		"github.com/acme/api":  "acme/api",
		"github.com/other/api": "",
		"github.com/acme/..":   "",
	} {
		got, ok := gh.AtlasValue("repo", ghValues, key)
		if (want == "") == ok || got != want && ok {
			t.Errorf("AtlasValue(%s) = %q, %v; want %q", key, got, ok, want)
		}
	}
}

// A DATADOG PAGE OPENS ONLY AT THE COMPANY'S OWN SITE, spelled as Datadog's
// client reads it; the default site is the home's alone. Mutation: default
// a company's site, or keep its case.
func TestADatadogPageOpensOnlyAtTheCompanysSite(t *testing.T) {
	t.Parallel()
	dd := vendor(t, "datadog")
	mixed := &config.Company{Integrations: config.Integrations{Datadog: &config.Datadog{
		Provisioning: &config.DatadogProvisioning{Site: "Datadoghq.EU"}}}}
	if l, err := dd.Resolve(outside.Target{Place: "monitors"}, dd.Values(mixed, nil)); err != nil ||
		l.Host != "app.datadoghq.eu" {
		t.Errorf("a mixed-case site built %+v (%v)", l, err)
	}
	unset := &config.Company{Integrations: config.Integrations{Datadog: &config.Datadog{}}}
	if l, err := dd.Resolve(outside.Target{Place: "monitors"}, dd.Values(unset, nil)); !errors.Is(err, outside.ErrNoValue) {
		t.Errorf("no site built %+v (%v), want no value", l, err)
	}
	unresolved := &config.Company{Integrations: config.Integrations{Datadog: &config.Datadog{
		Provisioning: &config.DatadogProvisioning{Site: "${DD_SITE}"}}}}
	if l, err := dd.Resolve(outside.Target{Place: "monitors"}, dd.Values(unresolved, func(string) string { return "" })); err == nil {
		t.Errorf("an unresolved site built %+v", l)
	}
}

// docsReferences are addresses on a vendor's host the integration docs cite
// that are not the company's pages: other projects' source and releases, and
// the vendor's public pages.
var docsReferences = regexp.MustCompile(`^https://(github\.com/[^/]+/[^/]+(/(blob|releases|issues|pull)/.*)?|` +
	`github\.com/\{owner\}/.*|gitlab\.com/gitlab-org/.*|gitlab\.com/\.\.\.|expo\.dev/pricing)$`)

// A DOCS PAGE EVERY INTEGRATION LINKS IS A SHORTCUT: each address on a
// vendor's host in docs/integrations that is a page of the company's own is
// a vendor's home or shortcut, so a doc never sends a person somewhere Ask
// Crewlet cannot open. Mutation: drop a shortcut a doc links.
func TestADocsPageEveryIntegrationLinksIsAShortcut(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("../../docs/integrations/*.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("no integration docs: %v", err)
	}
	address := regexp.MustCompile("https://[A-Za-z0-9.-]+[^\\s)<>\"`'\\]]*")
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range address.FindAllString(string(body), -1) {
			a = strings.TrimRight(a, ".,;:")
			u, err := url.Parse(a)
			if err != nil {
				continue
			}
			v, ok := vendorAt(u.Host)
			if !ok || docsReferences.MatchString(a) {
				continue
			}
			if !shortcutOf(v, a) {
				t.Errorf("%s links %s, which is no home or shortcut of %s", filepath.Base(f), a, v.Kind)
			}
		}
	}
}

// vendorAt is the vendor whose fixed hosts hold host.
func vendorAt(host string) (outside.Vendor, bool) {
	for _, v := range outside.Vendors() {
		if slices.Contains(v.Hosts, host) {
			return v, true
		}
	}
	return outside.Vendor{}, false
}

// shortcutOf reports whether address is v's home or one of its shortcuts,
// any bound value standing in for its placeholder.
func shortcutOf(v outside.Vendor, address string) bool {
	address = strings.TrimSuffix(address, "/")
	var templates []string
	for _, r := range v.Roots {
		templates = append(templates, r.URL)
	}
	for _, p := range v.Places {
		r, _ := v.Root(p.Root)
		base, query, _ := strings.Cut(r.URL, "?")
		path, tq, _ := strings.Cut(p.Tail, "?")
		t := strings.TrimSuffix(base, "/")
		if path != "" {
			t += "/" + path
		}
		if q := strings.Trim(query+"&"+tq, "&"); q != "" {
			t += "/?" + q
		}
		templates = append(templates, t)
	}
	for _, t := range templates {
		pattern := regexp.QuoteMeta(strings.TrimSuffix(t, "/"))
		pattern = regexp.MustCompile(`\\\{[a-z_]+\\\}`).ReplaceAllString(pattern, `[^?#]+`)
		if regexp.MustCompile("^" + pattern + "/?$").MatchString(address) {
			return true
		}
	}
	return false
}
