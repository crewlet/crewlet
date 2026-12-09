package config

import (
	"errors"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/iam"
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

// TWO ENTRIES ADMITTING ONE BEARER ARE REFUSED, whichever form each holds it
// in: otherwise which id the bearer acts as is left to chance.
func TestTwoEntriesAdmittingOneTokenAreRefused(t *testing.T) {
	t.Parallel()
	value := strings.Repeat("k", 32)
	for name, second := range map[string]APIToken{
		"value and digest": {ID: "ops", TokenSHA256: operateDigest(value), Grants: []iam.Grant{iam.GrantAdmin}},
		"value twice":      {ID: "ops", Token: value, Grants: []iam.Grant{iam.GrantAdmin}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := serving()
			b.API.Auth.Tokens = append(b.API.Auth.Tokens, second)
			err := b.Validate()
			if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "api.auth.tokens[1]") ||
				!strings.Contains(err.Error(), "api.auth.tokens[0]") {
				t.Fatalf("answered %v, want a conflict at api.auth.tokens[1] naming [0]", err)
			}
		})
	}
	t.Run("digest twice", func(t *testing.T) {
		t.Parallel()
		b := serving()
		b.API.Auth.Tokens[0] = APIToken{ID: "founder", TokenSHA256: operateDigest(value), Grants: []iam.Grant{iam.GrantAdmin}}
		b.API.Auth.Tokens = append(b.API.Auth.Tokens,
			APIToken{ID: "ops", TokenSHA256: operateDigest(value), Grants: []iam.Grant{iam.GrantAdmin}})
		if err := b.Validate(); !errors.Is(err, ErrConflict) {
			t.Fatalf("answered %v, want a conflict", err)
		}
	})
	t.Run("the founder's invitation secret", func(t *testing.T) {
		t.Parallel()
		b := serving()
		b.API.Auth.Founder.InvitationSHA256 = operateDigest(value)
		if err := b.Validate(); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "invitation_sha256") {
			t.Fatalf("answered %v, want a conflict naming invitation_sha256", err)
		}
	})
}

// AN EMPTY token_sha256 IS REPORTED WHERE IT WAS WRITTEN, as a ${VAR} that
// resolved to nothing arrives: at token_sha256, never at token.
func TestAnEmptyTokenDigestIsReportedAtItsField(t *testing.T) {
	t.Parallel()
	var auth APIAuth
	if err := yaml.Unmarshal([]byte("tokens:\n  - id: ops\n    token_sha256: \"\"\n    grants: [admin]\n"), &auth); err != nil {
		t.Fatal(err)
	}
	err := auth.validateTokens(field("api.auth"), true)
	if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "api.auth.tokens[0].token_sha256") {
		t.Fatalf("answered %v, want a missing value at api.auth.tokens[0].token_sha256", err)
	}
}
