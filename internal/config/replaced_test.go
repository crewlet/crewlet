package config_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
)

// A VENDOR'S OWN SERVER IS NOT RUN BESIDE A MODULE that says it stands in its place,
// under whatever name the module or its product is connected, and the refusal names the
// server to take out. A company that runs already is not stopped by it: an update of the
// module may name one more.
//
// Mutation: judge the definition by the module's name instead of the connection's, or hold
// a running company to it.
func TestAVendorsOwnServerIsRefusedBesideAModule(t *testing.T) {
	t.Parallel()
	product := &module.Definition{Name: "stripe_ads", Title: "Stripe Ads",
		Replaces: []module.Replaced{{Title: "Stripe's Ads MCP server", URL: "mcp.stripe.example.com/ads"}}}
	definition := stripeDefinition()
	definition.Replaces = []module.Replaced{{Title: "Stripe's own MCP server", Package: "stripe-mcp"}}
	definition.Products = []*module.Definition{product}
	const servers = `mcp_servers:
  - {name: ledger, transport: http, url: "https://ledger.example.com/mcp"}
  - {name: payments, command: npx, args: ["-y", "@stripe/stripe-mcp@1.2.0"]}
  - {name: campaigns, transport: http, url: "https://mcp.stripe.example.com/ads/v1"}
`
	for name, tc := range map[string]struct {
		integrations string
		unread       bool
		want         []string
	}{
		"installed alone": {},
		"connected": {integrations: "integrations: {stripe: {}}\n", want: []string{
			"mcp_servers[1]: conflicting settings: the server payments is Stripe's own MCP server, which reaches the same accounts as integrations.stripe,"}},
		"under another name": {integrations: "integrations: {payments_eu: {module: stripe}}\n", want: []string{
			"the same accounts as integrations.payments_eu,"}},
		"a product": {integrations: "integrations: {stripe: {}, ads_eu: {base: stripe, product: stripe_ads}}\n", want: []string{
			"mcp_servers[2]: conflicting settings: the server campaigns is Stripe's Ads MCP server, which reaches the same accounts as integrations.ads_eu,",
			"mcp_servers[1]: conflicting settings: the server payments is "}},
		"not read": {integrations: "integrations: {stripe: {}}\n", unread: true},
	} {
		c := withModules(t, stripe+tc.integrations+servers)
		if !tc.unread {
			if err := c.AttachModules(t.Context(), packages{stripeDigest: definition}); err != nil {
				t.Fatal(err)
			}
		}
		var said []string
		for _, p := range config.Problems(c.ValidateAdmission()) {
			if strings.HasPrefix(p.Path, "mcp_servers") {
				said = append(said, p.Message)
			}
		}
		if len(said) != len(tc.want) {
			t.Errorf("%s: refused %q, want %d", name, said, len(tc.want))
			continue
		}
		for i, want := range tc.want {
			if !strings.Contains(said[i], want) {
				t.Errorf("%s: refused with %q, want %q", name, said[i], want)
			}
		}
		if err := c.ValidateRunnable(); !tc.unread && err != nil {
			t.Errorf("%s: a company that runs is stopped: %v", name, err)
		}
	}
}
