package org

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/words"
)

// RoleKind is who holds a seat in the org chart.
//
// The zero value is an agent seat, which is what an unannotated role in a
// config file means. Human is always explicit — a seat that is never
// spawned is the exception, and making it the accident of a missing field
// would be the wrong way round.
type RoleKind string

const (
	// KindAgent is an AI agent: spawned with an inbox, an LLM and the full
	// turn-engine runtime.
	KindAgent RoleKind = "agent"

	// KindHuman is a human teammate: a first-class seat in the hierarchy —
	// rosters, colleague lookup, unit lead, escalation target — that is
	// never executable. No instance, no inbox topic, no LLM. Agents reach a human the same way they reach each other, on the
	// external surfaces with an @-mention; the engine never sends as itself.
	KindHuman RoleKind = "human"
)

// Transport is an external surface a human seat can be reached on: one of the
// engine's own integrations below, or the name of a connection to an app
// ([PeopleApp]).
type Transport string

// The transports a typed contact identity can name. Jira and Confluence are two
// transports over one Atlassian account id.
const (
	TransportSlack      Transport = "slack"
	TransportJira       Transport = "jira"
	TransportConfluence Transport = "confluence"
	TransportGitHub     Transport = "github"
	TransportGitLab     Transport = "gitlab"
)

// ValidHandle reports whether s is a registry-safe seat handle: lowercase
// alphanumerics and hyphens, starting with an alphanumeric, at most
// [iam.MaxLogin] bytes.
//
// IT IS [iam.ValidSeatHandle], and deliberately not a regex of its own: the
// identity leaf is what keeps a seat handle, a person's login and a machine's
// handle from ever colliding, and a second definition here would be a second
// rule that could let `jane.doe` through as a seat. One definition in the leaf
// every one of them imports is what makes a document and the party registry
// refuse exactly the same names.
// Slugify output always conforms but for its length, which [Role.Validate]
// checks.
func ValidHandle(s string) bool { return iam.ValidSeatHandle(s) }

// EnvLookup resolves an environment variable, reporting whether it is set.
// It matches os.LookupEnv, which is what a nil lookup falls back to.
type EnvLookup func(name string) (string, bool)

// HumanContact is how agents reach a human seat: the account ids to mention
// on each external surface, and the ids inbound webhooks carry when that
// person acts.
//
// Every field takes a literal id or exactly one whole-value ${VAR}
// reference — instance-specific ids cannot ship in a config file that gets
// committed. A reference is stored VERBATIM and resolved at consumption
// time by [HumanContact.ResolvedIdentities]; it is never case-mangled,
// because variable names are case-sensitive and a lowercased reference is
// permanently unresolvable.
type HumanContact struct {
	// SlackUserID is a Slack member id (U0123456789) — <@…> mentions and
	// DM delivery. Kept in the case it was written: an id is opaque, and
	// Slack tells a developer to assume nothing about its characters.
	SlackUserID string `yaml:"slack_user_id,omitempty" json:"slack_user_id,omitempty"`

	// AtlassianAccountID is an Atlassian Cloud account id — one id covers
	// both Jira and Confluence: assignments, <ri:user> mention markup, and
	// sender attribution on inbound webhooks. Kept in the case it was
	// written, as the opaque id Atlassian issues.
	AtlassianAccountID string `yaml:"atlassian_account_id,omitempty" json:"atlassian_account_id,omitempty"`

	// GitHubLogin is a GitHub username — review requests and sender
	// attribution. Literal values are lowercased: webhook parsers and
	// agent-side identity resolution both lowercase logins, so a mixed-case
	// value here would never match.
	GitHubLogin string `yaml:"github_login,omitempty" json:"github_login,omitempty"`

	// GitLabUsername is a GitLab username — assignment, review requests and
	// sender attribution. Lowercased for the same reason as GitHubLogin.
	GitLabUsername string `yaml:"gitlab_username,omitempty" json:"gitlab_username,omitempty"`

	// Accounts are the person's accounts at the company's connected apps, by the
	// connection's name. One at a connection that is gone, or whose module says
	// nothing of people or was not read, stands for nobody and is kept.
	Accounts map[string]string `yaml:"accounts,omitempty" json:"accounts,omitempty" desc:"The person's accounts at connected apps, each under the connection's name in integrations: an app whose module says how it knows a person."`

	// apps is [Organization.PeopleApps], which [Organization.Normalize] hands every
	// contact: what an account stands for is its app's to say.
	apps map[string]PeopleApp
}

// PeopleApp is a connected app that a person can have an account at, as its module
// says.
type PeopleApp struct {
	// Title is how people name the connection.
	Title string

	// IgnoreCase says that accounts which differ in case alone are one.
	IgnoreCase bool

	// Mention is the text around the account where an agent names a person there:
	// joined by it, that is what the agent writes. Nil for an app with no way to.
	Mention []string
}

// Fold is the one spelling of an account at this app.
func (a PeopleApp) Fold(account string) string {
	if !a.IgnoreCase {
		return account
	}
	return strings.ToLower(account)
}

// contactField describes one identity field: what an operator writes, how
// its literal values are normalised, and where the value lives.
type contactField struct {
	// key is the config key, so an error names what the operator typed
	// rather than a Go field name they have never seen.
	key string

	// lowercase marks a field whose LITERAL values are lowercased, because
	// two spellings differing only in case are one account:
	//
	//   - github_login, gitlab_username: both platforms compare logins without
	//     case, and the engine's webhook parser and identity lookup lowercase,
	//     so a mixed-case literal would never resolve.
	//
	// A ${VAR} reference is exempt and is lowercased after resolution. Unset
	// for the OPAQUE ids (Slack member id, Atlassian account id): nothing says
	// two that differ in case are one account.
	lowercase bool

	// value addresses the field, so normalisation and validation write
	// through the same table they read through: adding a surface is one
	// entry here rather than an edit in four loops.
	value func(*HumanContact) *string
}

// Indices into contactFields. Named so the transport table below reads as
// a mapping rather than as magic numbers.
const (
	fieldSlackUserID = iota
	fieldAtlassianAccountID
	fieldGitHubLogin
	fieldGitLabUsername
)

// contactFields is every identity a contact can carry, in config order.
// Treat as immutable.
var contactFields = []contactField{
	{key: "slack_user_id", value: func(c *HumanContact) *string { return &c.SlackUserID }},
	{key: "atlassian_account_id", value: func(c *HumanContact) *string { return &c.AtlassianAccountID }},
	{key: "github_login", lowercase: true, value: func(c *HumanContact) *string { return &c.GitHubLogin }},
	{key: "gitlab_username", lowercase: true, value: func(c *HumanContact) *string { return &c.GitLabUsername }},
}

// contactTransports is THE transport-to-field table: which field carries a
// given transport's external id, in the order identities are enumerated.
//
// Single source of truth beside [HumanContact.Accounts] — registration, party
// resolution and identity rendering all derive from the two, so a new surface
// reaches every consumer at once. Jira and Confluence deliberately share one
// field.
var contactTransports = []struct {
	transport Transport
	field     int
	title     string
}{
	{TransportSlack, fieldSlackUserID, "Slack"},
	{TransportJira, fieldAtlassianAccountID, "Jira"},
	{TransportConfluence, fieldAtlassianAccountID, "Confluence"},
	{TransportGitHub, fieldGitHubLogin, "GitHub"},
	{TransportGitLab, fieldGitLabUsername, "GitLab"},
}

// accountsKey begins the [Identity.Key] of an account at a connection.
const accountsKey = "accounts."

// AccountKey is where a contact has the person's account at a connection, as
// [Identity.Key] says it.
func AccountKey(connection string) string { return accountsKey + connection }

// Identity is one external account a human seat can be reached at.
type Identity struct {
	Transport  Transport
	ExternalID string

	// Key is where the contact has the account: `github_login`, `accounts.<name>`.
	// Two surfaces that know a person by one account share it, and two accounts
	// that only read alike do not.
	Key string

	// Title is how people name the surface.
	Title string

	// Mention is how an agent names the person in what it writes there, for a
	// surface whose module says how. Empty elsewhere.
	Mention string
}

// Mentionable reports whether agents can name the person there: on a typed surface,
// whose way of naming people they know, and at an app whose module says how. At
// any other app the person is known and not reached.
func (i Identity) Mentionable() bool {
	return i.Mention != "" || !strings.HasPrefix(i.Key, accountsKey)
}

// contactAccount is one account a contact has a value for, a typed field's or a
// connection's, with what every reader of a contact asks of it.
type contactAccount struct {
	key  string // under `contact`, dotted
	path []any  // the same, from the seat

	value string
	set   func(value string)

	// lowercase is [contactField.lowercase], or what the app says of its accounts.
	lowercase bool

	// as are the identities the account stands for, each still without the
	// account: none for a connection nobody can say anything of.
	as []Identity
	// mention is [PeopleApp.Mention].
	mention []string
}

// identities is what the account stands for as id, in the table's order.
func (a contactAccount) identities(id string) []Identity {
	out := slices.Clone(a.as)
	for i := range out {
		out[i].ExternalID, out[i].Key = id, a.key
		if a.mention != nil {
			out[i].Mention = strings.Join(a.mention, id)
		}
	}
	return out
}

// all is every account the contact has a value for: the typed fields in the table's
// order, then the connections' by name.
func (c *HumanContact) all() []contactAccount {
	if c == nil {
		return nil
	}
	var out []contactAccount
	for i, f := range contactFields {
		at := f.value(c)
		if *at == "" {
			continue
		}
		a := contactAccount{key: f.key, path: []any{"contact", f.key}, lowercase: f.lowercase,
			value: *at, set: func(v string) { *at = v }}
		for _, t := range contactTransports {
			if t.field == i {
				a.as = append(a.as, Identity{Transport: t.transport, Title: t.title})
			}
		}
		out = append(out, a)
	}
	for _, name := range slices.Sorted(maps.Keys(c.Accounts)) {
		if c.Accounts[name] == "" {
			continue
		}
		a := contactAccount{key: AccountKey(name), path: []any{"contact", "accounts", name},
			value: c.Accounts[name], set: func(v string) { c.Accounts[name] = v }}
		if app, known := c.apps[name]; known {
			a.lowercase, a.mention = app.IgnoreCase, app.Mention
			a.as = []Identity{{Transport: Transport(name), Title: app.Title}}
		}
		out = append(out, a)
	}
	return out
}

// Clone returns a copy the caller may normalise without touching the original,
// or nil for nil.
//
// A seat is BUILT from an authored document a reader may hold across many
// builds, and [Organization.Normalize] rewrites the contact in place. Shared,
// that would rewrite the source's contact from several goroutines: a data
// race, and a document changed by being read.
func (c *HumanContact) Clone() *HumanContact {
	if c == nil {
		return nil
	}
	dup := *c
	dup.Accounts = maps.Clone(c.Accounts)
	return &dup
}

// Normalize strips whitespace and lowercases the literal values of the
// case-normalised fields. It is idempotent.
//
// Whitespace goes first: it is never part of any of these ids, and a padded
// reference (" ${VAR} ") would otherwise fail the whole-value test and be
// silently case-mangled into something that can never resolve.
func (c *HumanContact) Normalize() {
	for _, a := range c.all() {
		v := strings.TrimSpace(a.value)
		if a.lowercase {
			if _, isRef := envref.Whole(v); !isRef {
				v = strings.ToLower(v)
			}
		}
		a.set(v)
	}
}

// Validate rejects a value that embeds a ${VAR} reference inside a longer
// string.
//
// Such a value is neither a literal id nor a reference: resolution
// substitutes embedded references too, so it would register a mangled
// identity matching nobody. "${A}${B}" is embedded for the same reason.
//
// The trigger is any "${" rather than [envref.Has], deliberately: "${1}" is
// left alone by the resolver and would register verbatim as somebody's id.
// No account id here contains a brace, so the broader read costs nothing.
func (c *HumanContact) Validate() error {
	return joinFieldErrors(c.faults())
}

// faults is [HumanContact.Validate] with each failure attached to the
// identity field it is about, relative to the seat that carries the contact.
func (c *HumanContact) faults() []fieldError {
	var out []fieldError
	for _, a := range c.all() {
		v := strings.TrimSpace(a.value)
		if !strings.Contains(v, "${") {
			continue
		}
		if _, isRef := envref.Whole(v); !isRef {
			out = append(out, fieldError{
				field: a.path,
				err:   fmt.Errorf("contact.%s: %w: %q", a.key, ErrEmbeddedEnvRef, v),
			})
		}
	}
	return out
}

// IsEmpty reports whether no identity is declared. A ${VAR} reference
// counts as declared — it is an identity the operator has committed to,
// resolved at use time — so a seat whose ids all live in the environment is
// still reachable.
func (c *HumanContact) IsEmpty() bool { return len(c.all()) == 0 }

// Has reports whether the contact has an account under key ([Identity.Key]), one
// that is still a ${VAR} reference among them.
func (c *HumanContact) Has(key string) bool {
	return slices.ContainsFunc(c.all(), func(a contactAccount) bool { return a.key == key })
}

// Identities returns the declared (transport, external id) pairs exactly as
// configured — values may still be unresolved ${VAR} references. An account at a
// connection nobody can say anything of is none ([HumanContact.Accounts]).
//
// Anything feeding routing, registration, prompts or mention markup wants
// [HumanContact.ResolvedIdentities] instead; this is for showing an
// operator what their config says.
func (c *HumanContact) Identities() []Identity {
	var out []Identity
	for _, a := range c.all() {
		out = append(out, a.identities(a.value)...)
	}
	return out
}

// ResolvedIdentities returns the pairs ready to consume: every ${VAR}
// reference resolved through lookup, then lowercased for the
// case-normalised transports. A nil lookup reads the process environment.
//
// An identity whose reference does not resolve is OMITTED. The raw ${VAR}
// text would poison registration, prompts and mention markup with a string
// nothing could match, surfacing as a person who never gets mentioned rather
// than a missing variable.
//
// The lookup is a parameter because the environment is this model's one
// ambient input, and ambient inputs make a test suite serial.
func (c *HumanContact) ResolvedIdentities(lookup EnvLookup) []Identity {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	var out []Identity
	for _, a := range c.all() {
		resolved := strings.TrimSpace(a.value)
		if name, isRef := envref.Whole(resolved); isRef {
			v, ok := lookup(name)
			if !ok {
				continue
			}
			resolved = strings.TrimSpace(v)
		}
		if resolved == "" {
			continue
		}
		if a.lowercase {
			resolved = strings.ToLower(resolved)
		}
		out = append(out, a.identities(resolved)...)
	}
	return out
}

// SlackIdentity is a seat's own Slack app: the signing secret its transport
// verifies inbound deliveries with, and the bot token it resolves the seat's
// own Slack identity from. Each agent has its own app, which is what makes an
// agent's messages come from that agent rather than from a shared company
// bot.
//
// These drive the TRANSPORT only. The Slack tool server is a separate MCP
// entry, and its bot token is named again under mcp_env.slack — two
// consumers, one secret, named twice on purpose so an operator can split
// them. The engine's own transport posts no message: every message an agent
// sends is the MCP server's call on this same token, which is also why
// nothing here names a channel.
type SlackIdentity struct {
	BotToken      string `yaml:"bot_token,omitempty" json:"bot_token,omitempty"`
	SigningSecret string `yaml:"signing_secret,omitempty" json:"signing_secret,omitempty"`
}

// IsZero reports an unconfigured Slack identity.
func (s SlackIdentity) IsZero() bool { return s == SlackIdentity{} }

// GitHubApp is a seat's own GitHub App, as the running company holds it.
//
// ONE APP PER AGENT: an app has exactly one bot identity, derived from its
// slug, and nothing varies the author. Agents sharing one would act as one
// account, and an @mention could no longer say which agent is meant.
//
// THE APP ITSELF IS WRITTEN BY THE ENGINE, what it may do by a person: GitHub
// returns its id, slug, key and webhook secret exactly once, at manifest
// conversion. Enabled, Permissions and Repos are the seat's settings.
//
// HOW MUCH IT MAY DO IS [GitHubApp.Permissions], in GitHub's terms, carried by
// every token and narrowed to Repos. [Role.CodeAccess] is Gitlet's alone.
type GitHubApp struct {
	// Enabled is the seat's stored on or off. Off suspends the installation
	// and keeps the app (D1), and an off seat is issued no token.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`

	// Permissions are the App permissions this seat's tokens carry, by
	// GitHub's key, each `read` or `write`; a key left out is No access.
	Permissions map[string]string `yaml:"permissions,omitempty" json:"permissions,omitempty"`

	// Repos are the repositories this seat works in, as owner/name. Empty
	// means every repository the installation covers, which is what the
	// operator chose when they installed the app.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`

	// AppID and AppSlug are the app GitHub created. The SLUG is what the
	// bot's login derives from, so it is what an @mention resolves through.
	AppID   int64  `yaml:"app_id,omitempty" json:"app_id,omitempty"`
	AppSlug string `yaml:"app_slug,omitempty" json:"app_slug,omitempty"`

	// InstallationID is the installation of that app on the organization.
	// SEPARATE FROM THE APP, because creating one and installing it are two
	// acts by a person and the second can be a day after the first.
	InstallationID int64 `yaml:"installation_id,omitempty" json:"installation_id,omitempty"`

	// PrivateKey and WebhookSecret are `${VAR}` POINTERS at the company's
	// secret store, never values. GitHub returns each once and reissues neither.
	//
	// THE WEBHOOK SECRET IS THE APP'S OWN, which is why it is here rather
	// than read off `integrations.github`: that one belongs to a different
	// app, or to no app at all in a company that only ever created
	// per-agent ones, and verifying against it refused every delivery from
	// every agent while GitHub's own hook page showed the app healthy.
	PrivateKey    string `yaml:"private_key,omitempty" json:"private_key,omitempty"`
	WebhookSecret string `yaml:"webhook_secret,omitempty" json:"webhook_secret,omitempty"`
}

// Held reports a seat whose app exists and is installed, which is the only
// state its credentials can be minted from.
func (g *GitHubApp) Held() bool {
	return g != nil && g.AppID != 0 && g.InstallationID != 0 &&
		strings.TrimSpace(g.PrivateKey) != ""
}

// RoleSandboxMCP is which of the seat's MCP servers the harness gets.
//
// Scoping is at the SERVER level only, and that is a platform fact rather
// than a simplification: OpenCode has no per-tool allowlist flag and Claude
// Code runs headless with permissions bypassed, so a curated tool list
// could not be enforced uniformly. Each platform gets the servers it is
// given.
type RoleSandboxMCP struct {
	Servers []string `yaml:"servers,omitempty" json:"servers,omitempty"`
}

// SandboxSetupStep is one provisioning step as the running seat holds it.
//
// THE VALUES ARE VERBATIM, `${VAR}` references included, and each is read
// where it is used, at LAUNCH: the env is expanded with the rest of the
// sandbox environment, and a file's body is read as CONTENT
// ([secrets.ReadContent]) — the value a whole `${VAR}` names, or the body as
// written. Resolving them here as well would double-resolve and silently
// mangle any secret whose real value contains a literal `${...}`. Commands and
// Brief are never resolved by the engine: a command runs through the box's own
// shell, which expands its `$VAR`s from the run environment, and a brief is
// agent-facing prose, into which substituting engine-host environment would
// be surprising at best.
type SandboxSetupStep struct {
	// Name identifies the step in logs and in setup-failure errors.
	Name string `yaml:"name" json:"name"`

	// Files are written into the box before Commands run.
	//
	// CONTENT, not a setting: a body is read whole at launch
	// ([secrets.ReadContent]), because a `${…}` inside a script or an
	// .npmrc is that file's own syntax and nothing on the way to the box
	// ever expands it.
	Files map[string]string `yaml:"files,omitempty" json:"files,omitempty"`

	// Commands run in order after the files land. A non-zero exit fails
	// the whole acquisition — the harness's brief promises this
	// environment, so a partially provisioned box must never reach a run.
	Commands []string `yaml:"commands,omitempty" json:"commands,omitempty"`

	// Env is merged into the harness's run environment.
	Env map[string]string `yaml:"env,omitempty" json:"env,omitempty"`

	// OptionalKeys names the keys of Env and the paths of Files whose value
	// may resolve to nothing at launch: such a variable is left out of the
	// run and such a file unwritten quietly, where any other one that
	// resolves to nothing is left out and logged as a gap.
	OptionalKeys []string `yaml:"optional_keys,omitempty" json:"optional_keys,omitempty"`

	// Brief is the paragraph handed to the harness: what this step
	// made TRUE about its box.
	Brief string `yaml:"brief,omitempty" json:"brief,omitempty"`

	// TimeoutSeconds is how long each of this step's commands may run.
	// Provisioning is not a control-plane call: without its own budget
	// these inherit a timeout sized for a mkdir, and any real step is
	// killed and fails the acquisition. Unset takes
	// [DefaultSetupTimeoutSeconds] — see [SetupTimeout].
	TimeoutSeconds float64 `yaml:"timeout_seconds,omitempty" json:"timeout_seconds,omitempty"`

	// EveryBox runs the step in every box, never into a container box's
	// cached home.
	EveryBox bool `yaml:"every_box,omitempty" json:"every_box,omitempty"`
}

// DefaultSetupTimeoutSeconds gives a provisioning command room for a
// dependency install or a cold image pull, which is what these steps
// actually do.
const DefaultSetupTimeoutSeconds = 300.0

// SetupTimeout is how long a provisioning command may run, given what the
// document said.
//
// ONE HOME FOR THE RULE, here rather than on either step type, because BOTH
// kinds of setup step answer it — the provider-wide ones a `providers.sandbox`
// block declares and the per-seat ones a seat's own sandbox block does — and the
// validator that refuses a negative value quotes the same number. Written
// once per type it is three copies of "unset means five minutes", which is
// exactly the shape that drifts.
func SetupTimeout(declared float64) float64 {
	if declared <= 0 {
		return DefaultSetupTimeoutSeconds
	}
	return declared
}

// RoleSandbox is what this seat's EXECUTOR BOX reads beyond the engine-wide
// catalogue: its own provisioning, environment and tool servers, how long a
// box blocked on a person stays paused, how many agentic rounds one run may
// take, how many of its runs hold it at once and whether it has a browser.
// Absent means the seat's box reads only the engine-wide settings.
//
// NOT A GATE, and nothing here places the box: every agent seat's executor
// runs as its harness's own run, in the cell the launching providers.llm entry
// names (its `run_in`, else providers.sandbox.default_run_in), on that entry's
// own harness. What is left is what differs from one seat's work to another's,
// which is why it stays on the seat.
type RoleSandbox struct {
	// PauseTTLSeconds bounds how long this seat's box, blocked on a
	// person's answer, stays paused before it is reaped and re-seeded.
	//
	// A POINTER, because there are three states and a float64 has two:
	// UNSET inherits the provider default, an explicit 0 means never pause.
	// A plain number would read an unset field as "never pause", so every
	// seat that said nothing would lose its checkout the moment a harness
	// asked a question.
	PauseTTLSeconds *float64 `yaml:"pause_ttl_seconds,omitempty" json:"pause_ttl_seconds,omitempty"`

	// Setup is this seat's OWN provisioning, applied after the engine-wide
	// steps: files written into the box, commands run over them, the env
	// they contribute and the paragraph the harness is told about
	// what they made true.
	//
	// HERE FOR THE REASON MaxTurns IS: read off the document beside the
	// running seat, a seat's own provisioning is one walk away from being
	// skipped — and a box that silently skipped its setup is one whose
	// harness was promised an environment it does not have.
	Setup []SandboxSetupStep `yaml:"setup,omitempty" json:"setup,omitempty"`

	// MaxTurns caps the agentic ROUNDS one of this seat's executor runs may
	// take. Unset inherits the provider default; ZERO IS UNCAPPED, which
	// is why it is a pointer — a seat that deliberately runs without a
	// round cap and a seat that said nothing are different settings, and
	// a plain int cannot tell them apart.
	//
	// It was in NEITHER half until this conversion carried it: the config
	// type declared it, the runtime seat did not, and the engine read it
	// off the document — so the moment a stored revision stopped carrying
	// seats, every seat's cap silently became the provider default. That
	// is the exact failure the seat partition gate exists to make loud,
	// one layer up from where the gate can see.
	MaxTurns *int `yaml:"max_turns,omitempty" json:"max_turns,omitempty"`

	// HoldCheckSeconds is how often this seat's agent is asked again whether to
	// keep a run open for what its finished turn left running. Unset inherits
	// the provider default.
	HoldCheckSeconds *int `yaml:"hold_check_seconds,omitempty" json:"hold_check_seconds,omitempty"`

	// MaxConcurrentRuns caps how many of this seat's executor runs hold it at
	// once, at most one per conversation; read through
	// [RoleSandbox.ConcurrentRuns], which answers for unset.
	MaxConcurrentRuns *int `yaml:"max_concurrent_runs,omitempty" json:"max_concurrent_runs,omitempty"`

	// Concurrency is how the seat uses the room it has for another run; read
	// through [RoleSandbox.DecidesIntake].
	Concurrency RunConcurrency `yaml:"concurrency,omitempty" json:"concurrency,omitempty"`

	MCP RoleSandboxMCP `yaml:"mcp,omitempty" json:"mcp,omitzero"`

	// Env is injected into this seat's executor run. External service
	// tokens are DECLARED here (GITHUB_TOKEN for the git-auth recipe, a
	// private-registry token, a test DATABASE_URL): the engine names no
	// tool-specific variable of its own, and only LLM credentials derive
	// automatically.
	Env map[string]string `yaml:"env,omitempty" json:"env,omitempty"`

	// OptionalKeys names the keys of Env whose value may resolve to nothing
	// at launch: such a key is left out of the run quietly, where any other
	// key that resolves to nothing is left out and logged as a gap.
	OptionalKeys []string `yaml:"optional_keys,omitempty" json:"optional_keys,omitempty"`

	// Browser gives the seat's executor a headless Chromium in its box
	// (internal/browser's package doc, "A seat's browser").
	Browser bool `yaml:"browser,omitempty" json:"browser,omitempty"`
}

// DefaultMaxConcurrentRuns is the runs a [ConcurrencyFixed] seat that names no
// sandbox.max_concurrent_runs holds at once (ADR-0169). TWO: a second run keeps
// a busy seat answering an unrelated request without a second seat, while a
// seat at rest holds no box, so a run that never starts spends nothing; a third
// would charge a third launch floor against the seat's budget, and nothing asks
// such a seat whether that is worth it.
const DefaultMaxConcurrentRuns = 2

// ConcurrentRuns is how many of the seat's executor runs may hold it at once: its
// max_concurrent_runs, or [DefaultMaxConcurrentRuns] where it names none. limited is
// false, and runs zero, for a seat that names none and decides for itself what it takes
// on: its node's room and its own choice hold it back, and no number does. Nil-safe, so
// a seat with no sandbox block reads the default.
func (s *RoleSandbox) ConcurrentRuns() (runs int, limited bool) {
	switch {
	case s != nil && s.MaxConcurrentRuns != nil && *s.MaxConcurrentRuns >= 1:
		return *s.MaxConcurrentRuns, true
	case s.DecidesIntake():
		return 0, false
	}
	return DefaultMaxConcurrentRuns, true
}

// RunConcurrency is how a seat uses the room it has for another run, below
// [RoleSandbox.ConcurrentRuns] where a number limits it, for work related to none of
// those it has.
type RunConcurrency string

const (
	// ConcurrencyFixed starts another run whenever there is room. Empty is it.
	ConcurrencyFixed RunConcurrency = "fixed"
	// ConcurrencyAuto has the seat decide, while one of its runs works,
	// whether to take each new piece of work on now, or in one of those runs
	// (internal/engine's intake, ADR-0169).
	ConcurrencyAuto RunConcurrency = "auto"
)

// RunConcurrencies is the closed set.
var RunConcurrencies = []RunConcurrency{ConcurrencyFixed, ConcurrencyAuto}

// Valid reports whether c is one of [RunConcurrencies].
func (c RunConcurrency) Valid() bool { return slices.Contains(RunConcurrencies, c) }

// DecidesIntake reports whether the seat decides for itself what it takes on
// while one of its runs works ([ConcurrencyAuto]). Nil-safe: a seat with no
// sandbox block does not.
func (s *RoleSandbox) DecidesIntake() bool { return s != nil && s.Concurrency == ConcurrencyAuto }

// MaxTitleLen bounds a seat's [Role.Title], in characters. A title shares one
// roster line with the name and handle in every lead's prompt; the longest a
// company writes ("Senior Staff Site Reliability Engineer, Platform
// Infrastructure") is about 65, and 100 leaves room without letting one row
// spend a lead's roster allowance.
const MaxTitleLen = 100

// Role is a SEAT in the org chart, held by an AI agent or a human.
//
// Each Role is one individual with its own identity, expertise and
// position. Agent seats map 1:1 to a running instance — they are not
// interchangeable. Human seats sit in the same hierarchy (manages, unit
// lead, rosters, lookup, escalation) and are never spawned.
//
// A Role is used by pointer everywhere: normalisation mutates it (a lead
// gains manages entries, a seat inherits its unit's MCP credentials) and
// callers compare seats by identity, so a copy would be a different seat
// that looks the same.
type Role struct {
	// Name is DISPLAY, plus the source of the derived handle when the seat
	// declares none. Nothing in the document resolves a seat by it — a
	// unit's `lead:` and every `manages:` entry are handles — so renaming a
	// seat moves nothing that points at it. What still reads it is prose: a
	// roster row, and a colleague a model addresses by the name it
	// remembers.
	Name string `yaml:"name" json:"name"`

	// Title is what the seat DOES, in a person's words ("Software Engineer",
	// "Founder"), so the name can be anything ("Ada", "Captain Biscuit").
	// Empty means the name says it. Prose like the name: it renders beside
	// the name wherever the seat is introduced, and a colleague lookup
	// matches it, but nothing references a seat by it.
	Title string   `yaml:"title,omitempty" json:"title,omitempty"`
	Kind  RoleKind `yaml:"kind,omitempty" json:"kind,omitempty"`

	// Contact is the external identities of a HUMAN seat. Nil on an agent
	// seat, and OPTIONAL on a human one: a person reached only through the
	// dashboard is bound to the seat in the identity directory and has no
	// chat account to name here. A human seat with none is a legitimate
	// seat nobody can @-mention on a vendor chat surface, which the
	// company's warnings report there rather than validation refusing it.
	Contact *HumanContact `yaml:"contact,omitempty" json:"contact,omitempty"`

	// Availability is a free-text note for a human seat, rendered into
	// rosters and colleague lookups: "CET business hours; replies within
	// ~4h". It is what sets a report's expectations before it waits.
	Availability string `yaml:"availability,omitempty" json:"availability,omitempty"`

	// DeclaredHandle is the operator's explicit handle override, empty when
	// the handle is derived from the name. Read [Role.Handle] instead —
	// this field is the config, not the identity.
	DeclaredHandle string `yaml:"handle,omitempty" json:"handle,omitempty"`

	// Email is the seat's address AS WRITTEN in the company document: a
	// literal, or a `${VAR}` reference to one. Anything that MATCHES on it
	// reads [Role.ResolvedEmail].
	Email string `yaml:"email,omitempty" json:"email,omitempty"`

	// UnitRef is a SOFT reference, by unit KEY ([Unit.Key]), to the unit
	// this seat belongs to, used when the seat is declared at the org root
	// rather than nested inside the unit — which is how the per-entity
	// config API adds one. [Organization.Normalize] moves such a seat into
	// the keyed unit so that everything downstream can treat it as
	// unit-scoped; without the move it would miss the unit's MCP
	// inheritance and be invisible to the unit lead. Empty for a genuinely
	// org-wide seat.
	UnitRef string `yaml:"unit,omitempty" json:"unit,omitempty"`

	Goal             string   `yaml:"goal,omitempty" json:"goal,omitempty"`
	Backstory        string   `yaml:"backstory,omitempty" json:"backstory,omitempty"`
	Responsibilities []string `yaml:"responsibilities,omitempty" json:"responsibilities,omitempty"`

	// Manages is the HANDLES of the seats this one manages. An entry that is
	// a UNIT KEY expands to every seat handle in it, descendants included,
	// except this seat itself (see [Organization.Normalize]). Read after
	// normalisation, every entry is a seat handle bar one that was neither a
	// handle nor a unit key: that entry is kept verbatim, because the seat
	// it names may not have been added yet, and
	// [Organization.DanglingRefs] reports it.
	Manages []string `yaml:"manages,omitempty" json:"manages,omitempty"`

	// AutoManaged is the handles [Organization.Normalize] added to Manages
	// because this seat leads their unit and nobody else in it manages them,
	// in the order they were added. Every one of them is also in Manages.
	//
	// Recorded because nothing else can tell them apart afterwards: once
	// normalized, an entry the operator wrote and one the lead gained read
	// identically, and a chart that shows a person which reports they wrote
	// and which the engine derived needs the difference. Not part of the
	// wire form: it is derived, and a caller building a Role leaves it empty.
	AutoManaged []string `yaml:"-" json:"-"`

	// UnitKeys is the key of the unit this seat sits in, then the key of each
	// unit enclosing that one, outward to the top, as [Organization.Normalize]
	// placed it; empty for a seat at the root. Derived, and not part of the
	// wire form: it is what an MCP server's grant to a unit is decided from,
	// since a grant to a unit reaches the seats beneath it at any depth.
	UnitKeys []string `yaml:"-" json:"-"`

	// AccessLanes is every integration lane this agent seat is on at
	// (`roles[].integrations.<lane>.enabled`), sorted. Set where the config
	// layer builds the organization, because the lanes are written on the
	// authored seat; derived, and not part of the wire form. It is what a
	// tool server bound to a vendor's per-seat credential is granted by.
	AccessLanes []string `yaml:"-" json:"-"`

	BehavioralGuidelines []string `yaml:"behavioral_guidelines,omitempty" json:"behavioral_guidelines,omitempty"`

	// TokenBudget caps this seat's spend per calendar window; a window it
	// does not name is uncapped, and the company's own ceilings apply on
	// top of it.
	TokenBudget TokenCeilings `yaml:"token_budget,omitempty" json:"token_budget,omitempty"`

	// LLM is the provider chain used when a phase does not name its own.
	LLM ProviderKeys `yaml:"llm,omitempty" json:"llm,omitzero"`

	// The per-phase chains. Each falls back to LLM when unset.
	LLMReview ProviderKeys `yaml:"llm_review,omitempty" json:"llm_review,omitzero"`
	// LLMIntake decides whether a seat set to `sandbox.concurrency: auto` takes
	// new work on while one of its runs works, and in which run (ADR-0169): one
	// bounded call that names a label, so a fast model too.
	LLMIntake ProviderKeys `yaml:"llm_intake,omitempty" json:"llm_intake,omitzero"`

	MCPEnv MCPEnv `yaml:"mcp_env,omitempty" json:"mcp_env,omitempty"`

	// MCPLimits is this seat's own limits on MCP servers, as written: a
	// server turned off, a tool held to approve or blocked ([MCPLimits]).
	MCPLimits MCPLimits `yaml:"mcp_limits,omitempty" json:"mcp_limits,omitempty"`

	// Limits is what this agent seat's own `mcp_limits` and every enclosing
	// unit's hold it to, per server, the strictest of them
	// ([Organization.Normalize]); nil for a human seat and for a seat nothing
	// limits. Derived, and not part of the wire form: read it through
	// [Role.LimitOn].
	Limits map[string]ServerLimit `yaml:"-" json:"-"`

	// Sandbox is what this seat's executor box reads beyond the
	// engine-wide catalogue; nil means it reads only that.
	Sandbox *RoleSandbox `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`

	// Placement constrains which nodes may run this seat; the zero value is
	// anywhere.
	//
	// It is a constraint on the fleet, not a schedule: the seat is claimed by
	// whichever eligible node reaches it first, and a node that stops matching
	// hands it back at the next turn boundary. A set no live node satisfies
	// leaves the seat unserved, and the engine reports that rather than
	// widening the constraint the operator set.
	//
	// An agent seat's alone: a human seat is never claimed, so [Role.Validate]
	// refuses it there.
	Placement placement.SeatPlacement `yaml:"placement,omitempty" json:"placement,omitzero"`

	Slack SlackIdentity `yaml:"slack,omitempty" json:"slack,omitzero"`

	// GitHub is this seat's own GitHub App, beside its chat identity: an
	// agent acts as ITSELF at the code host, and the app says which account.
	//
	// It lives on the runtime seat because the company DOCUMENT no longer
	// carries seats: a fact about a seat kept elsewhere is invisible to the
	// running company (the bot-login registry, missing-app report and webhook
	// secret index would each see no apps).
	//
	// A POINTER, because an absent block and an empty one differ: nil is a
	// seat with no app yet; a block whose app is not installed is a real,
	// reportable half-built record. See [GitHubApp.Held].
	GitHub *GitHubApp `yaml:"github,omitempty" json:"github,omitempty"`

	// Project and Space are this seat's tracker and knowledge IDENTITY:
	// where inbound activity with no better recipient routes, and where the
	// seat files its work. Meaningful for a root-level seat; for a
	// unit-nested one the unit carries it. They are authored at the top of
	// the seat rather than under `integrations:`, because each names a
	// container on whichever backend the company runs rather than an
	// identity at one vendor.
	//
	// Neither is an MCP credential, and neither scopes what the seat can
	// READ — read scope is org-wide, on the Organization.
	Project string `yaml:"project,omitempty" json:"project,omitempty"`
	Space   string `yaml:"space,omitempty" json:"space,omitempty"`

	// CodeAccess is the seat's `role.code.access` as written — read_only,
	// review or full_access — or empty where the document says nothing.
	//
	// GITLET'S TIER ALONE: it caps what the seat may do on Gitlet and reaches
	// nothing at a vendor; GitHub reads role.integrations.github.permissions.
	//
	// WHAT WAS WRITTEN, never a default: Gitlet reads silence as read_only
	// through its one reading (config.RoleCode.AccessOrDefault), so a default
	// here would be a second statement of it. What a seat may DO is that
	// reading, never this field read bare.
	CodeAccess string `yaml:"code_access,omitempty" json:"code_access,omitempty"`

	// HealthTools is the seat's `role.health_tools`: whether its role carries
	// the health grant (internal/authz's SeatGrantHealth), which admits this
	// agent to the fleet_health and code_status tools — an administrator's
	// reads of the deployment — and which its surfaces offer it for that
	// reason; the same grant is who an alarm's transition wakes
	// (internal/alarmwake). False is no grant, the default: a seat never holds
	// admin, and the deployment's health is given to a seat only by name.
	//
	// AN AGENT SEAT'S ALONE, refused on a human seat by the config layer as an
	// admission rule (internal/config, validateHumanSeatGrants): a person is
	// decided by their own permissions, so a grant on their seat would read
	// as live and do nothing.
	HealthTools bool `yaml:"health_tools,omitempty" json:"health_tools,omitempty"`

	// SSHLevel is the seat's SSH level where its `integrations.ssh` block is
	// on and names a host: "read" or "operate", which internal/authz's SSH
	// grants admit to ssh_read and ssh_operate. Empty is no grant.
	SSHLevel string `yaml:"ssh_level,omitempty" json:"ssh_level,omitempty"`

	// GrowthLevels is the seat's level on each growth lane it is on at, by
	// the lane's kind ("read", "operate" or "administer"), which
	// internal/authz's growth grants admit to that product's tools. A lane
	// that is off is absent.
	GrowthLevels map[string]string `yaml:"growth_levels,omitempty" json:"growth_levels,omitempty"`

	// Delegate is whether an enabled delegation rule names this agent seat a
	// delegate, which internal/authz's delegate grant admits to
	// review_delegated (ADR-0125). False is no grant.
	Delegate bool `yaml:"delegate,omitempty" json:"delegate,omitempty"`

	// Schedules are this seat's own recurring work; each fires a task into
	// this seat's inbox on its cron expression.
	Schedules []Schedule `yaml:"schedules,omitempty" json:"schedules,omitempty"`
}

// IsHuman reports whether a human holds this seat.
func (r *Role) IsHuman() bool { return r.Kind == KindHuman }

// EffectiveKind is this seat's kind with the document's default resolved.
//
// AN EMPTY KIND IS AN AGENT SEAT, which makes `kind:` optional in a file;
// [Role.IsHuman] already reads it so.
//
// A STORED ROW IS DIFFERENT: its kind is a closed set, so "" would be a value
// nothing recognises, and "agent, unstated" versus "unknown" is invisible in
// a file but load bearing in a table. Whatever writes a row resolves it here
// rather than deciding for itself.
func (r *Role) EffectiveKind() RoleKind {
	if r == nil || r.Kind == "" {
		return KindAgent
	}
	return r.Kind
}

// IsAgent reports whether an AI agent holds this seat — the case an unset
// kind means. Validate rejects any other kind, so these two are total.
func (r *Role) IsAgent() bool { return !r.IsHuman() }

// Handle is the canonical identity for this seat: the explicit handle if
// the operator set one, otherwise the slugified name.
//
// Everything that names a seat outside the org model goes through here —
// inbox topics, plus-addressed email, external-id registration, the derived
// agent id — so a caller reading the raw field would be identifying a
// different seat from the one the engine runs.
//
// IT IS IMMUTABLE in the company document (ADR-0013): every stored seat
// carries it ([config.MintIdentities]), and a document that changes it has
// removed one seat and created another — a new agent id, an empty mailbox
// and an empty memory.
func (r *Role) Handle() string {
	if r.DeclaredHandle != "" {
		return r.DeclaredHandle
	}
	return Slugify(r.Name)
}

// ResolvedEmail is the address this seat declares, ready to match on: a whole
// `${VAR}` reference resolved through lookup, a literal trimmed, and "" when
// the seat has none or its reference does not resolve. A nil lookup reads the
// process environment, as [HumanContact.ResolvedIdentities] does.
//
// A REFERENCE IS AN ORDINARY CASE: a company keeping addresses out of its
// document writes one per seat. Used as written, no vendor payload can carry
// it, the failure [HumanContact.ResolvedIdentities] names for a contact id.
//
// NOT FOLDED. The form an address is compared in is [iam.NormalizeEmail]'s,
// and a caller that compares folds both sides with it; this is the value a
// person would read back.
func (r *Role) ResolvedEmail(lookup EnvLookup) string {
	if r == nil {
		return ""
	}
	raw := strings.TrimSpace(r.Email)
	name, isRef := envref.Whole(raw)
	if !isRef {
		return raw
	}
	if lookup == nil {
		lookup = os.LookupEnv
	}
	v, ok := lookup(name)
	if !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

// humanForbidden is the runtime-only surface a human seat must not carry,
// in the order an error reports it. Human seats are never spawned or
// claimed, so each would be config that looks live and does nothing.
//
// The names are the keys an operator WROTE ([fieldOf] makes the name the
// refusal's field): chat apps under `integrations:`, `project` and `space`
// top-level.
//
// [Role.CodeAccess] and [Role.GitHub] are refused on a human seat by the
// config layer as an ADMISSION rule, not here: nothing running depends on
// either, so a stored revision carrying one must still apply, and a later
// build may relax the rule without refusing what its newer peer admitted.
func (r *Role) humanForbidden() []string {
	fields := []struct {
		name string
		set  bool
	}{
		{"llm", len(r.LLM) > 0},
		{"llm_review", len(r.LLMReview) > 0},
		{"llm_intake", len(r.LLMIntake) > 0},
		{"sandbox", r.Sandbox != nil},
		{"token_budget", len(r.TokenBudget) > 0},
		{"schedules", len(r.Schedules) > 0},
		{"placement", !r.Placement.IsAnywhere()},
		{"integrations.slack", !r.Slack.IsZero()},
		{"project", r.Project != ""},
		{"space", r.Space != ""},
		{"mcp_env", len(r.MCPEnv) > 0},
		{"mcp_limits", len(r.MCPLimits) > 0},
		{"behavioral_guidelines", len(r.BehavioralGuidelines) > 0},
	}
	var out []string
	for _, f := range fields {
		if f.set {
			out = append(out, f.name)
		}
	}
	return out
}

// Validate reports every rule this seat breaks, joined. Each is a
// [SeatError] naming this seat and the field the rule is about.
//
// It reports ALL of them rather than the first: a config author fixing one
// field at a time through a validate-edit loop pays a round trip per
// mistake, and the mistakes here are usually made together.
func (r *Role) Validate() error {
	var errs []error
	add := func(field []any, err error) {
		errs = append(errs, &SeatError{Seat: r, Field: field, Err: err})
	}
	name := strings.TrimSpace(r.Name)
	if name == "" {
		add([]any{"name"}, fmt.Errorf("role: %w", ErrMissingName))
	}

	switch r.Kind {
	case "", KindAgent, KindHuman:
	default:
		add([]any{"kind"}, fmt.Errorf("role %q: %w: %q (want agent or human)", name, ErrUnknownKind, r.Kind))
	}

	switch {
	case r.DeclaredHandle != "" && !ValidHandle(r.DeclaredHandle):
		suggestion := Slugify(r.DeclaredHandle)
		if suggestion == "" {
			suggestion = "my-handle"
		}
		add([]any{"handle"}, fmt.Errorf(
			"role %q: %w: %q — e.g. %q",
			name, ErrInvalidHandle, r.DeclaredHandle, suggestion))
	case name != "" && r.Handle() == "":
		// A name of nothing but punctuation slugifies to nothing, and a
		// seat with no handle derives no agent id and owns no inbox — it
		// would sit in the org looking fine and never receive anything.
		// Reported at the name, which is what yields nothing.
		add([]any{"name"}, fmt.Errorf(
			"role %q: %w: the name yields no handle, so set one explicitly",
			name, ErrInvalidHandle))
	case name != "" && r.DeclaredHandle == "" && !ValidHandle(r.Handle()):
		// A HANDLE DERIVED FROM A LONG NAME is the one way a slug fails the
		// grammar: it is past the width every handle shares. Reported at the
		// name, which is what the author typed, rather than at a handle
		// nobody did.
		add([]any{"name"}, fmt.Errorf(
			"role %q: %w: the name yields the handle %q, which is %d bytes "+
				"and the limit is %d — set a shorter handle explicitly",
			name, ErrInvalidHandle, r.Handle(), len(r.Handle()), iam.MaxLogin))
	case iam.IsEngineName(r.DeclaredHandle):
		add([]any{"handle"}, fmt.Errorf("role %q: %w: %q is %s; set another handle",
			name, ErrReservedHandle, r.DeclaredHandle, words.Or(iam.EngineNames())))
	case name != "" && r.DeclaredHandle == "" && iam.IsEngineName(r.Handle()):
		// Reported at the name, which is what the author typed.
		add([]any{"name"}, fmt.Errorf("role %q: %w: the name yields the handle %q, "+
			"which is %s; set another handle explicitly",
			name, ErrReservedHandle, r.Handle(), words.Or(iam.EngineNames())))
	}

	if why := titleFault(r.Title); why != "" {
		add([]any{"title"}, fmt.Errorf("role %q: %w: %s", name, ErrInvalidTitle, why))
	}

	errs = append(errs, r.fieldFaults(name)...)
	return errors.Join(errs...)
}

// titleFault is what is wrong with a title, or "" when nothing is; an empty
// title is none, which is valid.
func titleFault(title string) string {
	switch {
	case title == "":
		return ""
	case strings.TrimSpace(title) == "":
		return "it is blank; write what the seat does, or leave title out"
	case strings.ContainsFunc(title, breaksTheLine):
		return "it holds a line break or another control character; keep it to one line"
	case utf8.RuneCountInString(title) > MaxTitleLen:
		return fmt.Sprintf("it is %d characters and the limit is %d; shorten it",
			utf8.RuneCountInString(title), MaxTitleLen)
	}
	return ""
}

// breaksTheLine is a control character or one of Unicode's line and paragraph
// separators, which break a line as a newline does but are not controls.
func breaksTheLine(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Zl, unicode.Zp) }

// fieldFaults is every rule about what the seat carries beside its name and
// handle: the fields a seat of the other kind may not carry, the contact's own,
// the schedules' and the token ceilings'.
func (r *Role) fieldFaults(name string) []error {
	var errs []error
	add := func(field []any, err error) {
		errs = append(errs, &SeatError{Seat: r, Field: field, Err: err})
	}
	if r.IsHuman() {
		if offending := r.humanForbidden(); len(offending) > 0 {
			add(fieldOf(offending), fmt.Errorf(
				"role %q: %w: %s",
				name, ErrHumanSeatField, strings.Join(offending, ", ")))
		}
	} else {
		var humanOnly []string
		if r.Contact != nil {
			humanOnly = append(humanOnly, "contact")
		}
		if r.Availability != "" {
			humanOnly = append(humanOnly, "availability")
		}
		if len(humanOnly) > 0 {
			add(fieldOf(humanOnly), fmt.Errorf(
				"role %q: %w: %s (did you mean kind: human?)",
				name, ErrAgentSeatField, strings.Join(humanOnly, ", ")))
		}
		// EVERY CEILING IS ONE, at the key to change. An agent seat only:
		// a human seat's whole `token_budget` is refused above, and a
		// fault inside a key that has to go anyway is advice nobody needs.
		for _, f := range r.TokenBudget.Faults() {
			add([]any{"token_budget", string(f.Window)},
				fmt.Errorf("role %q: %w", name, f))
		}
	}

	for _, f := range r.Contact.faults() {
		add(f.field, fmt.Errorf("role %q: %w", name, f.err))
	}
	for _, f := range validateSchedules(fmt.Sprintf("role %q", name), r.Schedules) {
		add(f.field, f.err)
	}
	return errs
}

// fieldOf is where a rule about these authored fields is reported: at the
// field itself when there is exactly one, and at the seat when there are
// several, since one message names them all and belongs to none of them
// alone. A name is dotted field names (integrations.slack), never a map key.
func fieldOf(names []string) []any {
	if len(names) != 1 {
		return nil
	}
	parts := strings.Split(names[0], ".")
	out := make([]any, len(parts))
	for i, part := range parts {
		out[i] = part
	}
	return out
}
