package engine

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// A COMPANY WITHOUT EMAIL MISSES NO MAIL SERVER, and one with it does: the fleet's check for a
// role that nobody runs asks this on every sweep. Nobody has to give a node the role, or take
// it from one, for a company whose agents have no email.
//
// Mutations: need the role for every company; need it for none.
func TestACompanyWithoutEmailMissesNoRole(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		company *Company
		needed  bool
	}{
		"no company yet":  {nil, false},
		"no word of it":   {&Company{Config: &config.Company{}}, false},
		"email on":        {emailCompany(t, emailDoc), true},
		"email off again": {emailCompany(t, strings.Replace(emailDoc, "enabled: true", "enabled: false", 1)), false},
	} {
		e := &Engine{}
		if tc.company != nil {
			e.epoch.current.Store(tc.company)
		}
		if got := e.roleNeeded(placement.RoleMail); got != tc.needed {
			t.Errorf("%s: a mail server is needed %v, want %v", name, got, tc.needed)
		}
	}
}
