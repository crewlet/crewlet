package config_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
)

// asking is Stripe with a credential the engine keeps, and a product: which of the two has
// a tool that asks an administrator is the case's.
func asking(itself, product bool) *module.Definition {
	tools := func(asks bool) []module.Tool {
		refund := module.Tool{Name: "refund"}
		if asks {
			refund.Asks = &module.Asking{For: growth.ClassAdmin}
		}
		return []module.Tool{refund}
	}
	d := stripeDefinition()
	d.Tools = tools(itself)
	d.Company.Keeps = []module.Keep{{Name: "session", Secret: true}, {Name: "team"}}
	d.Products = []*module.Definition{{Name: "stripe_ads", Title: "Stripe Ads", Tools: tools(product)}}
	return d
}

// holding is a company whose `integrations` and the rest are these, with that definition of
// Stripe, or with none that this node could read.
func holding(t *testing.T, d *module.Definition, integrations, rest string) *config.Company {
	t.Helper()
	c := withModules(t, stripe+"integrations: {"+integrations+"}\n"+rest)
	if d != nil {
		if err := c.AttachModules(t.Context(), packages{stripeDigest: d}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

const (
	stripeSettings = `settings: {account: acme, secret_key: "${STRIPE_KEY}", live: true}`
	stripeAlone    = "stripe: {" + stripeSettings + "}"

	inServer = "mcp_servers:\n" +
		"  - {name: ledger, transport: http, url: \"https://ledger.example.com/mcp\", headers: {Authorization: \"Bearer ${STRIPE_KEY}\"}}\n"
	atServer = "mcp_servers[0].headers.Authorization"
)

// credentialsRefused is where next is refused for a credential, as a write from prior.
func credentialsRefused(next, prior *config.Company) (at []string) {
	for _, p := range config.Problems(next.ValidateChange(prior)) {
		if strings.Contains(p.Message, "is a credential of") {
			at = append(at, p.Path)
		}
	}
	slices.Sort(at)
	return at
}

// A CREDENTIAL OF WHAT AN ADMINISTRATOR ALLOWS CALLS OF IS NAMED UNDER INTEGRATIONS ALONE:
// a write that names it at any other place is refused there, and says whose it is.
//
// Mutation: leave one kind of place out of the walk, or hold the module's own settings alone.
func TestACredentialOfWhatAnAdministratorAllowsIsNamedUnderIntegrationsAlone(t *testing.T) {
	t.Parallel()
	const role = "roles:\n  - {name: Dev, "
	for name, tc := range map[string]struct {
		app                *module.Definition
		integrations, rest string
		at                 string // where it is refused, and "" for nowhere
		says               string
	}{
		"a tool server": {asking(true, false), stripeAlone, inServer, atServer,
			"${STRIPE_KEY} is a credential of Stripe, where an administrator allows some calls"},
		"an agent's part of a tool server": {asking(true, false), stripeAlone,
			role + "mcp_env: {ledger: {KEY: \"${STRIPE_KEY}\"}}}\n", "roles[0].mcp_env.ledger.KEY", "of Stripe,"},
		"a box's environment": {asking(true, false), stripeAlone,
			role + "sandbox: {env: {KEY: \"x${STRIPE_KEY}\"}}}\n", "roles[0].sandbox.env.KEY", "of Stripe,"},
		"a provider": {asking(true, false), stripeAlone,
			"providers: {llm: {main: {harness: claude-code, env: {KEY: \"${STRIPE_KEY}\"}}}}\n", "providers.llm.main.env.KEY", "of Stripe,"},
		"what the engine keeps": {asking(true, false), stripeAlone,
			strings.ReplaceAll(inServer, "STRIPE_KEY", "MODULE_STRIPE__SESSION"), atServer, "${MODULE_STRIPE__SESSION} is"},
		"what an agent has there": {asking(true, false), stripeAlone,
			strings.ReplaceAll(inServer, "STRIPE_KEY", "MODULE_STRIPE__TOKEN__DEV") +
				role + "handle: dev, integrations: {stripe: {enabled: true}}}\n", atServer, "of Stripe,"},
		"what a product rests on": {asking(false, true), stripeAlone + ", stripe_ads: {base: stripe}", inServer, atServer,
			"of Stripe Ads,"},
		"a second connection's": {asking(true, false), "stripe_eu: {module: stripe, " + stripeSettings + "}", inServer, atServer,
			"of Stripe (stripe_eu),"},

		"two connections with one": {asking(true, false), stripeAlone + ", stripe_eu: {module: stripe, " + stripeSettings + "}", "", "", ""},
		"another variable":         {asking(true, false), stripeAlone, strings.ReplaceAll(inServer, "STRIPE_KEY", "LEDGER_KEY"), "", ""},
		"what is kept and no secret": {asking(true, false), stripeAlone,
			strings.ReplaceAll(inServer, "STRIPE_KEY", "MODULE_STRIPE__TEAM"), "", ""},
		"a module that asks nobody":      {asking(false, false), stripeAlone, inServer, "", ""},
		"a product that isn't connected": {asking(false, true), stripeAlone, inServer, "", ""},
		"a module that is not read":      {nil, stripeAlone, inServer, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			next := holding(t, tc.app, tc.integrations, tc.rest)
			var want []string
			if tc.at != "" {
				want = []string{tc.at}
			}
			err := next.ValidateChange(holding(t, tc.app, "", ""))
			if got := credentialsRefused(next, holding(t, tc.app, "", "")); !slices.Equal(got, want) {
				t.Fatalf("refused at %q (%v), want %q", got, err, want)
			}
			if tc.says != "" && !strings.Contains(err.Error(), tc.says) {
				t.Errorf("it says %q, want %q", err, tc.says)
			}
			if err := next.ValidateRunnable(); tc.app != nil && len(credentialFaultsIn(err)) != 0 {
				t.Errorf("a company that runs is stopped: %v", err)
			}
		})
	}
}

// credentialFaultsIn is the faults of err that are about a credential's place.
func credentialFaultsIn(err error) []string {
	var out []string
	for _, p := range config.Problems(err) {
		if strings.Contains(p.Message, "is a credential of") {
			out = append(out, p.Path)
		}
	}
	return out
}

// A CREDENTIAL'S PLACE THAT STOOD REFUSES NO WRITE: a module's update that brings its first
// tool that asks goes through, and so does the write of anything else after it, each with a
// warning. What a write adds is refused, and so is a connection made with a credential that
// is elsewhere already.
//
// Mutation: judge the document alone, compare paths with their positions, or leave an
// agent's or a unit's key out of the place.
func TestACredentialsPlaceThatStoodRefusesNoWrite(t *testing.T) {
	t.Parallel()
	const (
		other  = "  - {name: other, transport: http, url: \"https://other.example.com/mcp\"}\n"
		second = "  - {name: second, transport: http, url: \"https://second.example.com/mcp\", headers: {Authorization: \"Bearer ${STRIPE_KEY}\"}}\n"
		box    = "roles:\n  - {name: Dev, sandbox: {env: {KEY: \"${STRIPE_KEY}\"}}}\n"

		ada   = "  - {name: Ada, handle: ada, sandbox: {env: {KEY: \"${STRIPE_KEY}\"}}}\n"
		bob   = "  - {name: Bob, handle: bob, sandbox: {env: {KEY: \"none\"}}}\n"
		sales = "  - {name: Sales, id: sales, mcp_env: {ledger: {KEY: \"${STRIPE_KEY}\"}}}\n"
		shop  = "  - {name: Shop, id: shop, mcp_env: {ledger: {KEY: \"none\"}}}\n"
	)
	bare := func(who string) string { return strings.Replace(who, "${STRIPE_KEY}", "none", 1) }
	given := func(who string) string { return strings.Replace(who, "none", "${STRIPE_KEY}", 1) }
	moved := "mcp_servers:\n" + other + strings.TrimPrefix(inServer, "mcp_servers:\n")
	for name, tc := range map[string]struct {
		before          bool // whether the module asked anybody before
		was, now        [2]string
		refused, warned []string
	}{
		"its module's update asks": {false, [2]string{stripeAlone, inServer}, [2]string{stripeAlone, inServer}, nil, []string{atServer}},
		"something else after it":  {true, [2]string{stripeAlone, inServer}, [2]string{stripeAlone, "mission: Sell more\n" + inServer}, nil, []string{atServer}},
		"another place in the list": {true, [2]string{stripeAlone, inServer}, [2]string{stripeAlone, moved}, nil,
			[]string{"mcp_servers[1].headers.Authorization"}},
		"it is taken out": {true, [2]string{stripeAlone, inServer}, [2]string{stripeAlone, ""}, nil, nil},
		"another place of the kind": {true, [2]string{stripeAlone, inServer}, [2]string{stripeAlone, inServer + second},
			[]string{atServer, "mcp_servers[1].headers.Authorization"}, []string{atServer, "mcp_servers[1].headers.Authorization"}},
		"a place of another kind": {true, [2]string{stripeAlone, inServer}, [2]string{stripeAlone, box},
			[]string{"roles[0].sandbox.env.KEY"}, []string{"roles[0].sandbox.env.KEY"}},
		"another agent gets it": {true, [2]string{stripeAlone, "roles:\n" + ada + bob}, [2]string{stripeAlone, "roles:\n" + bare(ada) + given(bob)},
			[]string{"roles[1].sandbox.env.KEY"}, []string{"roles[1].sandbox.env.KEY"}},
		"its agent is in another place": {true, [2]string{stripeAlone, "roles:\n" + ada + bob}, [2]string{stripeAlone, "roles:\n" + bob + ada}, nil,
			[]string{"roles[1].sandbox.env.KEY"}},
		"its agent is in a unit now": {true, [2]string{stripeAlone, "roles:\n" + bob + ada}, [2]string{stripeAlone,
			"roles:\n" + bob + "units:\n  - name: Sales\n    id: sales\n    roles:\n    " + ada}, nil,
			[]string{"units[0].roles[0].sandbox.env.KEY"}},
		"another unit gets it": {true, [2]string{stripeAlone, "units:\n" + sales + shop}, [2]string{stripeAlone, "units:\n" + bare(sales) + given(shop)},
			[]string{"units[1].mcp_env.ledger.KEY"}, []string{"units[1].mcp_env.ledger.KEY"}},
		"its module is connected": {true, [2]string{"", inServer}, [2]string{stripeAlone, inServer}, []string{atServer}, []string{atServer}},
		"the connection takes it": {true, [2]string{strings.ReplaceAll(stripeAlone, "STRIPE_KEY", "OLD_KEY"), inServer},
			[2]string{stripeAlone, inServer}, []string{atServer}, []string{atServer}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prior := holding(t, asking(tc.before, false), tc.was[0], tc.was[1])
			next := holding(t, asking(true, false), tc.now[0], tc.now[1])
			if got := credentialsRefused(next, prior); !slices.Equal(got, tc.refused) {
				t.Errorf("the write is refused at %q, want %q", got, tc.refused)
			}
			if err := next.ValidateChange(nil); err != nil {
				t.Errorf("the same document with none before it is refused: %v", err)
			}
			var warned []string
			for _, w := range next.AdmissionWarnings() {
				if strings.Contains(w.Message, "is a credential of") {
					warned = append(warned, w.Path)
				}
			}
			slices.Sort(warned)
			if !slices.Equal(warned, tc.warned) {
				t.Errorf("it is warned about at %q, want %q", warned, tc.warned)
			}
		})
	}
}
