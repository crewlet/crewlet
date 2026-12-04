// Command releasetag holds a release tag to semantic versioning and checks
// what goreleaser built for it. release.yml runs it in every job; RELEASING.md
// is the runbook.
//
//	git tag --list 'v*' | releasetag check [-gomod <file>] <tag>       refuse a tag that is not the next release
//	git tag --list 'v*' | releasetag next [-gomod <file>] minor|patch  print the tag the next release takes
//	releasetag verify [-tag <tag>] [-image <sums>] <dist>              check goreleaser's output in <dist>
//
// The existing tags arrive on stdin, one per line, rather than from a git this
// command runs: the engine's only git is gitproc's pool, and a release check
// needs no more than the list. check and next read the module path from
// -gomod, go.mod in the working directory unless named: every release job
// runs them from the checkout's root, so the file is the tagged commit's.
//
// # What a release tag is
//
// `v` and a SemVer 2.0.0 version, with an optional pre-release and NO build
// metadata: the tag is also the image tag, and an OCI tag cannot hold `+`. It
// must sort above the newest stable release and every pre-release of its own
// version, and its MAJOR.MINOR.PATCH must be the next patch, minor or major
// after the newest stable release, so a typo
// such as v0.20.0 for v0.2.0, or a re-tag of an old number, is refused before
// anything is built or published. A tag under `v*` that is not a version is
// not a release (this check would have refused it) and is ignored.
//
// Its major must also be the one go.mod's module path carries. From v2 on a
// Go module's major is part of its path (github.com/crewlet/crewlet/v2), and
// below v2 the path has no such suffix. A tag the path disagrees with builds
// and publishes like any other, and then `go install …@<tag>` refuses it, so
// check refuses it first. next follows the path too: once go.mod names a
// major above the newest stable release, no minor or patch of the older one
// can be tagged at this commit, and the next release is that major's first.
//
// # Why verify runs the binary
//
// The `-X` stamp is the one part of a release with no other symptom: a renamed
// variable or a moved package silently stops applying and the binary falls
// back to its module build info. Running the linux/amd64 binary and comparing
// its report with the version goreleaser recorded is what catches that. The
// comparison is equality, never a sentinel: since Go 1.24 an unstamped build
// reports a tag-derived pseudo-version, which contains no "dev". At a tagged
// commit an unstamped binary reports the tag anyway, so only a snapshot run,
// whose version no tag derives, proves the stamp itself applied.
//
// verify also holds checksums.txt to every archive goreleaser built: that file
// is what the checksum signature covers and what the build provenance names as
// its subjects, so an archive missing from it would ship unsigned and unattested.
//
// # Why verify reads the image's binaries
//
// goreleaser builds no image: every engine image is built from the binaries
// `make image-context` builds, so a release's image can be pushed by digest
// and scanned before anything names it (RELEASING.md, "The image scan"). Both
// builds are reproducible, so the image's linux binaries must be the archives'
// byte for byte. -image names their SHA-256 sums as `sha256sum` prints them
// from the image context's root (`linux/<arch>/crewlet`), and verify holds
// each linux binary goreleaser built to its sum, and each sum to a binary.
//
// Its suite also holds .trivyignore.yaml, the image scan's accepted findings,
// to their reasons, exact versions and review dates, and the workflows that
// tag an image to tagging it only after its scan, its signature and, for a
// release, this comparison.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "releasetag:", err)
		os.Exit(1)
	}
}

const usage = "usage: releasetag check [-gomod <file>] <tag> | next [-gomod <file>] minor|patch | verify [-tag <tag>] [-image <sums>] <dist>"

func run(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	tags := func() ([]string, error) { return readTags(in) }
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "check", "next":
		fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		gomod := fs.String("gomod", "go.mod", "the go.mod whose module path names the major")
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 1 {
			return errors.New(usage)
		}
		module, err := readModulePath(*gomod)
		if err != nil {
			return err
		}
		existing, err := tags()
		if err != nil {
			return err
		}
		if args[0] == "check" {
			err = Check(fs.Arg(0), existing, module)
			if err == nil {
				fmt.Fprintf(out, "%s is the next release\n", fs.Arg(0))
			}
			return err
		}
		next, err := Next(fs.Arg(0), existing, module)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, next)
		return nil
	case "verify":
		fs := flag.NewFlagSet("verify", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		tag := fs.String("tag", "", "the tag goreleaser built; empty for a snapshot")
		image := fs.String("image", "", "the SHA-256 sums of the image context's binaries; empty for none")
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 1 {
			return errors.New(usage)
		}
		report, err := Verify(fs.Arg(0), *tag, func(path string) (string, error) {
			out, err := exec.CommandContext(ctx, path, "--version").Output()
			return string(out), err
		})
		if err != nil {
			return err
		}
		fmt.Fprintln(out, report)
		if *image == "" {
			return nil
		}
		report, err = VerifyImage(fs.Arg(0), *image)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, report)
		return nil
	}
	return errors.New(usage)
}

// readModulePath reads the module path from the go.mod at path.
func readModulePath(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading the module path: %w (run releasetag from the module's root, or name its go.mod with -gomod)", err)
	}
	module, err := ModulePath(b)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return module, nil
}

// ModulePath is the path a go.mod's module directive declares, written on
// one line (`module example.com/m`) or as a block (`module (`, the path on its
// own line, `)`), as the go command reads both. Anything but exactly one path
// is refused, never read as some path: the major check trusts what this says.
func ModulePath(gomod []byte) (string, error) {
	var paths []string
	block, emptyBlock := "", false // block is the verb of the block being read
	for line := range strings.Lines(string(gomod)) {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		f := strings.Fields(parens.Replace(line))
		switch {
		case len(f) == 0:
		case block != "" && f[0] == ")":
			if len(f) != 1 {
				return "", fmt.Errorf("malformed end of a %s block %q", block, strings.TrimSpace(line))
			}
			if block == "module" && emptyBlock {
				return "", errors.New("empty module block")
			}
			block = ""
		case block == "module":
			if len(f) != 1 {
				return "", fmt.Errorf("malformed line in the module block %q", strings.TrimSpace(line))
			}
			paths, emptyBlock = append(paths, f[0]), false
		case block != "":
		case len(f) == 2 && f[1] == "(":
			block, emptyBlock = f[0], true
		case f[0] != "module":
		case len(f) != 2:
			return "", fmt.Errorf("malformed module directive %q", strings.TrimSpace(line))
		default:
			paths = append(paths, f[1])
		}
	}
	switch {
	case block != "":
		return "", fmt.Errorf("unterminated %s block", block)
	case len(paths) == 0:
		return "", errors.New("no module directive")
	case len(paths) > 1:
		return "", fmt.Errorf("%d module paths (%s): a go.mod declares exactly one", len(paths), strings.Join(paths, ", "))
	}
	if !strings.HasPrefix(paths[0], `"`) && !strings.HasPrefix(paths[0], "`") {
		return paths[0], nil
	}
	p, err := strconv.Unquote(paths[0])
	if err != nil {
		return "", fmt.Errorf("malformed module path %s: %w", paths[0], err)
	}
	return p, nil
}

// parens spaces out a block's parentheses, which the go command reads as
// tokens of their own (`module(`), so they split from what they touch. No
// module path holds one.
var parens = strings.NewReplacer("(", " ( ", ")", " ) ")

// PathMajor splits a module path into the path below its major version suffix
// and the major that suffix names: 0 for a path with none, as a module below
// v2 has. It follows the go command's rule (golang.org/x/mod/module's
// SplitPathVersion): the suffix is a final /vN with N 2 or more and no leading
// zero, and a final /v0, /v1, /v01 or /v2.0 makes the path invalid.
func PathMajor(path string) (prefix string, major uint64, err error) {
	i := strings.LastIndex(path, "/v")
	if i < 0 || i+2 == len(path) || strings.Trim(path[i+2:], "0123456789.") != "" {
		return path, 0, nil
	}
	n := path[i+2:]
	major, perr := strconv.ParseUint(n, 10, 64)
	if perr != nil || n[0] == '0' || major < 2 {
		return "", 0, fmt.Errorf("module path %s ends in /v%s, which is no major version suffix: "+
			"below v2 the path has none, and from v2 on it ends in /v2, /v3 and so on", path, n)
	}
	return path[:i], major, nil
}

// checkModule refuses a release whose major the module path does not carry.
func checkModule(v Version, module string) error {
	prefix, major, err := PathMajor(module)
	if err != nil {
		return fmt.Errorf("go.mod: %w", err)
	}
	if (v.Major < 2 && major == 0) || (v.Major >= 2 && v.Major == major) {
		return nil
	}
	want := prefix
	if v.Major >= 2 {
		want = fmt.Sprintf("%s/v%d", prefix, v.Major)
	}
	return fmt.Errorf("%s is major %d, so go.mod's module path must be %s, not %s: from v2 on a Go "+
		"module's major is part of its path, and `go install` refuses a tag the path disagrees with "+
		"(RELEASING.md, \"Cutting a release\")", v, v.Major, want, module)
}

// readTags reads the existing tags, one per line. The workflow checks out with
// full history and tags, which is what makes them the set of releases.
func readTags(in io.Reader) ([]string, error) {
	b, err := io.ReadAll(in)
	if err != nil {
		return nil, fmt.Errorf("reading the existing tags from stdin: %w", err)
	}
	return strings.Fields(string(b)), nil
}

// Version is one parsed release tag.
type Version struct {
	Major, Minor, Patch uint64
	// Pre is the dot-separated pre-release, empty for a stable release.
	Pre []string
}

// semverTag is SemVer 2.0.0's grammar behind a `v`, without build metadata.
var semverTag = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)` +
	`(?:-((?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*))?$`)

// Parse reads a release tag, naming what is wrong with one that is not.
func Parse(tag string) (Version, error) {
	m := semverTag.FindStringSubmatch(tag)
	if m == nil {
		hint := "write v<major>.<minor>.<patch>, optionally -<pre-release>, as in v0.2.0 or v0.3.0-rc.1"
		if strings.Contains(tag, "+") {
			hint = "drop the +build metadata: the tag is also the image tag, and an image tag cannot hold +"
		}
		return Version{}, fmt.Errorf("%q is not a release tag: %s", tag, hint)
	}
	var v Version
	var err error
	for i, dst := range []*uint64{&v.Major, &v.Minor, &v.Patch} {
		if *dst, err = strconv.ParseUint(m[i+1], 10, 64); err != nil {
			return Version{}, fmt.Errorf("%q: %w", tag, err)
		}
	}
	if m[4] != "" {
		v.Pre = strings.Split(m[4], ".")
	}
	return v, nil
}

func (v Version) String() string {
	s := fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch)
	if len(v.Pre) > 0 {
		s += "-" + strings.Join(v.Pre, ".")
	}
	return s
}

func (v Version) core() Version { return Version{Major: v.Major, Minor: v.Minor, Patch: v.Patch} }

// Compare orders two versions by SemVer 2.0.0 precedence.
func Compare(a, b Version) int {
	for _, d := range [][2]uint64{{a.Major, b.Major}, {a.Minor, b.Minor}, {a.Patch, b.Patch}} {
		if d[0] != d[1] {
			if d[0] < d[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a.Pre) == 0 && len(b.Pre) == 0:
		return 0
	case len(a.Pre) == 0:
		return 1
	case len(b.Pre) == 0:
		return -1
	}
	for i := 0; i < len(a.Pre) && i < len(b.Pre); i++ {
		if c := comparePre(a.Pre[i], b.Pre[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(a.Pre) < len(b.Pre):
		return -1
	case len(a.Pre) > len(b.Pre):
		return 1
	}
	return 0
}

// comparePre orders two pre-release identifiers: numeric ones numerically and
// below alphanumeric ones, which compare as ASCII.
func comparePre(a, b string) int {
	an, aErr := strconv.ParseUint(a, 10, 64)
	bn, bErr := strconv.ParseUint(b, 10, 64)
	switch {
	case aErr == nil && bErr == nil:
		switch {
		case an < bn:
			return -1
		case an > bn:
			return 1
		}
		return 0
	case aErr == nil:
		return -1
	case bErr == nil:
		return 1
	}
	return strings.Compare(a, b)
}

// releases parses every existing tag that is a release, skipping candidate.
func releases(existing []string, candidate string) []Version {
	var out []Version
	for _, t := range existing {
		if t == candidate {
			continue
		}
		if v, err := Parse(t); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// newestStable is the highest stable release, or v0.0.0 when there is none.
func newestStable(rs []Version) Version {
	var top Version
	for _, r := range rs {
		if len(r.Pre) == 0 && Compare(r, top) > 0 {
			top = r
		}
	}
	return top
}

// successors are the three cores a release after stable may take.
func successors(stable Version) []Version {
	return []Version{
		{Major: stable.Major, Minor: stable.Minor, Patch: stable.Patch + 1},
		{Major: stable.Major, Minor: stable.Minor + 1},
		{Major: stable.Major + 1},
	}
}

// Check refuses a tag that is not a well-formed release one step after the
// newest stable release, that does not sort above an existing pre-release of
// its own version, or whose major the module path does not carry. A patch of
// the stable line stays open while the next minor is in release candidates.
func Check(tag string, existing []string, module string) error {
	v, err := Parse(tag)
	if err != nil {
		return err
	}
	rs := releases(existing, tag)
	stable := newestStable(rs)
	for _, r := range rs {
		if (Compare(r.core(), v.core()) == 0 || Compare(r, stable) == 0) && Compare(v, r) <= 0 {
			return fmt.Errorf("%s does not sort above the existing release %s: a release "+
				"tag only moves forward, so take the next version after it", tag, r)
		}
	}
	next := successors(stable)
	if !slices.ContainsFunc(next, func(s Version) bool { return Compare(s, v.core()) == 0 }) {
		names := make([]string, len(next))
		for i, s := range next {
			names[i] = s.String()
		}
		return fmt.Errorf("%s skips versions: after %s the next release is %s "+
			"(a pre-release of one of them is fine)", tag, stable, strings.Join(names, ", "))
	}
	return checkModule(v, module)
}

// Next is the tag the next minor or patch release takes, or the first of the
// major the module path names when that is above the newest stable release's.
// It never names a tag Check refuses.
func Next(bump string, existing []string, module string) (string, error) {
	stable := newestStable(releases(existing, ""))
	next := successors(stable)
	var v Version
	switch bump {
	case "patch":
		v = next[0]
	case "minor":
		v = next[1]
	default:
		return "", fmt.Errorf("next takes minor or patch, not %q", bump)
	}
	if _, major, err := PathMajor(module); err == nil && major > stable.Major {
		v = Version{Major: major}
	}
	if err := Check(v.String(), existing, module); err != nil {
		return "", err
	}
	return v.String(), nil
}

// artifact is the part of goreleaser's dist/artifacts.json verify reads.
type artifact struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Goos   string `json:"goos"`
	Goarch string `json:"goarch"`
	Type   string `json:"type"`
}

// Verify checks goreleaser's output in dist: the version it recorded is the
// tag (when there is one), the linux/amd64 binary reports that version, and
// checksums.txt lists every archive.
func Verify(dist, tag string, runBin func(path string) (string, error)) (string, error) {
	var meta struct {
		Tag     string `json:"tag"`
		Version string `json:"version"`
	}
	if err := readJSON(filepath.Join(dist, "metadata.json"), &meta); err != nil {
		return "", err
	}
	built := "v" + meta.Version
	if tag != "" {
		if meta.Tag != tag {
			return "", fmt.Errorf("goreleaser built %s, but this run is for %s", meta.Tag, tag)
		}
		if built != tag {
			return "", fmt.Errorf("goreleaser stamps %s, which is not the tag %s it built", built, tag)
		}
	}

	var artifacts []artifact
	if err := readJSON(filepath.Join(dist, "artifacts.json"), &artifacts); err != nil {
		return "", err
	}
	bin := slices.IndexFunc(artifacts, func(a artifact) bool {
		return a.Type == "Binary" && a.Goos == "linux" && a.Goarch == "amd64"
	})
	if bin < 0 {
		return "", errors.New("goreleaser built no linux/amd64 binary to run")
	}
	out, err := runBin(artifacts[bin].Path)
	if err != nil {
		return "", fmt.Errorf("running %s --version: %w", artifacts[bin].Path, err)
	}
	fields := strings.Fields(out)
	if len(fields) < 2 || fields[1] != built {
		return "", fmt.Errorf("the version stamp did not land: the binary reports %q, goreleaser built %s",
			strings.TrimSpace(out), built)
	}

	listed, err := readSums(filepath.Join(dist, "checksums.txt"))
	if err != nil {
		return "", fmt.Errorf("reading the checksums: %w", err)
	}
	var archives int
	for _, a := range artifacts {
		if a.Type != "Archive" {
			continue
		}
		archives++
		if _, ok := listed[a.Name]; !ok {
			return "", fmt.Errorf("checksums.txt does not list %s, so it would ship unsigned and "+
				"with no provenance: the checksum and signs sections of .goreleaser.yaml must cover every archive", a.Name)
		}
	}
	if archives == 0 {
		return "", errors.New("goreleaser built no archive")
	}
	return fmt.Sprintf("%s: the binary reports it, and checksums.txt covers all %d archives", built, archives), nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading goreleaser's output: %w", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// VerifyImage holds the linux binaries goreleaser built in dist to the image
// context's, whose SHA-256 sums the file sums lists: each linux binary has a
// sum at linux/<arch>/crewlet and its bytes match it, and no sum is left over.
func VerifyImage(dist, sums string) (string, error) {
	var artifacts []artifact
	if err := readJSON(filepath.Join(dist, "artifacts.json"), &artifacts); err != nil {
		return "", err
	}
	want, err := readSums(sums)
	if err != nil {
		return "", fmt.Errorf("reading the image's binaries: %w", err)
	}
	var matched []string
	for _, a := range artifacts {
		if a.Type != "Binary" || a.Goos != "linux" {
			continue
		}
		name := "linux/" + a.Goarch + "/crewlet"
		sum, ok := want[name]
		if !ok {
			return "", fmt.Errorf("%s lists no %s, but goreleaser built %s", sums, name, a.Path)
		}
		got, err := sha256File(a.Path)
		if err != nil {
			return "", err
		}
		if got != sum {
			return "", fmt.Errorf("the image's %s is %s, the archives' %s is %s: make image-context "+
				"and .goreleaser.yaml no longer build alike (RELEASING.md)", name, sum, a.Path, got)
		}
		delete(want, name)
		matched = append(matched, name)
	}
	if len(want) > 0 {
		extra := slices.Sorted(maps.Keys(want))
		return "", fmt.Errorf("%s lists %s, which goreleaser did not build", sums, words.And(said(extra)))
	}
	if len(matched) == 0 {
		return "", errors.New("goreleaser built no linux binary to compare with the image's")
	}
	slices.Sort(matched)
	return fmt.Sprintf("the image's %s are the archives' binaries", words.And(said(matched))), nil
}

// said is paths as a sentence names them, unquoted.
func said(paths []string) []words.Said {
	out := make([]words.Said, len(paths))
	for i, p := range paths {
		out[i] = words.Said(p)
	}
	return out
}

func sha256File(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading goreleaser's binary: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// readSums reads a file in sha256sum's format into its names' sums.
func readSums(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sums := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 {
			sums[strings.TrimPrefix(f[1], "*")] = f[0]
		}
	}
	return sums, sc.Err()
}
