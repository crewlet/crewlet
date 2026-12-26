package coord

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/textcut"
)

// THE REPOSITORY CONFIG EACH SEAT TRUSTS: a checkout's own harness config
// loads in a seat's box only at a digest that seat trusted (internal/repoconfig
// says what the digest covers). One record per (seat, repository, harness,
// digest) in the positions register, which has no age: a trust holds until
// the seat or a person withdraws it, or a sweep finds its seat or repository
// gone. The seat's holder and people on any node race, so every write is a
// compare-and-set ([RepoConfigTrusts.PutRepoConfigTrust]). The digest is in
// the key, so a seat working several branches holds a trust for each.

// RepoConfigTrustClass is the key class trusts are filed under in the
// positions register.
const RepoConfigTrustClass = "repo_config_trust"

// MaxRepoConfigTrustsPerRepo is the most trusts one seat holds for one
// repository and harness; a writer past it drops the oldest by the store's
// version, never a node's clock. Each is a branch whose config differs, and a
// seat works a handful of open work items at once, so sixteen keeps them all
// while bounding what a long-lived seat piles up. A judgment call: no
// measurement backs it. A dropped trust shows as untrusted at the next start,
// so the seat can trust it again.
const MaxRepoConfigTrustsPerRepo = 16

// MaxRepoConfigRepoKeyBytes bounds a repository's key: a remote's host (a DNS
// name is at most 253 bytes) and its path, which no hosting service lets run
// to the rest. A judgment call.
const MaxRepoConfigRepoKeyBytes = 512

// MaxRepoConfigRepoNameBytes bounds the repository's name as a person reads
// it, and MaxRepoConfigBranchBytes the branch the config was read on: display
// only, so both are cut rather than refused.
const (
	MaxRepoConfigRepoNameBytes = 256
	MaxRepoConfigBranchBytes   = 256
)

// MaxRepoConfigReasonBytes bounds why the seat trusted a config, as its tool
// takes it.
const MaxRepoConfigReasonBytes = 1 << 10

// RepoConfigGitletPrefix opens the key of a Gitlet repository: its id, which
// survives a rename. Any other repository is keyed by its remote
// (repoconfig.RemoteKey).
const RepoConfigGitletPrefix = "gitlet:"

// RepoConfigGitletKey is the key of the Gitlet repository id.
func RepoConfigGitletKey(id uuid.UUID) string { return RepoConfigGitletPrefix + id.String() }

// RepoConfigTrustRef names one trust: whose, of which repository and harness,
// at which digest.
type RepoConfigTrustRef struct {
	Seat    uuid.UUID
	RepoKey string
	Harness repoconfig.Harness
	Digest  string
}

// Validate reports why ref names no trust a key can be built for. It does not
// ask whether this build knows the harness, so a record a newer node wrote can
// still be removed.
func (ref RepoConfigTrustRef) Validate() error {
	switch {
	case ref.Seat == uuid.Nil:
		return errors.New("coord: a repository config trust names its seat")
	case !validRepoConfigRepoKey(ref.RepoKey):
		return fmt.Errorf("coord: a repository config trust's repo_key %q is not %s<id> or %s<host>/<path> "+
			"of at most %d bytes", ref.RepoKey, RepoConfigGitletPrefix, repoconfig.RemotePrefix, MaxRepoConfigRepoKeyBytes)
	case ref.Harness == "" || len(ref.Harness) > maxHoldWordBytes:
		return errors.New("coord: a repository config trust names its harness")
	case len(ref.Digest) != 64 || !isLowerHex(ref.Digest):
		return fmt.Errorf("coord: a repository config trust's digest %q is not 64 lowercase hex digits", ref.Digest)
	}
	return nil
}

// validRepoConfigRepoKey reports whether k is a Gitlet repository's key or a
// remote's, within its bound.
func validRepoConfigRepoKey(k string) bool {
	if len(k) > MaxRepoConfigRepoKeyBytes {
		return false
	}
	if id, ok := strings.CutPrefix(k, RepoConfigGitletPrefix); ok {
		parsed, err := uuid.Parse(id)
		return err == nil && parsed != uuid.Nil && parsed.String() == id
	}
	rest, ok := strings.CutPrefix(k, repoconfig.RemotePrefix)
	return ok && strings.Contains(rest, "/") && utf8.ValidString(rest) &&
		!strings.ContainsFunc(rest, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '\\' })
}

// RepoConfigTrustKey is a trust's key. The repository key is hashed, as a
// conversation hold's conversation is, since a remote's spelling escapes to
// three bytes a character and would crowd the key; the record keeps it whole.
func RepoConfigTrustKey(ref RepoConfigTrustRef) string {
	return DocumentKey(RepoConfigTrustClass, ref.Seat.String(), repoKeyDigest(ref.RepoKey),
		string(ref.Harness), ref.Digest)
}

// repoKeyDigest is the key segment naming a repository key.
func repoKeyDigest(repoKey string) string {
	sum := sha256.Sum256([]byte(repoKey))
	return hex.EncodeToString(sum[:16])
}

// RepoConfigTrustOf recovers the seat, harness and digest from a trust's key,
// false for a key of another class or one this grammar did not write.
func RepoConfigTrustOf(key string) (seat uuid.UUID, harness repoconfig.Harness, digest string, ok bool) {
	segments, ok := DocumentSegments(key)
	if !ok || len(segments) != 5 || segments[0] != RepoConfigTrustClass ||
		segments[2] == "" || segments[3] == "" || segments[4] == "" {
		return uuid.Nil, "", "", false
	}
	seat, err := uuid.Parse(segments[1])
	if err != nil || seat == uuid.Nil {
		return uuid.Nil, "", "", false
	}
	return seat, repoconfig.Harness(segments[3]), segments[4], true
}

// RepoConfigTrustFilter selects every trust of seat.
func RepoConfigTrustFilter(seat uuid.UUID) string {
	return DocumentFilter(RepoConfigTrustClass, seat.String())
}

// RepoConfigRoot is one config root a trusted config was read with, and how
// many files and bytes it held. A folder of plugins is named by the repository's
// writers.
type RepoConfigRoot struct {
	Path  string `json:"path" untrusted:"name"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
}

// RepoConfigTrust is one seat's trust in one repository's harness config at
// one digest.
type RepoConfigTrust struct {
	// Seat, RepoKey, Harness and Digest name the trust (its key); the
	// store stamps Seat, Harness and Digest from the key it is filed under.
	// A remote's RepoKey carries its host and path, as its owner named them.
	Seat    uuid.UUID          `json:"seat"`
	RepoKey string             `json:"repo_key" untrusted:"name"`
	Harness repoconfig.Harness `json:"harness"`
	Digest  string             `json:"digest"`

	// Repo is the repository's name as a person reads it. Commit and Branch
	// are what the config was read at, "" where the seat did not say. Repo
	// and Branch are named by the repository's owner and pushers.
	Repo   string `json:"repo" untrusted:"name"`
	Commit string `json:"commit,omitempty"`
	Branch string `json:"branch,omitempty" untrusted:"name"`

	// Roots are the harness's config roots the config held, each once.
	Roots []RepoConfigRoot `json:"roots"`

	// Reason is why the seat trusted it, in the seat's words; By is who did,
	// as the audit names them, and At when.
	Reason string    `json:"reason,omitempty" untrusted:"fence"`
	By     string    `json:"by"`
	At     time.Time `json:"at"`

	// Version is the store's version of the record as it was read. Not on
	// the wire.
	Version uint64 `json:"-"`
}

// Ref names the trust.
func (t RepoConfigTrust) Ref() RepoConfigTrustRef {
	return RepoConfigTrustRef{Seat: t.Seat, RepoKey: t.RepoKey, Harness: t.Harness, Digest: t.Digest}
}

// Bounded is the trust held to its bounds: its display words cut.
func (t RepoConfigTrust) Bounded() RepoConfigTrust {
	out := t
	out.At = t.At.UTC()
	out.Repo = textcut.Within(t.Repo, MaxRepoConfigRepoNameBytes)
	out.Branch = textcut.Within(t.Branch, MaxRepoConfigBranchBytes)
	out.Reason = textcut.Within(t.Reason, MaxRepoConfigReasonBytes)
	out.By = textcut.Within(t.By, MaxActorBytes)
	out.Roots = slices.Clone(t.Roots)
	return out
}

// Validate reports why a trust cannot be written.
func (t RepoConfigTrust) Validate() error {
	if err := t.Ref().Validate(); err != nil {
		return err
	}
	switch {
	case !t.Harness.Valid():
		return fmt.Errorf("coord: a repository config trust names the harness %q, whose config this build "+
			"does not gate", t.Harness)
	case t.Repo == "" || t.By == "" || t.At.IsZero():
		return fmt.Errorf("coord: the trust of %s names the repository, who trusted it and when", t.RepoKey)
	case t.Commit != "" && (len(t.Commit) != 40 && len(t.Commit) != 64 || !isLowerHex(t.Commit)):
		return fmt.Errorf("coord: the trust of %s names the commit %q, which is not a lowercase hex object id",
			t.RepoKey, t.Commit)
	case len(t.Repo) > MaxRepoConfigRepoNameBytes || len(t.Branch) > MaxRepoConfigBranchBytes ||
		len(t.Reason) > MaxRepoConfigReasonBytes || len(t.By) > MaxActorBytes:
		return fmt.Errorf("coord: the trust of %s holds a field past its bound (Bounded cuts each)", t.RepoKey)
	}
	if err := CheckRepoConfigRoots(t.Harness, t.Roots); err != nil {
		return fmt.Errorf("%w (the trust of %s)", err, t.RepoKey)
	}
	return nil
}

// CheckRepoConfigRoots reports why roots are not what a trust of h's config
// holds: each one of h's [repoconfig.Roots], or a folder of plugins where h loads
// one from a checkout ([repoconfig.AllRoots]), named once, with a file at least,
// and all within [repoconfig.MaxFiles] and [repoconfig.MaxBytes]. The tool a
// seat trusts through holds its call to it, so a call the store would refuse
// is refused naming the field.
func CheckRepoConfigRoots(h repoconfig.Harness, roots []RepoConfigRoot) error {
	if len(roots) == 0 {
		return errors.New("coord: a repository config trust names no config root its files lie under")
	}
	known := repoconfig.Roots(h)
	var folders []string
	var files, bytes int64
	for i, r := range roots {
		switch {
		case !slices.Contains(known, r.Path) && !h.PluginRoots():
			return fmt.Errorf("coord: %q is not one of %s's config directories", r.Path, h)
		case slices.ContainsFunc(roots[:i], func(o RepoConfigRoot) bool { return o.Path == r.Path }):
			return fmt.Errorf("coord: the root %q is named twice", r.Path)
		case r.Files < 1 || r.Bytes < 0:
			return fmt.Errorf("coord: the root %q counts %d files and %d bytes", r.Path, r.Files, r.Bytes)
		}
		files, bytes = files+int64(r.Files), bytes+r.Bytes
		if !slices.Contains(known, r.Path) {
			folders = append(folders, r.Path)
		}
	}
	if _, err := repoconfig.AllRoots(h, folders...); err != nil {
		return fmt.Errorf("coord: %s", strings.TrimPrefix(err.Error(), "repoconfig: "))
	}
	if files > repoconfig.MaxFiles || bytes > repoconfig.MaxBytes {
		return fmt.Errorf("coord: the roots count %d files and %d bytes, past the %d and %d a trusted "+
			"config holds", files, bytes, repoconfig.MaxFiles, repoconfig.MaxBytes)
	}
	return nil
}

// RepoConfigTrusts is the fleet's record of the repository config each seat
// trusts. Every read RAISES rather than answering empty when the store cannot
// be read: an empty answer is a seat that trusts nothing, and its next start
// would load none of its repositories' config without saying why.
type RepoConfigTrusts interface {
	// PutRepoConfigTrust writes a trust, bounded ([RepoConfigTrust.Bounded])
	// and validated, AT A VERSION: zero creates it only where none is held,
	// any other replaces it only while it holds that version. False, and no
	// record, where the version did not hold.
	PutRepoConfigTrust(ctx context.Context, t RepoConfigTrust, version uint64) (RepoConfigTrust, bool, error)

	// DeleteRepoConfigTrust removes the trust ref names at a version,
	// reporting whether that version still held. Zero never holds.
	DeleteRepoConfigTrust(ctx context.Context, ref RepoConfigTrustRef, version uint64) (bool, error)

	// RepoConfigTrustsOf is every trust of seat, in [SortRepoConfigTrusts]'
	// order, each with its version.
	RepoConfigTrustsOf(ctx context.Context, seat uuid.UUID) ([]RepoConfigTrust, error)

	// ListRepoConfigTrusts is every trust of every seat, in the same order.
	ListRepoConfigTrusts(ctx context.Context) ([]RepoConfigTrust, error)
}

// SortRepoConfigTrusts orders trusts by seat, repository, harness and then
// digest, the order every listing of them answers in.
func SortRepoConfigTrusts(trusts []RepoConfigTrust) {
	slices.SortFunc(trusts, func(a, b RepoConfigTrust) int {
		return cmp.Or(cmp.Compare(a.Seat.String(), b.Seat.String()), cmp.Compare(a.RepoKey, b.RepoKey),
			cmp.Compare(a.Harness, b.Harness), cmp.Compare(a.Digest, b.Digest))
	})
}
