package seataccess

import "github.com/crewlet/crewlet/internal/config"

// IdentityMode is whose account a seat works with at an app, on a lane where a company
// chooses it. The values are stored (`identity` in a seat's block).
type IdentityMode string

const (
	// IdentityOwn is an account of the seat's own.
	IdentityOwn IdentityMode = config.SeatIdentityOwn
	// IdentityCompany is the company's, which every seat on it shares.
	IdentityCompany IdentityMode = config.SeatIdentityCompany
)

// Valid reports whether m is a mode this build stores; empty is the lane's
// default ([IdentitySpec.Default]).
func (m IdentityMode) Valid() bool { return m == IdentityOwn || m == IdentityCompany }

// IdentitySpec is whose account a lane's seats work with, statically. The zero value is a
// lane that says nothing of it.
type IdentitySpec struct {
	// Company is a lane where a seat works with the company's account.
	Company bool

	// Account is a lane where a company chooses, seat by seat, between that and an account
	// of the seat's own, which the lane's changes make. A seat on the company's has its own
	// turned off and kept ([Catalog.accountFor]).
	Account bool

	// Default is what a seat that nobody chose for works as, where Account is.
	Default IdentityMode
}

// CompanyOnly is the spec of a lane whose seats all work with the company's account.
var CompanyOnly = IdentitySpec{Company: true}

// ModeOf is the mode d asks for on a lane with spec s: the company's where nobody
// chooses, and the lane's default where d names none.
func (s IdentitySpec) ModeOf(d Desired) IdentityMode {
	switch {
	case !s.Account:
		return IdentityCompany
	case d.Identity.Valid():
		return d.Identity
	case s.Default.Valid():
		return s.Default
	}
	return IdentityCompany
}

// accountFor is what d asks of the account that lane's changes make for a seat. FOR ONE THAT
// WORKS AS THE COMPANY THAT IS NOTHING: an account it had is turned off as for a seat that is
// off, and its record stays, or turning it on again would be undoing somebody's hand.
func (c Catalog) accountFor(lane Lane, d Desired) Desired {
	if spec, ok := c.Lane(lane); ok && spec.SharesAccount(d) {
		d.Enabled = false
	}
	return d
}

// SharesAccount reports a seat that is on and works as the company, on a lane whose changes
// would make it an account of its own.
func (s LaneSpec) SharesAccount(d Desired) bool {
	return d.Enabled && s.Identity.Account && s.Identity.ModeOf(d) == IdentityCompany
}

// IdentityHolds is whose account a seat's calls go as now.
type IdentityHolds string

// Whose account the app sees: the seat's own, the company's, or none.
const (
	HoldsOwn     IdentityHolds = "own"
	HoldsCompany IdentityHolds = "company"
	// HoldsNone is a seat whose calls are refused until its own account is ready. The
	// company's is never put in its place.
	HoldsNone IdentityHolds = "none"
)

// IdentityAnswer is whose account a seat works with at a lane, as the Agents tab draws it
// and Ask Crewlet reads it, worded here once.
type IdentityAnswer struct {
	// Choice is a lane where a company chooses in the agent's own setting
	// ([IdentitySpec.Account]); absent where every agent works as the company.
	Choice bool `json:"choice,omitempty"` //wiregate:absent-is-false what a lane without the choice is

	// Mode is the document's setting, Holds who the app sees now.
	Mode  IdentityMode  `json:"mode"`
	Holds IdentityHolds `json:"holds"`

	// Name and ID are the seat's own account as the app names it, empty where it has none.
	Name string `json:"name,omitempty"`
	ID   string `json:"id,omitempty"`

	// Said is the one line of it: who the app sees.
	Said string `json:"said"`
}

// IdentityOf is whose account the seat works with at lane for the access answer, or nil
// where the lane says nothing of it. have is the seat's own account there.
func IdentityOf(v Vendor, c *config.Company, seat SeatRef, lane Lane, want Desired, have Observed) *IdentityAnswer {
	spec, ok := v.Catalog().Lane(lane)
	if !ok || !spec.Identity.Company {
		return nil
	}
	app, agent := KindNameIn(c, lane.Kind()), seat.Label()
	out := &IdentityAnswer{Choice: spec.Identity.Account, Mode: spec.Identity.ModeOf(want), Holds: HoldsCompany}
	if !out.Choice {
		out.Said = app + " sees the company's account for every agent."
		return out
	}
	if have.Exists {
		out.Name, out.ID = have.Account, have.AccountID
	}
	switch {
	case out.Mode == IdentityCompany:
		out.Said = app + " sees the company's account."
		if have.Exists {
			out.Said += " " + agent + "'s own is kept there, turned off."
		}
	case have.Exists && have.Enabled:
		out.Holds, out.Said = HoldsOwn, app+" sees "+agent+"'s own account."
	default:
		out.Holds = HoldsNone
		out.Said = agent + "'s own account isn't ready at " + app + ", so its calls are refused until it is."
	}
	return out
}
