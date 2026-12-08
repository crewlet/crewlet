package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

// operateFixture is a credential over the token floor and its digest.
const operateFixture = "an-operate-credential-of-forty-characters"

func operateDigest(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:])
}

// THE ZERO BLOCK SERVES NO OPERATE ROUTE and is valid: an engine nobody
// operates through a grant needs no setting.
func TestAnUnsetOperateBlockServesNothing(t *testing.T) {
	var o Operate
	if o.Serves() || o.Admits(operateFixture) || !o.IsZero() {
		t.Errorf("the zero block serves %v, admits %v, is zero %v", o.Serves(),
			o.Admits(operateFixture), o.IsZero())
	}
	if err := o.validate(field("operate")); err != nil {
		t.Errorf("the zero block is refused: %v", err)
	}
}

// THE GRANT ADMITS ITS OWN CREDENTIAL ALONE, and never one under the token
// floor, whose digest Tier A could still hold.
func TestTheOperateGrantAdmitsItsCredentialAlone(t *testing.T) {
	o := Operate{CredentialSHA256: operateDigest(operateFixture),
		AllowedSources: []string{"10.0.0.0/8"}, BackupDir: "/var/lib/crewlet/out"}
	if !o.Admits(operateFixture) {
		t.Error("the grant refused its own credential")
	}
	for _, other := range []string{"", operateFixture + "x", strings.ToUpper(operateFixture),
		o.CredentialSHA256} {
		if o.Admits(other) {
			t.Errorf("the grant admitted %q", other)
		}
	}
	short := Operate{CredentialSHA256: operateDigest("too-short"),
		AllowedSources: []string{"10.0.0.0/8"}, BackupDir: "/out"}
	if short.Admits("too-short") {
		t.Error("a credential under the token floor was admitted")
	}
}

// A BLOCK THAT CANNOT WORK IS REFUSED NAMING THE FIELD: a digest that is no
// SHA-256, either field without the other, and a relative backup directory.
// The refusal never quotes the digest.
func TestAnOperateBlockThatCannotWorkIsRefused(t *testing.T) {
	digest := operateDigest(operateFixture)
	sources := []string{"10.0.0.0/8"}
	for name, c := range map[string]struct {
		o     Operate
		field string
		want  error
	}{
		"not hex":          {Operate{CredentialSHA256: strings.Repeat("z", 64), AllowedSources: sources, BackupDir: "/out"}, "operate.credential_sha256", ErrShape},
		"too short":        {Operate{CredentialSHA256: digest[:40], AllowedSources: sources, BackupDir: "/out"}, "operate.credential_sha256", ErrShape},
		"upper case":       {Operate{CredentialSHA256: strings.ToUpper(digest), AllowedSources: sources, BackupDir: "/out"}, "operate.credential_sha256", ErrShape},
		"no directory":     {Operate{CredentialSHA256: digest, AllowedSources: sources}, "operate.backup_dir", ErrMissing},
		"no digest":        {Operate{AllowedSources: sources, BackupDir: "/out"}, "operate.credential_sha256", ErrMissing},
		"relative backups": {Operate{CredentialSHA256: digest, AllowedSources: sources, BackupDir: "out"}, "operate.backup_dir", ErrShape},
		"no sources":       {Operate{CredentialSHA256: digest, BackupDir: "/out"}, "operate.allowed_sources", ErrMissing},
		"every source":     {Operate{CredentialSHA256: digest, AllowedSources: []string{"0.0.0.0/0"}, BackupDir: "/out"}, "operate.allowed_sources[0]", ErrShape},
		"a bare address":   {Operate{CredentialSHA256: digest, AllowedSources: []string{"10.0.0.7"}, BackupDir: "/out"}, "operate.allowed_sources[0]", ErrShape},
		"too many backups": {Operate{CredentialSHA256: digest, AllowedSources: sources, BackupDir: "/out", BackupLimit: 101}, "operate.backup_limit", ErrOutOfRange},
	} {
		err := c.o.validate(field("operate"))
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
			continue
		}
		if got := Problems(err); len(got) != 1 || got[0].Path != c.field {
			t.Errorf("%s: %v does not name %s alone", name, err, c.field)
		}
		if strings.Contains(err.Error(), c.o.CredentialSHA256) && c.o.CredentialSHA256 != "" {
			t.Errorf("%s: the refusal quotes the digest: %v", name, err)
		}
	}
	ok := Operate{CredentialSHA256: digest, AllowedSources: sources, BackupDir: "/var/lib/crewlet/out/"}
	if err := ok.validate(field("operate")); err != nil {
		t.Errorf("a valid block is refused: %v", err)
	}
	if got := ok.StagingDir(); got != "/var/lib/crewlet/out" {
		t.Errorf("the staging directory is %q, want it cleaned", got)
	}
}

// THE GRANT ANSWERS ITS ALLOWED SOURCES ALONE, judged on the client address, an
// IPv4 address mapped into IPv6 included; an address that does not parse is
// allowed by no block.
func TestTheOperateGrantAllowsItsSourcesAlone(t *testing.T) {
	o := Operate{AllowedSources: []string{"10.0.0.0/8", "fd00::/8"}}
	for client, want := range map[string]bool{
		"10.1.2.3": true, "::ffff:10.1.2.3": true, "fd00::7": true,
		"192.0.2.1": false, "2001:db8::1": false, "": false, "not-an-address": false,
	} {
		if got := o.Allows(client); got != want {
			t.Errorf("Allows(%q) = %v, want %v", client, got, want)
		}
	}
	if got := (Operate{}).Backups(); got != DefaultOperateBackupLimit {
		t.Errorf("the unset limit is %d, want %d", got, DefaultOperateBackupLimit)
	}
}

// THE OPERATE CREDENTIAL IS A VALUE OF ITS OWN: one that is also an
// api.auth.tokens value would open the operate routes with whatever that
// token holds.
func TestTheOperateCredentialIsNoTierAToken(t *testing.T) {
	o := Operate{CredentialSHA256: operateDigest(operateFixture),
		AllowedSources: []string{"10.0.0.0/8"}, BackupDir: "/out"}
	err := o.validateAgainst(field("operate"), []APIToken{{ID: "ops", Token: operateFixture}}, FounderSeed{})
	if !errors.Is(err, ErrConflict) || strings.Contains(err.Error(), operateFixture) {
		t.Errorf("a grant sharing a token's value answered %v, want a conflict quoting neither", err)
	}
	if err := o.validateAgainst(field("operate"), []APIToken{{ID: "ops", Token: "another-value-entirely-of-its-own"}}, FounderSeed{}); err != nil {
		t.Errorf("a grant of its own was refused: %v", err)
	}
}
