package seatname_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/seatname"
)

var rules = map[string]seatname.Rule{
	"crewlet's cap": seatname.Crewlet,
	"meta_ads":      seatname.MetaAds,
	"a short name":  {What: "Name", Min: 3, Max: 12, LetterFirst: true},
}

// Every name the function answers passes its vendor's rule, whatever the
// handle: capitals, spaces, dots, accents, a handle too long, or none at all.
func TestEveryNameKeepsItsVendorsRule(t *testing.T) {
	handles := []string{
		"growth", "Growth Marketer", "qa.lead", "a", "--", "", "Ünïcode",
		strings.Repeat("very-long-handle-", 6), "UPPER_snake", "x1", "9lives",
	}
	for vendor, rule := range rules {
		for _, h := range handles {
			name := seatname.For(rule, h)
			if err := rule.Check(name); err != nil {
				t.Errorf("%s, handle %q: %v", vendor, h, err)
			}
			if !strings.HasPrefix(name, seatname.Prefix) {
				t.Errorf("%s, handle %q: %q does not begin with %q", vendor, h, name, seatname.Prefix)
			}
		}
	}
}

// The name is crewlet-<handle> where the vendor's names are the company's
// own: no company, no hash, nothing to strip by hand.
func TestTheNameIsCrewletAndTheHandle(t *testing.T) {
	for _, c := range []struct {
		rule         seatname.Rule
		handle, want string
	}{
		{seatname.MetaAds, "growth", "crewlet-growth"},
		{seatname.MetaAds, "Growth Marketer", "crewlet-growth-marketer"},
		{seatname.Crewlet, "qa.lead", "crewlet-qa-lead"},
		{seatname.MetaAds, "!!", "crewlet-agent"},
	} {
		if got := seatname.For(c.rule, c.handle); got != c.want {
			t.Errorf("For(%s, %q) = %q, want %q", c.rule.What, c.handle, got, c.want)
		}
	}
}

// Check refuses what each vendor refuses, so a test or a sheet can hold any
// name to it.
func TestCheckRefusesWhatTheVendorRefuses(t *testing.T) {
	for _, bad := range []string{"Crewlet-growth", "crewlet growth", "crewlet.growth", "crewlet-", "-crewlet",
		"ab", strings.Repeat("a", 31), "1crewlet"} {
		if seatname.Crewlet.Check(bad) == nil {
			t.Errorf("Crewlet's cap allowed %q", bad)
		}
	}
}

// Each vendor's length is the one it publishes, or Crewlet's cap: a longer
// handle is cut to exactly that, and never past it.
func TestEachVendorCutsToItsOwnLength(t *testing.T) {
	long := strings.Repeat("handle", 50)
	for _, c := range []struct {
		rule seatname.Rule
		max  int
	}{
		{seatname.MetaAds, 30},
	} {
		if got := seatname.For(c.rule, long); len(got) != c.max {
			t.Errorf("%s: a %d-character handle gave %d characters, want the vendor's %d",
				c.rule.What, len(long), len(got), c.max)
		}
	}
}
