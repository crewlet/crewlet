package atlassian

import (
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// What an operator supplies before this engine can give each agent its own
// Atlassian account.
//
// TWO FIELDS, and they are the two the control plane's own console asks for.
// Everything else is discovered: the site, its cloud id and its address all
// come from the organization's own product listing, so a person who has
// already told Atlassian what their sites are is not asked to type them
// again into this.

// Requirements says what this company still needs to provision Atlassian.
func Requirements(in *config.Atlassian, resolve func(string) (string, bool)) []setup.Requirement {
	var orgID, key string
	if in != nil {
		orgID, key = in.OrgID, in.APIKey
	}

	// THE DEPLOYMENT FIRST, because it decides which of the questions below
	// are worth asking. See [config.Atlassian.Deployment].
	reqs := []setup.Requirement{
		{
			Field:      "deployment",
			Connect:    true,
			Label:      "Atlassian deployment",
			Kind:       setup.KindChoice,
			ConfigPath: "integrations.atlassian.deployment",
			Required:   true,
			Default:    config.AtlassianCloud,
			Choices: []setup.Choice{
				{
					Value: config.AtlassianCloud,
					Label: "Atlassian Cloud",
					Hint:  "Crewlet reads your sites and creates each agent's account.",
				},
				{
					Value: config.AtlassianDataCenter,
					Label: "Atlassian Data Center",
					Hint:  "Self-hosted. Give each product's address and its own token.",
				},
			},
			Hint: vendortext.Plain("Cloud is read from your organization. Data Center is addressed directly."),
		},
		{
			Field: "org_id",
			// SHARED, so Jira's and Confluence's own fields can cite it.
			// The organization is one answer for the whole of Atlassian,
			// and the site addresses under it are read from a page whose
			// address contains it.
			Shared:     true,
			Connect:    true,
			Label:      "Atlassian organization ID",
			Kind:       setup.KindID,
			ConfigPath: "integrations.atlassian.org_id",
			Required:   true,
			Hint: vendortext.Of(vendortext.W("In your "), vendortext.W("admin console").At(adminConsoleURL),
				vendortext.W(" address, after /o/.")),
			Blocks: integration.FindingCredentialMissing,
		},
		{
			Field:      "api_key",
			Connect:    true,
			Label:      "Atlassian organization API Key",
			Kind:       setup.KindSecret,
			ConfigPath: "integrations.atlassian.api_key",
			SecretName: "ATLASSIAN_ORG_API_KEY",
			Required:   true,
			Checkable:  true,
			// UNSCOPED, and the form says so because getting it wrong is
			// invisible: a scoped key authenticates for everything here
			// except the one call that creates an account, which answers
			// 403 whatever scopes it holds.
			// The link is FILLED FROM THE ORGANIZATION ID, and not a link
			// until there is one: the keys live at a per-organization address.
			Hint: vendortext.Of(vendortext.W("From your "), vendortext.W("API keys page").At(apiKeysURL),
				vendortext.W(", created without scopes.")),
			Blocks: integration.FindingCredentialMissing,
		},
	}

	// HELD, NOT PLAIN, for every field the engine reads through the
	// resolver. Plain claims present AND resolved on the strength of
	// something being written down, which is true of a literal and false of
	// a `${VAR}` naming an entry that is not there: the form went green
	// over a field every call then failed on, which is the exact silent
	// outage this pair of facts exists to separate.
	reqs[0].Present, reqs[0].Resolved, reqs[0].Stored = setup.Plain(in.DeploymentOrDefault())
	reqs[1].Present, reqs[1].Resolved, reqs[1].Stored = setup.Held(orgID, resolve)
	reqs[2].Present, reqs[2].Resolved, reqs[2].Stored = setup.Held(key, resolve)

	// THE ORGANIZATION IS A CLOUD CONCEPT, and asking a Data Center operator
	// for one is asking for a credential nothing can spend: admin.atlassian.com
	// has no Data Center equivalent, so there is no organization, no cloud id
	// and no service account to create.
	if !in.IsCloud() {
		return reqs[:1]
	}
	return reqs
}

// The organization's admin console, and its API keys page, whose `{org_id}`
// the form fills from the organization ID field.
const (
	adminConsoleURL = outside.AtlassianAdminURL
	apiKeysURL      = outside.AtlassianAPIKeysURL
)

// Guide is the connect form's words for the declared deployment, Cloud (through
// the organization) or Data Center (site by site). It speaks for Jira and
// Confluence too, which are surfaces of the same form.
func Guide(in *config.Atlassian) setup.Guide {
	if !in.IsCloud() {
		return setup.Guide{
			Summary: "Crewlet reaches your Jira and Confluence Data Center sites with a personal access " +
				"token and registers their webhooks.",
			Prepare: []setup.Step{
				{ID: "enter-each-sites-address-as", Text: vendortext.Plain("Enter each site's address, as people open it in a browser."), Yields: "url",
					Asks: []string{"url"}},
				{ID: "create-a-personal-access-token", Text: vendortext.Plain("Create a personal access token for the account Crewlet reaches the sites as."),
					Yields: "token"},
				{ID: "paste-it-here-and-test", Text: vendortext.Plain("Paste it here and test it.")},
			},
		}
	}
	return setup.Guide{
		Summary: "Crewlet gives each agent its own Atlassian account and registers webhooks on your Jira " +
			"and Confluence sites.",
		Prepare: []setup.Step{
			{ID: "copy-your-organization-id-from", Text: vendortext.Of(vendortext.W("Copy your organization ID from the "),
				vendortext.W("admin console").At(adminConsoleURL), vendortext.W(" address, after /o/.")), Yields: "org_id"},
			{ID: "create-an-organization-api-key", Text: vendortext.Of(vendortext.W("Create an organization API key without scopes on your "),
				vendortext.W("API keys page").At(apiKeysURL), vendortext.W(".")), Yields: "api_key"},
			{ID: "create-a-user-api-token", Text: vendortext.Plain("Create a user API token for the account the sites are reached as."), Yields: "token"},
			{ID: "paste-them-here-and-test", Text: vendortext.Plain("Paste them here and test them.")},
		},
		// A SCOPED KEY FAILS SILENTLY: it authenticates everywhere except the
		// one call that creates an agent's account.
		Caution: &setup.Caution{
			Title: "Create the organization key without scopes",
			Body:  "A scoped key cannot create accounts, so the agents could not be given their own.",
		},
	}
}
