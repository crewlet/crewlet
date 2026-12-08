package config

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/netip"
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

	// AllowedSources are the address blocks the operate routes answer, read
	// as the guard reads a client (through api.trusted_proxies). REQUIRED
	// with the credential: every other caller is answered as if the routes
	// were not served.
	AllowedSources []string `yaml:"allowed_sources,omitempty" json:"allowed_sources,omitempty" desc:"CIDR blocks the operate routes answer, judged on the client address (through api.trusted_proxies). Every other caller is answered as if they were not served. Required with credential_sha256."`

	// BackupDir is the directory an operate backup is written under, one
	// new directory per backup. REQUIRED with the credential: the caller
	// never names a path on this host.
	BackupDir string `yaml:"backup_dir,omitempty" json:"backup_dir,omitempty" js:"maxlen=4096" desc:"Absolute directory on this node an operate backup is written under, one new directory per backup. Required with credential_sha256."`

	// BackupLimit is the most operate backups backup_dir holds at once.
	BackupLimit int `yaml:"backup_limit,omitempty" json:"backup_limit,omitempty" js:"min=0;max=100" desc:"Most operate backups backup_dir holds at once; past it a backup is refused until one is moved away or removed. 0 = 3. At most 100."`
}

// DefaultOperateBackupLimit is three: the scheduled backup not yet moved
// away, the one taken before an upgrade, and room for one more. Each is a
// whole copy of the store, so the limit is what bounds the directory's disk.
const DefaultOperateBackupLimit = 3

// maxOperateBackupLimit bounds the limit: a hundred whole copies is a disk
// nobody sized, and a number past it is a unit mistake.
const maxOperateBackupLimit = 100

// IsZero lets an unset block drop out of a JSON round trip.
func (o Operate) IsZero() bool {
	return o.CredentialSHA256 == "" && len(o.AllowedSources) == 0 && o.BackupDir == "" &&
		o.BackupLimit == 0
}

// Backups is [Operate.BackupLimit] with the default applied.
func (o Operate) Backups() int {
	if o.BackupLimit == 0 {
		return DefaultOperateBackupLimit
	}
	return o.BackupLimit
}

// Allows reports whether a client address may reach the operate routes.
// An address that does not parse is allowed by no block.
func (o Operate) Allows(client string) bool {
	addr, err := netip.ParseAddr(client)
	if err != nil {
		return false
	}
	addr = addr.WithZone("").Unmap()
	for _, block := range o.AllowedSources {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(block))
		if err == nil && prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// Serves reports whether this engine serves the operate routes.
func (o Operate) Serves() bool { return o.CredentialSHA256 != "" }

// Admits reports whether a presented bearer is the operate credential.
//
// A VALUE UNDER THE TIER A TOKEN FLOOR NEVER MATCHES, so the digest of a short
// credential is a grant nobody can use: the floor holds though the engine never
// sees the credential. The digests are compared in constant time.
func (o Operate) Admits(presented string) bool { return digestAdmits(o.CredentialSHA256, presented) }

// digestAdmits reports whether presented is the credential whose lowercase hex
// SHA-256 is digest. A value under the Tier A token floor never matches, and
// the digests are compared in constant time.
func digestAdmits(digest, presented string) bool {
	want, err := hex.DecodeString(digest)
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
	case digest == "" && !o.IsZero():
		p.add(at(path, "credential_sha256"), ErrMissing,
			"required once the operate block sets anything. Set the SHA-256 of "+
				"the operate credential, or remove the operate block")
	case digest != "" && !isSHA256Hex(digest):
		// THE VALUE NEVER REACHES THE MESSAGE: a refusal is printed by
		// `crewlet validate` and logged.
		p.add(at(path, "credential_sha256"), ErrShape,
			"this isn't a SHA-256 digest. Write the 64 lowercase hex "+
				"characters `printf '%%s' \"$CREDENTIAL\" | sha256sum` prints")
	}
	if digest != "" && len(o.AllowedSources) == 0 {
		p.add(at(path, "allowed_sources"), ErrMissing,
			"required with credential_sha256. Name the address blocks whatever "+
				"runs this engine calls from, e.g. 10.0.0.0/8")
	}
	for i, block := range o.AllowedSources {
		p.wrap(checkBlock(idx(at(path, "allowed_sources"), i), block,
			"lets every address call the operate routes. Name the block whatever "+
				"runs this engine calls from, e.g. 10.0.0.0/8"))
	}
	if o.BackupLimit < 0 || o.BackupLimit > maxOperateBackupLimit {
		p.add(at(path, "backup_limit"), ErrOutOfRange,
			"%d is outside 0..%d", o.BackupLimit, maxOperateBackupLimit)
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

// isSHA256Hex reports whether a value is a SHA-256 digest in lowercase hex, the
// one form Tier A takes a digest in.
func isSHA256Hex(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size && value == strings.ToLower(value)
}

// validateAgainst refuses a grant whose credential is also an api.auth.tokens
// value (that token would open the operate routes, and the grant would hold
// whatever the token holds) or the founder seed's link secret.
func (o *Operate) validateAgainst(path Path, tokens []APIToken, founder FounderSeed) error {
	var p problems
	if !o.Serves() {
		return nil
	}
	if founder.InvitationSHA256 != "" && founder.InvitationSHA256 == o.CredentialSHA256 {
		p.add(at(path, "credential_sha256"), ErrConflict,
			"is api.auth.founder.invitation_sha256. Give the operate grant a "+
				"credential of its own")
	}
	for i, t := range tokens {
		if t.Digest() == o.CredentialSHA256 {
			p.add(at(path, "credential_sha256"), ErrConflict,
				"is the SHA-256 of api.auth.tokens[%d]'s token. Give the operate "+
					"grant a credential of its own", i)
		}
	}
	return p.err()
}
