package iamdomain_test

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// mintedSecret is a link secret as an issuer must mint one: 32 bytes from a
// CSPRNG, base64url without padding.
func mintedSecret() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// mintedFounder is an invitation onto founder under a link its issuer minted,
// asked only while nobody is enrolled.
func mintedFounder(founder, id, secret string) iamdomain.InviteMint {
	return iamdomain.InviteMint{
		Email: "founder@example.com", Grants: []iam.Grant{iam.GrantAdmin}, Seat: founder,
		ExpiresAt: fleettime.StoredDeadline(brokerAt.Add(168 * time.Hour)), OpID: id, Reason: "the founder seed",
		Link:      &iamdomain.InviteLink{ID: id, Verifier: iamdomain.InvitationVerifier(secret)},
		Unclaimed: true,
	}
}

// AN INVITATION WHOSE LINK ITS ISSUER MINTED takes that link's id and verifier,
// so the issuer's secret redeems it, the engine holding none; asked again it
// writes nothing; and once anybody is enrolled it is refused, so a seeded first
// person is seeded once.
//
// Mutation: derive the id from the key whatever the mint says, and the
// minted secret opens nothing; drop the enrolment check, and a claimed company
// is invited into again.
func TestAMintedLinkInvitesTheFirstPersonOnce(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	founder := rig.vacantSeat("founder")
	id := uuid.Must(uuid.NewV7()).String()
	secret := mintedSecret()
	node := nodeWriter(rig)

	var issued iamdomain.InviteIssued
	if err := rig.draining(func() error {
		var err error
		issued, err = node.Invite(t.Context(), mintedFounder(founder, id, secret))
		return err
	}); err != nil {
		t.Fatalf("the minted invitation was refused: %v", err)
	}
	rig.drain()
	if issued.ID != id || issued.Secret != "" {
		t.Fatalf("issued %q with secret %q, want the minted id and no secret held",
			issued.ID, issued.Secret)
	}
	if err := rig.draining(func() error {
		_, err := node.Invite(t.Context(), mintedFounder(founder, id, secret))
		return err
	}); err != nil {
		t.Fatalf("the same minted invitation asked again was refused: %v", err)
	}
	rig.drain()

	person := uuid.Must(uuid.NewV7()).String()
	if err := rig.draining(func() error {
		_, err := node.Redeem(t.Context(), iamdomain.Redemption{
			PersonID: person, Stage: iam.StageActive, Name: "The founder",
			Email: "founder@example.com", Login: "the.founder", Password: aPassword(person),
			Grants: []iam.Grant{iam.GrantAdmin}, Seat: founder,
			Invitation: id, InvitationSecret: secret,
			OpID: "op-redeem-" + person, Reason: "redeemed the seeded invitation",
		})
		return err
	}); err != nil {
		t.Fatalf("the minted secret did not redeem the invitation: %v", err)
	}
	rig.drain()

	again := uuid.Must(uuid.NewV7()).String()
	err := rig.draining(func() error {
		_, err := node.Invite(t.Context(), mintedFounder(rig.vacantSeat("second"), again,
			mintedSecret()))
		return err
	})
	if !errors.Is(err, iamdomain.ErrClaimed) {
		t.Fatalf("an invitation asked only while unclaimed was answered %v once "+
			"somebody is enrolled, want ErrClaimed", err)
	}
}

// A MINTED LINK IS HELD TO ITS SHAPE: its id is a UUIDv7 and the operation
// key, and its verifier a SHA-256 in lowercase hex, refused before anything
// is published.
func TestAMintedLinkOfTheWrongShapeIsRefused(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	founder := rig.vacantSeat("founder")
	id := uuid.Must(uuid.NewV7()).String()
	for name, mint := range map[string]func(iamdomain.InviteMint) iamdomain.InviteMint{
		"an id that is no uuid7": func(m iamdomain.InviteMint) iamdomain.InviteMint {
			m.Link.ID, m.OpID = uuid.NewString(), m.Link.ID
			return m
		},
		"an id that is not the key": func(m iamdomain.InviteMint) iamdomain.InviteMint {
			m.OpID = uuid.Must(uuid.NewV7()).String()
			return m
		},
		"a verifier that is no digest": func(m iamdomain.InviteMint) iamdomain.InviteMint {
			m.Link.Verifier = "not-a-digest"
			return m
		},
		"an id spelled upper case": func(m iamdomain.InviteMint) iamdomain.InviteMint {
			m.Link.ID = strings.ToUpper(m.Link.ID)
			m.OpID = m.Link.ID
			return m
		},
	} {
		_, err := nodeWriter(rig).Invite(t.Context(), mint(mintedFounder(founder, id, "s")))
		if !errors.Is(err, iamdomain.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

// A FIRST-PERSON INVITATION IS REFUSED AT ITS REDEMPTION once anybody is
// enrolled, not only at its issue: a person enrolled meanwhile spends it.
//
// Mutation: ask only at the issue, and the link redeems as admin beside them.
func TestAFirstPersonInvitationIsSpentByAnybodyJoining(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	founder := rig.vacantSeat("founder")
	id, secret := uuid.Must(uuid.NewV7()).String(), mintedSecret()
	node := nodeWriter(rig)
	if err := rig.draining(func() error {
		_, err := node.Invite(t.Context(), mintedFounder(founder, id, secret))
		return err
	}); err != nil {
		t.Fatalf("the minted invitation was refused: %v", err)
	}
	rig.drain()
	if err := rig.draining(func() error {
		_, err := node.Create(t.Context(), iamdomain.Creation{
			PersonID: uuid.Must(uuid.NewV7()).String(), Kind: iam.KindPerson,
			Stage: iam.StageActive, Name: "Priya Shah", Email: "priya@example.com",
			Login: "priya.shah", Seat: rig.vacantSeat("priya"),
			LinkExpiresAt: fleettime.StoredDeadline(brokerAt.Add(168 * time.Hour)), OpID: operationKey(), Reason: "a hire",
		})
		return err
	}); err != nil {
		t.Fatalf("create somebody: %v", err)
	}
	rig.drain()
	person := uuid.Must(uuid.NewV7()).String()
	err := rig.draining(func() error {
		_, err := node.Redeem(t.Context(), iamdomain.Redemption{
			PersonID: person, Stage: iam.StageActive, Name: "The founder",
			Email: "founder@example.com", Login: "the.founder", Password: aPassword(person),
			Grants: []iam.Grant{iam.GrantAdmin}, Seat: founder,
			Invitation: id, InvitationSecret: secret,
			OpID: "op-redeem-" + person, Reason: "redeemed late",
		})
		return err
	})
	if err == nil {
		t.Fatal("a first-person invitation redeemed after somebody had joined")
	}
}

// A MINTED LINK ASKED AGAIN WITH ANOTHER DIGEST IS ANOTHER INVITATION, refused
// under the same key, so a rotated secret never leaves the old one working.
//
// Mutation: compare the address, grants and seat alone, and the second ask
// is answered as the first.
func TestAMintedLinkAskedWithAnotherDigestIsRefused(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	founder := rig.vacantSeat("founder")
	id := uuid.Must(uuid.NewV7()).String()
	node := nodeWriter(rig)
	if err := rig.draining(func() error {
		_, err := node.Invite(t.Context(), mintedFounder(founder, id, mintedSecret()))
		return err
	}); err != nil {
		t.Fatalf("the minted invitation was refused: %v", err)
	}
	rig.drain()
	err := rig.draining(func() error {
		_, err := node.Invite(t.Context(), mintedFounder(founder, id, mintedSecret()))
		return err
	})
	if !errors.Is(err, iamdomain.ErrOperationReused) {
		t.Fatalf("the same id with another digest answered %v, want ErrOperationReused", err)
	}
}

// A SECRET OF ANY OTHER SHAPE IS NEVER ADMITTED, whatever digest was stored:
// an outside issuer's secret is held to the 32 bytes the engine's own carry.
func TestOnlyAWholeSecretIsAdmitted(t *testing.T) {
	t.Parallel()
	for _, secret := range []string{"short", mintedSecret() + "=", mintedSecret()[:42], strings.Repeat("!", 43)} {
		row := iamdomain.InvitationRow{Verifier: iamdomain.InvitationVerifier(secret)}
		if row.Admits(secret) {
			t.Errorf("a secret %q of the wrong shape was admitted", secret)
		}
	}
	whole := mintedSecret()
	if !(iamdomain.InvitationRow{Verifier: iamdomain.InvitationVerifier(whole)}).Admits(whole) {
		t.Error("a whole secret was refused")
	}
}
