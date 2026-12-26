package repoconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxFiles is the most files a trusted config may hold, set by what checking
// one costs: every start walks and digests the config before its harness
// runs. BenchmarkWalkAndDigest on two cores of an AMD EPYC-Rome VM (with
// SHA-NI), four runs at 1 KiB a file and at MaxBytes in all: 1,024 files
// 18-114 ms, 4,096 files 72-301 ms, 16,384 files 304-386 ms. 16,384 is the
// largest count measured under a second, with room for a slower box.
const MaxFiles = 16 << 10

// MaxBytes is the most bytes a trusted config's files may hold together:
// config past it is assets, not config. One file of MaxBytes hashes in
// 53-63 ms on MaxFiles' VM; SHA-256 without CPU extensions runs near
// 400 MB/s, some 170 ms, so a walk at both bounds still costs under a second.
const MaxBytes = 64 << 20

// digestVersion opens every digest, so a change to the encoding is a new
// version rather than a silent collision with the old one.
const digestVersion = "crewlet.repo-config.v2"

// Kind is how a manifest entry is digested.
type Kind string

const (
	// KindFile is a regular file with no execute bit.
	KindFile Kind = "file"
	// KindExec is a regular file with any execute bit set.
	KindExec Kind = "exec"
	// KindLink is a symbolic link, digested as its target text.
	KindLink Kind = "link"
)

// Valid reports whether k is one of the three kinds.
func (k Kind) Valid() bool { return k == KindFile || k == KindExec || k == KindLink }

// File is one entry of a config's manifest: a checkout-relative path with
// forward slashes, its kind, the hex SHA-256 of its content (of its target
// text for a link) and that content's size in bytes. The path is a repository
// writer's words.
type File struct {
	Path   string `json:"path" untrusted:"name"`
	Kind   Kind   `json:"kind"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

var (
	// ErrUnknownHarness is a harness outside [Harnesses].
	ErrUnknownHarness = errors.New("repoconfig: not a harness whose repository config Crewlet gates")
	// ErrManifest is a manifest [Digest] cannot stand for.
	ErrManifest = errors.New("repoconfig: the manifest is malformed")
	// ErrTooLarge is a config past [MaxFiles] or [MaxBytes].
	ErrTooLarge = errors.New("repoconfig: the config is too large to trust")
	// ErrUntrustable is a config holding what no digest can stand for.
	ErrUntrustable = errors.New("repoconfig: the config holds what no trust can cover")
)

// Digest is h's digest of files (package doc), which may come in any order.
// It refuses an unknown harness, a malformed entry, a path outside h's
// [Roots] and the folders of plugins its config names ([AllRoots]) or listed
// twice, and a manifest past the bounds.
func Digest(h Harness, files []File, plugins ...string) (string, error) {
	roots, err := AllRoots(h, plugins...)
	if err != nil {
		return "", err
	}
	if len(files) > MaxFiles {
		return "", fmt.Errorf("%w: it holds %d files and may hold %d", ErrTooLarge, len(files), MaxFiles)
	}
	sorted := slices.Clone(files)
	slices.SortFunc(sorted, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	var total int64
	for i, f := range sorted {
		if err := f.check(roots); err != nil {
			return "", err
		}
		if i > 0 && sorted[i-1].Path == f.Path {
			return "", fmt.Errorf("%w: %q is listed twice", ErrManifest, f.Path)
		}
		if total += f.Bytes; total > MaxBytes {
			return "", fmt.Errorf("%w: its files hold more than %d bytes", ErrTooLarge, MaxBytes)
		}
	}
	d := sha256.New()
	d.Write([]byte(digestVersion + "\n" + string(h) + "\n"))
	for _, f := range sorted {
		d.Write([]byte(f.Path + "\x00" + string(f.Kind) + "\x00" + strconv.FormatInt(f.Bytes, 10) + "\x00" + f.SHA256 + "\n"))
	}
	return hex.EncodeToString(d.Sum(nil)), nil
}

// check refuses an entry Digest cannot stand for, naming its field.
func (f File) check(roots []string) error {
	if err := checkPath(roots, f.Path); err != nil {
		return err
	}
	switch {
	case !f.Kind.Valid():
		return fmt.Errorf("%w: %q's kind %q is not file, exec or link", ErrManifest, f.Path, f.Kind)
	case !isHexSHA256(f.SHA256):
		return fmt.Errorf("%w: %q's sha256 is not 64 lowercase hex digits", ErrManifest, f.Path)
	case f.Bytes < 0 || f.Bytes > MaxBytes:
		return fmt.Errorf("%w: %q's bytes %d is not from 0 to %d", ErrManifest, f.Path, f.Bytes, MaxBytes)
	}
	return nil
}

// checkPath refuses p unless it is a clean, relative, UTF-8 path with forward
// slashes under one of roots.
func checkPath(roots []string, p string) error {
	if err := cleanPath(p); err != nil {
		return err
	}
	if !UnderRoots(roots, p) {
		return fmt.Errorf("%w: %q lies outside the harness's config directories", ErrManifest, p)
	}
	return nil
}

// cleanPath refuses p unless it is a clean, UTF-8 path with forward slashes below the
// checkout.
func cleanPath(p string) error {
	switch {
	case !utf8.ValidString(p) || strings.ContainsRune(p, 0):
		return fmt.Errorf("%w: a path is not UTF-8 text", ErrManifest)
	case path.IsAbs(p) || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return fmt.Errorf("%w: %q is not a clean path relative to the checkout", ErrManifest, p)
	}
	return nil
}

// isHexSHA256 reports whether s is a SHA-256 in lowercase hex.
func isHexSHA256(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for _, c := range []byte(s) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
