// Package helperbuild builds the note helper (internal/notehelper) for every
// box platform: the one recipe the release, the image, `make notehelper` and
// the tests run, so a helper is always built from the source beside the engine
// it serves and nothing executable is committed.
//
// A container's or a pod's box is Linux whatever host the engine runs on, and
// its arch is its own, so every engine install carries a Linux build per arch.
// A direct box is the engine's host, so an engine on macOS carries the macOS
// build for its own arch too ([Platforms], each named [File]). The engine finds
// them at run time (internal/sandbox/executor's noteHelperSearch): only in the
// directory [DirEnv] names while it is set, else beside its executable (a
// release archive, `make crewlet`), then under /usr/local/share/crewlet (the
// image, which runs Linux boxes alone and carries the Linux builds).
//
// # The recipe
//
// Static (CGO_ENABLED=0), for the oldest CPU of each arch a box may run on
// (GOAMD64=v1, GOARM64=v8.0), with -trimpath, no VCS stamp and an empty build
// id, so the bytes depend on the source, the modules and the toolchain alone.
// GOFLAGS is cleared: a caller's flags (a test run's -race, a -tags) are for
// what the caller builds, never for the helper. Each build is stamped with the
// source digest ([SourceDigest]) and, for a release, its tag
// (internal/notehelper/helpersource): [Build] returns the digest, for the
// engine built beside it to be stamped with too. [StaticEnv] is that
// environment, named once so that every box program is built for the same
// boxes. It builds with the go that builds the engine beside it, with no
// toolchain pin of its own: the pin to go.mod's go line existed only so
// committed builds matched a rebuild.
//
// # Tests
//
// A test binary whose engine launches a run in a box wraps its run in
// [WithHelpers], which builds the helpers once into a temporary directory,
// names it in [DirEnv] and hands the test binary their digest
// (helpersource.Adopt), since no flag stamps a test binary. The test binary
// sits in go's own temporary directory, so nothing is found beside it.
package helperbuild

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/notehelper/helpersource"
)

// DirEnv names the environment variable holding a directory of note helper
// builds: while it is set, the only place the engine looks.
const DirEnv = "CREWLET_NOTE_HELPER_DIR"

// Platform is a box's kernel and arch, by GOOS's and GOARCH's names.
type Platform struct{ OS, Arch string }

// String is p as Go writes a target, `linux/amd64`.
func (p Platform) String() string { return p.OS + "/" + p.Arch }

// Platforms are the box platforms the helper is built for: Linux on each arch
// a container or a pod may run, and macOS on each a macOS host may.
var Platforms = []Platform{{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "amd64"}, {"darwin", "arm64"}}

// ForHost is the platforms an engine on goos and goarch launches boxes on: every
// Linux one, and its own where that is another (a direct box on a macOS host).
func ForHost(goos, goarch string) []Platform {
	var out []Platform
	for _, p := range Platforms {
		if p.OS == "linux" || p == (Platform{goos, goarch}) {
			out = append(out, p)
		}
	}
	return out
}

// pkg is the helper's import path: built by path, so a build runs from any
// directory of the module, a test's package directory included.
const pkg = "github.com/crewlet/crewlet/internal/notehelper"

// File is the name of the helper's build for a box of p.
func File(p Platform) string { return "notehelper-" + p.OS + "-" + p.Arch }

// StaticEnv is the environment a box program is built in for a linux box of
// arch, by the recipe the package doc gives ([PlatformEnv]).
func StaticEnv(arch string) []string { return PlatformEnv(Platform{"linux", arch}) }

// PlatformEnv is the environment a box program is built in for a box of p, by
// the recipe the package doc gives. A build appends it to its own environment,
// where the last of a duplicated key wins (os/exec), so the caller's settings
// never reach the program.
func PlatformEnv(p Platform) []string {
	return []string{"CGO_ENABLED=0", "GOOS=" + p.OS, "GOARCH=" + p.Arch, "GOAMD64=v1", "GOARM64=v8.0", "GOFLAGS="}
}

// Build writes the helper's build for each of platforms into dir, as [File]
// names each, by goCmd, stamped with its source digest and, when release is
// not empty, with that release tag's stamp; it returns the digest.
func Build(ctx context.Context, goCmd, dir string, platforms []Platform, release string) (string, error) {
	digest, err := SourceDigest(ctx, goCmd)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("helperbuild: making %s: %w", dir, err)
	}
	ldflags := "-ldflags=-s -w -buildid= -X " + helpersource.DigestVar + "=" + digest
	if release != "" {
		ldflags += " -X " + helpersource.ReleaseVar + "=" + helpersource.ReleaseStamp(release)
	}
	for _, p := range platforms {
		out := filepath.Join(dir, File(p))
		cmd := exec.CommandContext(ctx, goCmd, "build", "-trimpath", "-buildvcs=false", ldflags, //nolint:gosec // the caller's go, building this module's helper
			"-o", out, pkg)
		cmd.Env = append(os.Environ(), PlatformEnv(p)...)
		if msg, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("helperbuild: building %s with %s: %w\n%s", out, goCmd, err, msg)
		}
	}
	return digest, nil
}

// GoCommand is the go a test builds the helper with: the Makefile's
// (CREWLET_GO), else the one on PATH, which `go test` puts its own GOROOT's
// bin before.
func GoCommand() string {
	if selected := os.Getenv("CREWLET_GO"); selected != "" {
		return selected
	}
	return "go"
}

// WithHelpers builds the helpers this host's boxes run ([ForHost]) into a
// temporary directory, names it in [DirEnv], hands this binary their digest
// (helpersource.Adopt), and returns run's status, removing the directory after: a test binary's TestMain runs
// `os.Exit(helperbuild.WithHelpers(m.Run))`. A build that fails ends the binary
// with 1, naming why.
func WithHelpers(run func() int) int {
	dir, err := os.MkdirTemp("", "notehelper-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "helperbuild: a directory for the note helper's builds:", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	digest, err := Build(context.Background(), GoCommand(), dir, ForHost(runtime.GOOS, runtime.GOARCH), "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	helpersource.Adopt(digest)
	if err = os.Setenv(DirEnv, dir); err != nil {
		fmt.Fprintln(os.Stderr, "helperbuild:", err)
		return 1
	}
	return run()
}

// SourceDigest is the helper's source digest as its source stands now (the
// package doc of helpersource says what it covers), listed by goCmd.
func SourceDigest(ctx context.Context, goCmd string) (string, error) {
	dirs, err := sourcePackages(ctx, goCmd)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	paths := make([]string, 0, len(dirs))
	for path := range dirs {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		files, err := filepath.Glob(filepath.Join(dirs[path], "*.go"))
		if err != nil {
			return "", err
		}
		slices.Sort(files)
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			src, err := os.ReadFile(file) //nolint:gosec // a file of this module's own source
			if err != nil {
				return "", fmt.Errorf("helperbuild: reading the note helper's source: %w", err)
			}
			_, _ = fmt.Fprintf(h, "%s/%s %d\n", path, filepath.Base(file), len(src))
			_, _ = h.Write(src)
		}
	}
	return helpersource.Prefix + hex.EncodeToString(h.Sum(nil)), nil
}

// sourcePackages is every package of this module the helper links on any box
// platform, by import path, with its directory: what [SourceDigest] hashes.
func sourcePackages(ctx context.Context, goCmd string) (map[string]string, error) {
	dirs := map[string]string{}
	for _, p := range Platforms {
		cmd := exec.CommandContext(ctx, goCmd, "list", "-deps", "-json=ImportPath,Dir,Module", pkg) //nolint:gosec // the caller's go, listing this module's helper
		cmd.Env = append(os.Environ(), PlatformEnv(p)...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("helperbuild: listing the note helper's packages with %s: %w\n%s", goCmd, err, stderr.String())
		}
		for dec := json.NewDecoder(bytes.NewReader(out)); ; {
			var p struct {
				ImportPath, Dir string
				Module          *struct{ Main bool }
			}
			if err = dec.Decode(&p); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return nil, fmt.Errorf("helperbuild: reading go list's answer: %w", err)
			}
			if p.Module != nil && p.Module.Main {
				dirs[p.ImportPath] = p.Dir
			}
		}
	}
	return dirs, nil
}
