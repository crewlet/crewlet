// Package seataccess is the shared contract for what each agent seat may do at
// each third-party app the engine manages accounts on, and the reconcile that
// holds the vendor to it.
//
// # Why a contract of its own
//
// Five vendor packages create an account per agent: Datadog, GitLab, Atlassian
// (for Jira and Confluence), Slack and GitHub. Before this package
// each decided on its own whether a seat was "on" (by finding a `${VAR}` in the
// seat's `mcp_env`), what it could do (one company-wide role), and what to do
// when the vendor disagreed (nothing: no pass read an account back). Three
// failures came from that shape, and the incident that started this work had
// all three: a seat's credential sealed into a variable a company block also
// referenced, an access level nobody could set per agent, and an account
// changed at the vendor that the engine never noticed.
//
// So the rules that are the SAME for every vendor live here, once:
//
//   - On or off is a stored setting (`roles[].integrations.<lane>.enabled`),
//     never inferred from a variable's presence ([Desired]).
//
//   - Access is stored in the vendor's own terms, and any grouping the engine
//     needs (is this a raise to an administration role) is derived from the
//     vendor's own order and never stored ([NeedsStepUp]).
//
//   - A seat's credential is sealed only under the name the engine derives for
//     it ([SinkName]), never one the document names, and never one a company
//     block references ([CompanyVariables]). A lane whose credential the
//     engine alone holds and calls with ([LaneSpec.EngineHeld], a growth
//     lane, ADR-0170) seals and issues none: no seat, variable or box holds
//     it, and its tools are the engine's own built-ins ([ToolStateOf]).
//
//   - Every pass computes the same plan from the document (desired), the
//     account ledger, and what the vendor shows now (observed), and the
//     preview route runs the same function ([Plan]), so a preview cannot
//     promise what a sync will not do.
//
//   - Off disables and keeps the account (D1); remove is a separate,
//     confirmed action allowed only when off. Drift in level or scope is
//     restored and reported (D2). An account somebody disabled at the vendor
//     is never re-enabled without being asked (D3).
//
//   - A credential minted and then not sealed is revoked, for every vendor
//     ([Minted.Revoke]).
//
//   - A seat's own credential reaches its box from the integration, never a
//     line a person copies, while the seat is on (ADR-0102): its lanes'
//     [LaneSpec.BoxEnv] and its vendor's [BoxSet] ([BoxDefaults]).
//
//   - A seat's access is its level plus its live grants (ADR-0150): one
//     vendor permission each beside the level, stored in the seat's block
//     and saved as the level is, never applied past its expiry on the
//     fleet's time, at the latest edge (ADR-0203, fleettime.WindowClockErr),
//     and off the credential [LapseLead] before it ([Grant]).
//
//   - On a lane whose vendor offers it, a seat may hold its own identity
//     (ADR-0179): checked before it is kept and on every pass, the
//     company's identity the fallback only where the seat keeps none, never
//     where the vendor refused its own ([ResolveIdentity]), and the row
//     Needs you until it works ([IdentityOf]).
//
// What is NOT the same for every vendor is each step's call, and that is the
// [Vendor] interface each vendor package implements and registers ([Register]).
//
// # Who has to agree on the ledger
//
// The whole company, now. The reconcile runs as a worker duty on whichever node
// holds it, and the access routes answer from whichever node serves the
// request, so the ledger lives on the fleet's coordination store beside the
// integration statuses ([Ledger], coord.SeatAccess), and every writer holds the
// kind's provisioning lease while it writes, which is what makes a plain put
// safe (the argument coord.Integrations makes in full).
package seataccess

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
)

// Lane is one place a seat holds access within an integration, and the key of
// its block under `roles[].integrations`.
//
// ONE LANE PER KIND, except Atlassian: its organization is where a seat's ONE
// account is created, and Jira and Confluence are two products that account is
// granted separately, each with its own roles and its own scope. So Atlassian
// has two lanes over one account, and every other kind has one lane named
// after itself.
//
// The values are STORED (document keys, ledger records, the access routes'
// paths), so a rename is a migration rather than an edit.
type Lane string

// The lanes this build manages.
const (
	LaneDatadog      Lane = "datadog"
	LaneGitHub       Lane = "github"
	LaneGitLab       Lane = "gitlab"
	LaneJira         Lane = "jira"
	LaneConfluence   Lane = "confluence"
	LaneSlack        Lane = "slack"
	LaneCloudflare   Lane = "cloudflare"
	LaneExpo         Lane = "expo"
	LaneDigitalOcean Lane = "digitalocean"
	LaneScaleway     Lane = "scaleway"
	LaneAWS          Lane = "aws"
	LaneGoogleCloud  Lane = "google_cloud"
	LaneSSH          Lane = "ssh"
	// LaneMetaAds is a seat's level and ad accounts at Meta Ads, which the
	// engine reaches for it with the company's system user.
	LaneMetaAds Lane = "meta_ads"
	// LaneAppStoreConnect is a seat's level and apps at App Store Connect,
	// which the engine reaches for it with the company's keys.
	LaneAppStoreConnect Lane = "app_store_connect"
	// LaneAppleAds is a seat's level and ad accounts at Apple Ads, which the
	// engine reaches for it with the company's API users.
	LaneAppleAds Lane = "apple_ads"
	// LaneGoogleAnalytics is a seat's level and properties at Google
	// Analytics, which the engine reaches as the seat's growth identity.
	LaneGoogleAnalytics Lane = "google_analytics"

	// LaneAdMob is a seat's level and publisher accounts at AdMob, which the
	// engine reaches for it as the company's consent grant.
	LaneAdMob Lane = "admob"

	// LaneAdSense is a seat's level and publisher accounts at AdSense, which
	// the engine reaches for it as the company's consent grant.
	LaneAdSense Lane = "adsense"

	// LaneGoogleAds is a seat's level and accounts at Google Ads, which the
	// engine reaches as the seat's growth identity.
	LaneGoogleAds Lane = "google_ads"

	// LaneSearchConsole is a seat's level and sites at Search Console, which
	// the engine reaches as the seat's growth identity.
	LaneSearchConsole Lane = "search_console"

	// LaneGooglePlay is a seat's level and apps at Google Play, which the
	// engine reaches as the seat's growth identity.
	LaneGooglePlay Lane = "google_play"
)

// Lanes is every lane of the engine's own integrations, in the order an operator
// reads them ([integration.Kinds]): chat, then the tracker and its wiki, then the
// code hosts, then observability, the edge, app delivery, the cloud and servers.
// A company's connections have one each beside them ([LanesIn]).
func Lanes() []Lane {
	return []Lane{
		LaneSlack, LaneJira, LaneConfluence,
		LaneGitHub, LaneGitLab, LaneDatadog, LaneCloudflare, LaneExpo, LaneDigitalOcean, LaneScaleway, LaneAWS, LaneGoogleCloud,
		LaneSSH, LaneMetaAds, LaneAppStoreConnect, LaneAppleAds, LaneGoogleAnalytics, LaneAdMob, LaneAdSense,
		LaneGoogleAds, LaneSearchConsole, LaneGooglePlay,
	}
}

// Valid reports whether l is a lane of the engine's own integrations. A value
// off the wire is a value rather than a panic, for [integration.Kind.Valid]'s
// reason.
func (l Lane) Valid() bool { return slices.Contains(Lanes(), l) }

// String makes a Lane printable without a conversion at every log site.
func (l Lane) String() string { return string(l) }

// Kind is the integration whose account this lane grants: Atlassian for Jira
// and Confluence, the lane's own name for every other.
func (l Lane) Kind() integration.Kind {
	switch l {
	case LaneJira, LaneConfluence:
		return integration.KindAtlassian
	default:
		return integration.Kind(l)
	}
}

// Kinds is every integration of the engine's own that manages per-seat access,
// in reading order.
func Kinds() []integration.Kind {
	var out []integration.Kind
	for _, lane := range Lanes() {
		if kind := lane.Kind(); !slices.Contains(out, kind) {
			out = append(out, kind)
		}
	}
	return out
}

// KindsIn is every integration an agent of c's may be set up for, which the
// access routes answer for: the engine's own, then c's connections.
func KindsIn(c *config.Company) []integration.Kind {
	out := Kinds()
	for _, v := range VendorsOf(c) {
		if !v.Kind().Valid() {
			out = append(out, v.Kind())
		}
	}
	return out
}

// LanesIn is every lane an agent of c's may have: the engine's own, then one for
// each of c's connections.
func LanesIn(c *config.Company) []Lane {
	out := Lanes()
	for _, v := range VendorsOf(c) {
		if !v.Kind().Valid() {
			out = append(out, LanesOf(v.Kind())...)
		}
	}
	return out
}

// LanesOf is the lanes one integration grants, in reading order. Empty for one
// of the engine's own that manages no per-seat access. A connection to an
// installed module has the one of its own name.
func LanesOf(kind integration.Kind) []Lane {
	if !kind.Valid() {
		return []Lane{Lane(kind)}
	}
	var out []Lane
	for _, lane := range Lanes() {
		if lane.Kind() == kind {
			out = append(out, lane)
		}
	}
	return out
}

// Access is GitHub's word for one permission's grant: read or write. Absent
// from [Permissions] is GitHub's "No access". The document's own type, so the
// document and the wire cannot spell a grant two ways.
type Access = config.GitHubAccess

// GitHub's two grants, in its own order.
const (
	AccessRead  = config.GitHubRead
	AccessWrite = config.GitHubWrite
)

// Permissions is a GitHub App's repository permissions, by GitHub's own key
// (`contents`, `issues`, `pull_requests`, `checks`, `actions`, `workflows`).
type Permissions map[string]Access

// Equal reports whether two permission sets grant the same, treating an
// absent key and a nil map as No access.
func (p Permissions) Equal(other Permissions) bool {
	for _, key := range unionKeys(p, other) {
		if p[key] != other[key] {
			return false
		}
	}
	return true
}

// Wider is the keys want grants more on than held, sorted.
func (p Permissions) Wider(held Permissions) []string {
	var out []string
	for _, key := range unionKeys(p, held) {
		if p[key].Rank() > held[key].Rank() {
			out = append(out, key)
		}
	}
	return out
}

func unionKeys(a, b Permissions) []string {
	keys := slices.Collect(maps.Keys(a))
	for key := range b {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// Desired is what the company document asks for one seat on one lane.
//
// IN THE VENDOR'S TERMS. Level is the identifier the vendor's API takes (a
// Datadog role id, a GitLab access level as its integer, a Jira project role
// id, a Confluence space role id), never a cross-vendor word. GitHub has no levels: it holds Permissions.
//
// The wire shape is the dashboard's (`desired` on the access routes).
type Desired struct {
	// Enabled is the stored on or off. Off disables the vendor account and
	// keeps it (D1).
	Enabled bool `json:"enabled"`

	// Level is the vendor's identifier for the access held; empty on a lane that
	// has no levels (GitHub, Slack). Per lane:
	//
	//   - datadog, jira: the role id.
	//   - gitlab: the access level integer (`30`), or `member_role:<id>` (Ultimate).
	//   - confluence: the space role id, else the space permissions as sorted,
	//     space-separated `<operation>:<target>` (`create:page read:space`).
	//   - cloudflare `read`..`secure`; expo `viewer`, `runner`, `developer`,
	//     `release_manager`; scaleway and aws `read`, `operate`, `administer`;
	//     google_cloud `viewer`, `operator`, `administer`; ssh `read`, `operate`.
	//     Unset reads as the first.
	Level string `json:"level,omitempty"`

	// Permissions is GitHub's per-permission grant; nil elsewhere.
	Permissions Permissions `json:"permissions,omitempty"`

	// Scope is the repositories, projects, spaces or channels the seat is
	// narrowed to. Empty means the vendor's default reach for the lane, which
	// [LaneSpec.ScopeEmpty] says in words.
	Scope []string `json:"scope,omitempty"`

	// Grants are the seat's grants beside its level on a lane that takes
	// them ([LaneSpec.Grants]), as the document stores them. A plan reads
	// only the live ones ([LiveGrants]): the sync filters on the fleet's time.
	Grants []Grant `json:"grants,omitempty"`

	// Identity is who signs the seat's calls on a lane whose vendor offers a
	// seat its own identity ([IdentitySpec]); empty reads as the lane's
	// default. Not access: changing it changes who the vendor sees, never what
	// the seat may do, so [Desired.SameAccess] leaves it out.
	Identity IdentityMode `json:"identity,omitempty"`
}

// SameAccess reports whether two settings grant the same level, permissions,
// scope and grants, ignoring on or off and the order of the lists.
func (d Desired) SameAccess(other Desired) bool {
	return d.SameLevel(other) && sameSet(d.Scope, other.Scope) && d.SameGrants(other)
}

// SameLevel reports whether two settings grant the same level and
// permissions, ignoring scope and grants.
func (d Desired) SameLevel(other Desired) bool {
	return d.Level == other.Level && d.Permissions.Equal(other.Permissions)
}

// SameGrants reports whether two settings hold the same grants by what each
// gives ([GrantKey]), ignoring ids, authors and expiries.
func (d Desired) SameGrants(other Desired) bool { return SameGrants(d.Grants, other.Grants) }

// SameScope reports whether two settings narrow to the same scope.
func (d Desired) SameScope(other Desired) bool { return sameSet(d.Scope, other.Scope) }

// Normalized is d with its scope trimmed, deduplicated and sorted, which is
// the form the ledger records and the plan compares.
func (d Desired) Normalized() Desired {
	out := d
	out.Level = strings.TrimSpace(d.Level)
	out.Scope = normalSet(d.Scope)
	out.Grants = NormalGrants(d.Grants)
	if len(d.Permissions) > 0 {
		out.Permissions = maps.Clone(d.Permissions)
	}
	return out
}

func normalSet(in []string) []string {
	var out []string
	for _, item := range in {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func sameSet(a, b []string) bool { return slices.Equal(normalSet(a), normalSet(b)) }

// DisabledBy says who turned an account off: this engine, or somebody at the
// vendor. The difference is D3: an account this engine disabled is turned back
// on when its seat is, and one somebody else disabled never is without being
// asked, in case it was incident response.
type DisabledBy string

const (
	// DisabledByCrewlet is an account this engine disabled, recorded in the
	// ledger when it did.
	DisabledByCrewlet DisabledBy = "crewlet"

	// DisabledByHand is an account the vendor shows disabled that the ledger
	// does not record this engine disabling.
	DisabledByHand DisabledBy = "hand"
)

// Credential is the engine-owned variable a seat's credential is sealed in,
// and when and by whom it was sealed. Never the value.
type Credential struct {
	// Variable is the sealed name ([SinkName]); for a kind with two (an
	// Atlassian token and its account address, a Slack token and its signing
	// secret) the first is the credential and the rest ride in Others.
	Variable string   `json:"variable"`
	Others   []string `json:"others,omitempty"`

	// ID is the vendor's own identifier for the credential, never the value, where
	// a later step deletes it by that; empty where none was said.
	ID string `json:"id,omitempty"`

	// MintedAt is when the value was minted and sealed; zero for one never
	// sealed, which an issued credential is ([CredentialIssued]).
	MintedAt time.Time `json:"minted_at,omitzero"`

	// By is who the pass that sealed it ran for, as [iam.Actor] names them.
	By string `json:"by,omitempty"`

	// Source is [CredentialMinted] for a credential Crewlet minted at the
	// vendor, [CredentialExternal] for one handed in from outside Crewlet
	// (an operator's Secret, an app created elsewhere), which the engine
	// binds and never writes or rotates, and [CredentialIssued] for one the
	// engine issues at use.
	Source string `json:"source,omitempty"`
}

// The sources of a seat's credential ([Credential.Source]).
const (
	CredentialMinted   = "minted"
	CredentialExternal = "external"

	// CredentialIssued is a credential the engine issues when a seat's value
	// names it and never seals ([LaneSpec.Issued]): it carries no MintedAt,
	// since each node issues its own and a time would be the answering node's.
	CredentialIssued = "issued"
)

// IssuedCredential is the credential the seat with handle holds on lane where
// the lane's credential is issued at use ([LaneSpec.Issued]) and the seat is
// on with an account to issue for: its variable, from [CredentialIssued]. Nil
// for every other lane, an unregistered kind, and a seat off or not yet made.
func IssuedCredential(kind integration.Kind, lane Lane, handle string, want Desired, have Observed) *Credential {
	vendor, ok := Lookup(kind)
	if !ok {
		return nil
	}
	return issuedCredentialOf(vendor.Catalog(), lane, handle, want, have)
}

// issuedCredentialOf is [IssuedCredential] from cat.
func issuedCredentialOf(cat Catalog, lane Lane, handle string, want Desired, have Observed) *Credential {
	spec, ok := cat.Lane(lane)
	if !ok || spec.Issued == "" || strings.TrimSpace(handle) == "" || !want.Enabled || !have.Exists {
		return nil
	}
	return &Credential{Variable: cat.SinkName(spec.Issued, handle), Source: CredentialIssued}
}

// Observed is what the vendor showed on the last sync for one seat on one
// lane, read back every pass. The wire shape is the dashboard's (`observed`).
type Observed struct {
	// Exists is whether the account this engine made is there at all.
	Exists bool `json:"exists"`

	// Enabled is whether it can act on this lane: an active account at
	// most vendors, product access for an Atlassian lane, an installation
	// that is not suspended at GitHub.
	Enabled bool `json:"enabled"`

	// DisabledBy says who turned it off, where Enabled is false.
	DisabledBy DisabledBy `json:"disabled_by,omitempty"`

	// Account is the vendor's own name for the account (an address, a
	// username, a bot's @name) and AccountID its identifier, as the ledger
	// records it.
	Account   string `json:"account,omitempty"`
	AccountID string `json:"account_id,omitempty"`

	// Also are other ids the vendor's events name the account by, which the
	// ledger keeps with the account ([Account.Also]).
	Also []string `json:"-"`

	// Level, Permissions, Scope and Grants are what the vendor holds now, in
	// the same terms as [Desired].
	Level       string      `json:"level,omitempty"`
	Permissions Permissions `json:"permissions,omitempty"`
	Scope       []string    `json:"scope,omitempty"`
	Grants      []Grant     `json:"grants,omitempty"`

	// Ceiling is GitHub's only: the permissions the app is registered with,
	// which every token is narrowed from. A raise past it needs an owner to
	// accept the app's new permissions (D5).
	Ceiling Permissions `json:"ceiling,omitempty"`

	// Credential is the sealed variable and when it was minted; nil where
	// nothing is sealed for the seat.
	Credential *Credential `json:"credential,omitempty"`

	// CredentialGone is the vendor's proof that the account holds no
	// credential this engine minted: a key or token deleted at the vendor,
	// so whatever is sealed for the seat authenticates as nothing. It
	// overrides the ledger's record of a sealed credential, so a seat that
	// is on is given a fresh one. False where the vendor shows one, and
	// where it could not tell (a vendor that cannot read the account fails
	// its Observe instead).
	CredentialGone bool `json:"credential_gone,omitempty"`

	// Retired is every credential the account still holds besides the sealed
	// one, which a person deletes at the vendor or a step of the engine's ends there
	// ([OpRetire]). Nil where nobody can tell.
	Retired []Retired `json:"retired,omitempty"`

	// CreatedAt is when this engine created the account.
	CreatedAt time.Time `json:"created_at,omitzero"`

	// ChangedByHandAt is when a sync found the level or scope changed at the
	// vendor by somebody else (D2), cleared once the document and the vendor
	// agree again.
	ChangedByHandAt time.Time `json:"changed_by_hand_at,omitzero"`
}

// Retired is one credential an account holds besides the sealed one.
type Retired struct {
	// Label is what a person looks for at the vendor (a token's prefix or
	// name), drawn as it is.
	Label string `json:"label"`

	// Since is when it was created at the vendor, as near as Crewlet knows:
	// the vendor's own date, or when a person handed it in.
	Since time.Time `json:"since,omitzero"`
}

// Access is the observed grant in [Desired]'s shape, for comparing the two.
func (o Observed) Access() Desired {
	return Desired{
		Enabled: o.Exists && o.Enabled, Level: o.Level,
		Permissions: o.Permissions, Scope: o.Scope, Grants: o.Grants,
	}
}

// SeatRef names one agent seat for a vendor: its handle, which every account
// and every sealed name derives from (immutable, ADR-0013), and its display
// name, which accounts are labelled with.
type SeatRef struct {
	Handle string `json:"handle"`
	Name   string `json:"name"`
}

// Label is how a step names the seat: its name, or its handle where it has
// none.
func (s SeatRef) Label() string {
	if name := strings.TrimSpace(s.Name); name != "" {
		return name
	}
	return s.Handle
}
