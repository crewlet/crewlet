package outside

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/config"
)

// The vendor pages integration setup steps link, each the one constant both
// a setup step and a shortcut below are built from.
const (
	PlayConsoleURL = "https://play.google.com/console"
	PlayUsersURL   = "https://play.google.com/console/developers/users-and-permissions"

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
	DatadogAPIKeysURL  = "https://" + DatadogAppHost + "/" + datadogAPIKeysPath
	DatadogAppKeysURL  = "https://" + DatadogAppHost + "/" + datadogAppKeysPath
	DatadogWebhooksURL = "https://" + DatadogAppHost + "/" + datadogWebhooksPath
	datadogAPIKeysPath = "organization-settings/api-keys"
	datadogAppKeysPath = "organization-settings/application-keys"
	// datadogWebhooksPath is the Webhooks integration's tile.
	datadogWebhooksPath = "integrations/webhooks"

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

	ScalewayConsoleURL      = "https://console.scaleway.com/"
	ScalewayApplicationsURL = ScalewayConsoleURL + "iam/applications"
	ScalewayPoliciesURL     = ScalewayConsoleURL + "iam/policies"
	ScalewayAPIKeysURL      = ScalewayConsoleURL + "iam/api-keys"
	ScalewayProjectsURL     = ScalewayConsoleURL + "organization/projects"
	ScalewayOrganizationURL = ScalewayConsoleURL + "organization/settings"
	ScalewaySecurityURL     = ScalewayConsoleURL + "settings/organization/security"
	ScalewayQuotasURL       = ScalewayConsoleURL + "organization/quotas"
)

// grammars are the parameter grammars, each a vendor's own rule for the
// value, compiled at first use: Gitlet's push hook is this binary and pays
// every package's init (cmd/crewlet's TestTheHookPaysLittleForTheEnginesInit).
type grammars struct {
	digits, packageName, gcpProject, slug, expoProject, hex32, hostname, orgID, ghLogin, glGroup,
	repo, glProject, consolePath, awsRegion, scSite *regexp.Regexp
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
		// repo is owner/name, each held to GitHub's grammar; a name never
		// starts with a dot, so neither `.` nor `..` can be one.
		repo:        regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_-][A-Za-z0-9._-]{0,99}$`),
		glProject:   regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}/[A-Za-z0-9_-][A-Za-z0-9_.-]{0,254}$`),
		consolePath: regexp.MustCompile(`^[0-9]{1,25}/app/[0-9]{1,25}$`),
		awsRegion:   regexp.MustCompile(`^[a-z]{2}(?:-gov|-iso[a-z]?)?-[a-z]+-[0-9]$`),
		scSite:      regexp.MustCompile(`^(?:sc-domain:[a-z0-9.-]{1,253}|https?://[a-z0-9.-]{1,253}(?::[0-9]{1,5})?/[^?#\s]*)$`),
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

// none is a vendor whose roots take no value of the company's.
func none(*config.Company, func(string) string) Values { return Values{} }

// hostOf is a configured base URL's host, lower-cased, or def where base is
// empty or the public service's.
func hostOf(deref func(string) string, base, def string) string {
	if deref != nil {
		base = deref(base)
	}
	base = strings.TrimSuffix(strings.TrimSpace(base), "/")
	if base == "" {
		return def
	}
	rest, ok := strings.CutPrefix(base, "https://")
	if !ok {
		return ""
	}
	host, _, _ := strings.Cut(rest, "/")
	return strings.ToLower(host)
}

// Vendors are every integration with pages, in the integrations
// catalogue's order.
func Vendors() []Vendor { return vendors() }

// vendors are built at first use, as the grammars are.
var vendors = sync.OnceValue(func() []Vendor {
	g := compileGrammars()
	ddHosts := datadogHosts()
	host := Param{Pattern: g.hostname, Host: true}
	return []Vendor{
		{
			Kind: "github", Hosts: []string{"github.com"},
			Params: map[string]Param{"host": host, "org": {Pattern: g.ghLogin},
				"repo":         {Pattern: g.repo, Atlas: "{host}/{org}/", AtlasKind: "repository", AtlasOwner: true},
				"app":          {Pattern: g.slug},
				"installation": {Pattern: g.digits}},
			Roots: []Root{
				{ID: "home", Label: []string{"GitHub"}, URL: "https://{host}/"},
				{ID: "org", Label: []string{"GitHub", "{org}"}, URL: "https://{host}/{org}", Tail: true},
				{ID: "org_settings", Label: []string{"GitHub", "{org}", "Settings"},
					URL: "https://{host}/organizations/{org}/settings", Tail: true},
				{ID: "orgs", Label: []string{"GitHub", "{org}"}, URL: "https://{host}/orgs/{org}", Tail: true},
				{ID: "repo", Label: []string{"GitHub", "{repo}"}, URL: "https://{host}/{repo}", Which: "repo",
					Tail: true},
				{ID: "app", Label: []string{"GitHub", "{org}", "GitHub Apps", "{app}"}, Which: "app", Tail: true,
					URL: "https://{host}/organizations/{org}/settings/apps/{app}"},
				{ID: "installation", Label: []string{"GitHub", "{org}", "Installed GitHub App"}, Which: "installation",
					Tail: true, URL: "https://{host}/organizations/{org}/settings/installations/{installation}"},
				{ID: "account", Label: []string{"GitHub", "Your settings"}, URL: "https://{host}/settings", Tail: true},
			},
			Places: []Place{
				{ID: "org", Root: "org", Label: []string{"GitHub", "{org}"}},
				{ID: "org_settings", Root: "org_settings", Tail: "profile", Label: []string{"GitHub", "{org}", "Settings"}},
				{ID: "org_apps", Root: "org_settings", Tail: "installations",
					Label: []string{"GitHub", "{org}", "GitHub Apps"}},
				{ID: "repo_settings", Root: "repo", Tail: "settings", Label: []string{"GitHub", "{repo}", "Settings"}},
				{ID: "repo_variables", Root: "repo", Tail: "settings/variables/actions",
					Label: []string{"GitHub", "{repo}", "Settings", "Secrets and variables", "Actions", "Variables"}},
				{ID: "repo_new_variable", Root: "repo", Tail: "settings/variables/actions/new",
					Label: []string{"GitHub", "{repo}", "Settings", "Secrets and variables", "Actions", "New variable"}},
				{ID: "repo_secrets", Root: "repo", Tail: "settings/secrets/actions",
					Label: []string{"GitHub", "{repo}", "Settings", "Secrets and variables", "Actions", "Secrets"}},
				{ID: "repo_environments", Root: "repo", Tail: "settings/environments",
					Label: []string{"GitHub", "{repo}", "Settings", "Environments"}},
				{ID: "repo_pages", Root: "repo", Tail: "settings/pages",
					Label: []string{"GitHub", "{repo}", "Settings", "Pages"}},
				{ID: "repo_branches", Root: "repo", Tail: "settings/branches",
					Label: []string{"GitHub", "{repo}", "Settings", "Branches"}},
				{ID: "repo_actions", Root: "repo", Tail: "actions", Label: []string{"GitHub", "{repo}", "Actions"}},
				{ID: "app_settings", Root: "app", Label: []string{"GitHub", "{org}", "GitHub Apps", "{app}"}},
				{ID: "app_permissions", Root: "app", Tail: "permissions",
					Label: []string{"GitHub", "{org}", "GitHub Apps", "{app}", "Permissions and events"}},
				{ID: "app_advanced", Root: "app", Tail: "advanced",
					Label: []string{"GitHub", "{org}", "GitHub Apps", "{app}", "Advanced"}},
				{ID: "installation", Root: "installation",
					Label: []string{"GitHub", "{org}", "Installed GitHub App"}},
				{ID: "tokens", Root: "account", Tail: "tokens",
					Label: []string{"GitHub", "Settings", "Personal access tokens (classic)"}},
			},
			Deny: []string{"login", "logout", "session", "sessions", "signup", "join", "oauth", "authorize",
				"apps/*/installations", "settings/apps/new", "raw", "archive", "zipball", "tarball",
				"releases/download", "suites/*/logs", "attachments"},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.GitHub == nil {
					return Values{"host": {"github.com"}}
				}
				b := c.Integrations.GitHub
				out := Values{"host": one(nil, hostOf(deref, b.URL, "github.com"))}
				if b.Provisioning != nil {
					out["org"] = one(deref, b.Provisioning.Org)
					out["repo"] = each(deref, b.Provisioning.Repos)
				}
				for r := range c.EachRole() {
					s := r.Integrations.GitHub
					if s == nil {
						continue
					}
					out["repo"] = append(out["repo"], each(deref, s.Repos)...)
					if s.AppSlug != "" {
						out["app"] = append(out["app"], s.AppSlug)
					}
					if s.InstallationID != 0 {
						out["installation"] = append(out["installation"], strconv.FormatInt(s.InstallationID, 10))
					}
				}
				out["repo"] = each(nil, out["repo"])
				return out
			},
		},
		{
			Kind: "gitlab", Hosts: []string{"gitlab.com"},
			Params: map[string]Param{"host": host, "group": {Pattern: g.glGroup},
				"project": {Pattern: g.glProject, Atlas: "{host}/{group}/", AtlasKind: "repository", AtlasOwner: true}},
			Roots: []Root{
				{ID: "home", Label: []string{"GitLab"}, URL: "https://{host}/"},
				{ID: "group", Label: []string{"GitLab", "{group}"}, URL: "https://{host}/groups/{group}", Tail: true},
				{ID: "project", Label: []string{"GitLab", "{project}"}, URL: "https://{host}/{project}",
					Which: "project", Tail: true},
				{ID: "account", Label: []string{"GitLab", "User settings"}, URL: "https://{host}/-/user_settings",
					Tail: true},
			},
			Places: []Place{
				{ID: "groups", Root: "home", Tail: "dashboard/groups", Label: []string{"GitLab", "Groups"}},
				{ID: "identity_verification", Root: "home", Tail: "-/identity_verification",
					Label: []string{"GitLab", "Identity verification"}},
				{ID: "group", Root: "group", Label: []string{"GitLab", "{group}"}},
				{ID: "group_members", Root: "group", Tail: "-/group_members",
					Label: []string{"GitLab", "{group}", "Members"}},
				{ID: "access_tokens", Root: "account", Tail: "personal_access_tokens",
					Label: []string{"GitLab", "Personal access tokens"}},
				{ID: "legacy_token", Root: "account", Tail: "personal_access_tokens/legacy/new",
					Label: []string{"GitLab", "Personal access tokens", "Add new token"}},
			},
			Deny: []string{"users/sign_in", "users/sign_up", "users/sign_out", "oauth", "-/raw", "-/archive",
				"-/jobs/*/artifacts", "uploads"},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.GitLab == nil {
					return Values{"host": {"gitlab.com"}}
				}
				b := c.Integrations.GitLab
				out := Values{"host": one(nil, hostOf(deref, b.URL, "gitlab.com"))}
				if b.Provisioning != nil {
					out["group"] = one(deref, b.Provisioning.Group)
				}
				return out
			},
		},
		{
			Kind: "datadog", Hosts: ddHosts,
			Params: map[string]Param{"site": {Hosts: ddHosts}},
			Roots: []Root{
				{ID: "home", Label: []string{"Datadog"}, URL: "https://{site}/"},
				{ID: "site", Label: []string{"Datadog"}, URL: "https://{site}/", Tail: true},
			},
			Places: []Place{
				{ID: "monitors", Root: "site", Tail: "monitors/manage", Label: []string{"Datadog", "Monitors"}},
				{ID: "new_monitor", Root: "site", Tail: "monitors/create",
					Label: []string{"Datadog", "Monitors", "New Monitor"}},
				{ID: "api_keys", Root: "site", Tail: datadogAPIKeysPath,
					Label: []string{"Datadog", "Organization Settings", "API Keys"}},
				{ID: "application_keys", Root: "site", Tail: datadogAppKeysPath,
					Label: []string{"Datadog", "Organization Settings", "Application Keys"}},
				{ID: "users", Root: "site", Tail: "organization-settings/users",
					Label: []string{"Datadog", "Organization Settings", "Users"}},
				{ID: "roles", Root: "site", Tail: "organization-settings/roles",
					Label: []string{"Datadog", "Organization Settings", "Roles"}},
				{ID: "webhooks", Root: "site", Tail: datadogWebhooksPath,
					Label: []string{"Datadog", "Integrations", "Webhooks"}},
			},
			Deny: []string{"account/login", "oauth2", "logout"},
			// ONLY THE HOME TAKES THE DEFAULT SITE: a company's pages open at the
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
			Roots: []Root{
				{ID: "home", Label: []string{"Cloudflare dashboard"}, URL: CloudflareDashboardURL},
				{ID: "account", Label: []string{"Cloudflare", "Account home"},
					URL: "https://dash.cloudflare.com/{account_id}", Tail: true},
				{ID: "zone", Label: []string{"Cloudflare", "{zone}"}, Which: "zone", Tail: true,
					URL: "https://dash.cloudflare.com/{account_id}/{zone}"},
				{ID: "profile", Label: []string{"Cloudflare", "My Profile"}, URL: "https://dash.cloudflare.com/profile",
					Tail: true},
			},
			Places: []Place{
				{ID: "account", Root: "account", Label: []string{"Cloudflare", "Account home"}},
				{ID: "zone", Root: "zone", Label: []string{"Cloudflare", "{zone}"}},
				{ID: "dns_records", Root: "zone", Tail: "dns/records", Label: []string{"Cloudflare", "{zone}", "DNS", "Records"}},
				{ID: "api_tokens", Root: "home", Tail: "?to=/:account/api-tokens",
					Label: []string{"Cloudflare", "Account API tokens"}},
				{ID: "user_api_tokens", Root: "profile", Tail: "api-tokens",
					Label: []string{"Cloudflare", "My Profile", "API Tokens"}},
			},
			Deny: []string{"sign-up", "login", "oauth"},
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
				"project": {Pattern: g.expoProject, Atlas: "expo.dev/{account_name}/", AtlasKind: "pipeline"}},
			Roots: []Root{
				{ID: "home", Label: []string{"Expo dashboard"}, URL: ExpoDashboardURL},
				{ID: "account", Label: []string{"Expo", "{account_name}"},
					URL: "https://expo.dev/accounts/{account_name}", Tail: true},
				{ID: "project", Label: []string{"Expo", "{project}"}, Which: "project", Tail: true,
					URL: "https://expo.dev/accounts/{account_name}/projects/{project}"},
			},
			Places: []Place{
				{ID: "account", Root: "account", Label: []string{"Expo", "{account_name}"}},
				{ID: "projects", Root: "account", Tail: "projects", Label: []string{"Expo", "{account_name}", "Projects"}},
				{ID: "builds", Root: "project", Tail: "builds", Label: []string{"Expo", "{project}", "Builds"}},
				{ID: "channels", Root: "project", Tail: "channels", Label: []string{"Expo", "{project}", "Channels"}},
				{ID: "access_tokens", Root: "account", Tail: "settings/access-tokens",
					Label: []string{"Expo", "{account_name}", "Access tokens"}},
				{ID: "settings", Root: "home", Tail: "settings", Label: []string{"Expo", "Account settings"}},
			},
			Deny: []string{"login", "signup", "oauth"},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.Expo == nil || c.Integrations.Expo.Provisioning == nil {
					return Values{}
				}
				return Values{"account_name": one(deref, c.Integrations.Expo.Provisioning.AccountName)}
			},
		},
		{
			Kind: "digitalocean", Hosts: []string{"cloud.digitalocean.com"}, Values: none,
			Roots: []Root{
				{ID: "home", Label: []string{"DigitalOcean"}, URL: DigitalOceanURL},
				{ID: "console", Label: []string{"DigitalOcean"}, URL: DigitalOceanURL, Tail: true},
			},
			Places: []Place{
				{ID: "projects", Root: "console", Tail: "projects", Label: []string{"DigitalOcean", "Projects"}},
				{ID: "team", Root: "console", Tail: "account/team", Label: []string{"DigitalOcean", "Team"}},
				{ID: "api_tokens", Root: "console", Tail: "account/api/tokens",
					Label: []string{"DigitalOcean", "API", "Tokens"}},
				{ID: "new_api_token", Root: "console", Tail: "account/api/tokens/new",
					Label: []string{"DigitalOcean", "API", "Tokens", "Generate New Token"}},
				{ID: "security", Root: "console", Tail: "account/security",
					Label: []string{"DigitalOcean", "Account", "Security"}},
			},
			Deny: []string{"login", "logout", "registrations", "sso", "oauth"},
		},
		{
			Kind: "scaleway", Hosts: []string{"console.scaleway.com"}, Values: none,
			Roots: []Root{
				{ID: "home", Label: []string{"Scaleway console"}, URL: ScalewayConsoleURL},
				{ID: "console", Label: []string{"Scaleway console"}, URL: ScalewayConsoleURL, Tail: true},
			},
			Places: []Place{
				{ID: "organization", Root: "console", Tail: "organization/settings",
					Label: []string{"Scaleway", "Organization", "Settings"}},
				{ID: "applications", Root: "console", Tail: "iam/applications",
					Label: []string{"Scaleway", "IAM", "Applications"}},
				{ID: "policies", Root: "console", Tail: "iam/policies", Label: []string{"Scaleway", "IAM", "Policies"}},
				{ID: "api_keys", Root: "console", Tail: "iam/api-keys", Label: []string{"Scaleway", "IAM", "API keys"}},
				{ID: "projects", Root: "console", Tail: "organization/projects",
					Label: []string{"Scaleway", "Organization", "Projects"}},
				{ID: "security", Root: "console", Tail: "settings/organization/security",
					Label: []string{"Scaleway", "Organization", "Security"}},
				{ID: "quotas", Root: "console", Tail: "organization/quotas",
					Label: []string{"Scaleway", "Organization", "Quotas"}},
			},
			Deny: []string{"login", "register", "logout", "oauth"},
		},
		{
			Kind: "aws", Hosts: []string{"console.aws.amazon.com"},
			Params: map[string]Param{"region": {Pattern: g.awsRegion, Host: true, HostSuffix: ".console.aws.amazon.com"}},
			Roots: []Root{
				{ID: "home", Label: []string{"AWS Management Console"}, URL: AWSConsoleURL},
				{ID: "console", Label: []string{"AWS"}, URL: AWSConsoleURL, Tail: true},
				{ID: "regional", Label: []string{"AWS", "{region}"}, URL: "https://{region}.console.aws.amazon.com/",
					Tail: true},
			},
			Places: []Place{
				{ID: "stacks", Root: "console", Tail: "cloudformation/home", Label: []string{"AWS", "CloudFormation", "Stacks"}},
				{ID: "iam", Root: "console", Tail: "iam/home", Label: []string{"AWS", "IAM"}},
				{ID: "roles_anywhere", Root: "console", Tail: "rolesanywhere/home",
					Label: []string{"AWS", "IAM Roles Anywhere"}},
				{ID: "cloudshell", Root: "regional", Tail: "cloudshell/home", Label: []string{"AWS", "{region}", "CloudShell"}},
			},
			Deny: []string{"oauth", "signin", "logout"},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.AWS == nil || c.Integrations.AWS.Provisioning == nil {
					return Values{}
				}
				return Values{"region": one(deref, c.Integrations.AWS.Provisioning.HomeRegion)}
			},
		},
		{
			Kind: "google_cloud", Hosts: []string{"console.cloud.google.com"},
			Params: map[string]Param{"project": {Pattern: g.gcpProject}},
			Roots: []Root{
				{ID: "home", Label: []string{"Google Cloud console"}, URL: GoogleCloudConsoleURL},
				{ID: "console", Label: []string{"Google Cloud console", "{project}"}, Which: "project", Tail: true,
					URL: GoogleCloudConsoleURL + "?project={project}"},
			},
			Places: []Place{
				{ID: "new_project", Root: "home", Tail: "projectcreate", Label: []string{"Google Cloud console", "New project"}},
				{ID: "cloud_shell", Root: "home", Tail: "?cloudshell=true",
					Label: []string{"Google Cloud console", "Cloud Shell"}},
				{ID: "project", Root: "console", Tail: "home/dashboard", Label: []string{"Google Cloud console", "{project}"}},
				{ID: "api_library", Root: "console", Tail: "apis/library",
					Label: []string{"Google Cloud console", "{project}", "APIs & Services", "Library"}},
				{ID: "credentials", Root: "console", Tail: "apis/credentials",
					Label: []string{"Google Cloud console", "{project}", "APIs & Services", "Credentials"}},
				{ID: "audience", Root: "console", Tail: "auth/audience",
					Label: []string{"Google Cloud console", "{project}", "Google Auth Platform", "Audience"}},
				{ID: "iam", Root: "console", Tail: "iam-admin/iam",
					Label: []string{"Google Cloud console", "{project}", "IAM & Admin", "IAM"}},
				{ID: "service_accounts", Root: "console", Tail: "iam-admin/serviceaccounts",
					Label: []string{"Google Cloud console", "{project}", "IAM & Admin", "Service accounts"}},
				{ID: "workload_identity_pools", Root: "console", Tail: "iam-admin/workload-identity-pools",
					Label: []string{"Google Cloud console", "{project}", "IAM & Admin", "Workload Identity Federation"}},
				{ID: "quotas", Root: "console", Tail: "iam-admin/quotas",
					Label: []string{"Google Cloud console", "{project}", "IAM & Admin", "Quotas"}},
			},
			Deny: []string{"apis/credentials/oauthclient", "iam-admin/serviceaccounts/*/keys"},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.GoogleCloud == nil {
					return Values{}
				}
				b := c.Integrations.GoogleCloud
				var projects []string
				if b.Provisioning != nil {
					projects = append(projects, b.Provisioning.IdentityProject)
				}
				if b.SignInClient != nil {
					projects = append(projects, b.SignInClient.Project)
				}
				for r := range c.EachRole() {
					if s := r.Integrations.GoogleCloud; s != nil {
						projects = append(projects, s.Projects...)
					}
				}
				return Values{"project": each(deref, projects)}
			},
		},
		{
			Kind: "meta_ads", Hosts: []string{"adsmanager.facebook.com", "business.facebook.com",
				"developers.facebook.com"},
			Params: map[string]Param{"app_id": {Pattern: g.digits}},
			Roots: []Root{
				{ID: "home", Label: []string{"Meta Ads Manager"}, URL: "https://adsmanager.facebook.com/adsmanager/"},
				{ID: "app", Label: []string{"Meta for Developers", "App {app_id}"}, Tail: true,
					URL: "https://developers.facebook.com/apps/{app_id}"},
				{ID: "business_settings", Label: []string{"Meta Business Suite", "Business settings"},
					URL: "https://business.facebook.com/settings"},
				{ID: "developers", Label: []string{"Meta for Developers", "My Apps"}, URL: MetaAppsURL},
			},
			Places: []Place{
				{ID: "system_users", Root: "business_settings", Tail: "system-users",
					Label: []string{"Meta Business Suite", "Business settings", "System users"}},
				{ID: "apps", Root: "developers", Label: []string{"Meta for Developers", "My Apps"}},
				{ID: "app_basic", Root: "app", Tail: "settings/basic",
					Label: []string{"Meta for Developers", "App {app_id}", "App settings", "Basic"}},
				{ID: "app_advanced", Root: "app", Tail: "settings/advanced",
					Label: []string{"Meta for Developers", "App {app_id}", "App settings", "Advanced"}},
			},
			Deny: []string{"login", "dialog", "oauth", "logout"},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.MetaAds == nil {
					return Values{}
				}
				return Values{"app_id": one(deref, c.Integrations.MetaAds.AppID)}
			},
		},
		{
			Kind: "app_store_connect", Hosts: []string{"appstoreconnect.apple.com"}, Values: none,
			Roots: []Root{
				{ID: "home", Label: []string{"App Store Connect"}, URL: AppStoreConnectURL},
				{ID: "console", Label: []string{"App Store Connect"}, URL: AppStoreConnectURL, Tail: true},
			},
			Places: []Place{
				{ID: "apps", Root: "console", Tail: "apps", Label: []string{"App Store Connect", "Apps"}},
				{ID: "users", Root: "console", Tail: "access/users", Label: []string{"App Store Connect", "Users and Access"}},
				{ID: "api_keys", Root: "console", Tail: "access/integrations/api",
					Label: []string{"App Store Connect", "Users and Access", "Integrations"}},
				{ID: "agreements", Root: "console", Tail: "business",
					Label: []string{"App Store Connect", "Business"}},
			},
			Deny: []string{"login", "logout"},
		},
		{
			Kind: "apple_ads", Hosts: []string{"ads.apple.com"}, Values: none,
			Roots: []Root{{ID: "home", Label: []string{"Apple Ads"}, URL: AppleAdsURL}},
		},
		{
			Kind: "google_analytics", Hosts: []string{"analytics.google.com"}, Values: none,
			Roots: []Root{{ID: "home", Label: []string{"Google Analytics"}, URL: GoogleAnalyticsURL}},
		},
		{
			Kind: "google_ads", Hosts: []string{"ads.google.com"}, Values: none,
			Roots: []Root{
				{ID: "home", Label: []string{"Google Ads"}, URL: "https://ads.google.com/aw/overview"},
				{ID: "access", Label: []string{"Google Ads", "Access and security"}, URL: GoogleAdsAccessURL},
			},
			Places: []Place{{ID: "users", Root: "access", Label: []string{"Google Ads", "Access and security"}}},
		},
		{
			Kind: "search_console", Hosts: []string{"search.google.com"},
			Params: map[string]Param{"site": {Pattern: g.scSite}},
			Roots: []Root{
				{ID: "home", Label: []string{"Search Console"}, URL: "https://search.google.com/search-console"},
				{ID: "property_users", Label: []string{"Search Console", "{site}", "Users and permissions"},
					Which: "site", URL: SearchConsoleUsersURL + "?resource_id={site}"},
			},
			Places: []Place{
				{ID: "users", Root: "home", Tail: "users", Label: []string{"Search Console", "Users and permissions"}},
				{ID: "property_users", Root: "property_users",
					Label: []string{"Search Console", "{site}", "Users and permissions"}},
			},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.SearchConsole == nil {
					return Values{}
				}
				return Values{"site": each(deref, c.Integrations.SearchConsole.Sites)}
			},
		},
		{
			Kind: "google_play", Hosts: []string{"play.google.com"},
			Params: map[string]Param{"developer_account": {Pattern: g.digits}, "app": {Pattern: g.packageName},
				"console_app": {Pattern: g.packageName}, "console_path": {Pattern: g.consolePath, Pair: "console_app"}},
			Roots: []Root{
				{ID: "home", Label: []string{"Play Console"}, URL: PlayConsoleURL},
				{ID: "account", Label: []string{"Play Console", "Developer account {developer_account}"},
					Which: "developer_account", Tail: true,
					URL: "https://play.google.com/console/developers/{developer_account}"},
				{ID: "app", Label: []string{"Play Console", "{console_app}"}, Which: "console_app", Tail: true,
					URL: "https://play.google.com/console/developers/{console_path}"},
				{ID: "listing", Label: []string{"Google Play", "{app}"}, Which: "app",
					URL: "https://play.google.com/store/apps/details?id={app}"},
			},
			Places: []Place{
				{ID: "users", Root: "home", Tail: "developers/users-and-permissions",
					Label: []string{"Play Console", "Users and permissions"}},
				{ID: "app_list", Root: "account", Tail: "app-list", Label: []string{"Play Console", "All apps"}},
				{ID: "download_reports", Root: "account", Tail: "download-reports/statistics",
					Label: []string{"Play Console", "Download reports"}},
				{ID: "app_dashboard", Root: "app", Tail: "app-dashboard",
					Label: []string{"Play Console", "{console_app}", "Dashboard"}},
				{ID: "internal_testing", Root: "app", Tail: "tracks/internal-testing",
					Label: []string{"Play Console", "{console_app}", "Test and release", "Internal testing"}},
				{ID: "store_listing", Root: "listing", Label: []string{"Google Play", "{app}"}},
			},
			Deny: []string{"signup", "api-access/consent"},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.GooglePlay == nil {
					return Values{}
				}
				b := c.Integrations.GooglePlay
				out := Values{"developer_account": each(deref, b.DeveloperAccounts), "app": each(deref, b.Apps)}
				// THE CONSOLE APP AND ITS PATH ARE ONE PAIR, index for index, and
				// only under a developer account the company names.
				for _, pkg := range sortedKeys(b.ConsoleApps) {
					dev, id, ok := strings.Cut(b.ConsoleApps[pkg], "/")
					if !ok || !containsFold(out["developer_account"], dev) {
						continue
					}
					out["console_app"] = append(out["console_app"], pkg)
					out["console_path"] = append(out["console_path"], dev+"/app/"+id)
				}
				return out
			},
		},
		{
			Kind: "slack", Hosts: []string{"api.slack.com"}, Values: none,
			Roots: []Root{{ID: "home", Label: []string{"Slack API", "Your Apps"}, URL: SlackAppsURL}},
		},
		{
			Kind: "atlassian", Hosts: []string{"admin.atlassian.com", "id.atlassian.com"},
			Params: map[string]Param{"org_id": {Pattern: g.orgID}},
			Roots: []Root{
				{ID: "home", Label: []string{"Atlassian Administration"}, URL: AtlassianAdminURL},
				{ID: "org", Label: []string{"Atlassian Administration"}, URL: AtlassianAdminURL + "/o/{org_id}",
					Tail: true},
				{ID: "account", Label: []string{"Atlassian account"}, URL: "https://id.atlassian.com/manage-profile",
					Tail: true},
			},
			Places: []Place{
				{ID: "api_keys", Root: "org", Tail: "api-keys", Label: []string{"Atlassian Administration", "API keys"}},
				{ID: "users", Root: "org", Tail: "users", Label: []string{"Atlassian Administration", "Users"}},
				{ID: "profile", Root: "account", Tail: "profile-and-visibility",
					Label: []string{"Atlassian account", "Profile and visibility"}},
				{ID: "api_tokens", Root: "account", Tail: "security/api-tokens",
					Label: []string{"Atlassian account", "Security", "API tokens"}},
			},
			Deny: []string{"login", "logout", "signup", "oauth"},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.Atlassian == nil {
					return Values{}
				}
				return Values{"org_id": one(deref, c.Integrations.Atlassian.OrgID)}
			},
		},
		atlassianSite("jira", "Jira", func(c *config.Company) (string, string) {
			if c.Integrations.Jira == nil {
				return "", ""
			}
			return c.Integrations.Jira.SiteURL, c.Integrations.Jira.URL
		}, g, []Place{
			{ID: "webhooks", Root: "site", Tail: "plugins/servlet/webhooks", Label: []string{"Jira", "System", "WebHooks"}},
		}),
		atlassianSite("confluence", "Confluence", func(c *config.Company) (string, string) {
			if c.Integrations.Confluence == nil {
				return "", ""
			}
			return c.Integrations.Confluence.SiteURL, c.Integrations.Confluence.URL
		}, g, []Place{
			{ID: "webhooks", Root: "site", Tail: "wiki/admin/webhooks",
				Label: []string{"Confluence", "Settings", "Webhooks"}},
		}),
		{
			Kind: "mattermost", Params: map[string]Param{"host": host},
			Roots: []Root{
				{ID: "home", Label: []string{"Mattermost"}, URL: "https://{host}/"},
				{ID: "server", Label: []string{"Mattermost", "{host}"}, URL: "https://{host}/", Tail: true},
			},
			Places: []Place{
				{ID: "integrations", Root: "server", Tail: "admin_console/integrations/integration_management",
					Label: []string{"Mattermost", "System Console", "Integration Management"}},
				{ID: "users", Root: "server", Tail: "admin_console/user_management/users",
					Label: []string{"Mattermost", "System Console", "Users"}},
				{ID: "teams", Root: "server", Tail: "admin_console/user_management/teams",
					Label: []string{"Mattermost", "System Console", "Teams"}},
			},
			Deny: []string{"login", "signup_user_complete", "oauth", "files", "api"},
			Values: func(c *config.Company, deref func(string) string) Values {
				if c == nil || c.Integrations.Mattermost == nil {
					return Values{}
				}
				return Values{"host": one(nil, hostOf(deref, c.Integrations.Mattermost.URL, ""))}
			},
		},
	}
})

// atlassianSite is a Jira or Confluence site's vendor: the person's own
// Atlassian account, and the company's site at the host its config names.
func atlassianSite(kind, name string, urls func(*config.Company) (site, base string), g grammars,
	places []Place) Vendor {
	return Vendor{
		Kind: kind, Hosts: []string{"id.atlassian.com"},
		Params: map[string]Param{"site": {Pattern: g.hostname, Host: true}},
		Roots: []Root{
			{ID: "home", Label: []string{"Atlassian account"}, URL: "https://id.atlassian.com/manage-profile"},
			{ID: "account", Label: []string{"Atlassian account"}, URL: "https://id.atlassian.com/manage-profile",
				Tail: true},
			{ID: "site", Label: []string{name, "{site}"}, URL: "https://{site}/", Tail: true},
		},
		Places: append([]Place{
			{ID: "profile", Root: "account", Tail: "profile-and-visibility",
				Label: []string{"Atlassian account", "Profile and visibility"}},
			{ID: "api_tokens", Root: "account", Tail: "security/api-tokens",
				Label: []string{"Atlassian account", "Security", "API tokens"}},
			{ID: "site", Root: "site", Label: []string{name, "{site}"}},
		}, places...),
		Deny: []string{"login", "logout", "signup", "oauth", "plugins/servlet/oauth", "secure/attachment",
			"download"},
		Values: func(c *config.Company, deref func(string) string) Values {
			if c == nil {
				return Values{}
			}
			site, base := urls(c)
			if h := hostOf(deref, site, ""); h != "" {
				return Values{"site": {h}}
			}
			return Values{"site": one(nil, hostOf(deref, base, ""))}
		},
	}
}

// sortedKeys are m's keys in order, so values read alike on every call.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
