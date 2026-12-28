package webhooks

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
)

// Secrets is the verification material one configuration epoch supplies.
//
// A SNAPSHOT, taken per request rather than captured once at startup. Config is
// hot-reloadable, and a rotated webhook secret that only took effect on restart
// would leave a node rejecting every genuine delivery until somebody noticed —
// the failure looks exactly like an attack.
//
// An empty field is "cannot verify", never "nothing to verify". Every route
// whose secret is empty answers 503, because a verifier with nothing to check
// against is not a verifier: it would accept anyone's POST as the provider's.
type Secrets struct {
	Jira       string
	Confluence string

	// ConfluenceToken is the Cloud route's credential:
	// a shared TOKEN rather than a signing key: Confluence Cloud
	// attaches no signature to a delivery, so the token written into the
	// registered URL is the strongest check available. Compared
	// constant-time against the query the delivery carries.
	ConfluenceToken string

	// ForgeAppID is the audience claim a Forge invocation token must
	// carry. It is not a shared secret — the signature is checked against
	// Atlassian's published keys — but it plays the same role here: with no
	// app id there is nothing to check the token against.
	ForgeAppID string

	// ForgeSites, ForgeLookups and ForgeHeld bind a Forge token to the
	// company's sites, by product ("jira", "confluence"): a cloud id from
	// config, a Cloud site url whose id is read from the site, or a hold
	// for a block with no address yet ([config.ForgeRelay]).
	ForgeSites   map[string]string
	ForgeLookups map[string]string
	ForgeHeld    []config.ForgeHold

	// Slack is PER SEAT, keyed by agent handle, because each agent has its
	// own Slack app. The handle comes from the URL path, which is why that
	// route is the only one whose secret depends on where it was addressed.
	Slack map[string]string
}

// Verifiable names the surfaces whose material can actually verify a
// delivery, sorted: "would a real delivery be accepted right now", asked
// without sending one. NOT "is a secret configured": a ${VAR} that did not
// resolve renders as present while the route answers 503.
//
// SLACK IS PER SEAT, verifiable when AT LEAST ONE seat's signing secret
// resolved; leaving it out would read as refusal, since the company row
// carries a secret_present for Slack.
func (s Secrets) Verifiable() []string {
	var out []string
	// Confluence has TWO routes with two credentials, and either one makes
	// the surface verifiable: the signed Data Center route, or the
	// token-bearing Cloud route. Counted once, because the question is
	// whether a delivery from this surface could be accepted.
	if s.Confluence != "" || s.ConfluenceToken != "" {
		out = append(out, "confluence")
	}
	if s.Jira != "" {
		out = append(out, "jira")
	}
	// Forge needs a site beside the app id: a token is refused unless it
	// names one of the company's Cloud sites.
	if s.ForgeAppID != "" && len(s.ForgeSites)+len(s.ForgeLookups) > 0 {
		out = append(out, "forge")
	}
	// One seat is enough. A company with ten Slack apps and one unresolved
	// ${VAR} is not a company whose Slack is unverifiable; it is one seat
	// whose deliveries are refused, and that is what the per-seat
	// identity findings are for.
	for _, secret := range s.Slack {
		if secret != "" {
			out = append(out, "slack")
			break
		}
	}
	slices.Sort(out)
	return out
}

// IngressHolds names, by surface, why a route refuses every delivery of a
// kind although its material resolved, from config alone: today the Forge
// relay, for a product whose block names no address yet. A url-named site
// whose cloud id cannot be read is a run-time hold, which the integrations
// answer takes from the Jira and Confluence passes' shared findings, not from
// any one node's lookup. Empty holds nothing.
func (s Secrets) IngressHolds() map[string]string {
	var reasons []string
	if s.ForgeAppID != "" {
		for _, hold := range s.ForgeHeld {
			reasons = append(reasons, hold.Reason)
		}
	}
	holds := map[string]string{}
	if len(reasons) > 0 {
		holds["forge"] = strings.Join(reasons, "; ")
	}
	return holds
}

// SecretsOf reads the verification material out of a company epoch.
//
// Secrets are RESOLVED from their ${VAR}: the literal is a config field the
// dashboard renders, so a forged delivery would verify against a string an
// attacker could read.
//
// A nil resolve leaves every route's secret empty: 503, never accepting.
func SecretsOf(c *config.Company, o *org.Organization, resolve func(string) string) Secrets {
	if resolve == nil {
		resolve = func(string) string { return "" }
	}
	var s Secrets
	if c != nil {
		in := c.Integrations
		// The Forge app id is the JWT AUDIENCE, not a credential — it is
		// in every manifest an operator installs — so it is config
		// rather than a secret, and resolved the same way anything else
		// that can be a ${VAR} is.
		s.ForgeAppID = resolve(in.ForgeAppID)
		relay := in.ForgeRelay(resolve)
		s.ForgeSites, s.ForgeLookups, s.ForgeHeld = relay.Sites, relay.Lookups, relay.Held
		if in.Jira != nil {
			s.Jira = resolve(in.Jira.WebhookSecret)
		}
		if in.Confluence != nil {
			s.Confluence = resolve(in.Confluence.WebhookSecret)
			s.ConfluenceToken = resolve(in.Confluence.WebhookToken)
		}
	}
	if o == nil {
		return s
	}
	for role := range o.AllRoles() {
		// A human seat can hold a Slack identity — that is how a person
		// is addressed — but nothing delivers Events API traffic to one,
		// and a signing secret on a seat the engine never wakes would
		// open a route that can only ever be a dead end.
		if !role.IsAgent() {
			continue
		}
		secret := resolve(role.Slack.SigningSecret)
		if secret == "" {
			continue
		}
		if s.Slack == nil {
			s.Slack = map[string]string{}
		}
		s.Slack[role.Handle()] = secret
	}
	return s
}
