package executor

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/notehelper/helpersource"
	"github.com/crewlet/crewlet/internal/words"
)

// sharedHelperDir is where the engine image installs the note helper's builds,
// beside the speech files (Dockerfile).
const sharedHelperDir = "/usr/local/share/crewlet"

// helperSearch is where this engine looks for the note helper's builds, in
// order, and the refusal's words for where it looked and how to get them.
type helperSearch struct {
	dirs        []string
	looked, fix string
}

// noteHelperSearch is where this engine looks, read at each launch: only the
// directory helperbuild.DirEnv names while it is set, since a person who names
// one means that build; else beside its own executable (a release archive,
// `make notehelper`), then sharedHelperDir (the image).
func noteHelperSearch() helperSearch {
	if named := os.Getenv(helperbuild.DirEnv); named != "" {
		return helperSearch{dirs: []string{named},
			looked: fmt.Sprintf("in %s, which %s names, and while it is set the engine looks nowhere else",
				named, helperbuild.DirEnv),
			fix: fmt.Sprintf("Put the notehelper-* files of this engine's release archive there, or unset %s "+
				"for the engine to look "+
				"beside itself, then in %s", helperbuild.DirEnv, sharedHelperDir)}
	}
	beside, besideSays := "", "beside the engine (whose path could not be read)"
	if exe, err := os.Executable(); err == nil {
		if exe, err = filepath.EvalSymlinks(exe); err == nil {
			beside = filepath.Dir(exe)
			besideSays = "beside the engine (" + beside + ")"
		}
	}
	return helperSearch{dirs: []string{beside, sharedHelperDir},
		looked: fmt.Sprintf("%s, nor then in %s (%s is unset)", besideSays, sharedHelperDir, helperbuild.DirEnv),
		fix: fmt.Sprintf("Put the notehelper-* files from the release archive of this engine's version "+
			"beside it, run `make crewlet` in a checkout of its source, which builds them beside the engine, "+
			"or name a directory holding them in %s", helperbuild.DirEnv)}
}

// noteHelperBinary is the note helper's executable for a box of p, read from
// the first of [noteHelperSearch]'s directories holding it, at each launch. A
// platform with no build is [errNoHelperBuild]; a
// build missing from this install is a refusal that is NOT, so no harness that
// starts without the helper on an arch it has no build for starts without it
// here.
func noteHelperBinary(p helperbuild.Platform) ([]byte, error) {
	if !slices.Contains(helperbuild.Platforms, p) {
		return nil, fmt.Errorf("executor: no note helper is built for a %s box; the builds are %s: %w; %s",
			p, words.And(platformNames()), errNoHelperBuild, noHelperBuildFix)
	}
	_, helper, err := findNoteHelper(p, noteHelperSearch())
	return helper, err
}

// NoteHelpers is the path of every build of the note helper that an engine on this
// host needs beside it, each of this engine's own source: what another server of the
// fleet is given with the engine.
func NoteHelpers() ([]string, error) {
	var paths []string
	for _, p := range helperbuild.ForHost(runtime.GOOS, runtime.GOARCH) {
		path, _, err := findNoteHelper(p, noteHelperSearch())
		if err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// findNoteHelper reads p's build from the first of search's directories
// holding it, and says where it is.
func findNoteHelper(p helperbuild.Platform, search helperSearch) (string, []byte, error) {
	name := helperbuild.File(p)
	for _, dir := range search.dirs {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, name)
		helper, err := os.ReadFile(path) //nolint:gosec // the engine's own install directories
		if err == nil {
			if err = sameSource(path, helper); err != nil {
				return "", nil, err
			}
			return path, helper, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", nil, fmt.Errorf("executor: reading the note helper %s: %w", path, err)
		}
	}
	return "", nil, fmt.Errorf("executor: no note helper for a %s box: %s is not %s. %s",
		p, name, search.looked, search.fix)
}

// sameSource refuses a helper built from other source than this engine's: the
// flags, configs and routes between them are one commit's contract, and a
// helper found on disk is not tied to the engine by anything else
// (internal/notehelper/helpersource). The stamp is read from the file's bytes,
// since a darwin engine cannot run a linux helper to ask it.
func sameSource(path string, helper []byte) error {
	want, err := requiredStamp(helpersource.Digest(), installedBuild())
	if err != nil {
		return err
	}
	return carries(path, helper, want)
}

// carries refuses a helper whose bytes hold no stamp want requires, naming the
// source it was built from.
func carries(path string, helper []byte, want stampRequirement) error {
	if bytes.Contains(helper, []byte(want.stamp)) {
		return nil
	}
	from := "no source it names"
	if i := bytes.Index(helper, []byte(helpersource.Prefix)); i >= 0 && i+digestLen <= len(helper) {
		from = string(helper[i : i+digestLen])
	}
	return fmt.Errorf("executor: the note helper %s was built from %s, and this engine %s: put the "+
		"notehelper-* files of this engine's own release or image beside it, or build both with "+
		"`make crewlet` in one checkout", path, from, want.says)
}

// digestLen is the length of a source digest: its prefix and 64 hex digits.
const digestLen = len(helpersource.Prefix) + 64

// sourceDigest is the whole of a source digest, so a stamp cut short, which
// would be found inside any helper's, is never required.
var sourceDigest = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(helpersource.Prefix) + `[0-9a-f]{64}$`)
})

// stampRequirement is the stamp a helper must carry, and how a refusal names
// it.
type stampRequirement struct{ stamp, says string }

// engineBuild is what this binary records of how it was built: the main module's
// version, and whether a VCS checkout stamped it.
type engineBuild struct {
	version string
	fromVCS bool
}

// releaseTag matches a release tag, and pseudoVersion the commit a pseudo-version names.
var (
	releaseTag = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?$`)
	})
	pseudoVersion = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\d{14}-[0-9a-f]{12}$`) })
)

// requiredStamp is what this engine requires of a helper: the source digest
// its build stamped, else the release stamp of the tag `go install …@vX` built
// it at, beside vX's archive. Anything else (`go run`, a `go build` or `go
// install` in a checkout, `go install …@<commit>`) names no helper's source,
// since no release was built from it, and is refused.
func requiredStamp(digest string, b engineBuild) (stampRequirement, error) {
	switch {
	case digest != "" && !sourceDigest().MatchString(digest):
		return stampRequirement{}, fmt.Errorf("executor: this engine was stamped with %q, which is not a "+
			"note helper source digest, so it launches no executor: build it with `make crewlet`", digest)
	case digest != "":
		return stampRequirement{stamp: digest, says: "from " + digest}, nil
	case !b.fromVCS && releaseTag().MatchString(b.version) && !pseudoVersion().MatchString(b.version):
		return stampRequirement{stamp: helpersource.ReleaseStamp(b.version),
			says: "carries no source digest, so it takes only the helpers of its release, " + b.version}, nil
	}
	built := "no module version"
	if b.version != "" && b.version != "(devel)" {
		built = "module version " + b.version + ", which names no release"
	}
	return stampRequirement{}, fmt.Errorf("executor: this engine was built with no note helper source "+
		"stamped and %s (`go run`, `go build`, or `go install` from a checkout or at a commit), so no "+
		"helper is its own and it launches no executor: build it with `make crewlet`, which builds the "+
		"helpers beside it and stamps both from one source", built)
}

// installedBuild is what this binary records of its build.
func installedBuild() engineBuild {
	info, _ := debug.ReadBuildInfo()
	return buildOf(info)
}

// buildOf is what a build's recorded info says of it: nil records nothing.
func buildOf(info *debug.BuildInfo) engineBuild {
	if info == nil {
		return engineBuild{}
	}
	b := engineBuild{version: info.Main.Version}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			b.fromVCS = true
		}
	}
	return b
}
