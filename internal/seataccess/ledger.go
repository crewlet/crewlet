package seataccess

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
)

// AccountState is where an account the engine created stands, as the ledger
// records it.
type AccountState string

const (
	// AccountActive is an account the engine created and has not disabled.
	AccountActive AccountState = "active"

	// AccountDisabled is an account THIS ENGINE disabled (a seat turned off).
	// It is what tells a disable the engine performed from one somebody
	// performed at the vendor (D3).
	AccountDisabled AccountState = "disabled"

	// AccountClosed is an account the vendor shows deleted. The record stays
	// for the seat's history until the next create replaces it.
	AccountClosed AccountState = "closed"
)

// Valid reports whether s is a state this build writes.
func (s AccountState) Valid() bool {
	return s == AccountActive || s == AccountDisabled || s == AccountClosed
}

// Account is one ledger row: an account this engine created at a vendor.
//
// THE LEDGER IS WHAT LETS A PASS REACH A SEAT THAT LEFT THE DOCUMENT. Every
// teardown before it walked the current plan, so a seat removed from the
// document orphaned a live account nothing would ever disable.
type Account struct {
	// ID is the vendor's identifier for the account.
	ID string `json:"vendor_account_id"`

	// Name is the vendor's own name for it, for a person to find it there.
	Name string `json:"name,omitempty"`

	// Also are other ids the vendor's events name it by.
	Also []string `json:"also,omitempty"`

	// CreatedAt is when the engine created it, and CreatedByPass the sync
	// that did, for an audit to find the run.
	CreatedAt     time.Time `json:"created_at"`
	CreatedByPass string    `json:"created_by_pass"`

	// State is where it stands.
	State AccountState `json:"state"`

	// Adopted marks an account this engine found under its own naming with
	// no ledger row (one made before the ledger existed) and recorded rather
	// than creating a second; CreatedByPass is then the sync that adopted
	// it, and CreatedAt the vendor's own date where it gave one.
	Adopted bool `json:"adopted,omitempty"`
}

// LaneRecord is what the ledger keeps for one seat's lane between passes.
type LaneRecord struct {
	// Applied is the document's setting as of the last sync that converged
	// the lane. It is what tells drift from an edit (D2): the vendor moving
	// away from Applied while the document still asks for it is drift, and
	// the document moving away from Applied is an edit.
	Applied *Desired `json:"applied,omitempty"`

	// Observed is what the vendor showed on the last sync.
	Observed Observed `json:"observed"`

	// ObservedAt is when a pass last read Observed from the vendor: every
	// pass, a dry run included, where Sync moves only on a writing sync.
	ObservedAt time.Time `json:"observed_at,omitzero"`

	// Sync is what the last sync did.
	Sync *SyncResult `json:"sync,omitempty"`

	// Settling is what the lane's vendor is still applying, the longest of
	// what its syncs' steps reported ([StepResult.Settling]), kept
	// fleet-wide until it ends and cleared by the first write after; nil
	// where none is.
	Settling *Settling `json:"settling,omitempty"`

	// Words is the grant in the vendor's own names as the last writing sync
	// read its offer, nil where none has: what a turn names its level in,
	// since a turn's dispatch asks no vendor anything.
	Words *GrantWords `json:"words,omitempty"`

	// Shown is the same of what Observed holds and Words does not name, as the
	// last pass had it, a dry run included; nil where there is no such thing. It
	// is what a change made at the vendor is named in once it stops answering
	// ([NamedFrom]).
	Shown *GrantWords `json:"shown,omitempty"`
}

// Applying is the setting the vendor is still applying on fleet, nil where none is: the last
// sync ended well, and what it wrote settles. A vendor that is read before then may answer
// with what was there before the write, which is nobody's change.
func (lr LaneRecord) Applying(fleet fleettime.Clock) *Desired {
	if lr.Sync == nil || lr.Sync.Outcome != OutcomeOK || !lr.Settling.active(fleet) {
		return nil
	}
	return lr.Applied
}

// GrantWords is one seat's grant at a lane in its vendor's names: its level, and
// the names of its scope entries the vendor names apart from their ids.
type GrantWords struct {
	Level      *Level            `json:"level,omitempty"`
	ScopeNames map[string]string `json:"scope_names,omitempty" untrusted:"name"`
}

// GrantWordsOf is d's words in offer, nil where offer names neither its level
// nor any of its scope entries. Only a level's id, name and note are kept.
func GrantWordsOf(offer Options, d Desired) *GrantWords {
	var out GrantWords
	if l, _, ok := offer.Level(d.Level); ok {
		out.Level = &Level{ID: l.ID, Name: l.Name, Note: l.Note}
	} else if i := slices.IndexFunc(offer.UnlistedLevels, func(l Level) bool { return l.ID == d.Level }); i >= 0 {
		// THE NAME IT HAD LAST, so a level taken away at the vendor keeps it.
		last := offer.UnlistedLevels[i]
		out.Level = &last
	}
	for _, entry := range d.Scope {
		if name := offer.ScopeNames[entry]; name != "" && name != entry {
			if out.ScopeNames == nil {
				out.ScopeNames = map[string]string{}
			}
			out.ScopeNames[entry] = name
		}
	}
	if out.Level == nil && len(out.ScopeNames) == 0 {
		return nil
	}
	return &out
}

// shownWords is [LaneRecord.Shown] of lr, by offer's names.
func shownWords(offer Options, lr LaneRecord) *GrantWords {
	out := GrantWordsOf(offer, Desired{Level: lr.Observed.Level, Scope: lr.Observed.Scope})
	if out == nil || lr.Words == nil {
		return out
	}
	if out.Level != nil && lr.Words.Level != nil && out.Level.ID == lr.Words.Level.ID {
		out.Level = nil
	}
	maps.DeleteFunc(out.ScopeNames, func(entry, _ string) bool { return lr.Words.ScopeNames[entry] != "" })
	if out.Level == nil && len(out.ScopeNames) == 0 {
		return nil
	}
	return out
}

// Record is the ledger's record for one seat at one kind: the account, if the
// engine created one, and each lane's last sync. A seat with no account still
// has a record once a sync has run for it, so a failed create is reported.
type Record struct {
	Kind   integration.Kind `json:"kind"`
	Handle string           `json:"handle"`

	// Name is the seat's display name when the record was last written, for
	// a seat that has left the document.
	Name string `json:"name,omitempty"`

	// Account is the ledger row; nil where no account exists.
	Account *Account `json:"account,omitempty"`

	// Tried is when a create went out whose end nobody knows, zero where every
	// one was answered ([Catalog.Looks]). It is written BEFORE the vendor is asked,
	// so it stands after a node that died, and until the vendor was read again. A
	// person's trip is one too ([Ask.Back]).
	Tried time.Time `json:"tried,omitzero"`

	// Credential is the seat's sealed credential for this kind; nil where
	// nothing is sealed.
	Credential *Credential `json:"credential,omitempty"`

	// Leftovers is what stayed at the vendor as the seat was turned off, each
	// under a title of its own, and nothing once the seat is on again.
	Leftovers []Leftover `json:"leftovers,omitempty"`

	// Lanes are the kind's lanes the seat has a record on.
	Lanes map[Lane]LaneRecord `json:"lanes,omitempty"`
}

// Leftover is something the engine had at the vendor for a seat, such as a
// webhook, and could not take away as it turned the seat off.
//
// NO LATER PASS CAN LOOK FOR IT, since nothing is left to sign in with, so none
// can tell that somebody took it away either. The seat's record keeps it, also
// once the seat has left the document, and every pass tells of it until its
// time is over ([leftoverFor]).
type Leftover struct {
	// Title, Said, Remedy and ActionURL are the finding's ([integration.Finding]).
	// A record has one of a title.
	Title     string `json:"title"`
	Said      string `json:"said" untrusted:"fence"`
	Remedy    string `json:"remedy" untrusted:"fence"`
	ActionURL string `json:"action_url,omitempty" untrusted:"name"`

	// Until is when it is told of no more.
	Until fleettime.Deadline `json:"until"`
}

// Held reports a record whose account exists and has not been closed.
func (r Record) Held() bool {
	return r.Account != nil && r.Account.State != AccountClosed
}

// Off reports that the seat signs in nowhere: it has no account, or the last sync
// turned that off in every lane and went through. A create whose end nobody knows
// may have made one.
func (r Record) Off() bool {
	if !r.Held() {
		return r.Tried.IsZero()
	}
	return !slices.ContainsFunc(LanesOf(r.Kind), func(lane Lane) bool {
		lr := r.Lanes[lane]
		return lr.Applied == nil || lr.Applied.Enabled || lr.Sync == nil || lr.Sync.Outcome != OutcomeOK
	})
}

// Ledger is the fleet's record of the accounts the engine created and each
// seat's last sync, per kind.
//
// Every writer holds the kind's provisioning lease while it writes (the
// reconcile pass, and an access route's seat action), so a plain put cannot
// lose an update: the writes are the tail of work the lease already
// serializes, which is coord.Integrations's argument.
type Ledger interface {
	// Records is every record for kind, by handle. RAISES on an unreachable
	// store: "no accounts" and "cannot tell" send a pass down opposite paths.
	Records(ctx context.Context, kind integration.Kind) (map[string]Record, error)

	// SeatRecord is one seat's record for kind, decoded alone, and whether
	// there is one: another seat's unreadable record is no error of this one's.
	SeatRecord(ctx context.Context, kind integration.Kind, handle string) (Record, bool, error)

	// Put records one seat's record, replacing any prior one.
	Put(ctx context.Context, rec Record) error

	// Drop removes one seat's record: after a remove, or for a seat whose
	// account is gone and that the document no longer has.
	Drop(ctx context.Context, kind integration.Kind, handle string) error
}
