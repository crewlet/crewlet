package outside_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/outside"
)

// deskPages are pages of every kind at the made-up desk.
const deskPages = `
pages:
  home: {label: Overview, url: "https://desk.example.com/"}
  keys: {label: [Settings, API], url: "https://desk.example.com/{company.country}/keys?plan={company.plan.page}"}
  tag:
    label: "{args.tag}"
    url: "https://desk.example.com/{company.country}/t/{args.tag}"
    args: {tag: {from: {setting: tags}}}
    paths: true
    except: [settings/*/export]
  server: {label: Your server, url: "{company.url}/admin"}
`

// deskCompany is a company with the desk installed, whose document says the rest.
func deskCompany(t *testing.T, definition, rest string) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed + rest))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
		t.Fatal(err)
	}
	return c
}

// deskVendor is the desk's connection called name as a vendor.
func deskVendor(t *testing.T, name string) outside.Vendor {
	t.Helper()
	v, ok := outside.Of(deskCompany(t, moduletest.Desk+deskPages, "integrations:\n  desk_eu: {module: desk}\n")).Vendor(name)
	if !ok {
		t.Fatalf("%s names no pages", name)
	}
	return v
}

var deskValues = outside.Values{
	"company.country": {"nl"}, "company.plan.page": {"api-pro"}, "company.url": {"Help.Acme.example/Desk"},
	"args.tag": {"billing", "vip/eu"},
}

// EACH CONNECTION TO A MODULE THAT NAMES PAGES IS A VENDOR, beside this build's own
// and under its own name, and a module nobody connected yet is one too. Mutation: list
// the installed modules alone, and a second account has no pages.
func TestAConnectionToAModuleIsAVendor(t *testing.T) {
	t.Parallel()
	built := outside.BuiltIn().Kinds()
	for rest, want := range map[string][]string{
		"": {"desk"},
		"integrations:\n  desk: {settings: {country: nl}}\n  desk_eu: {module: desk}\n": {"desk", "desk_eu"},
	} {
		if got := outside.Of(deskCompany(t, moduletest.Desk+deskPages, rest)).Kinds(); !slices.Equal(got, slices.Concat(built, want)) {
			t.Errorf("the vendors are %q, want this build's and %q", got, want)
		}
	}
	for name, c := range map[string]*config.Company{"no pages": deskCompany(t, moduletest.Desk, ""), "no company": nil} {
		if got := outside.Of(c).Kinds(); !slices.Equal(got, built) {
			t.Errorf("%s: the vendors are %q", name, got)
		}
	}
}

// A PRODUCT'S PAGES ARE ITS OWN, under the name of its connection or, before anybody made
// one, its own. Mutation: read its module's file for them.
func TestAProductIsAVendorOfItsOwn(t *testing.T) {
	t.Parallel()
	const category = "category: advertising\n"
	definition := strings.Replace(moduletest.Suite(), category, category+"pages:\n  home: {label: Overview, url: \"https://ads.suite.example.com/\"}\n", 1)
	for connected, want := range map[string][]string{
		"{}":          nil,
		"{suite: {}}": {"suite_ads"},
		"{suite: {}, ads_eu: {base: suite, product: suite_ads}}": {"ads_eu"},
	} {
		c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.InstalledSuite + "integrations: " + connected + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
			t.Fatal(err)
		}
		if got := outside.Of(c).Kinds(); !slices.Equal(got, slices.Concat(outside.BuiltIn().Kinds(), want)) {
			t.Errorf("with %s the vendors are %q, want this build's and %q", connected, got, want)
		}
	}
}

// A MODULE'S PAGE IS WHAT ITS FILE WROTE, FILLED FROM THE COMPANY'S VALUES: escaped,
// held to each setting's shape and to https on the page's own host. Mutation: drop the
// escape, the shape or the dots' refusal.
func TestAModulesPageIsFilledFromTheCompanysValues(t *testing.T) {
	t.Parallel()
	v := deskVendor(t, "desk_eu")
	for name, c := range map[string]struct {
		target outside.Target
		values outside.Values
		url    string
		label  string
		fails  error
	}{
		"the first":            {outside.Target{Root: "home"}, nil, "https://desk.example.com/", "Acme Desk (desk_eu) › Overview", nil},
		"with a query":         {outside.Target{Place: "keys"}, deskValues, "https://desk.example.com/nl/keys?plan=api-pro", "Acme Desk (desk_eu) › Settings › API", nil},
		"one of several":       {outside.Target{Root: "tag", Which: "VIP/eu"}, deskValues, "https://desk.example.com/nl/t/vip/eu", "Acme Desk (desk_eu) › vip/eu", nil},
		"a path under it":      {outside.Target{Root: "tag", Which: "billing", Path: "rules/new"}, deskValues, "https://desk.example.com/nl/t/billing/rules/new", "Acme Desk (desk_eu) › billing › rules › new", nil},
		"at their own server":  {outside.Target{Place: "server"}, deskValues, "https://help.acme.example/Desk/admin", "Acme Desk (desk_eu) › Your server", nil},
		"none picked":          {outside.Target{Root: "tag"}, deskValues, "", "", outside.ErrAmbiguous},
		"one they don't have":  {outside.Target{Root: "tag", Which: "evil"}, deskValues, "", "", outside.ErrNotOne},
		"no value":             {outside.Target{Place: "keys"}, outside.Values{"company.country": {"nl"}}, "", "", outside.ErrNoValue},
		"off its shape":        {outside.Target{Place: "keys"}, with(deskValues, "company.country", "nl/x"), "", "", outside.ErrRefused},
		"no option's word":     {outside.Target{Place: "keys"}, with(deskValues, "company.plan.page", "other"), "", "", outside.ErrRefused},
		"a step up":            {outside.Target{Root: "tag"}, with(deskValues, "args.tag", ".."), "", "", outside.ErrRefused},
		"a query in a value":   {outside.Target{Root: "tag"}, with(deskValues, "args.tag", "a?b=1#c"), "https://desk.example.com/nl/t/a%3Fb=1%23c", "Acme Desk (desk_eu) › a?b=1#c", nil},
		"a server with a user": {outside.Target{Place: "server"}, with(deskValues, "company.url", "me@evil.example"), "", "", outside.ErrRefused},
		"a server with a hole": {outside.Target{Place: "server"}, with(deskValues, "company.url", "a.example/../b"), "", "", outside.ErrRefused},
		"a server with more":   {outside.Target{Place: "server"}, with(deskValues, "company.url", "a.example/b?c=1"), "", "", outside.ErrRefused},
		"no path there":        {outside.Target{Root: "home", Path: "x"}, nil, "", "", outside.ErrPath},
		"what the file rules out": {outside.Target{Root: "tag", Which: "billing", Path: "settings/7/export/csv"}, deskValues, "", "",
			outside.ErrPath},
		"signing in": {outside.Target{Root: "tag", Which: "billing", Path: "x/oauth/authorize"}, deskValues, "", "", outside.ErrPath},
	} {
		got, err := v.Resolve(c.target, c.values)
		if c.fails != nil {
			if !errors.Is(err, c.fails) {
				t.Errorf("%s: %+v, %v, want %v", name, got, err, c.fails)
			}
			continue
		}
		if err != nil || got.URL != c.url || strings.Join(got.Label, " › ") != c.label || !v.Allows(got.URL, c.values) {
			t.Errorf("%s: %q as %q, %v, want %q as %q", name, got.URL, got.Label, err, c.url, c.label)
		}
	}
	if v.Allows("https://desk.example.com.evil.example/", deskValues) || v.Allows("https://help.acme.example/", nil) {
		t.Error("a host none of the pages has is allowed")
	}
}

func with(values outside.Values, param, value string) outside.Values {
	return outside.Merged(values, outside.Values{param: {value}})
}

// EVERY PAGE THE COMPANY'S VALUES FILL IS LISTED ONCE, the first of them first.
func TestAModulesPagesAreListedOnce(t *testing.T) {
	t.Parallel()
	var got []string
	for _, l := range deskVendor(t, "desk").Built(deskValues) {
		got = append(got, l.Root+" "+l.Which)
	}
	if want := []string{"home ", "keys ", "tag billing", "tag vip/eu", "server "}; !slices.Equal(got, want) {
		t.Errorf("the pages are %q, want %q", got, want)
	}
}

// THE FIRST PAGE OPENS WITH NOTHING READ, on the host of the default answer where the
// host is a choice, which the page a person lands on in place of another needs.
func TestTheFirstPageOpensWithNothingRead(t *testing.T) {
	t.Parallel()
	for host, c := range map[string]struct{ desk, other string }{
		"{company.plan.page}.desk.example.com": {moduletest.Desk, "api-pro"},
		// AN OPTION THAT IS THE WHOLE HOST, as a vendor's regions have it.
		"{company.plan.page}": {strings.NewReplacer("page: api}", "page: api.desk.example.com}",
			"page: api-pro}", "page: api-pro.desk.example.com}").Replace(moduletest.Desk), "api-pro.desk.example.com"},
	} {
		pages := strings.Replace(deskPages, "https://desk.example.com/\"", "https://"+host+"/\"", 1)
		v, _ := outside.Of(deskCompany(t, c.desk+pages, "")).Vendor("desk")
		if got := v.Built(nil); len(got) != 1 || got[0].URL != "https://api.desk.example.com/" {
			t.Errorf("%s: without a value the pages are %+v", host, got)
		}
		if got := v.Built(outside.Values{"company.plan.page": {c.other}}); len(got) != 1 || got[0].URL != "https://api-pro.desk.example.com/" {
			t.Errorf("%s: with the answer the pages are %+v", host, got)
		}
	}
}

// AN APP CONNECTED TWICE IS NAMED ONCE in prose, whose words don't say which account,
// and an app of a module is recognised by its title. Mutation: count each connection,
// and one sentence asks for two links.
func TestAModulesAppIsRecognisedInWords(t *testing.T) {
	t.Parallel()
	c := deskCompany(t, moduletest.Desk+deskPages, "integrations:\n  desk: {}\n  desk_eu: {module: desk}\n")
	for said, want := range map[string][]string{
		"In Acme Desk, go to Settings and click API.": {"desk"},
		"Open desk.example.com and sign in.":          {"desk"},
		"Acme Desk holds three tickets.":              nil,
		"In Slack, click Settings.":                   {"slack"},
	} {
		if got := outside.Of(c).Mentions(said); !slices.Equal(got, want) {
			t.Errorf("%q sends somebody to %q, want %q", said, got, want)
		}
	}
	vendors := outside.Of(c)
	one, _ := vendors.Vendor("desk")
	two, _ := vendors.Vendor("desk_eu")
	if other := vendor(t, "slack"); !one.Same(two) || one.Same(other) {
		t.Error("two connections to one app are two apps, or two apps one")
	}
}

// A STEP OF A MODULE'S IS WORKED IN A BROWSER ONLY WHERE THE QUESTION BEFORE ITS
// INSTALL SAID (ADR-0186): every site of every page is a host that question lists.
// Mutation: take a site from anywhere but the module's pages, and this fails.
func TestAModulesStepIsWorkedOnlyWhereItsInstallSaid(t *testing.T) {
	t.Parallel()
	pages := deskPages + "  status: {label: Status, url: \"https://status.example.net/\"}\n"
	c := deskCompany(t, moduletest.Desk+pages, "")
	d, ok := c.Module("desk")
	v, listed := outside.Of(c).Vendor("desk")
	if !ok || !listed {
		t.Fatal("the desk is no vendor")
	}
	said := asks.Of(d).Links
	seen := 0
	for _, page := range v.Built(outside.Values{"company.country": {"nl"}, "company.plan.page": {"api"}, "args.tag": {"billing"}}) {
		for _, site := range v.Sites(page.Host, 5) {
			if seen++; !slices.Contains(said, site) {
				t.Errorf("%s may be worked on %s, and the install names %q", page.URL, site, said)
			}
		}
	}
	if seen == 0 {
		t.Error("no page was built")
	}
}
