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
	o := Operate{CredentialSHA256: operateDigest(operateFixture), BackupDir: "/var/lib/crewlet/out"}
	if !o.Admits(operateFixture) {
		t.Error("the grant refused its own credential")
	}
	for _, other := range []string{"", operateFixture + "x", strings.ToUpper(operateFixture),
		o.CredentialSHA256} {
		if o.Admits(other) {
			t.Errorf("the grant admitted %q", other)
		}
	}
	short := Operate{CredentialSHA256: operateDigest("too-short"), BackupDir: "/out"}
	if short.Admits("too-short") {
		t.Error("a credential under the token floor was admitted")
	}
}

// A BLOCK THAT CANNOT WORK IS REFUSED NAMING THE FIELD: a digest that is no
// SHA-256, either field without the other, and a relative backup directory.
// The refusal never quotes the digest.
func TestAnOperateBlockThatCannotWorkIsRefused(t *testing.T) {
	digest := operateDigest(operateFixture)
	for name, c := range map[string]struct {
		o     Operate
		field string
		want  error
	}{
		"not hex":          {Operate{CredentialSHA256: strings.Repeat("z", 64), BackupDir: "/out"}, "operate.credential_sha256", ErrShape},
		"too short":        {Operate{CredentialSHA256: digest[:40], BackupDir: "/out"}, "operate.credential_sha256", ErrShape},
		"upper case":       {Operate{CredentialSHA256: strings.ToUpper(digest), BackupDir: "/out"}, "operate.credential_sha256", ErrShape},
		"no directory":     {Operate{CredentialSHA256: digest}, "operate.backup_dir", ErrMissing},
		"no digest":        {Operate{BackupDir: "/out"}, "operate.credential_sha256", ErrMissing},
		"relative backups": {Operate{CredentialSHA256: digest, BackupDir: "out"}, "operate.backup_dir", ErrShape},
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
	ok := Operate{CredentialSHA256: digest, BackupDir: "/var/lib/crewlet/out/"}
	if err := ok.validate(field("operate")); err != nil {
		t.Errorf("a valid block is refused: %v", err)
	}
	if got := ok.StagingDir(); got != "/var/lib/crewlet/out" {
		t.Errorf("the staging directory is %q, want it cleaned", got)
	}
}
