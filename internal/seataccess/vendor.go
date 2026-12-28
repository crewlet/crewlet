package seataccess

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provision"
)

// Vendor is one integration's half of per-seat access: what it offers, the
// steps its transitions take, and a session that reads and writes the vendor.
//
// Each vendor package implements it and registers it from its own init
// ([Register]), so the engine's setup pass and the access routes reach every
// vendor through [VendorOf] and no vendor is named in either. A connected
// module's is made from its definition ([RegisterConnected]).
type Vendor interface {
	// Kind is the integration whose accounts this manages: one of [Kinds], or
	// the name of a connection.
	Kind() integration.Kind

	// Catalog is the static half of what this vendor offers per seat.
	Catalog() Catalog

	// Steps is the vendor's own steps for one op on one seat's lane, in the
	// order Apply takes them, drawn in the vendor's words. PURE: no call to
	// the vendor, because the preview route draws a plan with it and a
	// preview must not depend on the vendor answering. An op the vendor
	// cannot take for this lane (a rotate where tokens are issued
	// hourly) answers no steps, and the plan omits it.
	Steps(seat SeatRef, lane Lane, op Op, want Desired, have Observed) []Step

	// Open builds a session against the vendor from the company's active
	// document. An error wrapping [integration.ErrNotConfigured] is a
	// company that does not provision this vendor (its block absent, off,
	// or without the connection's credentials); any other error is a fault.
	Open(ctx context.Context, in OpenInput) (Session, error)
}

// OpenInput is what a vendor builds its session from.
type OpenInput struct {
	// Config is the company's active document and Org its seats.
	Config *config.Company
	Org    *org.Organization

	// Env resolves the document's `${VAR}` references, the sealed store
	// included.
	Env *config.Resolver

	// Operator is the transient vendor credential a pass was handed
	// ([setup.PassInput.Operator]), empty where the vendor needs none or the
	// run is the loop's.
	Operator string

	// Sink seals a COMPANY value the session itself must keep current
	// before it can act: Slack's app-configuration token, whose refresh
	// token is single use, so a rotation is sealed before it is used. A
	// seat's credentials never go through it (the sync seals [Minted]), save
	// for what the engine makes for an agent of a connected module: a second
	// one would break the vendor's page a person pasted the first into, so
	// the session makes it only where the store holds none.
	// Nil on a preview, where the session rotates nothing.
	Sink provision.TokenSink

	// WebhookBase is the public address vendors reach this deployment at
	// ([setup.PassInput.WebhookBase]), which Slack builds each app's
	// request and redirect URLs from, and a connected module each agent's
	// own webhook. Empty on a preview, where the session creates and
	// restores nothing.
	WebhookBase string

	// Derive is a 32-byte key for one purpose, derived from the fleet's
	// secrets keyring and alike on every node ([secrets.Keyring.Derive]),
	// for a fingerprint the ledger may record in place of a value. Nil where
	// the caller holds no keyring, as a migration's read does.
	Derive func(info string) []byte

	// Tokens issues what a session checks an identity with where nothing is
	// sealed ([IssuedTokens]); nil on a preview or a migration's read, which
	// check no identity.
	Tokens IssuedTokens

	// Reads is what the company half of the same pass already read at the
	// vendor, handed on so the session reads it no second time: Google
	// Cloud's inspection of its projects and roles is one read a pass, not
	// two. Nil where the session opens on its
	// own (a preview, a migration), or the pass read nothing it can use. A
	// session takes only its own vendor's reads and never another's.
	Reads PassReads
}

// PassReads is what one vendor's company half read in a pass, as that vendor
// hands it to its own session. The vendor's own type carries it; the one
// method names the vendor, so a session never takes another's.
type PassReads interface {
	ReadFor() integration.Kind
}

// Session is one pass's connection to the vendor.
type Session interface {
	// Options is what the vendor offers on lane now: its levels in its own
	// order, read live where the vendor lists them (Jira
	// project roles, Confluence space roles) and from
	// its fixed set otherwise, and the scope it lists now. A [DocumentReach]
	// vendor's reach is the document's, which [ReadOptions] applies over
	// this answer, so its session never restates it.
	Options(ctx context.Context, lane Lane) (Options, error)

	// Observe reads back every account the ledger records and every seat in
	// the document, and says what the vendor holds for each seat's lanes. A
	// seat with no account answers Exists false. A seat in Records that the
	// document no longer has is observed too: it is what lets a pass reach a
	// seat that left the document.
	//
	// ONE SEAT'S READ IS ONE SEAT'S FAULT. A vendor that could read some
	// seats and not others (one agent's own credential refused, one account
	// timing out) answers the rest with a [SeatFaults] error naming the
	// others, and the sync records each as that seat's fault and syncs the
	// rest. Any other error is the kind's, and a pass whose context is done
	// answers that.
	Observe(ctx context.Context, in ObserveInput) (Observation, error)

	// Apply takes one step. A vendor refusal is a [*Refusal]; any other
	// error is a fault. A [ByYou] step is not taken: Apply answers
	// [StepResult.Waiting] with where the person acts, or Done where the
	// vendor shows the person already did it.
	Apply(ctx context.Context, in ApplyInput) (StepResult, error)
}

// Reporter is a [Session] that found something no seat's record holds, such as a
// credential that ends soon. The sync says it beside its own findings.
type Reporter interface{ Findings() []integration.Finding }

// Finisher is a [Session] with something left to do at the vendor for each account that
// works, once every seat's is as the document has it: a webhook of the account's own. The
// sync has it done before it asks the [Reporter], and not as it disconnects the integration.
type Finisher interface {
	// Finish does it for the seats with these records, by handle: those whose account is on
	// and takes what it signs in with, with no change to it that the vendor is still applying
	// ([Settling]). A session without a sink only looks. WHAT CAN'T BE DONE FOR ONE SEAT IS A
	// FINDING of that one's: an error ends the sync, as one whose context is done does.
	Finish(ctx context.Context, works map[string]Record) error
}

// ObserveInput is the seats a session reads back.
type ObserveInput struct {
	// Seats are the document's agent seats.
	Seats []SeatRef

	// Records are the ledger's records for this kind, by handle, including
	// seats the document no longer has.
	Records map[string]Record

	// Fleet is the fleet's time a record's [Settling] is judged on; a
	// session that judges one refuses it unset.
	Fleet fleettime.Clock

	// Disconnect is a read for the integration's disconnect, which turns every
	// seat off whatever the document says ([SyncInput.Disconnect]).
	Disconnect bool
}

// Handles is every handle a pass reads back, sorted and each once: the
// document's seats, and every seat the ledger still records.
func (in ObserveInput) Handles() []string {
	out := make([]string, 0, len(in.Seats)+len(in.Records))
	for _, seat := range in.Seats {
		out = append(out, seat.Handle)
	}
	for handle := range in.Records {
		out = append(out, handle)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Record is a handle's ledger record, or nil where the ledger holds none.
func (in ObserveInput) Record(handle string) *Record {
	if record, ok := in.Records[handle]; ok {
		return &record
	}
	return nil
}

// Observation is what the vendor holds, by handle then lane.
type Observation map[string]map[Lane]Observed

// SeatFaults is an [Session.Observe] error naming the seats the vendor could
// not read, each with why, beside an [Observation] of every other seat.
type SeatFaults map[string]error

// Error implements error, naming each seat in order.
func (f SeatFaults) Error() string {
	parts := make([]string, 0, len(f))
	for _, h := range slices.Sorted(maps.Keys(f)) {
		parts = append(parts, h+": "+f[h].Error())
	}
	return "seataccess: could not read " + strings.Join(parts, "; ")
}

// ApplyInput is one step for one seat's lane.
type ApplyInput struct {
	Seat SeatRef
	Lane Lane
	Step Step

	// Want is the document's setting and Have what the vendor showed when
	// the pass began.
	Want Desired
	Have Observed

	// Record is the ledger's record for the seat, nil where it has none. A
	// vendor addresses an existing account by Record.Account.ID.
	Record *Record

	// Sinks are the engine-owned names the seat's credentials are sealed
	// under, by field ([SinkNames]). Never values: a vendor that needs the
	// seat's current credential (to revoke it) resolves it through its
	// session's resolver.
	Sinks map[string]string

	// Prior is what this op's earlier steps did, in order: a create's
	// account id for the mint after it, a mint's credential id for the
	// retire after it ([Minted.CredentialID]). Empty for an op's first step.
	Prior []StepResult

	// Credential is the seat's as this op began, nil for none. Record has the new
	// one from the step that made it, and only this still says which one it replaces.
	Credential *Credential

	// Disconnect is a step of the integration's disconnect, after which no
	// pass reads this seat again ([SyncInput.Disconnect]).
	Disconnect bool
}

// StepResult is what one step did.
type StepResult struct {
	// AccountID and Account are set by a step that created the account: the
	// vendor's identifier, which the ledger records, its own name for it, and the
	// other ids its events name it by.
	AccountID string
	Account   string
	Also      []string

	// Minted are credentials the step created, which the sync seals under
	// the seat's engine-owned names. A value that cannot be sealed is revoked
	// through its Revoke, for every vendor.
	Minted []Minted

	// Kept are the credential fields the step sealed itself under the seat's
	// engine-owned names, as its [Session] does whose vendor's answer is read by
	// somebody no credential may reach. The sync records them and seals nothing.
	// CredentialID is the vendor's for what was made ([Credential.ID]).
	Kept         []string
	CredentialID string

	// Revoked are the fields whose sealed values this step made dead (an off
	// that revoked the token, a rotate's old key), which the sync clears from
	// the store.
	Revoked []string

	// Waiting is set by a [ByYou] step the person has not taken yet.
	Waiting *Waiting

	// Disabled is set by a step that disabled the account, so the ledger
	// records that this engine did (D3).
	Disabled bool

	// Gone is set where the vendor shows the account deleted: the ledger
	// record is closed and the next pass creates a fresh one if the seat is
	// on.
	Gone bool

	// Leftover is what the step was to take away and is still there. Nil says
	// nothing of any; one that has its title alone, that there is none of those,
	// whatever an earlier try at the step left. The sync dates it.
	Leftover *Leftover

	// Did is the vendor's sentence for what the step actually did, where
	// the drawn step covered more than one case ("Removed its memberships,
	// since this token cannot block accounts"). The sync records it
	// as the step outcome's text; empty keeps the drawn text.
	Did string

	// Settling is set by a step whose grant the vendor has written and is
	// still applying, so the seat cannot use it yet. The sync records it on
	// the lane, from a step that then failed too, since the vendor applies
	// the write whatever came after it. It is never a [Waiting]: nobody owes
	// a step.
	Settling *StepSettling
}

// StepSettling is a step's guess at when its vendor has applied what it
// wrote: Until on this node's clock, read as the step wrote, never earlier
// than the write plus the vendor's window. The sync converts it at receipt
// into the lane's [Settling], so no other node ever judges it.
type StepSettling struct {
	Reason string
	Until  time.Time
}

// Settling is a grant the vendor is still applying: until Until the lane's
// tool reads waiting, for Reason, a sentence in the engine's own words ("the
// vendor is still applying the grant"). Past Until it clears itself.
//
// UNTIL IS FLEET TIME (ADR-0203): the syncing node converts its vendor's
// guess at receipt, on the pass's one reading held to [fleettime.WindowClockErr]
// ([StepSettling]), so every node that judges it reads it passed never
// earlier than that reading put it, and at most 4·WindowClockErr later.
type Settling struct {
	Reason string             `json:"reason"`
	Until  fleettime.Deadline `json:"until"`
}

// SettleClock is c held to [fleettime.WindowClockErr], the clock a [Settling] is
// minted and judged on.
func SettleClock(c fleettime.Clock) fleettime.Clock { return c.WithinAtMost(fleettime.WindowClockErr) }

// active reports whether s still holds the lane's tool on fleet.
func (s *Settling) active(fleet fleettime.Clock) bool {
	return s != nil && !s.Until.Passed(SettleClock(fleet))
}

// later is whichever of s and o the vendor is applying longer, nil standing
// for none: a grant still applying is never cut short by a quicker write
// after it.
func (s *Settling) later(o *Settling) *Settling {
	switch {
	case s == nil:
		return o
	case o == nil, s.Until.Later(o.Until).Equal(s.Until):
		return s
	}
	return o
}

// Minted is one credential a step created.
type Minted struct {
	// Field is the credential's field ([Catalog.Credentials]), which names
	// the variable it is sealed under.
	Field string

	// Value is the credential. Never logged, never marshalled.
	Value string `json:"-"`

	// CredentialID is the vendor's identifier for the minted credential (a
	// key id, a token id), never the value, so a later step can tell it from
	// the credentials it replaces.
	CredentialID string

	// Revoke undoes the mint at the vendor. Nil only for a value that grants
	// nothing by itself (an Atlassian account's address). The sync calls it
	// with a context that outlives its own cancellation.
	Revoke func(ctx context.Context) error `json:"-"`
}

// Waiting is a step a person has to take at the vendor.
type Waiting struct {
	// ActionURL is where.
	ActionURL string

	// Detail says what, in the vendor's words.
	Detail string

	// Trip is the trip they set out on for it, in place of a link: where that leads is
	// worked out for whoever presses its button, as they do, and never kept.
	Trip *Trip
}

// Trip is a way there and back that a person goes for an agent's account, by the name
// its integration has for it, with the words on the button.
type Trip struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// Catalog is the static half of what a vendor offers per seat: no call to the
// vendor is needed to read it.
type Catalog struct {
	// Kind is the integration.
	Kind integration.Kind

	// Credentials are the fields the engine seals per seat for this kind, the
	// credential itself first: `TOKEN` and `EMAIL`
	// for Atlassian; `BOT_TOKEN` and `SIGNING_SECRET` for Slack. Each is sealed under
	// [Catalog.SinkName]. Empty only where every lane's credential is issued
	// at use ([LaneSpec.Issued]).
	Credentials []string

	// Space is where a connection to a module has them sealed. Its owner chose
	// its name, which could be any kind's, so it is empty for a kind of the
	// engine's own.
	Space module.Space

	// Lanes are the lanes this kind grants, each with what it offers.
	Lanes []LaneSpec

	// Looks is a kind whose create may go out and never be answered, and whose
	// session finds what became of it by a mark on the account and not by its
	// name. The ledger then says that one was tried ([Record.Tried]).
	Looks bool

	// SignedIn is a kind whose account for a seat is whoever its credential
	// signs in as. A person may paste another account's at any time, so the
	// ledger's account follows what the vendor answers.
	SignedIn bool
}

// isCredential reports whether field is the sealed credential itself, the
// first of [Catalog.Credentials]: false for every field of a catalog whose
// lanes are all issued at use ([LaneSpec.Issued]), which seals none.
func (c Catalog) isCredential(field string) bool {
	return len(c.Credentials) > 0 && c.Credentials[0] == field
}

// Lane is the spec for one lane, or false where the catalog has none.
func (c Catalog) Lane(lane Lane) (LaneSpec, bool) {
	for _, spec := range c.Lanes {
		if spec.Lane == lane {
			return spec, true
		}
	}
	return LaneSpec{}, false
}

// fixed is o with what the catalog says of its lane whatever the vendor answers.
func (c Catalog) fixed(o Options) Options {
	if spec, ok := c.Lane(o.Lane); ok {
		o.Scoped, o.ScopeRequired, o.ScopeWords = spec.Scoped, spec.ScopeRequired, spec.ScopeWords
		o.Levelled, o.SignedIn = spec.Levels, c.SignedIn
		if spec.Identity.Account {
			o.Identity = spec.Identity.ModeOf(Desired{})
		}
	}
	return o
}

// ScopeWords are a scope's own words: what its entries are, a single one of them, and
// what an agent that names none reaches.
type ScopeWords struct {
	Label string `json:"label"`
	One   string `json:"one"`
	Empty string `json:"empty,omitempty"`
}

// LaneSpec is what one lane offers, statically.
type LaneSpec struct {
	Lane Lane

	// Levels is whether the lane grants by level (every lane but one
	// that grants permissions, and Slack, whose scopes live in the app's
	// manifest).
	Levels bool

	// LiveLevels is whether the levels are read live from the vendor rather
	// than taken from its fixed set.
	LiveLevels bool

	// Permissions are the ones a seat holds each of at no access, read or write, in
	// the vendor's order, on a lane that has no levels; nil elsewhere.
	Permissions []PermissionSpec

	// Scoped is whether the lane narrows by scope.
	Scoped bool

	// ScopeRequired is a Scoped lane whose agent, once on, must name at least
	// one scope entry: one with none would reach nothing. The access routes,
	// the sync and the document's rules refuse it alike
	// (config.SeatScopeRequired restates it, held equal by a test).
	ScopeRequired bool

	// ScopeWords is what a connected module calls its scope; nil for the engine's own
	// lanes, whose words a surface has.
	ScopeWords *ScopeWords

	// CreatedBy and EnabledBy are who makes the account and who turns it
	// back on: [ByYou] for a Slack install.
	CreatedBy StepActor
	EnabledBy StepActor

	// Rotatable is whether a person can ask to rotate the credential.
	// A lane whose tokens are issued hourly has nothing to rotate; Slack's
	// rotate revokes the bot token and waits for a person to approve the
	// reinstall.
	Rotatable bool

	// Issued is the field of a lane whose credential the engine issues at use
	// and never seals, its variable [SinkName] of it; empty where the
	// credential is sealed. The access answer reports it as the seat's
	// credential ([IssuedCredential]). Never one of [Catalog.Credentials].
	Issued string

	// EngineHeld is a lane whose credential the engine holds and calls with
	// itself, which no seat, variable or box ever holds (a growth lane,
	// ADR-0170): it names no sealed or issued field.
	EngineHeld bool

	// Grants is a lane that takes extra grants beside its level ([Grant]):
	// its session is a [Granter], its Observe reads them back and its steps
	// take [OpGrants]. Static, so a tool and the dashboard know without a
	// call to the vendor.
	Grants bool

	// GrantTerms is how an agent reads the lane's grants ([GrantTerms]):
	// set wherever Grants is.
	GrantTerms GrantTerms

	// Identity is how the lane offers a seat its own identity at the vendor
	// ([IdentitySpec]); zero on a lane that offers none.
	Identity IdentitySpec
}

// Granter is the session of a vendor whose lane takes grants
// ([LaneSpec.Grants]): the one call the shared core needs beyond Observe and
// Apply.
type Granter interface {
	// GrantCatalogue is every permission the vendor offers a seat beside its
	// level on lane now, read live (once per session), the vendor's
	// never-granted permissions left out and each the connection cannot
	// grant yet marked [GrantEntry.Unavailable]; and the scope entries a
	// grant may name ([Options.GrantScope]).
	GrantCatalogue(ctx context.Context, lane Lane) ([]GrantEntry, []string, error)
}

// Spender is the session of a vendor where agents may ask to spend, in accounts the company
// caps: which there are, for whoever sets the caps. No seat's access depends on it, so
// [ReadOptions] leaves it out, and with it the sync.
type Spender interface {
	// SpendAccounts is every account the vendor bills, read live (once per session), and none
	// where no agent may ask to spend. unlisted is why there is none yet, in whole sentences
	// for a person, where nothing went wrong. Its error may be a [*Refusal].
	SpendAccounts(ctx context.Context) (accounts []SpendAccount, unlisted string, err error)
}

// SpendAccount is one account that is billed for what agents spend.
type SpendAccount struct {
	// ID is what the company's caps name it by, and Name what the vendor calls it.
	ID   string `json:"id"`
	Name string `json:"name,omitempty" untrusted:"name"`

	// Currency is the account's own (EUR), empty where the vendor did not say.
	Currency string `json:"currency,omitempty"`
}

// ReadOptions is what v's session sess, opened from in, offers on lane: its
// reach the document's where v writes it there ([WithReach]), and its grant
// catalogue where it is a [Granter]. The one read the sync, the access routes
// and the request tool make, so each judges a scope and a grant against the
// same offer.
func ReadOptions(ctx context.Context, v Vendor, sess Session, in OpenInput, lane Lane) (Options, error) {
	opts, err := sess.Options(ctx, lane)
	if err != nil {
		return Options{}, err
	}
	opts.Lane = lane
	opts = v.Catalog().fixed(opts)
	opts = WithReach(opts, v, in.Config, in.Org)
	opts.ReadAt = time.Now().UTC()
	if g, ok := sess.(Granter); ok {
		entries, scope, err := g.GrantCatalogue(ctx, lane)
		if err != nil {
			return Options{}, err
		}
		opts.Grants, opts.GrantScope = entries, scope
		if opts.Grants == nil {
			opts.Grants = []GrantEntry{}
		}
		terms := GrantTermsOf(in.Config, lane)
		opts.GrantWhole, opts.GrantAccount = terms.Whole, terms.Account
	}
	return opts, nil
}

// BoxDefaulter is a [Vendor] whose tool is, or comes with, a CLI in the seat's
// box: a setting it reads (a default project), a credential it reads (a code
// host's token for git), or a file holding a token issued at use. The engine
// puts them in the box of every seat with one of the vendor's lanes on
// ([BoxDefaults]).
type BoxDefaulter interface {
	// BoxDefaults is what the engine puts in the box of the seat whose role
	// is role.
	BoxDefaults(c *config.Company, role *config.Role) BoxSet
}

// DocumentReach is a [Vendor] whose lanes' reach is written in the company
// document rather than read from the vendor, so it is known whether or not the
// vendor answers ([WithReach]). Its session's Options never restates it:
// [ReadOptions] applies it over that answer, so the sync and the access routes
// judge a seat's scope by one reach.
type DocumentReach interface {
	// Reach is what the company's connection reaches on lane, as the
	// document and its roster write it.
	Reach(c *config.Company, roster *org.Organization, lane Lane) Reach
}

// Reach is a lane's reach as the company document writes it: the entries a
// seat's scope must be within, or Open where it lists none and so reaches
// whatever the vendor accepts.
type Reach struct {
	Scope []string
	Open  bool
}

// WithReach is o with its reach from the document where v writes it there
// ([DocumentReach]), marked as read: a list the document holds is known even
// while the vendor cannot be asked. o unchanged for any other vendor.
//
// AN OPEN REACH KEEPS WHAT THE VENDOR LISTED: where the document names no
// entries, any entry the vendor accepts is within reach ([Options.ScopeOpen]),
// and the entries its session read live (the apps a team's keys reach) stay in
// Scope as what a picker offers. A list the document names is the reach whole.
func WithReach(o Options, v Vendor, c *config.Company, roster *org.Organization) Options {
	doc, ok := v.(DocumentReach)
	if !ok || !o.Scoped {
		return o
	}
	r := doc.Reach(c, roster, o.Lane)
	if !r.Open {
		o.ScopeListed, o.ScopeDocument = o.Scope, true
		o.Scope = slices.Clone(r.Scope)
	}
	o.ScopeOpen, o.ScopeLive = r.Open, true
	return o
}

// Listing is what the vendor's session itself listed for the lane, whatever
// the company document's list made of Scope: what a company reader reaches.
func (o Options) Listing() []string {
	if o.ScopeDocument {
		return o.ScopeListed
	}
	return o.Scope
}

// BoxSet is what a vendor supplies to one seat's box.
//
// A CREDENTIAL IS THE INTEGRATION'S, A SETTING THE PERSON'S. A line the
// document writes under a credential's name, or a setup file at a credential
// file's path, is ignored for the seat and said ([config.Warning]): the
// integration's state (on or off, its level, a rotation, a token the vendor
// refused) is the one authority on which identity the box acts as. A setting
// is beneath every layer a person writes, so their line wins.
type BoxSet struct {
	// Env is each setting and its value: a literal, or a `${VAR}` reference
	// the launch resolves. Never a secret, since a setting is not scrubbed
	// from the run's output.
	Env map[string]BoxValue

	// Credentials is each variable that holds one of the seat's own
	// credentials, by the `${VAR}` reference of its sealed or issued name,
	// resolved through the seat's own resolution, scrubbed from the run's
	// output and never the harness's sign-in.
	Credentials map[string]BoxValue

	// Files are written into the box at launch, beside the files a person's
	// setup steps write and never into its environment, which holds at most a
	// file's path ([BoxFile.PathEnv]), so no file can sign a harness in.
	Files []BoxFile
}

// BoxFile is one file a vendor puts in a seat's box: at Path, relative to the
// box's home, holding Content, filled at launch through the seat's own
// resolution, so a credential issued at use is issued there. What it is filled
// with is scrubbed from the run's output as a credential's is. One that carries
// a secret is a credential file and any other a setting ([BoxSet]). It names no
// home: a file is written, renewed and compared as it is.
type BoxFile struct {
	Path    string
	Content BoxValue

	// PathEnv is the variable the launch sets to this file's absolute path in
	// the box, joined onto that box's own home, for a CLI pointed at the file
	// by one; empty for none. Never a sign-in, and beneath every other layer.
	PathEnv string

	// Rewritten is a file the completion poll keeps current for as long as
	// the run lasts, where Content holds a credential issued at use, which
	// renews under a running box; a launch alone writes the rest.
	Rewritten bool

	// Git is the host that git signs in to with this file ([GitSignIn]), nil for a
	// file of any other use. The launch points git at it, for that host alone.
	Git *GitHost
}

// permission is the one of the lane's permissions with that key.
func (s LaneSpec) permission(key string) PermissionSpec {
	i := slices.IndexFunc(s.Permissions, func(p PermissionSpec) bool { return p.Key == key })
	if i < 0 {
		return PermissionSpec{Key: key, Name: key}
	}
	return s.Permissions[i]
}

// PermissionName is what a person calls the permission with that key.
func (s LaneSpec) PermissionName(key string) string { return s.permission(key).Name }

// Needs is all that the permission with that key does nothing without: what it needs,
// and what that needs in turn, each once at the most any of them asks for.
func (s LaneSpec) Needs(key string) []PermissionNeed {
	var out []PermissionNeed
	for queue := s.permission(key).Needs; len(queue) > 0; queue = queue[1:] {
		need := queue[0]
		i := slices.IndexFunc(out, func(n PermissionNeed) bool { return n.Key == need.Key })
		switch {
		case need.Key == key || i >= 0 && out[i].Level.Rank() >= need.Level.Rank():
			continue
		case i >= 0:
			out[i] = need
		default:
			out = append(out, need)
		}
		queue = append(slices.Clone(queue), s.permission(need.Key).Needs...)
	}
	return out
}

// PermissionSpec is one permission a seat can hold.
type PermissionSpec struct {
	// Key is the vendor's key (`contents`), Name its label (`Contents`).
	Key  string `json:"key"`
	Name string `json:"name"`

	// WriteOnly is one the vendor grants as write or nothing.
	WriteOnly bool `json:"write_only,omitempty"`

	// AdministersOnWrite marks a permission whose write is an
	// administration grant for the step-up rule (D10): writing
	// a repository's workflows at a code host.
	AdministersOnWrite bool `json:"administers_on_write,omitempty"`

	// Unavailable is why no seat can be given it yet, as [Level.Unavailable] is.
	Unavailable string `json:"unavailable,omitempty"`

	// Needs is what it does nothing without, which a grant of it gives as well. The
	// form's own rule refuses the pair half-set, so no surface reads this.
	Needs []PermissionNeed `json:"-"`
}

// PermissionNeed is another permission, at that level or more.
type PermissionNeed = module.PermissionNeed

// Offers reports whether a seat can hold p at level.
func (p PermissionSpec) Offers(level Access) bool {
	return level == AccessWrite || level == AccessRead && !p.WriteOnly
}

// Options is what a vendor offers on one lane now.
type Options struct {
	Lane Lane `json:"lane"`

	// Levels are the vendor's levels in its own order, least access first.
	Levels []Level `json:"levels,omitempty"`

	// Live is whether Levels were read from the vendor just now.
	Live bool `json:"live"`

	// Permissions is [LaneSpec.Permissions].
	Permissions []PermissionSpec `json:"permissions,omitempty"`

	// Identity is who a seat works as that nobody chose for, on a lane where a company
	// chooses in the seat's setting ([IdentitySpec.Account]); empty on any other.
	// OwnUnavailable is why no seat can get an account of its own now.
	Identity       IdentityMode `json:"identity,omitempty"`
	OwnUnavailable string       `json:"own_unavailable,omitempty"`

	// Scope is every entry the company's connection reaches, which a seat's
	// scope must be within. ScopeOpen is a connection that does not list its
	// reach (an installation on every repository), where any entry the vendor accepts is within it.
	Scope     []string `json:"scope,omitempty"`
	ScopeOpen bool     `json:"scope_open,omitempty"`

	// Scoped is [LaneSpec.Scoped], set whatever Scope holds, so a lane whose
	// scope is open or unread is still a scoped lane.
	Scoped bool `json:"scoped,omitempty"`

	// ScopeDocument is a Scope the company document's list replaced
	// ([WithReach]), and ScopeListed then what the vendor's session listed
	// itself; with ScopeDocument false, Scope is that listing ([Options.Listing]).
	ScopeDocument bool     `json:"scope_document,omitempty"` //wiregate:absent-is-false Scope is the listing unless the document replaced it
	ScopeListed   []string `json:"scope_listed,omitempty"`

	// ScopeNames is each Scope entry's name where the vendor names one apart
	// from its id, for the pickers; nil where the entry is its own name.
	ScopeNames map[string]string `json:"scope_names,omitempty"`

	// ScopeDetails is each Scope entry's second identifier where the vendor
	// gives one beside its id (an app's bundle ID), which a picker shows
	// quietly under its name; nil where it gives none.
	ScopeDetails map[string]string `json:"scope_details,omitempty"`

	// ScopeGroups is what holds each Scope entry where the vendor nests them
	// (an Analytics property's account), by entry, for a picker's headings;
	// nil where entries stand alone.
	ScopeGroups map[string]string `json:"scope_groups,omitempty"`

	// ScopeTyped is the shape an entry a person types must have (a property's
	// digits), a regular expression Go and the dashboard both read; "" where
	// any text may be one. The company document holds entries to the same rule.
	ScopeTyped string `json:"scope_typed,omitempty"`

	// ScopeUnlisted is why the entries a seat may be given could not be
	// listed, in a person's words; "" where they were. ScopeUnanswered marks
	// a vendor that did not answer the listing just now, which says nothing
	// of the company's reach (Crewlet asks again shortly), apart from one
	// that refused it or a connection not set up yet.
	ScopeUnlisted   string `json:"scope_unlisted,omitempty"`
	ScopeUnanswered bool   `json:"scope_unanswered,omitempty"` //wiregate:absent-is-false the vendor answered, or nothing was asked

	// ScopeLive is whether Scope and ScopeOpen were answered by the vendor's
	// session just now; false where it could not be read, so an empty Scope
	// then says nothing about the company's reach.
	ScopeLive bool `json:"scope_live,omitempty"`

	// ScopeRequired is [LaneSpec.ScopeRequired].
	ScopeRequired bool `json:"scope_required,omitempty"`

	// ScopeWords is [LaneSpec.ScopeWords], Levelled [LaneSpec.Levels] whatever Levels
	// holds, and SignedIn [Catalog.SignedIn].
	ScopeWords *ScopeWords `json:"scope_words,omitempty"`
	Levelled   bool        `json:"levelled,omitempty"`
	SignedIn   bool        `json:"signed_in,omitempty"`

	// ToolServer is the mcp_servers entry a per-seat tool server for the lane
	// is started from ([ToolServerOf]), so a remedy can name it; empty where
	// no server reads the lane's credential.
	ToolServer string `json:"tool_server,omitempty"`

	// Rotatable is whether a person can ask for a seat's credential on this
	// lane to be rotated ([LaneSpec.Rotatable]).
	Rotatable bool `json:"rotatable,omitempty"`

	// ActionURL is where a person takes the lane's [ByYou] steps at the
	// vendor, which each such step drawn without one of its own carries.
	ActionURL string `json:"action_url,omitempty"`
	// VendorAccount is the account, organization or team the company
	// connected, as the vendor shows it, for a step that says where to act.
	VendorAccount string `json:"vendor_account,omitempty"`

	// Managed is [ManagedExternal] where the engine does not provision this
	// lane for the company (D4b): a seat's switch still binds its tool to
	// the credential handed in, and its access is managed outside Crewlet.
	// Empty where the engine provisions it.
	Managed string `json:"managed,omitempty"`

	// Multiple is a lane whose access is a SET of Levels rather than one:
	// Confluence's space permissions by operation, on a site without space
	// roles. Its Desired.Level is the chosen ids, sorted and space-separated,
	// and the picker offers a multi-select.
	Multiple bool `json:"multiple,omitempty"`

	// Grants is every permission a seat may be granted beside its level on
	// this lane ([Granter]); nil on a lane that takes no grants, empty on
	// one whose catalogue offers none. GrantScope is the entries a grant's
	// scope may name (the zones the company's agents reach).
	Grants     []GrantEntry `json:"grants,omitempty"`
	GrantScope []string     `json:"grant_scope,omitempty"`

	// GrantWhole is where a scoped grant naming no entry applies, and
	// GrantAccount where one on the whole connection does, in the lane's own
	// words ([GrantTerms]), for a picker's labels; empty with no grants.
	GrantWhole   string `json:"grant_whole,omitempty"`
	GrantAccount string `json:"grant_account,omitempty"`

	// SpendAccounts is every account the company may cap agents' spending in ([Spender]),
	// and SpendUnlisted why they could not be listed, in a person's words; "" where they
	// were, and where no agent may ask to spend.
	SpendAccounts []SpendAccount `json:"spend_accounts,omitempty"`
	SpendUnlisted string         `json:"spend_unlisted,omitempty"`

	// ReadAt is when [ReadOptions] read the offer, kept while the read is reused;
	// zero for an offer drawn without one.
	ReadAt time.Time `json:"read_at,omitzero"`

	// RequiredLevel is, on a [Options.Multiple] lane, the level every other
	// level in a set needs, so a set naming any level holds this one too:
	// Confluence's View (`read:space`), without which Confluence grants no
	// other space permission. The picker keeps it checked while anything
	// else is, and the sync and the access routes refuse a set without it
	// ([Options.MissingRequired]). Empty where no level is required.
	RequiredLevel string `json:"required_level,omitempty"`
}

// ManagedExternal is [Options.Managed] for a lane the engine does not
// provision for the company.
const ManagedExternal = "external"

// Level returns the level with id, or false.
func (o Options) Level(id string) (Level, int, bool) {
	for i, level := range o.Levels {
		if level.ID == id {
			return level, i, true
		}
	}
	return Level{}, -1, false
}

// LevelsOf is the levels a stored level names: the one it is, or each of a
// [Options.Multiple] set. ok is false where any of them is not offered.
//
// THE EMPTY LEVEL IS A LEVEL where the vendor offers one with an empty id
// (Jira's and Confluence's product access only), on a set lane as on any
// other: an empty set is that level, not a set of nothing.
func (o Options) LevelsOf(level string) (out []Level, ok bool) {
	if strings.TrimSpace(level) == "" {
		if l, _, found := o.Level(""); found {
			return []Level{l}, true
		}
		return nil, false
	}
	ids := []string{level}
	if o.Multiple {
		ids = strings.Fields(level)
	}
	for _, id := range ids {
		l, _, found := o.Level(id)
		if !found {
			return nil, false
		}
		out = append(out, l)
	}
	return out, true
}

// StepsInput is what a vendor draws one op's steps from.
type StepsInput struct {
	Seat SeatRef
	Lane Lane
	Op   Op
	Want Desired
	Have Observed

	// Options is what the lane offers now, so a step names a level by the
	// vendor's own name rather than by its id. Zero where the caller read
	// none, and a vendor then names what it can without it.
	Options Options
}

// NamedSteps is a vendor whose steps name its levels by the vendor's own
// names, which only the lane's Options can tell it (a Jira project role, a
// Confluence space role). [Plan] prefers it to
// [Vendor.Steps]. It draws the same steps in the same order as Steps does:
// only the words differ, so an Apply that redraws without Options takes the
// same step at the same index.
type NamedSteps interface {
	StepsFor(in StepsInput) []Step
}

// drawSteps is a vendor's steps for one op, named where the vendor can.
func drawSteps(v Vendor, in StepsInput) []Step {
	var out []Step
	if named, ok := v.(NamedSteps); ok {
		out = named.StepsFor(in)
	} else {
		out = v.Steps(in.Seat, in.Lane, in.Op, in.Want, in.Have)
	}
	for i := range out {
		if out[i].By == ByYou && out[i].ActionURL == "" {
			out[i].ActionURL = in.Options.ActionURL
		}
	}
	return out
}

// Level is one level a vendor offers, as the vendor defines it.
type Level struct {
	// ID is the identifier the vendor's API takes, which the document
	// stores; Name is the vendor's exact name for it.
	ID   string `json:"id"`
	Name string `json:"name"`

	// Custom is a role the company defined at the vendor rather than one the
	// vendor ships.
	Custom bool `json:"custom,omitempty"`

	// Administers marks an administration role (D10):
	// Jira Administrators, Confluence Admin.
	// DERIVED by the vendor from its own facts, never stored in the
	// document.
	Administers bool `json:"administers,omitempty"`

	// Note is the sentence that says what the level means where its name
	// cannot ("Product access only": the account has the product, and the
	// site's permission schemes decide what it sees).
	Note string `json:"note,omitempty"`

	// Unavailable is why no seat can be given the level yet ([LevelGap]),
	// empty where one can. A picker offers it disabled with this reason,
	// rather than as a choice a save would only fail at.
	Unavailable string `json:"unavailable,omitempty"`
}

// ToolState is whether a seat can use its credential through a tool right now.
// The values are the wire's (`tool` on a lane).
type ToolState string

const (
	// ToolOff is a seat that is off, or whose account is not active.
	ToolOff ToolState = "off"

	// ToolBuiltin is a kind whose credential the engine's own tools read
	// directly, with no server to start.
	ToolBuiltin ToolState = "builtin"

	// ToolNoServer is a kind with a tool server the company has not declared
	// in `mcp_servers`: the seat has an account and no tool to use it with.
	ToolNoServer ToolState = "no_server"

	// ToolServerOff is a kind whose every tool server the company has turned
	// off (`enabled: false`): declared, and started for nobody until it is
	// turned back on.
	ToolServerOff ToolState = "server_off"

	// ToolWaiting is a declared server whose credential is not sealed yet.
	ToolWaiting ToolState = "waiting"

	// ToolLive is a declared server with the seat's credential bound.
	ToolLive ToolState = "live"
)
