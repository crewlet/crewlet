package seataccess_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// AN ENTRY IS WITHIN REACH AS IT IS COMPARED: a space beside it is nobody's, its case is
// the vendor's own, and an open reach takes anything.
func TestAnEntryIsWithinReachAsItIsCompared(t *testing.T) {
	t.Parallel()
	listed := seataccess.Options{Lane: robots, Scope: []string{"ENG", " OPS "}}
	for _, tc := range []struct {
		opts  seataccess.Options
		entry string
		want  bool
	}{
		{listed, "ENG", true},
		{listed, " OPS", true},
		{listed, "eng", false},
		{listed, "WEB", false},
		{listed, " ", false},
		{seataccess.Options{Lane: robots, ScopeOpen: true}, "acme/anything", true},
	} {
		if got := tc.opts.Reaches(tc.entry); got != tc.want {
			t.Errorf("of %q: Reaches(%q) = %v, want %v", tc.opts.Scope, tc.entry, got, tc.want)
		}
	}
	if d := (seataccess.Desired{Scope: []string{"b", " a", "a "}}).Keyed(); !slices.Equal(d.Scope, []string{"a", "b"}) {
		t.Errorf("Keyed = %q, want each entry once as it is compared", d.Scope)
	}
}

// THE DOCUMENT IS READ AND WRITTEN AS ENTRIES ARE COMPARED, so the access a save wrote
// and the access a pass holds the vendor to are one setting.
func TestTheDocumentIsReadAndWrittenAsEntriesAreCompared(t *testing.T) {
	t.Parallel()
	role := &config.Role{Integrations: atRobots(&config.RoleConnection{Enabled: yes(), Level: "a", Scope: []string{" x "}})}
	if d, _ := seataccess.DesiredOf(nil, role, robots); !slices.Equal(d.Scope, []string{"x"}) {
		t.Fatalf("read = %q", d.Scope)
	}
	if err := seataccess.SetDesired(role, seataccess.LaneSSH, seataccess.Desired{Enabled: true, Scope: []string{" web-1", "db-1"}}); err != nil {
		t.Fatal(err)
	}
	if got := role.Integrations.SSH.Hosts; !slices.Equal(got, []string{"db-1", "web-1"}) {
		t.Fatalf("written = %q", got)
	}
}

// A SPACE BESIDE AN ENTRY IS NEVER DRIFT: the first pass grants it, and the next finds
// what the vendor holds the same and does nothing.
func TestASpaceBesideAnEntryIsNeverDrift(t *testing.T) {
	t.Parallel()
	h := newHarness()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "a", Scope: []string{" x "}})
	if report := h.sync(t, c, nil); len(report.Findings) != 0 || len(h.v.Applied) == 0 {
		t.Fatalf("the first pass applied %v with the findings %+v", h.v.Applied, report.Findings)
	}
	before := len(h.v.Applied)
	if report := h.sync(t, c, nil); len(report.Findings) != 0 {
		t.Fatalf("second pass findings = %+v", report.Findings)
	}
	if again := h.v.Applied[before:]; len(again) != 0 {
		t.Fatalf("the second pass applied %v, want nothing", again)
	}
}
