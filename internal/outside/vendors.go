package outside

import (
	"regexp"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/config"
)

// The vendor pages integration setup steps link, each the one constant both
// a setup step and a shortcut below are built from.
const (
	GoogleCloudConsoleURL    = "https://console.cloud.google.com/"
	GoogleCloudNewProjectURL = GoogleCloudConsoleURL + "projectcreate"
	GoogleCloudShellURL      = GoogleCloudConsoleURL + "?cloudshell=true"

	AtlassianAdminURL     = "https://admin.atlassian.com"
	AtlassianAPIKeysURL   = AtlassianAdminURL + "/o/{org_id}/api-keys"
	AtlassianProfileURL   = "https://id.atlassian.com/manage-profile/profile-and-visibility"
	AtlassianAPITokensURL = "https://id.atlassian.com/manage-profile/security/api-tokens"

	MetaSystemUsersURL = "https://business.facebook.com/settings/system-users"
	MetaAppsURL        = "https://developers.facebook.com/apps"
)

// grammars are the parameter grammars, each a vendor's own rule for the
// value, compiled at first use: Gitlet's push hook is this binary and pays
// every package's init (cmd/crewlet's TestTheHookPaysLittleForTheEnginesInit).
type grammars struct {
	digits, gcpProject, hostname, orgID *regexp.Regexp
}

func compileGrammars() grammars {
	return grammars{
		digits:     regexp.MustCompile(`^[0-9]{1,20}$`),
		gcpProject: regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`),
		hostname:   regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`),
		orgID:      regexp.MustCompile(`^[0-9A-Za-z-]{1,64}$`),
	}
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

// BuiltIn is every integration of this build with pages, in the integrations
// catalogue's order.
func BuiltIn() Set { return vendors() }

// vendors are built at first use, as the grammars are.
var vendors = sync.OnceValue(func() Set {
	g := compileGrammars()
	return Set{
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
