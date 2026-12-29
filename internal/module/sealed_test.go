package module_test

import (
	"regexp"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// A NAME SAYS WHOSE VALUE IT IS, and no two values share one: a value read
// under another's name is a credential handed to the wrong app.
func TestASealedValuesNameIsItsOwn(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, tc := range []struct{ connection, installed, product, value, agent, want string }{
		{"stripe", "stripe", "", "secret_key", "", "MODULE_STRIPE__SECRET_KEY"},
		{"stripe", "stripe", "", "secret_key", "sre-lead", "MODULE_STRIPE__SECRET_KEY__SRE_LEAD"},
		{"stripe_eu", "stripe_eu", "", "key", "", "MODULE_STRIPE_EU__KEY"},
		{"stripe", "stripe", "", "eu_key", "", "MODULE_STRIPE__EU_KEY"},
		{"stripe", "stripe", "", "eu", "key", "MODULE_STRIPE__EU__KEY"},
		{"stripe", "stripe", "", "key", "eu", "MODULE_STRIPE__KEY__EU"},
		{"stripe", "stripe", "", "key", "a--b", "MODULE_STRIPE__KEY__A__B"},
		// A SECOND CONNECTION, and one its owner pointed at another module: what
		// the first was given is not there for the second to read.
		{"stripe_eu", "stripe", "", "key", "", "CONNECTION_STRIPE_EU__STRIPE__KEY"},
		{"stripe_eu", "stripe", "", "key", "eu", "CONNECTION_STRIPE_EU__STRIPE__KEY__EU"},
		{"stripe", "stripe_eu", "", "key", "", "CONNECTION_STRIPE__STRIPE_EU__KEY"},
		{"stripe", "stripe_eu", "", "key", "eu", "CONNECTION_STRIPE__STRIPE_EU__KEY__EU"},
		// A PRODUCT'S, under its own name or another, and of whichever module.
		{"stripe", "acme", "stripe", "key", "", "PRODUCT_STRIPE__ACME__STRIPE__KEY"},
		{"stripe", "acme", "stripe", "key", "eu", "PRODUCT_STRIPE__ACME__STRIPE__KEY__EU"},
		{"stripe", "stripe_eu", "acme", "key", "eu", "PRODUCT_STRIPE__STRIPE_EU__ACME__KEY__EU"},
		{"stripe_eu", "acme", "stripe", "key", "eu", "PRODUCT_STRIPE_EU__ACME__STRIPE__KEY__EU"},
		// NEVER THE ENGINE'S OWN, whatever a module calls itself and its values.
		{"crewlet", "crewlet", "", "master_key", "", "MODULE_CREWLET__MASTER_KEY"},
	} {
		space := module.Ref{Installed: tc.installed, Product: tc.product}.Space(tc.connection)
		got := space.SecretName(tc.value, tc.agent)
		if got != tc.want {
			t.Errorf("%+v is sealed as %q", tc, got)
		}
		of := module.Ref{Installed: tc.installed, Product: tc.product}
		if back, ours := of.ConnectionAt(got, tc.value); ours != (tc.agent == "") || ours && back != tc.connection {
			t.Errorf("%q is the company's %s at the connection %q: %t", got, tc.value, back, ours)
		}
		if back, ours := (module.Ref{Installed: "other", Product: tc.product}).ConnectionAt(got, tc.value); ours {
			t.Errorf("%q is taken for one of another module's, at %q", got, back)
		}
		if whose, taken := seen[got]; taken {
			t.Errorf("%q names two values: %s, and %v", got, whose, tc)
		}
		seen[got] = tc.connection + " " + tc.installed + " " + tc.product + " " + tc.value + " " + tc.agent
		for _, connection := range []string{"stripe", "stripe_eu", "crewlet"} {
			if of := module.AgentSecret(connection, got); of != (tc.agent != "" && connection == tc.connection) {
				t.Errorf("%s is one of an agent's at %s: %t", got, connection, of)
			}
			if of := module.RenewedAt(connection, space.Renewed(tc.value)); of != (connection == tc.connection) {
				t.Errorf("%s is renewed at %s: %t", space.Renewed(tc.value), connection, of)
			}
		}
	}
	for _, name := range []string{"", "STRIPE__KEY__ADA", "MODULE_STRIPE", "CONNECTION_STRIPE", "CONNECTION_STRIPE__", "DESK_TOKEN_ADA",
		"PRODUCT_STRIPE", "PRODUCT_STRIPE__ACME", "PRODUCT_STRIPE__ACME__ADS"} {
		if module.AgentSecret("stripe", name) {
			t.Errorf("%q is taken for an agent's at stripe", name)
		}
	}
	// NO CONNECTION IS CALLED THAT, or its values have another name.
	for _, name := range []string{"", "MODULE_STRIPE__OTHER", "CONNECTION___STRIPE__KEY", "CONNECTION_Eu__STRIPE__KEY", "CONNECTION_1__STRIPE__KEY",
		"CONNECTION_A__B__STRIPE__KEY", "CONNECTION_STRIPE__STRIPE__KEY", "PRODUCT_EU__STRIPE__KEY", "EU__STRIPE__KEY", "CONNECTION_EU__STRIPE__KEY__ADA"} {
		if back, ours := (module.Ref{Installed: "stripe"}).ConnectionAt(name, "key"); ours {
			t.Errorf("%q is taken for the key of the connection %q", name, back)
		}
	}
	for _, name := range []string{"", "module/", "module/stripe/key", "mcp/module_stripe/refresh", "module_stripe/key", "MODULE_STRIPE__KEY"} {
		if module.RenewedAt("stripe", name) {
			t.Errorf("%q is taken for what stripe renews", name)
		}
	}
}

// A MADE SECRET HOLDS 32 RANDOM BYTES in the form its vendor takes: a shorter
// one is guessed sooner, and one of another form is refused where it is pasted.
func TestAMadeSecretHasItsForm(t *testing.T) {
	t.Parallel()
	forms := map[module.Make]string{
		module.MakeToken: `^[A-Za-z0-9_-]{43}$`,
		module.MakeHex:   `^[0-9a-f]{64}$`,
		module.MakeWhsec: `^whsec_[A-Za-z0-9+/]{43}=$`,
		// A key of 256 bits, and whom it is of.
		module.MakeES256:     `^-----BEGIN PRIVATE KEY-----\n[A-Za-z0-9+/=\n]+-----END PRIVATE KEY-----\n$`,
		module.MakeAuthority: `^-----BEGIN EC PRIVATE KEY-----\n[A-Za-z0-9+/=\n]+-----END EC PRIVATE KEY-----\n-----BEGIN CERTIFICATE-----\n[A-Za-z0-9+/=\n]+-----END CERTIFICATE-----\n$`,
	}
	for _, m := range module.Makes {
		form, ok := forms[m]
		if !ok {
			t.Errorf("no form is held for %s", m)
			continue
		}
		one, err := m.New(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		other, err := m.New(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(form).MatchString(one) || one == other {
			t.Errorf("%s makes a secret of %d characters, and the next is another: %t", m, len(one), one != other)
		}
	}
}
