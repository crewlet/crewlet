package seataccess_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// robotsOffer is the robots' levels as read: Admin administers.
var robotsOffer = seataccess.Options{Lane: robots, Live: true,
	Levels: []seataccess.Level{
		{ID: "role-ro", Name: "View"},
		{ID: "role-std", Name: "Build"},
		{ID: "role-admin", Name: "Admin", Administers: true},
	}}

// A RAISE IS ASKED A STEP-UP WHEREVER IT CANNOT BE TOLD NOT TO BE ONE (D10).
//
// On an offer that was read, the vendor's own facts decide: a raise to the
// Admin Role asks, a move between ordinary roles does not. On an offer nobody
// could read, a turn-on or a change of level asks, since which level
// administers is unknown; turning off and changing nothing never ask. A lane
// managed outside Crewlet never asks, since the engine grants nothing there.
// Mutation: judge an unread offer as the vendor's facts, or ask of an external
// lane, and a case here fails.
func TestAStepUpFailsClosedOnAnUnreadOffer(t *testing.T) {
	t.Parallel()
	unread := seataccess.UnreadOffers(nil, robotsKind, false)[robots]
	external := seataccess.UnreadOffers(nil, robotsKind, true)[robots]
	on := func(level string) seataccess.Desired {
		return seataccess.Desired{Enabled: true, Level: level}
	}
	off := seataccess.Desired{Level: "role-std"}
	for name, tc := range map[string]struct {
		opts          seataccess.Options
		before, after seataccess.Desired
		want          bool
	}{
		"read: a raise to admin":         {robotsOffer, on("role-std"), on("role-admin"), true},
		"read: an ordinary move":         {robotsOffer, on("role-ro"), on("role-std"), false},
		"unread: a turn-on":              {unread, off, on("role-std"), true},
		"unread: a change of level":      {unread, on("role-ro"), on("role-std"), true},
		"unread: a turn-off":             {unread, on("role-admin"), off, false},
		"unread: the same level, again":  {unread, on("role-std"), on("role-std"), false},
		"external: a turn-on at a level": {external, off, on("role-admin"), false},
	} {
		if got := seataccess.AsksStepUp(tc.opts, tc.before, tc.after); got != tc.want {
			t.Errorf("%s: asks step-up = %v, want %v", name, got, tc.want)
		}
	}
}

// robotsSeats is a company with the robots connected and the SRE on it at
// level.
func robotsSeats(level string, enabled bool) *config.Company {
	return &config.Company{
		Integrations: config.Integrations{Connections: map[string]config.Connection{"robots": {}}},
		Roles: []config.Role{{Name: "SRE", Handle: "sre",
			Integrations: atRobots(&config.RoleConnection{
				Enabled: &enabled, Level: level})}},
	}
}

// A WRITE OF THE DOCUMENT IS A RAISE WHERE ITS SEATS MOVE UP, AND ONLY THERE.
//
// The decider compares the revision replaced with the one proposed, seat by
// seat and lane by lane: the SRE moved to the Admin Role is a raise, a seat
// new to the document already at it is too, and a write that leaves every
// seat's setting as it was is never one and reads no vendor at all.
// Mutation: compare the proposal alone, or read the vendor for a write that
// moves no seat, and a case here fails.
func TestAWriteRaisesOnlyWhereASeatMovesUp(t *testing.T) {
	t.Parallel()
	reads := 0
	offers := func(kind integration.Kind) map[seataccess.Lane]seataccess.Options {
		reads++
		if kind != robotsKind {
			return nil
		}
		return map[seataccess.Lane]seataccess.Options{robots: robotsOffer}
	}
	std, admin := robotsSeats("role-std", true), robotsSeats("role-admin", true)
	if got := seataccess.RaisesBetween(std, admin, offers); len(got) != 1 ||
		got[0] != (seataccess.Raise{Kind: robotsKind, Handle: "sre",
			Lane: robots}) {
		t.Errorf("std to admin = %+v, want the SRE's robots", got)
	}
	if got := seataccess.RaisesBetween(nil, admin, offers); len(got) != 1 {
		t.Errorf("a first document with the SRE at admin = %+v, want one raise", got)
	}
	if got := seataccess.RaisesBetween(admin, std, offers); len(got) != 0 {
		t.Errorf("a lowering = %+v, want none", got)
	}
	reads = 0
	if got := seataccess.RaisesBetween(admin, robotsSeats("role-admin", true), offers); len(got) != 0 ||
		reads != 0 {
		t.Errorf("an unchanged seat = %+v after %d vendor reads, want none and none", got, reads)
	}
}

// LOWERING IS NEVER A RAISE, even to a role that administers and even where no
// offer could be read, so a unit's lead may always lower an agent.
// Mutation: judge a lowered level by the vendor's offer alone, and both fail.
func TestLoweringAnAgentIsNoRaiseWhateverTheOffer(t *testing.T) {
	t.Parallel()
	at := func(level string) *config.Company {
		on := true
		return &config.Company{
			Integrations: config.Integrations{SSH: &config.SSH{Enabled: true, Hosts: []config.SSHHost{{ID: "api-1"}},
				Provisioning: &config.SSHProvisioning{CertificateAuthority: "${SSH_CA}"}}},
			Roles: []config.Role{{Name: "SRE", Handle: "sre", Integrations: config.RoleIntegrations{
				SSH: &config.RoleSSH{Enabled: &on, Level: level, Hosts: []string{"api-1"}}}}},
		}
	}
	unread := func(kind integration.Kind) map[seataccess.Lane]seataccess.Options {
		return seataccess.UnreadOffers(nil, kind, false)
	}
	read, operate := at(config.SSHLevelRead), at(config.SSHLevelOperate)
	if got := seataccess.RaisesBetween(operate, read, unread); len(got) != 0 {
		t.Errorf("Operate to Read = %+v, want no raise", got)
	}
	if got := seataccess.RaisesBetween(read, operate, unread); len(got) != 1 {
		t.Errorf("Read to Operate = %+v, want one raise", got)
	}
}

// KEEPING THE VENDOR'S SETTING WRITES EACH VENDOR'S OWN TERMS (D2, D3).
//
// An account turned off at the vendor is kept off with the role the document
// names, so turning it back on restores that; an account at another role keeps
// that role, and its permissions and scope as the vendor has them. An account
// that is not there is off. Mutation: keep the observed state wholesale, or the
// document's, and a case here fails.
func TestKeepingTheVendorsSettingWritesItsOwnTerms(t *testing.T) {
	t.Parallel()
	want := seataccess.Desired{Enabled: true, Level: "role-std"}
	got := seataccess.KeptAccess(robots, want,
		seataccess.Observed{Exists: true, Enabled: false})
	if got.Enabled || got.Level != "role-std" {
		t.Errorf("kept off = %+v; want off at the document's role", got)
	}
	got = seataccess.KeptAccess(robots, want,
		seataccess.Observed{Exists: true, Enabled: true, Level: "role-ro", Scope: []string{"eu"},
			Permissions: seataccess.Permissions{"contents": config.PermissionRead}})
	if !got.Enabled || got.Level != "role-ro" || !slices.Equal(got.Scope, []string{"eu"}) ||
		got.Permissions["contents"] != config.PermissionRead {
		t.Errorf("kept the vendor's role = %+v; want on at role-ro, on eu alone, reading contents", got)
	}
	if got = seataccess.KeptAccess(robots, want, seataccess.Observed{Enabled: true}); got.Enabled {
		t.Errorf("kept an account that is not there = %+v; want off", got)
	}
}

// A KIND THE ENGINE STARTS GRANTING IS A TURN-ON, in two writes as in one.
//
// The SRE is set to the robots' Admin level while the robots are handed in from
// outside Crewlet, which grants nothing and asks nobody. A later write adds the
// provisioning block and moves no seat setting at all, yet from it on the
// engine creates the account at that role, so that write is the raise.
// Mutation: compare the seat with its prior setting whatever the kind's mode,
// and the second write passes with no person asked.
func TestAKindTheEngineStartsGrantingIsATurnOn(t *testing.T) {
	t.Parallel()
	offers := func(kind integration.Kind) map[seataccess.Lane]seataccess.Options {
		if kind != robotsKind {
			return nil
		}
		return map[seataccess.Lane]seataccess.Options{robots: robotsOffer}
	}
	external := robotsSeats("role-admin", true)
	external.Integrations = config.Integrations{}
	provisioned := robotsSeats("role-admin", true)
	got := seataccess.RaisesBetween(external, provisioned, offers)
	if len(got) != 1 || got[0] != (seataccess.Raise{Kind: robotsKind,
		Handle: "sre", Lane: robots}) {
		t.Errorf("provisioning a kind under a seat already at admin = %+v, want the SRE's robots", got)
	}
	if got := seataccess.RaisesBetween(provisioned, robotsSeats("role-admin", true), offers); len(got) != 0 {
		t.Errorf("a provisioned kind left as it was = %+v, want none", got)
	}
	if got := seataccess.RaisesBetween(external, robotsSeats("role-std", true), offers); len(got) != 0 {
		t.Errorf("provisioning a kind under a seat at an ordinary role = %+v, want none", got)
	}
}
