package seataccess

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// Op is one transition the shared rules decide a lane needs. [Plan] decides
// WHICH ops a lane needs and in what order; the vendor turns each into its own
// steps ([Vendor.Steps]) and takes them ([Session.Apply]).
//
// The split is the point. Whether an account somebody disabled by hand may be
// re-enabled, whether remove is allowed, whether a changed role is drift or an
// edit: those are decided here, once, so no vendor can answer them
// differently. How a role is changed at GitLab is GitLab's.
type Op string

const (
	// OpCreate makes the seat's account with its level and scope, and seals
	// its credential: a seat that is on with no account.
	OpCreate Op = "create"

	// OpEnable turns an account back on, at the document's level and scope:
	// one this engine disabled, one somebody disabled at the vendor that a
	// person asked to turn back on, or a second lane of an account an earlier
	// lane created. It mints a fresh credential where none is sealed, since
	// off revoked the old one.
	OpEnable Op = "enable"

	// OpLevel moves the account to the document's level or permissions: an
	// edit, or a restore of drift ([Step.Drift]).
	OpLevel Op = "level"

	// OpScope moves the account to the document's scope.
	OpScope Op = "scope"

	// OpGrants moves the account to the seat's live grants beside its level
	// ([Grant]): one added, one removed by a person, one lapsed. A vendor
	// whose credential is written whole takes it as the level's write.
	OpGrants Op = "grants"

	// OpMint seals a credential for an account that is on and holds none.
	OpMint Op = "mint"

	// OpDisable is off on one lane (D1): the account is disabled at the
	// vendor (or, at Atlassian, the lane's product access removed) and kept.
	OpDisable Op = "disable"

	// OpRevoke revokes the account's credential at the vendor and clears its
	// sealed value, once every lane of the kind is off. Planned once per
	// account, after the last lane's disable, so a kind with two products
	// keeps its token while either is on.
	OpRevoke Op = "revoke"

	// OpRemove is the separate, confirmed removal, allowed only when the seat
	// is off. Never from a document edit or a timer.
	OpRemove Op = "remove"

	// OpRotate mints a new credential, seals it, and revokes the old one, on
	// request.
	OpRotate Op = "rotate"

	// OpRetire is a person deleting the credentials an account still holds
	// besides the sealed one ([Observed.Retired]), planned on every pass
	// until the vendor no longer shows them.
	OpRetire Op = "retire"
)

// Ops is every op this build plans, which the dashboard's contract is held
// to as well as [Op.Valid].
func Ops() []Op {
	return []Op{
		OpCreate, OpEnable, OpLevel, OpScope, OpGrants, OpMint, OpDisable, OpRevoke, OpRemove, OpRotate,
		OpRetire,
	}
}

// Valid reports whether o is an op this build knows.
func (o Op) Valid() bool { return slices.Contains(Ops(), o) }

// Seals reports whether a step of o may seal a credential under the seat's
// own name: a create, an enable that mints where none is sealed, a mint and a
// rotate.
func (o Op) Seals() bool {
	return o == OpCreate || o == OpEnable || o == OpMint || o == OpRotate
}

// Retires reports whether a step of o may stop the seat's current credential
// from working at the vendor: a mint (a vendor may retire the keys it holds
// for the account), a rotate, a disable, a revoke and a remove.
func (o Op) Retires() bool {
	return o == OpMint || o == OpRotate || o == OpDisable || o == OpRevoke || o == OpRemove
}

// StepVerb is the word a step is drawn with on the dashboard. The values are
// the wire's (`verb` on a plan step).
type StepVerb string

// The verbs a step can carry.
const (
	VerbCreate  StepVerb = "create"
	VerbGrant   StepVerb = "grant"
	VerbMint    StepVerb = "mint"
	VerbEnable  StepVerb = "enable"
	VerbRerole  StepVerb = "rerole"
	VerbScope   StepVerb = "scope"
	VerbDisable StepVerb = "disable"
	VerbRevoke  StepVerb = "revoke"
	VerbRemove  StepVerb = "remove"
	VerbRotate  StepVerb = "rotate"
	VerbRestore StepVerb = "restore"
	VerbApprove StepVerb = "approve"

	// VerbUngrant takes a grant off the account: removed, or lapsed.
	VerbUngrant StepVerb = "ungrant"

	// VerbObserve is no step a plan draws: it names a failure to read a
	// seat's account back ([SeatFaults]), which the sync records on the
	// seat's lanes.
	VerbObserve StepVerb = "observe"
)

// StepVerbs is every verb this build draws or reports a failure at, which
// the dashboard's contract is held to as well as [StepVerb.Valid].
func StepVerbs() []StepVerb {
	return []StepVerb{
		VerbCreate, VerbGrant, VerbMint, VerbEnable, VerbRerole, VerbScope,
		VerbDisable, VerbRevoke, VerbRemove, VerbRotate, VerbRestore, VerbApprove,
		VerbUngrant, VerbObserve,
	}
}

// Valid reports whether v is a verb this build draws or reports a failure
// at.
func (v StepVerb) Valid() bool { return slices.Contains(StepVerbs(), v) }

// StepActor is who takes a step: this engine, or a person at the vendor (a
// GitHub App's creation and a raise past its registered permissions, a Slack
// install, an app registration only a person can delete). The values are the
// wire's (`by` on a plan step).
type StepActor string

const (
	// ByCrewlet is a step a pass takes.
	ByCrewlet StepActor = "crewlet"

	// ByYou is a step only a person can take; a sync reaching it waits
	// ([OutcomeWaiting]) with the link in [Step.ActionURL].
	ByYou StepActor = "you"
)

// Valid reports whether a is an actor this build names.
func (a StepActor) Valid() bool { return a == ByCrewlet || a == ByYou }

// Step is one thing a sync does at the vendor, or one thing a person must do
// there, in the order it is done. The wire shape is the dashboard's (a `plan`
// entry).
type Step struct {
	// Op is the transition this step belongs to, which the vendor's Apply
	// dispatches on.
	Op Op `json:"op"`

	// Verb, Text and Note are how the step is drawn: Text is one sentence in
	// the vendor's own words ("Add it to acme/infra as Developer"), Note
	// a caveat printed under it.
	Verb StepVerb `json:"verb"`
	Text string   `json:"text"`
	Note string   `json:"note,omitempty"`

	// By is who takes it.
	By StepActor `json:"by"`

	// ActionURL is where a person takes a [ByYou] step.
	ActionURL string `json:"action_url,omitempty"`

	// Drift marks a step that restores the document's setting over a change
	// somebody made at the vendor (D2). The sync records a drift_restored
	// event with the before and after when it takes it.
	Drift bool `json:"drift,omitempty"`

	// Index is the step's place within its op, so a vendor whose op takes
	// several calls (create, then grant, then mint) knows which this is.
	Index int `json:"-"`
}

// Ask is a one-off a person asked for on one seat's lane, carried by the sync
// that takes it. None of these can come from a document edit or a timer.
type Ask struct {
	// Rotate mints a new credential and revokes the old.
	Rotate bool

	// Remove removes the account. Refused while the seat is on
	// ([ErrStillOn]).
	Remove bool

	// Reenable turns back on an account somebody disabled at the vendor
	// ("Turn back on"), which no pass does unasked (D3).
	Reenable bool

	// Release closes a step that waits for a person to delete the account at
	// the vendor: they keep it there, and Crewlet stops tracking it.
	Release bool

	// Lane is the lane the person asked on. Reenable applies to it alone,
	// and to every lane where it is empty. Rotate and Remove act on the
	// ACCOUNT, which every lane of a kind shares, so they are taken once.
	Lane Lane

	// HandIn is a credential a person pasted for the seat ([HandsIn]),
	// which the step that checks it seals. Never logged or marshalled.
	HandIn string `json:"-"`

	// Identity is a person keeping or giving up the seat's own identity on
	// Lane ([IdentityAsk]); nil where they asked nothing of it.
	Identity *IdentityAsk `json:"-"`
}

// Zero reports an ask for nothing.
func (a Ask) Zero() bool { return a == Ask{} }

// ErrStillOn refuses a removal asked for a seat that is still on. Remove is
// allowed only when off (D1): the caller turns it off first.
var ErrStillOn = errors.New("seataccess: turn the agent off on this integration before removing its account")

// Outcome is how a sync of one seat's lane ended. The values are the wire's
// (`outcome` on a sync result).
type Outcome string

const (
	// OutcomeOK is a lane whose steps all succeeded, or which needed none.
	OutcomeOK Outcome = "ok"

	// OutcomeFailed is a lane stopped at a vendor refusal or a fault. The
	// step is retried on every pass and on Retry.
	OutcomeFailed Outcome = "failed"

	// OutcomeWaiting is a lane stopped at a step only a person can take.
	OutcomeWaiting Outcome = "waiting"
)

// StepOutcome is one step a sync took, with whether it got done.
type StepOutcome struct {
	Step
	Done bool `json:"done"`
}

// Failure is why a sync stopped: the failed step's verb, the vendor's own
// reason, the remedy, who acts, and where.
type Failure struct {
	Step      StepVerb  `json:"step"`
	Said      string    `json:"said"`
	Remedy    string    `json:"remedy"`
	Actor     StepActor `json:"actor"`
	ActionURL string    `json:"action_url,omitempty"`
}

// SyncResult is what the last sync did for one seat's lane. The wire shape is
// the dashboard's (`sync`).
type SyncResult struct {
	At      time.Time     `json:"at"`
	Outcome Outcome       `json:"outcome"`
	Steps   []StepOutcome `json:"steps"`
	Error   *Failure      `json:"error,omitempty"`
}

// Refusal is a vendor's refusal of a step, which a vendor's Apply returns so
// the sync can name the vendor's reason, the remedy and who acts. Any other
// error from Apply is a fault (a transport failure, a 5xx): reported the same
// way, with the remedy to retry, because it may clear on its own.
//
// THE REASON IS THE VENDOR'S, AND NEVER A CREDENTIAL. Said ends up in the
// fleet's coordination store and on the access route, so a vendor quotes the
// vendor's message and never a value it sent.
type Refusal struct {
	Said      string
	Remedy    string
	Actor     StepActor
	ActionURL string
}

// Error implements error.
func (r *Refusal) Error() string {
	return fmt.Sprintf("%s (%s)", r.Said, r.Remedy)
}

// ErrUnanswered is wrapped by the error of a step that may have changed the vendor
// and was never answered. A create that ends so leaves its [Record.Tried].
var ErrUnanswered = errors.New("nobody knows whether the change was made")

// vendorRefused is a vendor client's error that may be the vendor's definite
// answer refusing a call (a 4xx about the account, never a 5xx or a rate
// limit), declared by each vendor's own type as it declares VendorUnavailable.
type vendorRefused interface{ VendorRefusal() *Refusal }

// RefusalOf is err as a refusal a person fixes: a [*Refusal], or a vendor's
// definite answer in its own words. False is a fault: no answer, or Crewlet's.
func RefusalOf(err error) (*Refusal, bool) {
	if r, ok := errors.AsType[*Refusal](err); ok {
		return r, true
	}
	var v vendorRefused
	if errors.As(err, &v) {
		if r := v.VendorRefusal(); r != nil {
			return r, true
		}
	}
	return nil, false
}
