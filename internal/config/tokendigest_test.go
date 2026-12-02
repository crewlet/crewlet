package config

import (
	"errors"
	"strings"
	"testing"
)

// A TOKEN HELD AS ITS DIGEST VALIDATES with no value at all: a node that only
// verifies the token never needs it.
func TestATokenHeldAsItsDigestValidates(t *testing.T) {
	t.Parallel()
	b := serving()
	b.API.Auth.Tokens[0].Token = ""
	b.API.Auth.Tokens[0].TokenSHA256 = operateDigest(operateFixture)
	if err := b.Validate(); err != nil {
		t.Fatalf("a token held as its digest was refused: %v", err)
	}
}

// A DIGEST THAT CANNOT WORK IS REFUSED AT token_sha256, never quoting it:
// beside the token, not a SHA-256, or not in lowercase hex.
func TestATokenDigestThatCannotWorkIsRefused(t *testing.T) {
	t.Parallel()
	digest := operateDigest(operateFixture)
	for name, c := range map[string]struct {
		token, digest string
		want          error
	}{
		"beside the token": {strings.Repeat("k", 32), digest, ErrConflict},
		"too short":        {"", digest[:63], ErrShape},
		"not hex":          {"", strings.Repeat("g", 64), ErrShape},
		"uppercase":        {"", strings.ToUpper(digest), ErrShape},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := serving()
			b.API.Auth.Tokens[0].Token = c.token
			b.API.Auth.Tokens[0].TokenSHA256 = c.digest
			err := b.Validate()
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), "api.auth.tokens[0].token_sha256") {
				t.Fatalf("answered %v, want %v at api.auth.tokens[0].token_sha256", err, c.want)
			}
			if strings.Contains(err.Error(), c.digest) {
				t.Errorf("the refusal carries the digest: %v", err)
			}
		})
	}
}

// NEITHER A TOKEN NOR A DIGEST IS STILL A MISSING TOKEN, and the refusal names
// both ways to give one.
func TestATokenWithNeitherValueNorDigestIsRefused(t *testing.T) {
	t.Parallel()
	b := serving()
	b.API.Auth.Tokens[0].Token = ""
	err := b.Validate()
	if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "token_sha256") {
		t.Fatalf("answered %v, want a missing token naming token_sha256", err)
	}
}

// THE OPERATE GRANT SHARES NO CREDENTIAL WITH A TOKEN HELD AS ITS DIGEST
// either: the comparison is on digests, whichever way the token is held.
func TestTheOperateGrantSharesNoCredentialWithADigestToken(t *testing.T) {
	t.Parallel()
	o := Operate{CredentialSHA256: operateDigest(operateFixture),
		AllowedSources: []string{"10.0.0.0/8"}, BackupDir: "/var/lib/crewlet/out"}
	held := []APIToken{{ID: "ops", TokenSHA256: operateDigest(operateFixture)}}
	if err := o.validateAgainst(field("operate"), held, FounderSeed{}); !errors.Is(err, ErrConflict) {
		t.Errorf("a token digest equal to the operate credential answered %v, want a conflict", err)
	}
}
