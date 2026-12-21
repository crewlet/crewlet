// Package helpersource names the source a note helper build was made from, so
// the engine refuses a helper built from other source than its own: the
// helper's flags, configs and bridge routes are a contract the two hold from
// one commit's source, and nothing else ties a helper found on disk
// (internal/sandbox/executor's noteHelperSearch) to the engine that writes it
// into a box.
//
// # The source digest
//
// A SHA-256 over the non-test .go files of every package of this module the
// helper links (`go list -deps`, this one included: the digest is stamped, so
// no source holds it), by import path and file name: derived, so a new import
// is covered with no list to keep. Module versions are left out: a bump of x/net,
// compress or yaml.v3 changes no flag, config or route between the two.
// internal/notehelper/helperbuild computes it ([Prefix] and 64 hex digits).
//
// It is computed by every build that makes a pair and stamped into both with
// `-ldflags -X` ([DigestVar]): helperbuild.Build stamps each helper, and
// `make crewlet`, `make install` and goreleaser stamp the engine with what
// that run of the helper build wrote. Nothing is committed, so a change to the
// helper's source rewrites no file, and a dirty tree is stamped with its own
// source rather than with a committed figure that matches itself. A test
// binary, which no flag stamps, is handed the digest by helperbuild.WithHelpers
// ([Adopt]).
//
// The helper prints its stamps in its usage, which keeps them in the binary,
// and the engine looks for the one it requires in the helper file's bytes: a
// darwin engine cannot run a linux helper to ask.
//
// # The release stamp
//
// `go install …@vX` builds an engine no flag stamps, and the helpers beside it
// come from vX's release archive. A release's helpers also carry
// [ReleaseStamp] of their tag ([ReleaseVar]), and an engine with no digest
// requires the stamp of its own module version (runtime/debug's Main.Version)
// only when that version is a release tag: not a pseudo-version, and with no
// vcs.revision recorded, which cmd/go records only for a build in a checkout.
// One tag is one commit's source, so the two agree without a digest. The tag
// is hashed so the stamp has a fixed length: a stamp is found by its bytes, and
// v0.2.0 must not match inside v0.2.0-rc.1.
//
// Every other engine requires no helper, and the executor refuses its
// launches, naming `make crewlet`: `go run`, any `go build` or `go install` in
// a checkout (at a tag or not, dirty or clean), `go install …@<commit>` (a
// pseudo-version), and an engine whose stamped digest is not [Prefix] and 64
// lowercase hex digits.
package helpersource

import (
	"crypto/sha256"
	"encoding/hex"
)

// Prefix begins every source digest.
const Prefix = "crewlet-notehelper-source/"

// ReleasePrefix begins every [ReleaseStamp].
const ReleasePrefix = "crewlet-notehelper-release/"

// DigestVar and ReleaseVar are the variables a build stamps with -X.
const (
	DigestVar  = "github.com/crewlet/crewlet/internal/notehelper/helpersource.digest"
	ReleaseVar = "github.com/crewlet/crewlet/internal/notehelper/helpersource.release"
)

// digest and release are stamped by the build ([DigestVar], [ReleaseVar]);
// empty when it stamped none.
var digest, release string

// Digest is the helper source this binary was stamped with, empty when its
// build stamped none.
func Digest() string { return digest }

// Release is the [ReleaseStamp] a release's helper build was stamped with,
// empty for any other build.
func Release() string { return release }

// ReleaseStamp is the stamp a helper built for release tag carries.
func ReleaseStamp(tag string) string {
	sum := sha256.Sum256([]byte(tag))
	return ReleasePrefix + hex.EncodeToString(sum[:])
}

// Adopt makes d this binary's digest when its build stamped none: a test
// binary, which helperbuild.WithHelpers hands the digest of the helpers it
// built, before any test runs. It never overrides a stamp, so a stamped
// engine's requirement stays its build's.
func Adopt(d string) {
	if digest == "" {
		digest = d
	}
}
