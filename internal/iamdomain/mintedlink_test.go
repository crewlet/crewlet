package iamdomain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// mintedFounder is an invitation onto founder under a link its issuer minted,
// asked only while nobody is enrolled.
func mintedFounder(founder, id, secret string) iamdomain.InviteMint {
	return iamdomain.InviteMint{
		Email: "founder@example.com", Grants: []iam.Grant{iam.GrantAdmin}, Seat: founder,
		ExpiresAt: brokerAt.Add(168 * time.Hour), OpID: id, Reason: "the founder seed",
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
	const secret = "a-secret-the-issuer-minted-and-delivers"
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
			Email: "founder@example.com", Login: "the.founder", Password: aPassword(),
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
			"another-secret-the-issuer-minted"))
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
	} {
		_, err := nodeWriter(rig).Invite(t.Context(), mint(mintedFounder(founder, id, "s")))
		if !errors.Is(err, iamdomain.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}
