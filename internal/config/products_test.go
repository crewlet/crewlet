package config_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

const deskDigest = "sha256:" + "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"

// acmeSuite is a company with the made-up module with products installed, and the one
// without any beside it, whose document says the rest.
func acmeSuite(t *testing.T, rest string) *config.Company {
	t.Helper()
	c := withModules(t, "  suite: {source: ghcr.io/acme/crewlet-suite, version: 1.0.0, digest: \""+moduletest.Digest+"\"}\n"+
		"  desk: {source: ghcr.io/acme/crewlet-desk, version: 1.0.0, digest: \""+deskDigest+"\"}\n"+rest)
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Suite(), deskDigest: moduletest.Desk}); err != nil {
		t.Fatal(err)
	}
	return c
}

const suiteAndProducts = `integrations:
  suite: {settings: {account: acme, key: "${MODULE_SUITE__KEY}"}}
  suite_eu: {module: suite, settings: {account: acme-eu, key: "${CONNECTION_SUITE_EU__SUITE__KEY}"}}
  suite_mail: {base: suite, settings: {domain: acme.example}}
  suite_ads: {base: suite}
  ads_eu: {base: suite_eu, product: suite_ads}
roles:
  - {name: Ada, integrations: {suite_mail: {enabled: true, level: send}, ads_eu: {enabled: true}}}
`

// A PRODUCT IS CONNECTED LIKE ANY OTHER APP, at the connection to its module it names, and
// both encodings say the same of it.
func TestAProductIsConnectedAtItsModule(t *testing.T) {
	t.Parallel()
	c := acmeSuite(t, suiteAndProducts)
	if err := c.Validate(); err != nil {
		t.Errorf("the company is refused: %v", err)
	}
	for name, want := range map[string]module.Ref{
		"suite": {Installed: "suite"}, "suite_eu": {Installed: "suite"},
		"suite_mail": {Installed: "suite", Product: "suite_mail"}, "ads_eu": {Installed: "suite", Product: "suite_ads"},
	} {
		d, read := c.Connected(name)
		if got := c.ConnectionOf(name); got != want || !read || d.Name != want.Own() {
			t.Errorf("%s is to %+v, %+v (%v)", name, got, d, read)
		}
	}
	if got := c.RestOn("suite"); !slices.Equal(got, []string{"suite_ads", "suite_mail"}) || len(c.RestOn("suite_ads")) > 0 {
		t.Errorf("on suite rest %q", got)
	}
	encoded, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"suite_mail":{"base":"suite","settings":{`, `"ads_eu":{"base":"suite_eu","product":"suite_ads"}`} {
		if !strings.Contains(string(encoded), want) {
			t.Errorf("the stored document has no %s:\n%s", want, encoded)
		}
	}
	stored, err := config.DecodeCompany(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.Integrations.Connections, c.Integrations.Connections) {
		t.Errorf("the stored company is connected to\n%+v", stored.Integrations.Connections)
	}
	// WHAT IS KEPT FOR ITS AGENTS is under names of its own, which nobody clears out.
	reads := c.VariablesRead()
	if at := "PRODUCT_SUITE_MAIL__SUITE__SUITE_MAIL__TOKEN__ADA"; !slices.ContainsFunc(reads, func(r config.Reference) bool { return r.Name == at }) {
		t.Errorf("the engine reads %+v, and no %s", reads, at)
	}
}

// WHAT A PRODUCT RESTS ON IS A CONNECTION TO ITS MODULE, and a fault is named at the key
// that is wrong.
func TestAProductIsHeldToWhatItRestsOn(t *testing.T) {
	t.Parallel()
	const suite = "  suite: {settings: {account: acme, key: k}}\n"
	for name, tc := range map[string]struct {
		rest string
		want []string // the path of each fault, then what it says
	}{
		"nothing of that name": {"  suite_ads: {base: suit}\n", []string{"integrations.suite_ads.base", "no connection is called suit, and suite_ads works only with one to its module"}},
		"no base":              {"  suite_ads: {product: suite_ads}\n", []string{"integrations.suite_ads.base", "names the connection that the product suite_ads rests on"}},
		"its module too":       {"  suite_ads: {base: suite, module: suite}\n", []string{"integrations.suite_ads.module", "a product is of the module that suite connects"}},
		"another product": {"  suite_mail: {base: suite, settings: {domain: a.example}}\n  suite_ads: {base: suite_mail}\n",
			[]string{"integrations.suite_ads.base", "suite_mail is a connection to a product itself"}},
		"itself":          {"  suite_ads: {base: suite_ads}\n", []string{"integrations.suite_ads.base", "suite_ads is a connection to a product itself"}},
		"no such product": {"  suite_sms: {base: suite}\n", []string{"integrations.suite_sms.product", `Acme Suite has no product "suite_sms": write "suite_mail" or "suite_ads"`}},
		"a module without products": {"  desk: {settings: {url: \"https://desk.example.com\", key: k}}\n  ads: {base: desk}\n",
			[]string{"integrations.ads.base", "Acme Desk has no products: name the module this connects under module instead"}},
		"the same twice": {"  suite_ads: {base: suite}\n  ads: {base: suite, product: suite_ads}\n",
			[]string{"integrations.ads", "ads and suite_ads are the same product of suite", "integrations.suite_ads", "suite_ads and ads are the same product of suite"}},
		"under a module's name": {"  desk: {base: suite, product: suite_ads}\n", []string{"integrations.desk", "desk is an installed module, whose own connection has that name"}},
		"a wrong answer":        {"  suite_mail: {base: suite, settings: {domian: a.example}}\n", []string{"integrations.suite_mail.settings.domian", "domian"}},
	} {
		c := acmeSuite(t, "integrations:\n"+suite+tc.rest)
		found := config.Problems(c.Validate())
		if len(found)*2 != len(tc.want) {
			t.Errorf("%s: found %+v", name, found)
			continue
		}
		for i, p := range found {
			if p.Path != tc.want[2*i] || !strings.Contains(p.Message, tc.want[2*i+1]) {
				t.Errorf("%s: at %s it says %q, want %q at %s", name, p.Path, p.Message, tc.want[2*i+1], tc.want[2*i])
			}
		}
		if err := c.ValidateRunnable(); err != nil {
			t.Errorf("%s: a stored company does not run: %v", name, err)
		}
	}
	c := acmeSuite(t, suiteAndProducts)
	delete(c.Integrations.Connections, "suite_eu")
	if got := moduleFaults(c.Validate()); !slices.Equal(got, []string{"integrations.ads_eu.base"}) {
		t.Errorf("with its module's connection gone, a product's is at fault at %q", got)
	}
}

// A PRODUCT NOBODY CONNECTED IS FOUND BY ITS NAME, on the one connection it can rest on. Where
// there are several a person says which, and a name that means something else keeps its own.
//
// Mutations: take the first of several; offer one that is connected under another name; let a
// product have an installed module's name.
func TestAProductIsFoundByItsName(t *testing.T) {
	t.Parallel()
	const suite, eu = "  suite: {settings: {account: acme}}\n", "  suite_eu: {module: suite, settings: {account: acme-eu}}\n"
	for name, tc := range map[string]struct {
		rest    string
		offered []string
		at      []string // what suite_ads can rest on
	}{
		"its module isn't connected":    {"", nil, nil},
		"at its module":                 {suite, []string{"suite_mail", "suite_ads"}, []string{"suite"}},
		"under the module's other name": {eu, []string{"suite_mail", "suite_ads"}, []string{"suite_eu"}},
		"at either of two":              {suite + eu, nil, []string{"suite", "suite_eu"}},
		"at the one that has none yet":  {suite + eu + "  ads: {base: suite, product: suite_ads}\n", []string{"suite_ads"}, []string{"suite_eu"}},
		"connected":                     {suite + "  suite_ads: {base: suite}\n", []string{"suite_mail"}, nil},
		"connected as something else":   {suite + "  ads: {base: suite, product: suite_ads}\n", []string{"suite_mail"}, nil},
	} {
		rest := ""
		if tc.rest != "" {
			rest = "integrations:\n" + tc.rest
		}
		c := acmeSuite(t, rest)
		if got := c.Offered(); !slices.Equal(got, tc.offered) {
			t.Errorf("%s: it offers %q, want %q", name, got, tc.offered)
		}
		if got := c.Offering("suite_ads"); !slices.Equal(got, tc.at) {
			t.Errorf("%s: suite_ads can rest on %q, want %q", name, got, tc.at)
		}
		for _, product := range tc.offered {
			conn, made := c.Connection(product)
			if of := c.ConnectionOf(product); made || !slices.Equal(c.Offering(product), []string{conn.Base}) || of != (module.Ref{Installed: "suite", Product: product}) {
				t.Errorf("%s: %s would be %+v, to %+v (made: %v)", name, product, conn, of, made)
			}
			if err := c.CanConnect(product, conn); err != nil {
				t.Errorf("%s: %s is offered and can't be made: %v", name, product, err)
			}
		}
	}
	taken := acmeSuite(t, "integrations:\n"+suite)
	taken.Modules["suite_ads"] = taken.Modules["desk"]
	if conn, _ := taken.Connection("suite_ads"); conn.Base != "" || !slices.Equal(taken.Offered(), []string{"suite_mail"}) {
		t.Errorf("under an installed module's name it is %+v, of %q", conn, taken.Offered())
	}
}

// A NEW VERSION IS FITTED TO THE PRODUCTS TOO: what it asks at one of them is asked for,
// and an answer it no longer takes there goes.
func TestAnUpdateIsFittedToTheProducts(t *testing.T) {
	t.Parallel()
	file := strings.Replace(moduletest.Suite(), "    domain: {kind: text, label: Domain}\n", "    host: {kind: text, label: Host}\n", 1)
	next, err := module.ParseAll(moduletest.Unbundled(strings.Replace(file, "{agent.handle}@{company.domain}", "{agent.handle}@{company.host}", 1)))
	if err != nil {
		t.Fatal(err)
	}
	stale, needed := acmeSuite(t, suiteAndProducts).Refit("suite", next)
	at := func(of []config.Answer) (out []string) {
		for _, a := range of {
			out = append(out, a.Path.String())
		}
		return out
	}
	if got := at(stale); !slices.Equal(got, []string{"integrations.suite_mail.settings.domain"}) {
		t.Errorf("answers that go: %q", got)
	}
	if got := at(needed); !slices.Equal(got, []string{"integrations.suite_mail.settings.host"}) {
		t.Errorf("answers it asks for: %q", got)
	}
}
