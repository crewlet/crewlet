package outside

import (
	"regexp"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/config"
)

// The vendor pages integration setup steps link, each the one constant both
// a setup step and a place below are built from.
const (
	PlayConsoleURL      = "https://play.google.com/console"
	PlayUsersURL        = "https://play.google.com/console/developers/users-and-permissions"
	playAppListURL      = "https://play.google.com/console/developers/{developer_account}/app-list"
	playStoreListingURL = "https://play.google.com/store/apps/details?id={app}"

	GoogleCloudConsoleURL    = "https://console.cloud.google.com/"
	GoogleCloudNewProjectURL = GoogleCloudConsoleURL + "projectcreate"
	GoogleCloudShellURL      = GoogleCloudConsoleURL + "?cloudshell=true"
	GoogleCloudCredentialURL = GoogleCloudConsoleURL + "apis/credentials"
	GoogleCloudAudienceURL   = GoogleCloudConsoleURL + "auth/audience"

	ExpoDashboardURL    = "https://expo.dev/"
	ExpoAccessTokensURL = "https://expo.dev/accounts/{account_name}/settings/access-tokens"

	// DatadogAppHost is the default site's web app, which a setup step links
	// before the company has named its site.
	DatadogAppHost     = "app.datadoghq.com"
	DatadogAPIKeysURL  = "https://" + DatadogAppHost + datadogAPIKeysPath
	DatadogAppKeysURL  = "https://" + DatadogAppHost + datadogAppKeysPath
	DatadogWebhooksURL = "https://" + DatadogAppHost + datadogWebhooksPath
	datadogAPIKeysPath = "/organization-settings/api-keys"
	datadogAppKeysPath = "/organization-settings/application-keys"
	// datadogWebhooksPath is the Webhooks integration's tile.
	datadogWebhooksPath = "/integrations/webhooks"

	CloudflareDashboardURL = "https://dash.cloudflare.com/"
	CloudflareAPITokensURL = "https://dash.cloudflare.com/?to=/:account/api-tokens"

	DigitalOceanURL     = "https://cloud.digitalocean.com/"
	DigitalOceanTeamURL = DigitalOceanURL + "account/team"

	AppStoreConnectURL = "https://appstoreconnect.apple.com/"

	AWSConsoleURL = "https://console.aws.amazon.com/"
	AWSStacksURL  = AWSConsoleURL + "cloudformation/home"

	GitLabURL         = "https://gitlab.com/"
	GitLabGroupsURL   = GitLabURL + "dashboard/groups"
	GitLabTokensURL   = GitLabURL + "-/user_settings/personal_access_tokens"
	GitLabLegacyToken = GitLabTokensURL + "/legacy/new"

	AtlassianAdminURL     = "https://admin.atlassian.com"
	AtlassianAPIKeysURL   = AtlassianAdminURL + "/o/{org_id}/api-keys"
	AtlassianProfileURL   = "https://id.atlassian.com/manage-profile/profile-and-visibility"
	AtlassianAPITokensURL = "https://id.atlassian.com/manage-profile/security/api-tokens"

	SlackAppsURL = "https://api.slack.com/apps"

	MetaSystemUsersURL = "https://business.facebook.com/settings/system-users"
	MetaAppsURL        = "https://developers.facebook.com/apps"

	AppleAdsURL = "https://ads.apple.com"

	GoogleAnalyticsURL    = "https://analytics.google.com/analytics/web/"
	GoogleAdsAccessURL    = "https://ads.google.com/aw/accountaccess/users"
	SearchConsoleUsersURL = "https://search.google.com/search-console/users"
)

// grammars are the parameter grammars, each a vendor's own rule for the
// value, compiled at first use: Gitlet's push hook is this binary and pays
// every package's init (cmd/crewlet's TestTheHookPaysLittleForTheEnginesInit).
type grammars struct {
	digits, packageName, gcpProject, slug, expoProject, hex32, hostname, orgID, ghLogin, glGroup *regexp.Regexp
}

func compileGrammars() grammars {
	return grammars{
		digits:      regexp.MustCompile(`^[0-9]{1,20}$`),
		packageName: regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(?:\.[A-Za-z][A-Za-z0-9_]*)+$`),
		gcpProject:  regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`),
		slug:        regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`),
		expoProject: regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`),
		hex32:       regexp.MustCompile(`^[0-9a-f]{32}$`),
		hostname:    regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`),
		orgID:       regexp.MustCompile(`^[0-9A-Za-z-]{1,64}$`),
		ghLogin:     regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`),
		glGroup:     regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`),
	}
}

// datadogHosts are the web app of each Datadog site, in config.DatadogSites'
// order: a regional site is its own host, a bare domain's app is on `app.`.
func datadogHosts() []string {
	out := make([]string, 0, len(config.DatadogSites))
	for _, site := range config.DatadogSites {
		out = append(out, datadogHost(site))
	}
	return out
}

// datadogHost is site's web app host.
func datadogHost(site string) string {
	if strings.Count(site, ".") > 1 {
		return site
	}
	return "app." + site
}

// one is v alone, nil for an empty value.
func one(deref func(string) string, v string) []string {
	if deref != nil {
		v = deref(v)
	}
	if v = strings.TrimSpace(v); v == "" {
		return nil
	}
	return []string{v}
}

// each is every non-empty value of vs, each once.
func each(deref func(string) string, vs []string) []string {
	var out []string
	for _, v := range vs {
		for _, got := range one(deref, v) {
			if !containsFold(out, got) {
				out = append(out, got)
			}
		}
	}
	return out
}

func containsFold(vs []string, v string) bool {
	for _, have := range vs {
		if strings.EqualFold(have, v) {
			return true
		}
	}
	return false
}

// none is a vendor whose places take no value of the company's.
func none(*config.Company, func(string) string) Values { return Values{} }

// publicHost reports whether a GitHub or GitLab block names the public
// service, whose host the places open, rather than a self-hosted instance.
func publicHost(base, host string) bool {
	base = strings.TrimSuffix(strings.TrimSpace(base), "/")
	return base == "" || base == "https://"+host
}

// Vendors are every integration with places, in the integrations
// catalogue's order.
func Vendors() []Vendor { return vendors() }

// vendors are built at first use, as the grammars are.
var vendors = sync.OnceValue(func() []Vendor {
	g := compileGrammars()
	ddHosts := datadogHosts()
	return []Vendor{
		{
			Kind: "github", Hosts: []string{"github.com"},
			Params: map[string]Param{"org": {Pattern: g.ghLogin}},
			Places: []Place{
				{ID: "home", Label: []string{"GitHub"}, URL: "https://github.com/"},
				{ID: "org", Label: []string{"GitHub", "{org}"}, URL: "https://github.com/{org}"},
				{ID: "org_settings", Label: []string{"GitHub", "{org}", "Settings"},
					URL: "https://github.com/organizations/{org}/settings/profile"},
				{ID: "org_apps", Label: []string{"GitHub", "{org}", "GitHub Apps"},
					URL: "https://github.com/organizations/{org}/settings/installations"},
			},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.GitHub == nil {
					return Values{}
				}
				b := c.Integrations.GitHub
				if b.Provisioning == nil || !publicHost(b.URL, "github.com") {
					return Values{}
				}
				return Values{"org": one(deref, b.Provisioning.Org)}
			},
		},
		{
			Kind: "gitlab", Hosts: []string{"gitlab.com"},
			Params: map[string]Param{"group": {Pattern: g.glGroup}},
			Places: []Place{
				{ID: "home", Label: []string{"GitLab"}, URL: GitLabURL},
				{ID: "groups", Label: []string{"GitLab", "Groups"}, URL: GitLabGroupsURL},
				{ID: "group", Label: []string{"GitLab", "{group}"}, URL: "https://gitlab.com/{group}"},
				{ID: "access_tokens", Label: []string{"GitLab", "Personal access tokens"}, URL: GitLabTokensURL},
			},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.GitLab == nil {
					return Values{}
				}
				b := c.Integrations.GitLab
				if b.Provisioning == nil || !publicHost(b.URL, "gitlab.com") {
					return Values{}
				}
				return Values{"group": one(deref, b.Provisioning.Group)}
			},
		},
		{
			Kind: "datadog", Hosts: ddHosts,
			Params: map[string]Param{"site": {Hosts: ddHosts}},
			Places: []Place{
				{ID: "home", Label: []string{"Datadog"}, URL: "https://{site}/"},
				{ID: "monitors", Label: []string{"Datadog", "Monitors"}, URL: "https://{site}/monitors/manage"},
				{ID: "api_keys", Label: []string{"Datadog", "Organization Settings", "API Keys"},
					URL: "https://{site}" + datadogAPIKeysPath},
				{ID: "application_keys", Label: []string{"Datadog", "Organization Settings", "Application Keys"},
					URL: "https://{site}" + datadogAppKeysPath},
				{ID: "webhooks", Label: []string{"Datadog", "Integrations", "Webhooks"},
					URL: "https://{site}" + datadogWebhooksPath},
			},
			// ONLY THE HOME TAKES THE DEFAULT SITE: a company's places open at the
			// site it names, never a guessed one (datadog.DefaultSite).
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil {
					return Values{"site": {DatadogAppHost}}
				}
				if c.Integrations.Datadog == nil || c.Integrations.Datadog.Provisioning == nil {
					return Values{}
				}
				named := one(deref, c.Integrations.Datadog.Provisioning.Site)
				if len(named) == 0 {
					return Values{}
				}
				return Values{"site": {datadogHost(strings.ToLower(named[0]))}}
			},
		},
		{
			Kind: "cloudflare", Hosts: []string{"dash.cloudflare.com"},
			Params: map[string]Param{"account_id": {Pattern: g.hex32}, "zone": {Pattern: g.hostname}},
			Places: []Place{
				{ID: "home", Label: []string{"Cloudflare dashboard"}, URL: CloudflareDashboardURL},
				{ID: "account", Label: []string{"Cloudflare", "Account home"},
					URL: "https://dash.cloudflare.com/{account_id}"},
				{ID: "zone", Label: []string{"Cloudflare", "{zone}"}, Which: "zone",
					URL: "https://dash.cloudflare.com/{account_id}/{zone}"},
				{ID: "api_tokens", Label: []string{"Cloudflare", "Account API tokens"}, URL: CloudflareAPITokensURL},
			},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.Cloudflare == nil || c.Integrations.Cloudflare.Provisioning == nil {
					return Values{}
				}
				p := c.Integrations.Cloudflare.Provisioning
				return Values{"account_id": one(deref, p.AccountID), "zone": each(deref, p.Zones)}
			},
		},
		{
			Kind: "expo", Hosts: []string{"expo.dev"},
			Params: map[string]Param{"account_name": {Pattern: g.slug},
				"project": {Pattern: g.expoProject, Atlas: "expo.dev/{account_name}/"}},
			Places: []Place{
				{ID: "home", Label: []string{"Expo dashboard"}, URL: ExpoDashboardURL},
				{ID: "account", Label: []string{"Expo", "{account_name}"},
					URL: "https://expo.dev/accounts/{account_name}"},
				{ID: "projects", Label: []string{"Expo", "{account_name}", "Projects"},
					URL: "https://expo.dev/accounts/{account_name}/projects"},
				{ID: "builds", Label: []string{"Expo", "{project}", "Builds"}, Which: "project",
					URL: "https://expo.dev/accounts/{account_name}/projects/{project}/builds"},
				{ID: "access_tokens", Label: []string{"Expo", "{account_name}", "Access tokens"},
					URL: ExpoAccessTokensURL},
			},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.Expo == nil || c.Integrations.Expo.Provisioning == nil {
					return Values{}
				}
				return Values{"account_name": one(deref, c.Integrations.Expo.Provisioning.AccountName)}
			},
		},
		{
			Kind: "digitalocean", Hosts: []string{"cloud.digitalocean.com"}, Values: none,
			Places: []Place{
				{ID: "home", Label: []string{"DigitalOcean"}, URL: DigitalOceanURL},
				{ID: "projects", Label: []string{"DigitalOcean", "Projects"}, URL: DigitalOceanURL + "projects"},
				{ID: "team", Label: []string{"DigitalOcean", "Team"}, URL: DigitalOceanTeamURL},
				{ID: "api_tokens", Label: []string{"DigitalOcean", "API", "Tokens"},
					URL: DigitalOceanURL + "account/api/tokens"},
			},
		},
		{
			Kind: "aws", Hosts: []string{"console.aws.amazon.com"}, Values: none,
			Places: []Place{
				{ID: "home", Label: []string{"AWS Management Console"}, URL: AWSConsoleURL},
				{ID: "stacks", Label: []string{"AWS", "CloudFormation", "Stacks"}, URL: AWSStacksURL},
				{ID: "iam", Label: []string{"AWS", "IAM"}, URL: AWSConsoleURL + "iam/home"},
				{ID: "roles_anywhere", Label: []string{"AWS", "IAM Roles Anywhere"},
					URL: AWSConsoleURL + "rolesanywhere/home"},
			},
		},
		{
			Kind: "google_cloud", Hosts: []string{"console.cloud.google.com"},
			Params: map[string]Param{"project": {Pattern: g.gcpProject}},
			Places: []Place{
				{ID: "home", Label: []string{"Google Cloud console"}, URL: GoogleCloudConsoleURL},
				{ID: "project", Label: []string{"Google Cloud console", "{project}"},
					URL: GoogleCloudConsoleURL + "home/dashboard?project={project}"},
				{ID: "api_library", Label: []string{"Google Cloud console", "APIs & Services", "Library"},
					URL: GoogleCloudConsoleURL + "apis/library?project={project}"},
				{ID: "credentials", Label: []string{"Google Cloud console", "APIs & Services", "Credentials"},
					URL: GoogleCloudCredentialURL + "?project={project}"},
				{ID: "iam", Label: []string{"Google Cloud console", "IAM & Admin", "IAM"},
					URL: GoogleCloudConsoleURL + "iam-admin/iam?project={project}"},
			},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.GoogleCloud == nil || c.Integrations.GoogleCloud.Provisioning == nil {
					return Values{}
				}
				return Values{"project": one(deref, c.Integrations.GoogleCloud.Provisioning.IdentityProject)}
			},
		},
		{
			Kind: "meta_ads", Hosts: []string{"adsmanager.facebook.com", "business.facebook.com",
				"developers.facebook.com"}, Values: none,
			Places: []Place{
				{ID: "home", Label: []string{"Meta Ads Manager"}, URL: "https://adsmanager.facebook.com/adsmanager/"},
				{ID: "system_users", Label: []string{"Meta Business Suite", "Business settings", "System users"},
					URL: MetaSystemUsersURL},
				{ID: "apps", Label: []string{"Meta for Developers", "My Apps"}, URL: MetaAppsURL},
			},
		},
		{
			Kind: "app_store_connect", Hosts: []string{"appstoreconnect.apple.com"}, Values: none,
			Places: []Place{
				{ID: "home", Label: []string{"App Store Connect"}, URL: AppStoreConnectURL},
				{ID: "apps", Label: []string{"App Store Connect", "Apps"}, URL: AppStoreConnectURL + "apps"},
				{ID: "users", Label: []string{"App Store Connect", "Users and Access"},
					URL: AppStoreConnectURL + "access/users"},
				{ID: "api_keys", Label: []string{"App Store Connect", "Users and Access", "Integrations"},
					URL: AppStoreConnectURL + "access/integrations/api"},
			},
		},
		{
			Kind: "apple_ads", Hosts: []string{"ads.apple.com"}, Values: none,
			Places: []Place{{ID: "home", Label: []string{"Apple Ads"}, URL: AppleAdsURL}},
		},
		{
			Kind: "google_analytics", Hosts: []string{"analytics.google.com"}, Values: none,
			Places: []Place{{ID: "home", Label: []string{"Google Analytics"}, URL: GoogleAnalyticsURL}},
		},
		{
			Kind: "google_ads", Hosts: []string{"ads.google.com"}, Values: none,
			Places: []Place{
				{ID: "home", Label: []string{"Google Ads"}, URL: "https://ads.google.com/aw/overview"},
				{ID: "users", Label: []string{"Google Ads", "Access and security"}, URL: GoogleAdsAccessURL},
			},
		},
		{
			Kind: "search_console", Hosts: []string{"search.google.com"}, Values: none,
			Places: []Place{
				{ID: "home", Label: []string{"Search Console"}, URL: "https://search.google.com/search-console"},
				{ID: "users", Label: []string{"Search Console", "Users and permissions"}, URL: SearchConsoleUsersURL},
			},
		},
		{
			Kind: "google_play", Hosts: []string{"play.google.com"},
			Params: map[string]Param{"developer_account": {Pattern: g.digits}, "app": {Pattern: g.packageName}},
			Places: []Place{
				{ID: "home", Label: []string{"Play Console"}, URL: PlayConsoleURL},
				{ID: "app_list", Label: []string{"Play Console", "All apps"}, Which: "developer_account",
					URL: playAppListURL},
				{ID: "users", Label: []string{"Play Console", "Users and permissions"}, URL: PlayUsersURL},
				{ID: "store_listing", Label: []string{"Google Play", "{app}"}, Which: "app",
					URL: playStoreListingURL},
			},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.GooglePlay == nil {
					return Values{}
				}
				b := c.Integrations.GooglePlay
				return Values{"developer_account": each(deref, b.DeveloperAccounts), "app": each(deref, b.Apps)}
			},
		},
		{
			Kind: "slack", Hosts: []string{"api.slack.com"}, Values: none,
			Places: []Place{{ID: "home", Label: []string{"Slack API", "Your Apps"}, URL: SlackAppsURL}},
		},
		{
			Kind: "atlassian", Hosts: []string{"admin.atlassian.com", "id.atlassian.com"},
			Params: map[string]Param{"org_id": {Pattern: g.orgID}},
			Places: []Place{
				{ID: "home", Label: []string{"Atlassian Administration"}, URL: AtlassianAdminURL},
				{ID: "api_keys", Label: []string{"Atlassian Administration", "API keys"}, URL: AtlassianAPIKeysURL},
				{ID: "users", Label: []string{"Atlassian Administration", "Users"},
					URL: AtlassianAdminURL + "/o/{org_id}/users"},
				{ID: "api_tokens", Label: []string{"Atlassian account", "Security", "API tokens"},
					URL: AtlassianAPITokensURL},
			},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.Atlassian == nil {
					return Values{}
				}
				return Values{"org_id": one(deref, c.Integrations.Atlassian.OrgID)}
			},
		},
	}
})
