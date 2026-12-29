package connection_test

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// A KEY MADE FOR A FORM NOBODY SAVED SAYS WHICH FORM: the document has nothing of it, so
// whoever finds it in the store can't tell what it is, or whether it may go. Once the
// connection is made the document's own readers name it, and this says nothing more.
func TestAKeySaysWhichSetupItWasMadeFor(t *testing.T) {
	t.Parallel()
	const own, second = "MODULE_CLOUD__AUTHORITY", "CONNECTION_CLOUD_EU__CLOUD__AUTHORITY"
	installed := strings.NewReplacer("desk", "cloud").Replace(moduletest.Installed)
	of := func(definition, integrations string) *config.Company {
		t.Helper()
		c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + installed + integrations))
		if err != nil {
			t.Fatal(err)
		}
		if definition != "" {
			if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
				t.Fatal(err)
			}
		}
		return c
	}
	names := []string{own, second, "MODULE_CLOUD__KEY", "MODULE_CLOUD__AUTHORITY__ADA", "MODULE_OTHER__AUTHORITY", "CLOUD_AUTHORITY", ""}
	for what, tc := range map[string]struct {
		company *config.Company
		want    map[string]connection.Setup
		unread  bool
	}{
		"none is connected": {of(moduletest.Cloud, ""), map[string]connection.Setup{
			own: {Connection: "cloud", Title: "Acme Cloud", Name: "Acme Cloud"}, second: {Connection: "cloud_eu", Title: "Acme Cloud", Name: "Acme Cloud (cloud_eu)"}}, false},
		"one is connected": {of(moduletest.Cloud, "integrations: {cloud: {settings: {slug: acme}}}\n"), map[string]connection.Setup{
			second: {Connection: "cloud_eu", Title: "Acme Cloud", Name: "Acme Cloud (cloud_eu)"}}, false},
		"both are connected":  {of(moduletest.Cloud, "integrations: {cloud: {settings: {slug: acme}}, cloud_eu: {module: cloud}}\n"), nil, false},
		"nobody read it yet":  {of("", ""), nil, true},
		"there is no company": {nil, nil, false},
	} {
		got, err := connection.SetupKeys(tc.company, names)
		if !maps.Equal(got, tc.want) || errors.Is(err, config.ErrModuleUnavailable) != tc.unread || (err != nil) != tc.unread {
			t.Errorf("where %s, the keys are for %+v (%v), want %+v", what, got, err, tc.want)
		}
	}
	// ONE OF ITS PRODUCTS' TOO, which is a connection of its own.
	const domain = "    domain: {kind: text, label: Domain}\n"
	mail := strings.Replace(moduletest.Mail, domain, domain+`    anchor:
      kind: text
      label: Anchor
      run: {by: program, label: Setup script, language: sh, from: [company.domain, company.authority]}
  keeps:
    authority: {label: Authority, secret: true, make: authority}
`, 1)
	suite, _ := moduletest.Unbundled(moduletest.Suite())
	mails := suiteOf(t, moduletest.Bundle(string(suite), map[string]string{"suite_mail": mail, "suite_ads": moduletest.Ads}), "")
	const product = "PRODUCT_MAIL_EU__SUITE__SUITE_MAIL__AUTHORITY"
	got, err := connection.SetupKeys(mails, []string{product, own})
	if want := (map[string]connection.Setup{product: {Connection: "mail_eu", Title: "Acme Mail", Name: "Acme Mail (mail_eu)"}}); err != nil || !maps.Equal(got, want) {
		t.Errorf("a product's keys are for %+v (%v), want %+v", got, err, want)
	}

	// THE FORM SEALS IT UNDER THE NAME THAT IS HELD AGAINST THE DEFINITION HERE.
	c := of(moduletest.Cloud, "")
	for name, conn := range map[string]config.Connection{"cloud": {}, "cloud_eu": {Module: "cloud"}} {
		made, err := connection.New(c, name, conn)
		if err != nil {
			t.Fatal(err)
		}
		r := asked(t, made, nil)["authority"]
		got, err := connection.SetupKeys(c, []string{r.SecretName})
		if err != nil || !r.MintFirst || got[r.SecretName].Connection != name {
			t.Errorf("the form of %s makes %q as it opens (%v), which is told of as %+v (%v)", name, r.SecretName, r.MintFirst, got, err)
		}
	}
}
