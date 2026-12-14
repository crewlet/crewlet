package engine

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// aSeedOn is a founder seed onto seat, under a fresh link minted at at.
func aSeedOn(t *testing.T, seat string, at time.Time) config.FounderSeed {
	t.Helper()
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	digest := sha256.Sum256([]byte(base64.RawURLEncoding.EncodeToString(raw)))
	id, err := uuid.NewV7FromReader(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	minted := uuid.Must(uuid.FromBytes(stampedAt(id, at)))
	return config.FounderSeed{Email: "dana@example.com", Seat: seat,
		InvitationID: minted.String(), InvitationSHA256: hex.EncodeToString(digest[:])}
}

// stampedAt is id with its UUIDv7 time set to at.
func stampedAt(id uuid.UUID, at time.Time) []byte {
	ms := at.UnixMilli()
	out := id[:]
	for i := range 6 {
		out[i] = byte(ms >> (8 * (5 - i)))
	}
	return out
}

// openInvitations is the open invitations this node holds, by id.
func openInvitations(t *testing.T, e *Engine) map[string]iamdomain.InvitationRow {
	t.Helper()
	page, err := e.IAM().Invitations(t.Context(), iamdomain.InvitationsQuery{Fleet: e.FleetTime()})
	if err != nil {
		t.Fatalf("list the invitations: %v", err)
	}
	out := map[string]iamdomain.InvitationRow{}
	for _, row := range page.Invitations {
		out[row.ID] = row
	}
	return out
}

// A ROTATED OR REMOVED SEED LEAVES NO LINK THAT STILL REDEEMS: the publish that
// issues the new seed withdraws the old one's open invitation, and a publish
// with no seed withdraws every first-person invitation.
//
// Mutation: skip the withdrawal, and the first link stays open beside the
// second.
func TestARotatedFounderSeedWithdrawsTheLinkBefore(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	first := aSeedOn(t, founderSeat, time.Now())
	e.issueFounderSeed(t.Context(), e.Company(), first, e.IAMWriter(), e.IAMWriter().Now,
		e.FleetTime(), &followRun{})
	if row, ok := openInvitations(t, e)[first.InvitationID]; !ok || !row.FirstPerson {
		t.Fatalf("the first seed's invitation is not open as a first-person one: %+v", row)
	}
	second := aSeedOn(t, colleagueSeat, time.Now())
	e.issueFounderSeed(t.Context(), e.Company(), second, e.IAMWriter(), e.IAMWriter().Now,
		e.FleetTime(), &followRun{})
	open := openInvitations(t, e)
	if _, ok := open[first.InvitationID]; ok {
		t.Error("the rotated seed's invitation is still open")
	}
	if _, ok := open[second.InvitationID]; !ok {
		t.Error("the new seed's invitation was not issued")
	}
	e.issueFounderSeed(t.Context(), e.Company(), config.FounderSeed{}, e.IAMWriter(), e.IAMWriter().Now,
		e.FleetTime(), &followRun{})
	if len(openInvitations(t, e)) != 0 {
		t.Error("a publish with no seed left a first-person invitation open")
	}
}

// A SEED WHOSE ID WAS MINTED PAST THE OPERATION KEYS' HORIZON IS NEVER ISSUED:
// the ledger no longer remembers such a key, so its retry could not be told
// from a new invitation.
func TestAStaleFounderSeedIsNotIssued(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	stale := aSeedOn(t, founderSeat, time.Now().Add(-40*24*time.Hour))
	e.issueFounderSeed(t.Context(), e.Company(), stale, e.IAMWriter(), e.IAMWriter().Now,
		e.FleetTime(), &followRun{})
	if _, ok := openInvitations(t, e)[stale.InvitationID]; ok {
		t.Error("a seed minted forty days ago was issued")
	}
	ahead := aSeedOn(t, founderSeat, time.Now().Add(time.Hour))
	e.issueFounderSeed(t.Context(), e.Company(), ahead, e.IAMWriter(), e.IAMWriter().Now,
		e.FleetTime(), &followRun{})
	if _, ok := openInvitations(t, e)[ahead.InvitationID]; ok {
		t.Error("a seed minted an hour ahead was issued")
	}
}

// A FOUNDER SEED'S ID IS AN OUTSIDE INSTANT, JUDGED WITH ITS ALLOWANCES ON ONE
// READING OF THIS NODE'S CLOCK (ADR-0203): minted up to founderSkew ahead (the
// two hosts' clocks) or MintHorizon behind is fresh, and past either is not.
//
// Mutation: founderSkew to zero, and an id four minutes ahead is refused.
func TestAFounderSeedsIDIsJudgedWithItsAllowancesOnThisNodesClock(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC)
	e := &Engine{}
	for _, tc := range []struct {
		name   string
		minted time.Time
		fresh  bool
	}{
		{"four minutes ahead", now.Add(4 * time.Minute), true},
		{"six minutes ahead", now.Add(6 * time.Minute), false},
		{"a minute inside the horizon behind", now.Add(-statelog.MintHorizon + time.Minute), true},
		{"a minute past the horizon behind", now.Add(-statelog.MintHorizon - time.Minute), false},
	} {
		seed := aSeedOn(t, founderSeat, tc.minted)
		if got := e.founderIDFresh(t.Context(), seed.InvitationID, now); got != tc.fresh {
			t.Errorf("an id minted %s reads fresh %v, want %v", tc.name, got, tc.fresh)
		}
	}
}

// A FOUNDER SEED'S INVITATION IS STAMPED ON THE CAPPED CLOCK: handed a fleet
// time whose measure says the fleet is an hour ahead of this node, to within
// a nanosecond more than [fleettime.WindowClockErr], the seed's expiry is stamped on
// the raw clock; at the cap, at the fleet's latest.
//
// Mutation: stamp on the clock as handed, and this is red.
func TestAFounderSeedIsStampedOnTheRawClockPastTheMeasuresCap(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	raw := time.Now().UTC().Truncate(time.Millisecond)
	for _, tc := range []struct {
		within, from time.Duration
	}{{fleettime.WindowClockErr, time.Hour + fleettime.WindowClockErr}, {fleettime.WindowClockErr + time.Nanosecond, 0}} {
		seed := aSeedOn(t, founderSeat, time.Now())
		fleet := fleettime.New(func() time.Time { return raw },
			func() (time.Duration, time.Duration, bool) { return -time.Hour, tc.within, true })
		e.issueFounderSeed(t.Context(), e.Company(), seed, e.IAMWriter(), e.IAMWriter().Now,
			fleet, &followRun{})
		row, ok := openInvitations(t, e)[seed.InvitationID]
		want := fleettime.StoredDeadline(raw.Add(tc.from + credential.EnrolmentLinkLifetime))
		if !ok || !row.ExpiresAt.Equal(want) {
			t.Errorf("on a measure within %s the seed's invitation (open %v) expires %s, want %s",
				tc.within, ok, row.ExpiresAt.Shown(), want.Shown())
		}
	}
}
