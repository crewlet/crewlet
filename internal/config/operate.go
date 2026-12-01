package config

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"path/filepath"
	"strings"

	"github.com/crewlet/crewlet/internal/secrets"
)

// ---- operate --------------------------------------------------------------- //

// Operate is the operate grant: the one credential that reaches the
// `/operate/` routes, and nothing else, held by whatever runs this engine (an
// orchestrator, a Kubernetes operator). See docs/guides/operate.md.
//
// ONLY THE CREDENTIAL'S DIGEST IS HERE. Its holder keeps the credential; this
// file, its renders and its backups carry a value that opens nothing. Not
// tagged `secret`: a digest is no credential position.
type Operate struct {
	// CredentialSHA256 is the lowercase hex SHA-256 of the operate
	// credential. Set, the operate routes are served; empty, they are not.
	CredentialSHA256 string `yaml:"credential_sha256,omitempty" json:"credential_sha256,omitempty" js:"pattern=^[0-9a-f]{64}$" desc:"Lowercase hex SHA-256 of the operate credential, the one bearer the /operate/ routes accept and no other route does. Empty serves no operate route. The credential itself is never written here."`

	// BackupDir is the directory an operate backup is written under, one
	// new directory per backup. REQUIRED with the credential: the caller
	// never names a path on this host.
	BackupDir string `yaml:"backup_dir,omitempty" json:"backup_dir,omitempty" js:"maxlen=4096" desc:"Absolute directory on this node an operate backup is written under, one new directory per backup. Required with credential_sha256."`
}

// IsZero lets an unset block drop out of a JSON round trip.
func (o Operate) IsZero() bool { return o.CredentialSHA256 == "" && o.BackupDir == "" }

// Serves reports whether this engine serves the operate routes.
func (o Operate) Serves() bool { return o.CredentialSHA256 != "" }

// Admits reports whether a presented bearer is the operate credential.
//
// A VALUE UNDER THE TIER A TOKEN FLOOR NEVER MATCHES, so the digest of a short
// credential is a grant nobody can use: the floor holds though the engine never
// sees the credential. The digests are compared in constant time.
func (o Operate) Admits(presented string) bool {
	want, err := hex.DecodeString(o.CredentialSHA256)
	if err != nil || len(want) != sha256.Size || presented == "" ||
		secrets.CheckOperatorToken(presented) != nil {
		return false
	}
	got := sha256.Sum256([]byte(presented))
	return subtle.ConstantTimeCompare(got[:], want) == 1
}

// StagingDir is [Operate.BackupDir], cleaned.
func (o Operate) StagingDir() string {
	return filepath.Clean(strings.TrimSpace(o.BackupDir))
}

func (o *Operate) validate(path Path) error {
	var p problems
	digest := o.CredentialSHA256
	switch {
	case digest == "" && o.BackupDir != "":
		p.add(at(path, "credential_sha256"), ErrMissing,
			"required with backup_dir. Set the SHA-256 of the operate credential, "+
				"or remove the operate block")
	case digest != "":
		if raw, err := hex.DecodeString(digest); err != nil || len(raw) != sha256.Size ||
			digest != strings.ToLower(digest) {
			// THE VALUE NEVER REACHES THE MESSAGE: a refusal is printed
			// by `crewlet validate` and logged.
			p.add(at(path, "credential_sha256"), ErrShape,
				"this isn't a SHA-256 digest. Write the 64 lowercase hex "+
					"characters `printf '%%s' \"$CREDENTIAL\" | sha256sum` prints")
		}
	}
	dir := strings.TrimSpace(o.BackupDir)
	switch {
	case digest != "" && dir == "":
		p.add(at(path, "backup_dir"), ErrMissing,
			"required with credential_sha256. Name the absolute directory an "+
				"operate backup is written under")
	case dir != "" && !filepath.IsAbs(dir):
		p.add(at(path, "backup_dir"), ErrShape,
			"%q is relative. Name an absolute directory on this node", dir)
	}
	return p.err()
}
