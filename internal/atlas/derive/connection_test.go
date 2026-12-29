package derive_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/derive"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// desks is a company with the desk installed, whose definition says atlas of it
// and whose document connects it as connections says.
func desks(t *testing.T, atlasPart, connections string) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed + connections))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Desk + atlasPart}); err != nil {
		t.Fatal(err)
	}
	return c
}

// EVERY CONNECTION TO AN INSTALLED MODULE IS AN ACCOUNT on the atlas, as every
// integration of the engine's own is: under the vendor's word, by the name the
// settings hold, and never by what a variable or a secret holds.
func TestAConnectionIsAnAccount(t *testing.T) {
	t.Parallel()
	const named = "\natlas:\n  account: \"{company.country}\"\n  does: [tracker]\n"
	const two = `integrations:
  desk: {settings: {url: "https://a.example.com", country: ch}}
  desk_eu: {module: desk, settings: {url: "https://b.example.com", country: de}}
`
	for name, c := range map[string]struct {
		atlas, connections string
		want               map[string]string // the connection, and its account's key
	}{
		"each by its own name":     {named, two, map[string]string{"desk": "desk/ch", "desk_eu": "desk/de"}},
		"without a word about it":  {"", two, map[string]string{"desk": "desk", "desk_eu": "desk/desk_eu"}},
		"one account, twice":       {named, "integrations:\n  desk: {settings: {country: ch}}\n  desk_eu: {module: desk, settings: {country: ch}}\n", map[string]string{"desk": "desk/ch", "desk_eu": "desk/ch"}},
		"in a variable":            {named, "integrations:\n  desk: {settings: {country: \"${LAND}\"}}\n", map[string]string{"desk": "desk"}},
		"a vendor the atlas knows": {"\natlas: {vendor: google, account: \"{company.country}\"}\n", two, map[string]string{"desk": "google/ch", "desk_eu": "google/de"}},
		"installed, not connected": {named, "", map[string]string{}},
	} {
		s := derive.FromSettings(desks(t, c.atlas, c.connections), "r1", derive.Deployment{})
		got := map[string]string{}
		for kind, r := range s.Accounts(now) {
			got[string(kind)] = r.Key
		}
		if !maps.Equal(got, c.want) {
			t.Errorf("%s: the accounts are %v, want %v", name, got, c.want)
		}
		if held := s.Claims(now).Withheld; len(held) > 0 {
			t.Errorf("%s: withheld %+v", name, held)
		}
	}

	c := desks(t, named, two)
	e := find(t, read(c), atlas.KindAccount, "desk/de")
	for f, want := range map[atlas.Fact]string{
		atlas.FactName: "Acme Desk (desk_eu)", atlas.FactVendor: "desk", atlas.FactAccountRef: "de",
		atlas.FactIntegration: "on", atlas.FactCapability: "tracker",
	} {
		if got := factOf(e, f); !slices.Equal(got, []string{want}) {
			t.Errorf("%s of the account is %q, want %q", f, got, want)
		}
	}
	s := derive.FromSettings(c, "r1", derive.Deployment{})
	if got := s.VendorApps(); len(got) != 1 || got["desk"] != (derive.App{Title: "Acme Desk", Package: c.Modules["desk"]}) {
		t.Errorf("the vendors are %+v", got)
	}
	if got := s.Connections(); !maps.Equal(got, map[string]derive.Connection{
		"desk": {Title: "Acme Desk", Vendor: "desk"}, "desk_eu": {Title: "Acme Desk (desk_eu)", Vendor: "desk"}}) {
		t.Errorf("the connections are %+v", got)
	}

	// AN ACCOUNT OF ANOTHER VENDOR'S DOES NOT RENAME IT: the module is not all that
	// vendor is.
	other := derive.FromSettings(desks(t, "\natlas: {vendor: google}\n", two), "r1", derive.Deployment{})
	if got := other.VendorApps(); len(got) != 0 {
		t.Errorf("a module that names another vendor calls it %+v", got)
	}
	if got := other.Connections()["desk"]; got != (derive.Connection{Title: "Acme Desk", Vendor: "google"}) {
		t.Errorf("its connection is %+v", got)
	}

	// A MODULE'S PRODUCT IS A VENDOR OF ITS OWN, by its own title.
	suite, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.InstalledSuite + "integrations: {suite: {}, suite_ads: {base: suite}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := suite.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Suite()}); err != nil {
		t.Fatal(err)
	}
	if got := derive.FromSettings(suite, "r1", derive.Deployment{}).VendorApps(); len(got) != 2 || got["suite"].Title != "Acme Suite" || got["suite_ads"].Title != "Acme Ads" {
		t.Errorf("a module and its product are called %v", got)
	}

	// THE ENGINE'S RECORDS about a connection land on its account.
	_, joined := s.Records(derive.Records{Integrations: []derive.IntegrationStatus{{Kind: integration.Kind("desk_eu"), Blocked: true, Since: now}}}, now)
	if got := joined.Signals[e.Ref]; len(got) != 1 || got[0].Kind != atlas.SignalIntegrationBlocked {
		t.Errorf("a connection that is blocked shows %+v on its account", got)
	}
}
