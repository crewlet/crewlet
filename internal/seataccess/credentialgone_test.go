package seataccess_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
)

// opsOf is the ops a plan takes on one lane, in order.
func opsOf(plan map[seataccess.Lane][]seataccess.Step, lane seataccess.Lane) []seataccess.Op {
	var out []seataccess.Op
	for _, step := range plan[lane] {
		out = append(out, step.Op)
	}
	return out
}

// A CREDENTIAL DELETED AT THE VENDOR IS RE-MINTED. The ledger records a sealed
// credential, and the vendor proves the account holds none, so the sealed value
// authenticates as nothing: a seat that is on is given a fresh one, rather than
// being reported in sync over a credential every call refuses.
func TestACredentialGoneAtTheVendorIsReMinted(t *testing.T) {
	t.Parallel()
	vendor := seataccesstest.NewVendor(robotsKind, "APP_KEY")
	lane := robots
	record := &seataccess.Record{
		Kind: robotsKind, Handle: "sre",
		Account:    &seataccess.Account{ID: "u-1", State: seataccess.AccountActive},
		Credential: &seataccess.Credential{Variable: "ROBOTS_APP_KEY_SRE"},
	}
	on := seataccess.Desired{Enabled: true, Level: "a"}
	held := seataccess.Observed{Exists: true, Enabled: true, Level: "a", AccountID: "u-1"}
	gone := held
	gone.CredentialGone = true

	for _, tc := range []struct {
		name string
		want seataccess.Desired
		have seataccess.Observed
		ask  seataccess.Ask
		ops  []seataccess.Op
	}{
		{name: "held: nothing to do", want: on, have: held},
		{name: "gone: re-minted", want: on, have: gone, ops: []seataccess.Op{seataccess.OpMint}},
		{
			name: "gone with a rotation asked: one mint, no rotation of a dead key",
			want: on, have: gone, ask: seataccess.Ask{Rotate: true},
			ops: []seataccess.Op{seataccess.OpMint},
		},
		{
			name: "gone and the seat off: no mint, and the dead sealed value is cleared",
			want: seataccess.Desired{Level: "a"}, have: gone,
			ops: []seataccess.Op{seataccess.OpDisable, seataccess.OpRevoke},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan, err := seataccess.Plan(vendor, seataccess.SeatInput{
				Seat:   seataccess.SeatRef{Handle: "sre"},
				Want:   map[seataccess.Lane]seataccess.Desired{lane: tc.want},
				Have:   map[seataccess.Lane]seataccess.Observed{lane: tc.have},
				Record: record, Ask: tc.ask,
			})
			if err != nil {
				t.Fatalf("plan: %v", err)
			}
			if got := opsOf(plan, lane); !slices.Equal(got, tc.ops) {
				t.Errorf("ops = %q, want %q", got, tc.ops)
			}
		})
	}
}

// shownGone is what a vendor shows that has no credential at handle's account any more.
func shownGone(obs seataccess.Observation, handle string) seataccess.Observation {
	for lane, one := range obs[handle] {
		one.CredentialGone = true
		obs[handle][lane] = one
	}
	return obs
}

// forgetful is a vendor that lost the credential of sre's account.
type forgetful struct{ *seataccesstest.Vendor }

func (v forgetful) Open(ctx context.Context, in seataccess.OpenInput) (seataccess.Session, error) {
	s, err := v.Vendor.Open(ctx, in)
	return forgetfulSession{s}, err
}

type forgetfulSession struct{ seataccess.Session }

func (s forgetfulSession) Observe(ctx context.Context, in seataccess.ObserveInput) (seataccess.Observation, error) {
	obs, err := s.Session.Observe(ctx, in)
	return shownGone(obs, "sre"), err
}

// AND THE RECORD HAS THE NEW ONE, not that there is none: the vendor was read before the mint,
// and until the next sync reads it again the record is what says how the account stands.
func TestAReplacedCredentialIsNotRecordedAsGone(t *testing.T) {
	t.Parallel()
	h, doc := newHarness(), company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	h.sync(t, doc, nil)
	first := slices.Clone(h.v.Account("sre").Keys)
	if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return at }, nil),
		Vendor: forgetful{h.v}, Open: seataccess.OpenInput{Config: doc}, Ledger: h.ledger, Sink: h.sink,
		Pass: "pass-2", By: "reconcile loop", Now: func() time.Time { return at },
	}); err != nil {
		t.Fatal(err)
	}
	if now := h.v.Account("sre").Keys; len(now) != 1 || slices.Equal(now, first) {
		t.Fatalf("its account has %q, and had %q: nothing was minted", now, first)
	}
	if got := h.record(t).Lanes[robots].Observed; !got.Exists || !got.Enabled || got.CredentialGone {
		t.Errorf("after the mint the record says %+v", got)
	}
}

// THE RETIRE AFTER A MINT READS THE MINT'S CREDENTIAL ID, the latest first,
// and nothing where no earlier step minted one.
func TestPriorCredentialID(t *testing.T) {
	t.Parallel()
	in := seataccess.ApplyInput{Prior: []seataccess.StepResult{
		{AccountID: "u-1"},
		{Minted: []seataccess.Minted{{Field: "APP_KEY", CredentialID: "k-1"}}},
		{Minted: []seataccess.Minted{{Field: "APP_KEY", CredentialID: "k-2"}, {Field: "EMAIL"}}},
	}}
	if got := in.PriorCredentialID("APP_KEY"); got != "k-2" {
		t.Errorf("APP_KEY = %q, want the latest mint", got)
	}
	if got := in.PriorCredentialID("EMAIL"); got != "" {
		t.Errorf("EMAIL = %q, want none: that mint carried no id", got)
	}
	if got := (seataccess.ApplyInput{}).PriorCredentialID("APP_KEY"); got != "" {
		t.Errorf("an op's first step = %q, want none", got)
	}
}

// WHO TURNED AN ACCOUNT OFF is the ledger's answer where it has a record, and
// the vendor's marker only where it has none: a stale marker never makes
// somebody's own disable read as this engine's.
func TestDisabledByOf(t *testing.T) {
	t.Parallel()
	recorded := func(state seataccess.AccountState) seataccess.Record {
		return seataccess.Record{Account: &seataccess.Account{ID: "u-1", State: state}}
	}
	for _, tc := range []struct {
		name     string
		marked   bool
		rec      seataccess.Record
		recorded bool
		want     seataccess.DisabledBy
	}{
		{"ledger says off", false, recorded(seataccess.AccountDisabled), true, seataccess.DisabledByCrewlet},
		{"ledger says active, stale marker", true, recorded(seataccess.AccountActive), true, seataccess.DisabledByHand},
		{"no record, marker", true, seataccess.Record{}, false, seataccess.DisabledByCrewlet},
		{"no record, no marker", false, seataccess.Record{}, false, seataccess.DisabledByHand},
		{"record with no account, marker", true, seataccess.Record{Handle: "sre"}, true, seataccess.DisabledByCrewlet},
	} {
		if got := seataccess.DisabledByOf(tc.marked, tc.rec, tc.recorded); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
