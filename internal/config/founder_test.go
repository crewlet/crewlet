package config

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// aFounder is a seed that validates: an address, a seat, a UUIDv7 and a digest.
func aFounder() FounderSeed {
	return FounderSeed{Email: "jane@example.com", Seat: "founder",
		InvitationID:     uuid.Must(uuid.NewV7()).String(),
		InvitationSHA256: operateDigest("a-secret-whatever-runs-the-engine-minted")}
}

// A FOUNDER SEED IS THE OTHER WAY THE FIRST PERSON ARRIVES, so with one a
// serving node may hold no Tier A token at all; without one, it still must.
//
// Mutation: keep requiring a token whatever the seed says, and the seeded
// posture is refused.
func TestAFounderSeedLetsADeploymentHoldNoToken(t *testing.T) {
	t.Parallel()
	b := serving()
	b.API.Auth.Tokens = nil
	refuses(t, b, "at least one token is required")
	b.API.Auth.Founder = aFounder()
	if err := b.Validate(); err != nil {
		t.Errorf("a seeded deployment with no token was refused: %v", err)
	}
}

// A SEED THAT CANNOT ISSUE ITS INVITATION IS REFUSED NAMING THE FIELD: every
// field is required once one is set, and each is held to its shape. The
// refusal never quotes the digest.
func TestAFounderSeedThatCannotIssueIsRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		mutate func(*FounderSeed)
		field  string
		want   error
	}{
		"no address":       {func(f *FounderSeed) { f.Email = "" }, "api.auth.founder.email", ErrMissing},
		"a named address":  {func(f *FounderSeed) { f.Email = "Jane <jane@example.com>" }, "api.auth.founder.email", ErrShape},
		"no seat":          {func(f *FounderSeed) { f.Seat = "" }, "api.auth.founder.seat", ErrShape},
		"a uuid4 id":       {func(f *FounderSeed) { f.InvitationID = uuid.NewString() }, "api.auth.founder.invitation_id", ErrShape},
		"an upper-case id": {func(f *FounderSeed) { f.InvitationID = strings.ToUpper(f.InvitationID) }, "api.auth.founder.invitation_id", ErrShape},
		"no digest":        {func(f *FounderSeed) { f.InvitationSHA256 = "" }, "api.auth.founder.invitation_sha256", ErrShape},
		"a short digest":   {func(f *FounderSeed) { f.InvitationSHA256 = f.InvitationSHA256[:62] }, "api.auth.founder.invitation_sha256", ErrShape},
	} {
		seed := aFounder()
		c.mutate(&seed)
		err := seed.validate(field("api.auth.founder"))
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
			continue
		}
		if got := Problems(err); len(got) != 1 || got[0].Path != c.field {
			t.Errorf("%s: %v does not name %s alone", name, err, c.field)
		}
		if seed.InvitationSHA256 != "" && strings.Contains(err.Error(), seed.InvitationSHA256) {
			t.Errorf("%s: the refusal quotes the digest: %v", name, err)
		}
	}
	var unset FounderSeed
	if err := unset.validate(field("api.auth.founder")); err != nil || !unset.IsZero() {
		t.Errorf("the unset seed is refused: %v", err)
	}
}
