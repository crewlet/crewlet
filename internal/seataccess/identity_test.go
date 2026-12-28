package seataccess_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
)

// identityVendor is a lane whose seats work with whichever account spec says.
type identityVendor struct {
	*seataccesstest.Vendor
	spec seataccess.IdentitySpec
}

func (v identityVendor) Catalog() seataccess.Catalog {
	cat := v.Vendor.Catalog()
	for i := range cat.Lanes {
		cat.Lanes[i].Identity = v.spec
	}
	return cat
}

// THE TAB SAYS WHOSE ACCOUNT THE APP SEES: the agent's own only where it is set
// to that and has a working one there, the company's only where it is set to
// that, and none in between, since the company's never stands in for an account
// that isn't ready. A lane that says nothing of it answers nothing, so it is
// never worded as the company's by accident.
//
// Mutation: answer the company's for an account that isn't ready, and a case
// fails.
func TestTheTabSaysWhoseAccountTheAppSees(t *testing.T) {
	t.Parallel()
	seat := seataccess.SeatRef{Handle: "growth", Name: "Growth Marketer"}
	choice := seataccess.IdentitySpec{Company: true, Account: true, Default: seataccess.IdentityOwn}
	company := seataccess.Desired{Enabled: true, Identity: seataccess.IdentityCompany}
	on := seataccess.Desired{Enabled: true}
	account := seataccess.Observed{Exists: true, Enabled: true, Account: "crewlet-growth", AccountID: "u-7"}
	off := account
	off.Enabled = false
	for name, c := range map[string]struct {
		spec  seataccess.IdentitySpec
		want  seataccess.Desired
		have  seataccess.Observed
		holds seataccess.IdentityHolds
		said  string
	}{
		"every agent as the company": {seataccess.CompanyOnly, on, seataccess.Observed{}, seataccess.HoldsCompany,
			"robots sees the company's account for every agent."},
		"its own, not made yet": {choice, on, seataccess.Observed{}, seataccess.HoldsNone,
			"Growth Marketer's own account isn't ready at robots, so its calls are refused until it is."},
		"its own, turned off there": {choice, on, off, seataccess.HoldsNone,
			"Growth Marketer's own account isn't ready at robots, so its calls are refused until it is."},
		"its own": {choice, on, account, seataccess.HoldsOwn, "robots sees Growth Marketer's own account."},
		"the company's": {choice, company, seataccess.Observed{}, seataccess.HoldsCompany,
			"robots sees the company's account."},
		"the company's, its own kept": {choice, company, off, seataccess.HoldsCompany,
			"robots sees the company's account. Growth Marketer's own is kept there, turned off."},
	} {
		v := identityVendor{seataccesstest.NewVendor(robotsKind), c.spec}
		got := seataccess.IdentityOf(v, nil, seat, robots, c.want, c.have)
		if got == nil || got.Holds != c.holds || got.Said != c.said || got.Choice != c.spec.Account {
			t.Errorf("%s: %+v, want %s and %q", name, got, c.holds, c.said)
		}
	}
	plain := seataccesstest.NewVendor(robotsKind)
	if got := seataccess.IdentityOf(plain, nil, seat, robots, on, seataccess.Observed{}); got != nil {
		t.Errorf("a lane that says nothing of it answers %+v", got)
	}
}
