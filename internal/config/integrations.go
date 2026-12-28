package config

import (
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/atlassianhost"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/secrets"
)

// Integrations is the INBOUND half of the external world: how events reach
// agents, and how notifications get delivered.
//
// It carries no tool credentials. Agent tools are MCP servers under
// mcp_servers, and the engine never derives one from an integration block: they
// are opposite directions with different identities. A chat-enabled seat names
// its bot token twice (transport and tool server) pointing at ONE ${VAR}.
//
// Every block is a POINTER, and nil turns the integration off. An empty block
// is not the same: `slack: {}` enables Slack with nothing overridden.
type Integrations struct {
	Jira            *Jira            `yaml:"jira,omitempty" json:"jira,omitempty" desc:"Jira instance or Cloud site, org read account and webhook secret. Absent = disabled."`
	Confluence      *Confluence      `yaml:"confluence,omitempty" json:"confluence,omitempty" desc:"Confluence instance or Cloud site, org read account and webhook secret. Absent = disabled."`
	Slack           *Slack           `yaml:"slack,omitempty" json:"slack,omitempty" desc:"Slack, where each seat has its own app under role.integrations.slack. Absent = disabled."`
	GoogleCloud     *GoogleCloud     `yaml:"google_cloud,omitempty" json:"google_cloud,omitempty" desc:"Google Cloud provisioner service account and federation key, used to create one service account per agent and grant it on the projects prepared for Crewlet. Absent = disabled."`
	Atlassian       *Atlassian       `yaml:"atlassian,omitempty" json:"atlassian,omitempty" desc:"Atlassian organization and its unscoped API key, used to create one service account per agent. Absent = accounts are made by hand."`
	GoogleAnalytics *GoogleAnalytics `yaml:"google_analytics,omitempty" json:"google_analytics,omitempty" desc:"Google Analytics 4: agents read and manage properties as their own Google growth identity, through the Google Cloud connection's identity. Absent = disabled."`
	GoogleAds       *GoogleAds       `yaml:"google_ads,omitempty" json:"google_ads,omitempty" desc:"Google Ads: agents read and manage accounts as their own Google growth identity, through the Google Cloud connection's identity, spend held to each account's caps. Absent = disabled."`
	SearchConsole   *SearchConsole   `yaml:"search_console,omitempty" json:"search_console,omitempty" desc:"Google Search Console, with Site Verification and the Indexing API: agents read and manage properties as their own Google growth identity, through the Google Cloud connection's identity. Absent = disabled."`
	GooglePlay      *GooglePlay      `yaml:"google_play,omitempty" json:"google_play,omitempty" desc:"Google Play: agents read and manage apps as their own Google growth identity, through the Google Cloud connection's identity, publishing held for an administrator. Absent = disabled."`
	SSH             *SSH             `yaml:"ssh,omitempty" json:"ssh,omitempty" desc:"The engine's SSH certificate authority and the servers agents may reach with short-lived certificates it signs. Absent = disabled."`
	AdMob           *AdMob           `yaml:"admob,omitempty" json:"admob,omitempty" desc:"AdMob: agents read and change app monetization through one Google sign-in by a person who manages the account, made as the company's own OAuth client. Absent = disabled."`
	AdSense         *AdSense         `yaml:"adsense,omitempty" json:"adsense,omitempty" desc:"AdSense: agents read and change website monetization through one Google sign-in by a person who manages the account, made as the company's own OAuth client. Absent = disabled."`

	MetaAds *MetaAds `yaml:"meta_ads,omitempty" json:"meta_ads,omitempty" desc:"The company's Meta app and one system user's tokens, through which the engine makes every Marketing API call for the agents. Absent = disabled."`

	AppleAds *AppleAds `yaml:"apple_ads,omitempty" json:"apple_ads,omitempty" desc:"Apple Ads API users, each one organization's client credentials and private key, through which the engine makes every Apple Ads Platform API call for the agents. Absent = disabled."`

	// ForgeAppID verifies the Forge app's invocation tokens: the JWT's
	// audience claim must match it. Required when the Forge app is used —
	// the endpoint rejects every request without it.
	ForgeAppID string `yaml:"forge_app_id,omitempty" json:"forge_app_id,omitempty" desc:"Forge app id, verified against a relayed Cloud event's invocation token. Required for Jira or Confluence Cloud."`

	// CheckIntervalSeconds is how long a CONVERGED integration is trusted
	// before the loop reads it back, and so how long access somebody revoked by
	// hand at the third-party app goes unnoticed.
	//
	// It is the only thing that finds a revoked credential (every other cadence
	// retries something known wrong), so it trades against what a converged
	// pass COSTS at the vendor: O(seats x projects) requests per surface per
	// interval, tens for a small company, hundreds for a large one. Ten minutes
	// is the default because it is affordable at the large end. Zero takes the
	// default, not "never": a surface never read back would be reported healthy
	// for ever. Below [MinCheckInterval] is refused, not clamped.
	CheckIntervalSeconds int `yaml:"check_interval_seconds,omitempty" json:"check_interval_seconds,omitempty" desc:"How often a converged integration is read back, in seconds. 0 takes the default of 600; the floor is 60."`

	// Connections are the installed modules connected, each under a name of
	// its own beside the engine's integrations. See [Connection].
	Connections map[string]Connection `yaml:",inline" json:"-"`
}

// MinCheckInterval is the floor under [Integrations.CheckIntervalSeconds].
//
// One minute, which is four of the loop's own ticks — below that the interval
// stops being a schedule and becomes the tick rate, and a converged company
// would spend O(seats x projects) requests a minute at every vendor for ever
// to shorten a detection window nobody is watching.
const MinCheckInterval = time.Minute

// DefaultCheckInterval is what an unset [Integrations.CheckIntervalSeconds]
// means.
//
// Restated here rather than imported from internal/integration, since config
// is the leaf every other package depends on, and asserted equal to integration.DefaultSchedule.Settled by a
// test.
const DefaultCheckInterval = 10 * time.Minute

// CheckInterval is how long a converged integration is trusted.
func (i *Integrations) CheckInterval() time.Duration {
	if i == nil || i.CheckIntervalSeconds <= 0 {
		return DefaultCheckInterval
	}
	return time.Duration(i.CheckIntervalSeconds) * time.Second
}

func (i *Integrations) validate(path Path) error {
	var p problems

	// A CHECK INTERVAL BELOW THE FLOOR IS REFUSED RATHER THAN CLAMPED.
	// Silently raising it would leave a document saying one thing and a loop
	// doing another, and the likeliest way to get here is a value typed in
	// seconds by somebody who meant minutes — which a clamp hides and this
	// says out loud. Zero is not a value: it is the field being unset.
	if secs := i.CheckIntervalSeconds; secs != 0 {
		if d := time.Duration(secs) * time.Second; d < MinCheckInterval {
			p.add(at(path, "check_interval_seconds"), ErrUnknownValue,
				"%d is below the floor of %d: a converged pass costs one read "+
					"per seat and per project at every vendor, so an interval "+
					"this short spends that every minute for ever. Leave it "+
					"unset for the default of %d",
				secs, int(MinCheckInterval.Seconds()), int(DefaultCheckInterval.Seconds()))
		}
	}

	// THE ORGANIZATION HAS NO BLOCK VALIDATOR of its own: it is two fields,
	// and the only rule either carries is that neither is a phrase. A space
	// in the organization id is sent to Atlassian as the subject of every
	// admin call and refused with nothing naming the character.
	if i.Atlassian != nil {
		noSpaces(&p, at(path, "atlassian.org_id"), i.Atlassian.OrgID)
		if d := strings.TrimSpace(i.Atlassian.Deployment); d != "" &&
			!slices.Contains(AtlassianDeployments, strings.ToLower(d)) {
			p.add(at(path, "atlassian.deployment"), ErrUnknownValue,
				"%q is not an Atlassian deployment; give %q or %q",
				d, AtlassianCloud, AtlassianDataCenter)
		}
		// THE ORGANIZATION IS A CLOUD CONCEPT. admin.atlassian.com has no
		// Data Center equivalent: there is no organization, no cloud id and
		// no service account to create, so a key here would be a credential
		// nothing can spend.
		if !i.Atlassian.IsCloud() && strings.TrimSpace(i.Atlassian.OrgID) != "" {
			p.add(at(path, "atlassian.org_id"), ErrConflict,
				"a Data Center deployment has no organization: the admin APIs "+
					"this names are Cloud only, so nothing would read it")
		}
	}
	if i.Jira != nil {
		p.wrap(i.Jira.validate(at(path, "jira"), i.DiscoversAtlassianSite(), i.Atlassian.Declared()))
	}
	if i.GoogleCloud != nil {
		p.wrap(i.GoogleCloud.validate(at(path, "google_cloud")))
	}
	if i.GoogleAnalytics != nil {
		p.wrap(i.GoogleAnalytics.validate(i, at(path, "google_analytics")))
	}
	if i.GoogleAds != nil {
		p.wrap(i.GoogleAds.validate(i, at(path, "google_ads")))
	}
	if i.SearchConsole != nil {
		p.wrap(i.SearchConsole.validate(i, at(path, "search_console")))
	}
	if i.GooglePlay != nil {
		p.wrap(i.GooglePlay.validate(i, at(path, "google_play")))
	}
	if i.SSH != nil {
		p.wrap(i.SSH.validate(at(path, "ssh")))
	}
	if i.MetaAds != nil {
		p.wrap(i.MetaAds.validate(at(path, "meta_ads")))
	}
	if i.AdMob != nil {
		p.wrap(i.AdMob.validate(i, at(path, "admob")))
	}
	if i.AdSense != nil {
		p.wrap(i.AdSense.validate(i, at(path, "adsense")))
	}
	if i.AppleAds != nil {
		p.wrap(i.AppleAds.validate(at(path, "apple_ads")))
	}
	if i.Confluence != nil {
		p.wrap(i.Confluence.validate(at(path, "confluence"), i.DiscoversAtlassianSite(), i.Atlassian.Declared()))
	}
	if i.Slack != nil {
		p.wrap(i.Slack.validate(at(path, "slack")))
	}
	return p.err()
}

// atlassianGatewayURL is the REST base a cloud id is read through, for one
// product: https://<gateway>/ex/<product>/<cloudid>.
//
// THE GATEWAY FOLLOWS THE SITE ([atlassianhost.Gateway]). A cloud id says
// nothing about which of Atlassian's Clouds issued it, and the commercial
// gateway does not serve a Government Cloud site, so the site address beside
// the id is what places it; with none, it is the commercial gateway. Built on
// the hosts [atlassianhost.IsGateway] recognises, so an address made here is
// never one the deployment rule reads as Data Center.
func atlassianGatewayURL(site, product, cloudID string) string {
	return "https://" + atlassianhost.Gateway(site) + "/ex/" + product + "/" + cloudID
}

// Jira is the org-level Jira admin account.
//
// NOT a per-agent identity — each agent authenticates through its own
// mcp_env credentials. This account exists for the org-wide reads routing
// needs (who is watching this ticket) and for the inbound webhook secret.
type Jira struct {
	// URL is a direct instance URL. Mutually exclusive with CloudID.
	URL string `yaml:"url,omitempty" json:"url,omitempty" desc:"Instance URL. Give this or cloud_id, not both."`

	// CloudID is an Atlassian Cloud id; the gateway URL is built from it.
	CloudID string `yaml:"cloud_id,omitempty" json:"cloud_id,omitempty" desc:"Atlassian Cloud id. Give this or url, not both."`

	// Token is the admin account's API token or PAT.
	Token string `secret:"true" yaml:"token" json:"token" js:"required" desc:"Admin API token or PAT; ${VAR} supported."`

	// SiteURL is the human-readable base for shareable links, needed only
	// with a cloud id — the API gateway URL is not something to hand a
	// person, and a link built from it looks right and opens nothing.
	// With a direct URL this defaults to it.
	SiteURL string `yaml:"site_url,omitempty" json:"site_url,omitempty" desc:"Human-readable base for shareable links; needed with cloud_id."`

	// Email switches authentication to Basic base64(email:token), which is
	// what Cloud requires. Omitted uses a bearer token, which is what a
	// service account and a Data Center PAT want.
	Email string `yaml:"email,omitempty" json:"email,omitempty" desc:"Set for Cloud Basic auth; omit for bearer-token auth."`

	// WebhookSecret verifies inbound webhook signatures. Empty means
	// signatures are not verified, and the route answers 503 rather than
	// accepting an unverifiable payload.
	WebhookSecret string `secret:"true" yaml:"webhook_secret,omitempty" json:"webhook_secret,omitempty" desc:"HMAC secret for inbound webhooks."`

	// WebhookName is the name the engine's own hook is registered under, and so
	// WHICH HOOK ON THIS INSTANCE IS THIS DEPLOYMENT'S.
	//
	// The reconcile converges the hook carrying this name whatever address it
	// points at, so a change of public base leaves no live orphan delivering
	// nowhere. It must differ between two deployments watching ONE instance
	// (staging and production share this document): with one name each pass
	// would repoint the other's hook.
	WebhookName string `yaml:"webhook_name,omitempty" json:"webhook_name,omitempty" desc:"Name the engine's own Jira webhook is registered under; give two deployments watching one instance two names (default crewlet)."`
}

// WebhookNameOrDefault is the name the engine's hook carries at Jira.
//
// Restated here rather than imported from internal/jira, since config
// is the leaf the vendor packages depend on, and asserted equal by a test.
func (j *Jira) WebhookNameOrDefault() string {
	if name := strings.TrimSpace(j.WebhookName); name != "" {
		return name
	}
	return "crewlet"
}

// BaseURL is the REST base: the gateway of the site's environment for a
// cloud id, the instance URL otherwise.
func (j *Jira) BaseURL() string {
	if j.CloudID != "" {
		return atlassianGatewayURL(j.SiteURL, "jira", j.CloudID)
	}
	return j.URL
}

// ResolvedBaseURL is [Jira.BaseURL] over the block's addresses resolved
// through value: each half's ${VAR} first, because a cloud id and a site are
// as deployment-specific as a hostname and companies do reference them — and
// the site with them, since it is what places a cloud id's gateway.
func (j *Jira) ResolvedBaseURL(value func(string) string) string {
	resolved := Jira{
		URL:     strings.TrimSpace(value(j.URL)),
		CloudID: strings.TrimSpace(value(j.CloudID)),
		SiteURL: strings.TrimSpace(value(j.SiteURL)),
	}
	return resolved.BaseURL()
}

// ShareableBaseURL is the base for links handed to a person.
//
// With a cloud id and no site url there is NONE, and the empty answer is the
// honest one: the API gateway is not a place a browser can go, so a link
// built from it looks right and opens nothing. A prompt omits the link
// rather than printing a dead one.
func (j *Jira) ShareableBaseURL() string {
	if j.SiteURL != "" {
		return j.SiteURL
	}
	return j.URL
}

// validate checks the org account.
//
// The one refusal that matters is the ADDRESS. url and cloud_id are two ways
// to say where the instance is, and giving both is an ambiguity the engine
// would resolve silently — BaseURL prefers the gateway — so a company that
// moved from Data Center to Cloud and left the old url behind would keep
// looking correct while every read went to the new place and every link to
// the old one.
func (j *Jira) validate(path Path, discovers bool, declared atlassianhost.Deployment) error {
	var probs problems
	noSpaces(&probs, at(path, "url"), j.URL)
	noSpaces(&probs, at(path, "cloud_id"), j.CloudID)
	noSpaces(&probs, at(path, "site_url"), j.SiteURL)
	noSpaces(&probs, at(path, "email"), j.Email)
	url, cloud := strings.TrimSpace(j.URL), strings.TrimSpace(j.CloudID)
	switch {
	case url == "" && cloud == "" && discovers:
		// NOTHING OUTSTANDING. The Atlassian organization supplies the site
		// and its cloud id on the first pass, which is why the form does not
		// ask — see [Integrations.DiscoversAtlassianSite]. Until it has, the
		// surface reports itself unconverged through the reconcile status,
		// which is where a state that fixes itself belongs. Refusing the
		// document instead blocked the write that starts the pass.
	case url == "" && cloud == "":
		probs.add(path, ErrMissing,
			"give url (a Data Center instance or a Cloud site) or cloud_id "+
				"(an Atlassian Cloud id): without one there is nowhere to read "+
				"an issue's watchers from")
	case url != "" && cloud != "":
		probs.add(path, ErrConflict,
			"url (%q) and cloud_id (%q) are two ways to name one instance; "+
				"give one. The engine reads through the cloud gateway when both "+
				"are set, so the url would be used for links only", j.URL, j.CloudID)
	case url != "" && !hasHTTPScheme(j.URL):
		probs.add(at(path, "url"), ErrUnknownValue,
			"%q must start with http:// or https://", j.URL)
	}
	if site := strings.TrimSpace(j.SiteURL); site != "" && !hasHTTPScheme(j.SiteURL) {
		probs.add(at(path, "site_url"), ErrUnknownValue,
			"%q must start with http:// or https://", j.SiteURL)
	}
	if strings.TrimSpace(j.Token) == "" {
		probs.add(at(path, "token"), ErrMissing,
			"required: the org account is what reads an issue's watchers, "+
				"which is the one routing input a Jira webhook never carries")
	}
	// AN UNIDENTIFIED INSTANCE IS NOT A DATA CENTER ONE, which is what the
	// missing `url != ""` used to make it. With neither url nor cloud_id the
	// deployment is unknown — the problem above says exactly that — and this
	// fired anyway, telling an operator who had just chosen Atlassian Cloud in
	// the connect dialog that a signing secret was "required for a Data Center
	// instance". Two problems where there is one, and the second one asking
	// for a field Cloud is explicitly exempt from, on a form that offers
	// neither. Naming the deployment is the only thing outstanding until it is
	// named — and a url whose host is a ${VAR}, in a company that declared
	// nothing, has not named it either.
	deploy := atlassianDeployment(&probs, path, url, cloud, declared)
	if strings.TrimSpace(j.WebhookSecret) == "" && deploy == atlassianhost.DataCenter {
		// CLOUD IS EXEMPT, and stays exempt now that it can register an
		// admin webhook of its own. The reason changed rather than
		// disappearing: a Cloud company may take EITHER route, and one
		// on the Forge relay has no HMAC secret in its path at all, so
		// requiring one here would refuse a correct config.
		//
		// What stops that becoming a silent gap is where the refusal
		// moved to: the reconcile will not register a hook without a
		// secret to sign it with, so a Cloud company that chose webhooks
		// is told at the moment it tries to register one, by the command
		// that was going to do it.
		probs.add(at(path, "webhook_secret"), ErrMissing,
			"required for a Data Center instance: the /webhooks/jira route "+
				"has nothing to verify a delivery with otherwise, and answers "+
				"503 to every one")
	}
	return probs.err()
}

// Confluence is the org-level Confluence admin account.
//
// Like Jira, this is the org-wide read account behind webhook routing, not
// a per-agent identity. The org-wide READ SCOPE is knowledge.scope and lives
// nowhere near here.
type Confluence struct {
	URL     string `yaml:"url,omitempty" json:"url,omitempty" desc:"Instance URL. Give this or cloud_id, not both."`
	CloudID string `yaml:"cloud_id,omitempty" json:"cloud_id,omitempty" desc:"Atlassian Cloud id. Give this or url, not both."`

	// SiteURL is the human-readable base for shareable links, needed only
	// with a cloud id — the API gateway URL is not something to hand a
	// person. With a direct URL this defaults to it.
	SiteURL string `yaml:"site_url,omitempty" json:"site_url,omitempty" desc:"Human-readable base for shareable links; needed with cloud_id."`

	Token         string `secret:"true" yaml:"token" json:"token" js:"required" desc:"Admin API token or PAT; ${VAR} supported."`
	Email         string `yaml:"email,omitempty" json:"email,omitempty" desc:"Set for Cloud Basic auth; omit for bearer-token auth."`
	WebhookSecret string `secret:"true" yaml:"webhook_secret,omitempty" json:"webhook_secret,omitempty" desc:"HMAC secret for Data Center webhooks."`

	// WebhookToken is the shared token a Confluence CLOUD webhook carries in
	// its delivery URL, compared constant-time by /webhooks/confluence/{event}.
	//
	// A second field rather than a second use of WebhookSecret, because the
	// two are different kinds of thing and a config that conflated them
	// would let an operator believe a Cloud delivery was signed. Data
	// Center signs the body with WebhookSecret; Cloud signs nothing, drops
	// userinfo, and honours no registration field, so the only credential
	// it can carry is one written into the URL it was registered with.
	// So it is a token doing a signing key's job with none of the guarantees,
	// rotated like one, never logged.
	WebhookToken string `secret:"true" yaml:"webhook_token,omitempty" json:"webhook_token,omitempty" desc:"Shared token for Confluence Cloud webhooks, carried in the registered URL; minted by crewlet confluence provision."`
}

// BaseURL is the REST base: the gateway of the site's environment for a
// cloud id, the instance URL otherwise.
func (c *Confluence) BaseURL() string {
	if c.CloudID != "" {
		return atlassianGatewayURL(c.SiteURL, "confluence", c.CloudID)
	}
	return c.URL
}

// ResolvedBaseURL is [Confluence.BaseURL] over the block's addresses resolved
// through value — see [Jira.ResolvedBaseURL].
func (c *Confluence) ResolvedBaseURL(value func(string) string) string {
	resolved := Confluence{
		URL:     strings.TrimSpace(value(c.URL)),
		CloudID: strings.TrimSpace(value(c.CloudID)),
		SiteURL: strings.TrimSpace(value(c.SiteURL)),
	}
	return resolved.BaseURL()
}

// ShareableBaseURL is the base for links handed to a person. With a cloud
// id and no site URL there is none, and returning the gateway URL would
// produce links that look right and open nothing.
func (c *Confluence) ShareableBaseURL() string {
	if c.SiteURL != "" {
		return c.SiteURL
	}
	return c.URL
}

// validate checks the knowledge account.
//
// The same address rule as the tracker's, for the same reason: url and
// cloud_id are two ways to say where the instance is, and resolving the
// ambiguity silently would let a company that moved from Data Center to
// Cloud keep looking correct while every read went to one place and every
// link to the other.
func (c *Confluence) validate(path Path, discovers bool, declared atlassianhost.Deployment) error {
	var probs problems
	noSpaces(&probs, at(path, "url"), c.URL)
	noSpaces(&probs, at(path, "cloud_id"), c.CloudID)
	noSpaces(&probs, at(path, "site_url"), c.SiteURL)
	noSpaces(&probs, at(path, "email"), c.Email)
	url, cloud := strings.TrimSpace(c.URL), strings.TrimSpace(c.CloudID)
	switch {
	case url == "" && cloud == "" && discovers:
		// NOTHING OUTSTANDING — see the same arm on [Jira.validate].
	case url == "" && cloud == "":
		probs.add(path, ErrMissing,
			"give url (a Data Center instance or a Cloud site) or cloud_id "+
				"(an Atlassian Cloud id): without one there is nowhere to "+
				"search")
	case url != "" && cloud != "":
		probs.add(path, ErrConflict,
			"url (%q) and cloud_id (%q) are two ways to name one instance; "+
				"give one. The engine reads through the cloud gateway when both "+
				"are set, so the url would be used for links only", c.URL, c.CloudID)
	case url != "" && !hasHTTPScheme(c.URL):
		probs.add(at(path, "url"), ErrUnknownValue,
			"%q must start with http:// or https://", c.URL)
	}
	if site := strings.TrimSpace(c.SiteURL); site != "" && !hasHTTPScheme(c.SiteURL) {
		probs.add(at(path, "site_url"), ErrUnknownValue,
			"%q must start with http:// or https://", c.SiteURL)
	}
	if strings.TrimSpace(c.Token) == "" {
		probs.add(at(path, "token"), ErrMissing,
			"required: it is the account a seat with no Confluence "+
				"credential of its own searches under, and the one the "+
				"tool-skill walk reads with")
	}
	sharedToken(&probs, at(path, "webhook_token"), c.WebhookToken)
	// AN UNIDENTIFIED INSTANCE IS NOT A DATA CENTER ONE — see the same guard
	// on [Jira.validate], which had the same bug for the same reason.
	deploy := atlassianDeployment(&probs, path, url, cloud, declared)
	if strings.TrimSpace(c.WebhookSecret) == "" && deploy == atlassianhost.DataCenter {
		// CLOUD IS EXEMPT, on either of its routes. The Forge relay is
		// verified by the app's invocation token and the token-bearing
		// hook by webhook_token, and neither carries an HMAC, so requiring
		// a signing secret would refuse every correct Cloud config. The
		// refusal lives where it can be honest instead: the provisioner
		// will not register a Cloud hook without a token to put in it.
		probs.add(at(path, "webhook_secret"), ErrMissing,
			"required for a Data Center instance: the /webhooks/confluence "+
				"route has nothing to verify a delivery with otherwise, and "+
				"answers 503 to every one")
	}
	return probs.err()
}

// sharedToken refuses a token too weak to be the whole authentication for a
// route.
//
// ONE ROUTE HAS NOTHING ELSE: Confluence Cloud signs no delivery; see
// [secrets.CheckSharedToken] for the rule and the number. Every other inbound
// route verifies an HMAC.
//
// A ${VAR} IS UNKNOWN, NOT WRONG: Tier B holds a pointer verbatim and resolves
// it where the transport is built. The webhook edge makes the same check on the
// resolved value, so a reference is no way around this.
func sharedToken(p *problems, path Path, value string) {
	token := strings.TrimSpace(value)
	if token == "" || envref.Has(token) {
		return
	}
	if err := secrets.CheckSharedToken(token); err != nil {
		p.add(path, ErrUnknownValue, "%s", err.Error())
	}
}

// Slack is the org-level Slack block.
//
// Every CREDENTIAL is per-agent (role.integrations.slack), and what the
// company decides about its chat, whichever that is, is under `chat`. This
// block connects Slack: declaring it at all, even as `slack: {}`, turns the
// transport and per-agent webhook routing on.
type Slack struct {
	// AppConfigToken points at the sealed app-configuration token the
	// engine creates and keeps every agent's Slack app with (D11). A whole
	// ${VAR} and never a literal: Slack's refresh token works once, so each
	// rotation is sealed back under the same name, which a literal has not.
	AppConfigToken string `secret:"true" yaml:"app_config_token,omitempty" json:"app_config_token,omitempty" desc:"Reference to the sealed Slack app-configuration token the engine creates agents' apps with; a whole ${VAR}."`
}

func (s *Slack) validate(path Path) error {
	var p problems
	if token := strings.TrimSpace(s.AppConfigToken); token != "" {
		if _, whole := envref.Whole(token); !whole {
			p.add(at(path, "app_config_token"), ErrShape,
				"must be one whole ${VAR}: Slack's refresh token works once, and the "+
					"engine seals each new one back under the same name")
		}
	}
	return p.err()
}

// atlassianDeployment is the deployment a Jira or Confluence block is on as far
// as validation can tell, by [atlassianhost.Of], the rule both vendor clients
// read, so a block is never admitted as one deployment and served as the other.
// It refuses the one combination no answer can serve: an address Atlassian's
// Cloud hosts, in a company that declared Data Center.
//
// A cloud id is Cloud by construction (read through a gateway). A url whose
// host is a ${VAR} is unknown when the company declared nothing: Tier B holds
// the reference verbatim, so `${JIRA_URL}` has no host here, and reading that
// as Data Center refused the integration guide's own Cloud example on the Forge
// relay. A reference in the path leaves a written host judged by that host.
func atlassianDeployment(p *problems, path Path, url, cloudID string, declared atlassianhost.Deployment) atlassianhost.Deployment {
	switch {
	case cloudID != "":
		if declared == atlassianhost.DataCenter {
			p.add(at(path, "cloud_id"), ErrConflict,
				"a cloud id is read through Atlassian Cloud's gateway, and "+
					"integrations.atlassian.deployment declares %s: give the "+
					"instance's url, or declare %s", AtlassianDataCenter, AtlassianCloud)
		}
		return atlassianhost.Cloud
	case url == "":
		return atlassianhost.Unknown
	}
	deploy := atlassianhost.Of(url, declared)
	if deploy == atlassianhost.Cloud && declared == atlassianhost.DataCenter {
		p.add(at(path, "url"), ErrConflict,
			"%q is an Atlassian Cloud address, and integrations.atlassian.deployment "+
				"declares %s: no Data Center instance is served there, so one "+
				"of the two is wrong. Declare %s, or give the instance's own address",
			url, AtlassianDataCenter, AtlassianCloud)
	}
	return deploy
}

// noSpaces refuses a value that cannot hold whitespace.
//
// An address, an identifier and an email are each a SINGLE TOKEN, and a space
// in one is never a shorter way of writing something valid: it is a value the
// vendor has no record of. Caught here rather than at the vendor because the
// failure there is a 401 or a DNS miss that names neither the field nor the
// character, and the config is the one place that can say both.
func noSpaces(p *problems, path Path, value string) {
	if trimmed := strings.TrimSpace(value); strings.ContainsAny(trimmed, " \t\r\n") {
		p.add(path, ErrUnknownValue,
			"%q contains a space, and this field is a single token: an "+
				"address, an identifier and an email each name one thing, "+
				"so a space inside is a value nothing answers to", value)
	}
}

// hasHTTPScheme reports a URL the clients can actually use, treating a
// value that still carries a ${VAR} as unknown rather than wrong.
func hasHTTPScheme(url string) bool {
	return strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") ||
		envref.Has(url)
}

// The two Atlassian deployments, as [Atlassian.Deployment] spells them.
const (
	AtlassianCloud      = string(atlassianhost.Cloud)
	AtlassianDataCenter = string(atlassianhost.DataCenter)
)

// AtlassianDeployments is the closed set, for a form's picker and for
// validation, so a value the form offers and a value the config accepts
// cannot diverge.
var AtlassianDeployments = []string{AtlassianCloud, AtlassianDataCenter}

// DeploymentOrDefault is which Atlassian this company runs.
//
// CLOUD IS THE DEFAULT because it is the deployment this engine can
// provision: an organization key creates the accounts, discovers the sites
// and mints their tokens, and a company that says nothing is far likelier to
// be on it. A Data Center operator says so once, and every question after
// that follows from the answer.
func (a *Atlassian) DeploymentOrDefault() string {
	if a == nil {
		return AtlassianCloud
	}
	if d := strings.ToLower(strings.TrimSpace(a.Deployment)); d == AtlassianDataCenter {
		return AtlassianDataCenter
	}
	return AtlassianCloud
}

// IsCloud reports the deployment this engine can provision.
func (a *Atlassian) IsCloud() bool { return a.DeploymentOrDefault() == AtlassianCloud }

// Declared is the deployment this company STATED, or [atlassianhost.Unknown]
// when it stated none — the input [atlassianhost.Of] decides an address's
// deployment with, wherever a Jira or Confluence address is read.
//
// NOT [Atlassian.DeploymentOrDefault]. Cloud is the default a FORM opens on,
// before anybody has answered; read as a declaration, it would tell a company
// that never mentioned Atlassian's deployment that its self-hosted Jira is on
// Cloud. Only a company that said so has its unrecognised hosts read as
// Cloud — an Isolated Cloud site, at a base domain of its own.
func (a *Atlassian) Declared() atlassianhost.Deployment {
	if a == nil {
		return atlassianhost.Unknown
	}
	switch strings.ToLower(strings.TrimSpace(a.Deployment)) {
	case AtlassianCloud:
		return atlassianhost.Cloud
	case AtlassianDataCenter:
		return atlassianhost.DataCenter
	}
	return atlassianhost.Unknown
}

// DiscoversAtlassianSite reports whether this company's Atlassian organization
// will supply the Jira and Confluence site addresses, so nobody has to give
// one.
//
// THE PREDICATE THE SETUP FORM ALREADY ACTS ON, so validation acts on the same
// one. `cloud_id` is Hidden on both products ("DISCOVERED, NOT ASKED") and on
// Cloud so is the site `url`: an address typed there is used INSTEAD of the
// gateway, where a provisioned account's token authenticates.
//
// NIL IS NOT CLOUD HERE, although [Atlassian.IsCloud] answers true for it: a
// company with no organization block has nothing to discover a site WITH, so it
// must name one.
func (i Integrations) DiscoversAtlassianSite() bool {
	return i.Atlassian != nil && i.Atlassian.IsCloud()
}

// ForgeHoldTitle leads every finding a Forge hold is reported as, which is
// how the integrations answer finds those findings in the shared status store.
const ForgeHoldTitle = "Forge relay events are refused"

// ForgeHold is a product whose Forge relay events are refused, and the
// sentence saying what clears it.
type ForgeHold struct {
	Product string
	Reason  string
}

// ForgeRelay is what the Jira and Confluence blocks bind the Forge relay to.
// A Forge token names its site by cloud id only, so each Cloud product is
// bound by one: its `cloud_id` or a gateway `url`'s (Sites), or the id read
// from the site a `url` names (Lookups, read at run time). A block with no
// address yet is Held while `forge_app_id` is set. A Data Center block is in
// none: no Forge event is its own.
type ForgeRelay struct {
	Sites   map[string]string
	Lookups map[string]string
	Held    []ForgeHold
}

// ForgeRelay reads the blocks through resolve, in catalogue order.
func (i Integrations) ForgeRelay(resolve func(string) string) ForgeRelay {
	type block struct{ product, url, cloudID string }
	var blocks []block
	if j := i.Jira; j != nil {
		blocks = append(blocks, block{"jira", j.URL, j.CloudID})
	}
	if c := i.Confluence; c != nil {
		blocks = append(blocks, block{"confluence", c.URL, c.CloudID})
	}
	declared := i.Atlassian.Declared()
	relayed := strings.TrimSpace(resolve(i.ForgeAppID)) != ""
	var out ForgeRelay
	put := func(m *map[string]string, product, value string) {
		if *m == nil {
			*m = map[string]string{}
		}
		(*m)[product] = value
	}
	for _, b := range blocks {
		address := strings.TrimSpace(resolve(b.url))
		id := strings.ToLower(strings.TrimSpace(resolve(b.cloudID)))
		if id == "" && atlassianhost.IsGateway(address) {
			id = atlassianhost.GatewayCloudID(address)
		}
		switch {
		case id != "":
			put(&out.Sites, b.product, id)
		case address != "" && atlassianhost.Of(address, declared) == atlassianhost.Cloud:
			put(&out.Lookups, b.product, address)
		case address == "" && relayed:
			// A site the organization has not supplied yet.
			out.Held = append(out.Held, ForgeHold{b.product, "Forge relay events for " +
				forgeProductName(b.product) + " are refused until integrations." +
				b.product + ".cloud_id (with site_url) is set"})
		}
	}
	return out
}

// ForgeLookupHold is the hold for a product whose site's cloud id could not
// be read: cause names the address asked and why ([ForgeRelay.Lookups]).
func ForgeLookupHold(product string, cause error) ForgeHold {
	return ForgeHold{product, "Forge relay events for " + forgeProductName(product) +
		" are refused: " + cause.Error() + "; check the site is reachable, or set integrations." +
		product + ".cloud_id with site_url in place of url"}
}

func forgeProductName(product string) string {
	return map[string]string{"jira": "Jira", "confluence": "Confluence"}[product]
}

// Atlassian is the organization one service account per agent is created in.
//
// A DIFFERENT THING FROM THE TWO PRODUCT BLOCKS. Jira and Confluence are sites
// this engine reads and writes AS an account. This is the organization those
// sites belong to, the only place an identity can be created: the site APIs
// have no route for it and the organization APIs take a credential no site
// accepts.
//
// OPTIONAL, and its absence is a working configuration: an operator who creates
// each agent's Atlassian account by hand and pastes the token into the seat's
// mcp_env needs none of this. What it buys is that nobody has to.
type Atlassian struct {
	// Deployment says which Atlassian this company runs, and it is ASKED rather
	// than derived.
	//
	// The rest of this file works out Cloud from a hostname, useless before an
	// address exists: a form must decide what to ask BEFORE the operator
	// answers. Cloud has an ORGANIZATION yielding sites and addresses from one
	// key; Data Center has none, so its address is required.
	//
	// Once an address exists, a WRITTEN value decides what its host cannot
	// ([Atlassian.Declared], [atlassianhost.Of]): a url at a host not
	// Atlassian's own is on the deployment declared here, the only way an
	// Isolated Cloud site is read as Cloud.
	Deployment string `yaml:"deployment,omitempty" json:"deployment,omitempty" desc:"Which Atlassian this company runs: cloud or data_center. The form opens on cloud; a value written here also decides a Jira or Confluence url whose host is not Atlassian's own."`

	// OrgID is the organization the admin APIs take as their subject. It is
	// in the admin console's own URL.
	OrgID string `yaml:"org_id,omitempty" json:"org_id,omitempty" desc:"Atlassian organization id, from admin.atlassian.com."`

	// APIKey is an organization API key created WITHOUT scopes.
	//
	// Unscoped is not a convenience. The account-management service refuses
	// a scoped key with 403 whatever scopes it holds, so a key created the
	// way the reference suggests authenticates for everything here except
	// the one call that creates an account.
	APIKey string `secret:"true" yaml:"api_key,omitempty" json:"api_key,omitempty" desc:"Unscoped organization API key. A scoped key is refused by the account-management API."`
}
