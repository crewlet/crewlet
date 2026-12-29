package outside_test

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/outside"
)

// cloud is a made-up vendor whose pages are one console's, the project in their query.
var cloud = outside.Vendor{
	Kind: "cloud", Names: []string{"Acme Cloud"}, Hosts: []string{"console.cloud.example"},
	Params: map[string]outside.Param{"project": {Pattern: regexp.MustCompile(`^[a-z-]+$`)}},
	Roots: []outside.Root{
		{ID: "home", Label: []string{"Acme Cloud"}, URL: "https://console.cloud.example/"},
		{ID: "console", Label: []string{"Acme Cloud", "{project}"}, Which: "project", Tail: true,
			URL: "https://console.cloud.example/?project={project}"},
	},
	Places: []outside.Place{
		{ID: "new_project", Root: "home", Tail: "projects/new", Label: []string{"Acme Cloud", "New project"}},
		{ID: "quotas", Root: "console", Tail: "iam/quotas", Label: []string{"Acme Cloud", "{project}", "Quotas"}},
	},
	Deny: []string{"iam/accounts/*/keys"},
}

// bureau is a made-up vendor with a page for each organization, and one of a person's own
// on another host.
var bureau = outside.Vendor{
	Kind: "bureau", Names: []string{"Acme Bureau"}, Hosts: []string{"admin.bureau.example", "id.bureau.example"},
	Params: map[string]outside.Param{"org_id": {Pattern: regexp.MustCompile(`^[0-9A-Za-z-]{1,64}$`)}},
	Roots: []outside.Root{
		{ID: "home", Label: []string{"Acme Bureau"}, URL: "https://admin.bureau.example"},
		{ID: "org", Label: []string{"Acme Bureau"}, URL: "https://admin.bureau.example/o/{org_id}", Tail: true},
		{ID: "account", Label: []string{"Your account"}, URL: "https://id.bureau.example/profile", Tail: true},
	},
	Places: []outside.Place{{ID: "api_keys", Root: "org", Tail: "api-keys", Label: []string{"Acme Bureau", "API keys"}}},
	Deny:   []string{"logout"},
}

// madeUp are the vendors made up here.
func madeUp() outside.Set { return outside.Set{hub, cloud, bureau} }

// hub is a made-up code host a company may run itself: a repository of the company's
// owner, and pages under it.
var hub = outside.Vendor{
	Kind: "hub", Names: []string{"Acme Hub"}, Hosts: []string{"hub.example.com"}, HostsOf: []string{"{host}"},
	Params: map[string]outside.Param{
		"host": {Pattern: regexp.MustCompile(`^[a-z0-9.-]+$`)},
		"org":  {Pattern: regexp.MustCompile(`^[a-z-]+$`)},
		"repo": {Pattern: regexp.MustCompile(`^[a-z-]+/[a-z-]+$`)},
	},
	Roots: []outside.Root{
		{ID: "home", Label: []string{"Acme Hub"}, URL: "https://{host}"},
		{ID: "repo", Label: []string{"Acme Hub", "{repo}"}, URL: "https://{host}/{repo}", Which: "repo", Tail: true},
	},
	Places: []outside.Place{
		{ID: "repo_settings", Root: "repo", Tail: "settings", Label: []string{"Acme Hub", "{repo}", "Settings"}},
		{ID: "repo_new_variable", Root: "repo", Tail: "settings/variables/actions/new",
			Label: []string{"Acme Hub", "{repo}", "Settings", "Secrets and variables", "Actions", "New variable"}},
	},
	Deny: []string{"login", "releases/download"},
}

// atHub is what the company has at the hub that answers at host.
func atHub(host string) outside.Values {
	return outside.Values{"host": {host}, "org": {"acme"}, "repo": {"acme/web"}}
}

// A PAGE'S VALUES ARE THE COMPANY'S: a pick is only matched against them, and
// a value outside its grammar builds nothing, even from the config.
// Mutation: write the pick into the address, or drop a grammar check.
func TestAPagesValuesAreOnlyTheCompanys(t *testing.T) {
	t.Parallel()
	values := outside.Values{"project": {"acme-staging", "acme-prod"}}
	got, err := cloud.Resolve(outside.Target{Place: "quotas", Which: "acme-prod"}, values)
	if err != nil || got.URL != "https://console.cloud.example/iam/quotas?project=acme-prod" {
		t.Fatalf("quotas = %+v, %v", got, err)
	}
	for _, pick := range []string{"evil-prod", "../../evil", "acme-prod/../x"} {
		if l, err := cloud.Resolve(outside.Target{Place: "quotas", Which: pick}, values); !errors.Is(err, outside.ErrNotOne) {
			t.Errorf("a pick of %q built %+v (%v), want it refused as not the company's", pick, l, err)
		}
	}
	if _, err := cloud.Resolve(outside.Target{Place: "quotas"}, values); !errors.Is(err, outside.ErrAmbiguous) {
		t.Errorf("two projects and no pick built a page (%v), want the choice asked", err)
	}
	evil := outside.Values{"project": {"acme/../../x?y=1"}}
	if l, err := cloud.Resolve(outside.Target{Place: "quotas"}, evil); !errors.Is(err, outside.ErrRefused) {
		t.Errorf("a config value outside the grammar built %+v (%v)", l, err)
	}
	if _, err := cloud.Resolve(outside.Target{Place: "quotas"}, outside.Values{}); !errors.Is(err, outside.ErrNoValue) {
		t.Errorf("no project built a page (%v)", err)
	}
	repo, err := hub.Resolve(outside.Target{Root: "repo", Which: "ACME/web"}, atHub("hub.example.com"))
	if err != nil || repo.URL != "https://hub.example.com/acme/web" || !slices.Contains(repo.Label, "acme/web") {
		t.Errorf("repo = %+v, %v; want the config's spelling in the address and the label", repo, err)
	}
}

// A COMPOSED PAGE IS ITS ROOT'S WORDS AND ITS PATH, and a path equal to a
// shortcut's tail reads in that shortcut's words. Mutation: label a composed
// page with words a caller gave, or never match a shortcut.
func TestAComposedPageIsLabelledFromItsRootAndPath(t *testing.T) {
	t.Parallel()
	values := atHub("hub.example.com")
	got, err := hub.Resolve(outside.Target{Root: "repo", Which: "acme/web", Path: "settings/variables/actions/new"}, values)
	if err != nil || got.URL != "https://hub.example.com/acme/web/settings/variables/actions/new" || !got.Declared ||
		got.Place != "repo_new_variable" ||
		strings.Join(got.Label, " › ") != "Acme Hub › acme/web › Settings › Secrets and variables › Actions › New variable" {
		t.Fatalf("new variable = %+v, %v; want the shortcut's words", got, err)
	}
	got, err = hub.Resolve(outside.Target{Root: "repo", Which: "acme/web", Path: "settings/hooks"}, values)
	if err != nil || got.URL != "https://hub.example.com/acme/web/settings/hooks" || got.Declared || got.Place != "" ||
		got.Path != "settings/hooks" || strings.Join(got.Label, " › ") != "Acme Hub › acme/web › settings › hooks" {
		t.Fatalf("composed = %+v, %v; want the root's words then the path", got, err)
	}
	project := outside.Values{"project": {"acme-prod"}}
	got, err = cloud.Resolve(outside.Target{Root: "console", Path: "apis/library/shop.example.com"}, project)
	if err != nil || got.URL !=
		"https://console.cloud.example/apis/library/shop.example.com?project=acme-prod" {
		t.Errorf("api page = %+v, %v; want the path before the declared query", got, err)
	}
}

// A PATH CANNOT LEAVE THE COMPANY'S ROOT: no traversal, escape, host, query,
// fragment, credential shape, or more than the grammar's segments and bytes,
// and no path on a root that takes none. Mutation: drop any one rule of
// [outside.CheckPath].
func TestAPathCannotLeaveTheCompanysRoot(t *testing.T) {
	t.Parallel()
	values := atHub("hub.example.com")
	for _, path := range []string{
		"..", "settings/../../evil", "./x", "%2e%2e/evil", "settings%2Fx", "@evil.example", "evil.example:443",
		"settings?next=https://evil.example", "settings#x", `settings\x`, "a;b", "a b", "/",
		"a/b/c/d/e/f/g/h/i", strings.Repeat("a", 161),
		"settings/ghp_0123456789abcdefghijklmnopqrstuvwxyzAB",
	} {
		if l, err := hub.Resolve(outside.Target{Root: "repo", Which: "acme/web", Path: path}, values); err == nil &&
			path != "/" {
			t.Errorf("path %q built %s", path, l.URL)
		} else if err == nil && l.URL != "https://hub.example.com/acme/web" {
			t.Errorf("path %q built %s, want the root itself", path, l.URL)
		}
	}
	if l, err := hub.Resolve(outside.Target{Root: "repo", Which: "evil/x", Path: "settings"}, values); !errors.Is(err, outside.ErrNotOne) {
		t.Errorf("an owner the company does not hold built %+v (%v)", l, err)
	}
	if l, err := hub.Resolve(outside.Target{Root: "home", Path: "evil/x"}, values); !errors.Is(err, outside.ErrPath) {
		t.Errorf("a path under the bare host built %+v (%v); home takes none", l, err)
	}
}

// A MODEL NEVER SUPPLIES A QUERY: a root's query takes only bound values, and
// a path carrying one is refused. Mutation: let a root's query hold a literal
// a caller could reach, or pass `?` through the path.
func TestAModelNeverSuppliesAQuery(t *testing.T) {
	t.Parallel()
	for _, v := range madeUp() {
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
	values := map[string]outside.Values{
		"cloud":  {"project": {"acme-prod"}},
		"hub":    atHub("hub.example.com"),
		"bureau": {"org_id": {"abc-123"}},
	}
	for _, v := range madeUp() {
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

// AN ADDRESS OFF THE VENDOR'S HOSTS IS NEVER BUILT, nor [outside.Vendor.Allows], and
// a configured host is allowed for that company alone. Mutation: drop the host
// check from the build or from Allowed.
func TestAnAddressOffTheVendorsHostsIsRefused(t *testing.T) {
	t.Parallel()
	v := outside.Vendor{Kind: "desk", Hosts: []string{"desk.example.com"},
		Params: map[string]outside.Param{"site": {Pattern: regexp.MustCompile(`^[a-z.]+$`)}},
		Roots:  []outside.Root{{ID: "home", Label: []string{"x"}, URL: "https://{site}/"}}}
	if l, err := v.Resolve(outside.Target{Root: "home"}, outside.Values{"site": {"evil.example"}}); !errors.Is(err, outside.ErrRefused) {
		t.Errorf("built %+v (%v), want refused", l, err)
	}
	for address, want := range map[string]bool{
		"https://admin.bureau.example/o":             true,
		"http://admin.bureau.example/o":              false,
		"https://admin.bureau.example.evil.example/": false,
		"https://user@admin.bureau.example/o":        false,
		"https://evil.example/admin.bureau.example":  false,
		"javascript:alert(1)//admin.bureau.example":  false,
		"https://admin.bureau.example:8443/o":        false,
		"https://console.cloud.example/":             false,
	} {
		if got := bureau.Allows(address, nil); got != want {
			t.Errorf("Allowed(bureau, %s) = %v, want %v", address, got, want)
		}
	}
	if !hub.Allows("https://hub.acme.example/", atHub("hub.acme.example")) || hub.Allows("https://hub.acme.example/", nil) {
		t.Error("a configured host is not allowed for its company alone")
	}
}

// A CODE HOST THE COMPANY RUNS OPENS AT ITS OWN HOST. Mutation: hard-code the
// vendor's host in a root.
func TestASelfHostedCodeHostOpensAtItsOwnHost(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"hub.example.com", "hub.acme.example"} {
		got, err := hub.Resolve(outside.Target{Place: "repo_settings", Which: "acme/web"}, atHub(host))
		if want := "https://" + host + "/acme/web/settings"; err != nil || got.URL != want {
			t.Errorf("at %s = %+v, %v, want %s", host, got, err, want)
		}
	}
}
