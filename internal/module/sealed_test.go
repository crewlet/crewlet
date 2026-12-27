package module_test

import (
	"regexp"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
)

// A NAME SAYS WHOSE VALUE IT IS, and no two values share one: a value read
// under another's name is a credential handed to the wrong app.
func TestASealedValuesNameIsItsOwn(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, tc := range []struct{ connection, value, agent, want string }{
		{"stripe", "secret_key", "", "MODULE_STRIPE__SECRET_KEY"},
		{"stripe", "secret_key", "sre-lead", "MODULE_STRIPE__SECRET_KEY__SRE_LEAD"},
		{"stripe_eu", "key", "", "MODULE_STRIPE_EU__KEY"},
		{"stripe", "eu_key", "", "MODULE_STRIPE__EU_KEY"},
		{"stripe", "eu", "key", "MODULE_STRIPE__EU__KEY"},
		{"stripe", "key", "eu", "MODULE_STRIPE__KEY__EU"},
		// NEVER THE ENGINE'S OWN, whatever a module calls itself and its values.
		{"crewlet", "master_key", "", "MODULE_CREWLET__MASTER_KEY"},
	} {
		got := module.SecretName(tc.connection, tc.value, tc.agent)
		if got != tc.want {
			t.Errorf("SecretName(%q, %q, %q) = %q, want %q", tc.connection, tc.value, tc.agent, got, tc.want)
		}
		if whose, taken := seen[got]; taken {
			t.Errorf("%q names two values: %s, and %v", got, whose, tc)
		}
		seen[got] = tc.connection + " " + tc.value + " " + tc.agent
		for _, connection := range []string{"stripe", "stripe_eu", "crewlet"} {
			if of := module.AgentSecret(connection, got); of != (tc.agent != "" && connection == tc.connection) {
				t.Errorf("%s is one of an agent's at %s: %t", got, connection, of)
			}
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
	}
	for _, m := range module.Makes {
		form, ok := forms[m]
		if !ok {
			t.Errorf("no form is held for %s", m)
			continue
		}
		one, other := m.New(), m.New()
		if !regexp.MustCompile(form).MatchString(one) || one == other {
			t.Errorf("%s makes a secret of %d characters, and the next is another: %t", m, len(one), one != other)
		}
	}
}
