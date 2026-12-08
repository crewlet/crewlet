package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestATagIsSemverWithAVAndNoBuildMetadata(t *testing.T) {
	for _, tag := range []string{"v0.2.0", "v1.0.0", "v0.3.0-rc.1", "v0.3.0-alpha", "v0.3.0-0.3.7", "v0.3.0-x-y.1"} {
		if _, err := Parse(tag); err != nil {
			t.Errorf("Parse(%q) = %v, want a release", tag, err)
		}
	}
	for _, tag := range []string{
		"0.2.0", "v0.2", "v0.2.0.1", "v00.2.0", "v0.02.0", "v0.2.0-", "v0.2.0-rc.01",
		"v0.2.0+build.1", "V0.2.0", "v0.2.0-rc..1", "v-1.0.0", "vnext",
	} {
		if _, err := Parse(tag); err == nil {
			t.Errorf("Parse(%q) succeeded, want it refused", tag)
		}
	}
	if _, err := Parse("v0.2.0+build.1"); err == nil || !strings.Contains(err.Error(), "image tag") {
		t.Errorf("a tag with build metadata is refused for %v, want the image-tag reason", err)
	}
}

// The ordering is SemVer 2.0.0's own example, section 11.
func TestPrecedenceFollowsSemver(t *testing.T) {
	ordered := []string{
		"v1.0.0-alpha", "v1.0.0-alpha.1", "v1.0.0-alpha.beta", "v1.0.0-beta",
		"v1.0.0-beta.2", "v1.0.0-beta.11", "v1.0.0-rc.1", "v1.0.0", "v1.0.1", "v1.1.0", "v2.0.0",
	}
	for i := range ordered {
		for j := range ordered {
			a, _ := Parse(ordered[i])
			b, _ := Parse(ordered[j])
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := Compare(a, b); got != want {
				t.Errorf("Compare(%s, %s) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
}

func TestOnlyTheNextVersionIsARelease(t *testing.T) {
	existing := []string{"v0.1.0", "v0.2.0-rc.1", "b6-pre-a4", "vnext"}
	cases := []struct {
		tag  string
		want string // empty when the tag is accepted
	}{
		{"v0.1.1", ""},
		{"v0.2.0", ""},
		{"v0.2.0-rc.2", ""},
		{"v1.0.0", ""},
		{"v1.0.0-rc.1", ""},
		{"v0.2.0-beta.1", "does not sort above"},
		{"v0.0.9", "does not sort above"},
		{"v0.20.0", "skips versions"},
		{"v0.3.0", "skips versions"},
		{"v0.1.2", "skips versions"},
		{"v0.1.1-rc.1", ""},
		{"v2.0.0", "skips versions"},
		{"0.2.0", "not a release tag"},
	}
	for _, c := range cases {
		err := Check(c.tag, existing, module)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("Check(%s) = %v, want it accepted", c.tag, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("Check(%s) = %v, want a refusal saying %q", c.tag, err, c.want)
		}
	}
}

// The publish job checks the tag that triggered it, which is already in the
// checkout's tag list: it must not be compared with itself.
func TestTheTagBeingCheckedIsNotItsOwnPredecessor(t *testing.T) {
	if err := Check("v0.2.0", []string{"v0.1.0", "v0.2.0"}, module); err != nil {
		t.Fatalf("Check(v0.2.0) with itself tagged = %v, want it accepted", err)
	}
}

func TestTheFirstReleaseIsOneStepFromNothing(t *testing.T) {
	if err := Check("v0.1.0", nil, module); err != nil {
		t.Errorf("Check(v0.1.0) with no tags = %v, want it accepted", err)
	}
	if err := Check("v0.4.0", nil, module); err == nil {
		t.Error("Check(v0.4.0) with no tags succeeded, want it refused as skipping versions")
	}
}

func TestNextIsAStepAfterTheNewestStableRelease(t *testing.T) {
	existing := []string{"v0.1.0", "v0.1.1", "v0.2.0-rc.1"}
	for bump, want := range map[string]string{"minor": "v0.2.0", "patch": "v0.1.2"} {
		got, err := Next(bump, existing, module)
		if err != nil || got != want {
			t.Errorf("Next(%s) = %q, %v, want %s", bump, got, err, want)
		}
		if err := Check(got, existing, module); err != nil {
			t.Errorf("the next %s release %s is refused by Check: %v", bump, got, err)
		}
	}
	if _, err := Next("major", existing, module); err == nil {
		t.Error("Next(major) succeeded, want it refused")
	}
}

// module is this repository's module path below v2.
const module = "github.com/crewlet/crewlet"

// goMod writes a go.mod declaring path, for run to read with -gomod.
func goMod(t *testing.T, path string) string {
	t.Helper()
	return writeGoMod(t, "module "+path+"\n\ngo 1.27.2\n")
}

// writeGoMod writes a go.mod of the given contents.
func writeGoMod(t *testing.T, contents string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "go.mod")
	if err := os.WriteFile(f, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// From v2 on a Go module's major is part of its path, and `go install`
// refuses a tag the path disagrees with, after the release has published.
func TestAReleaseIsTheMajorTheModulePathCarries(t *testing.T) {
	cases := []struct {
		tag      string
		existing []string
		path     string
		want     string // empty when the tag is accepted
	}{
		{"v1.1.0", []string{"v1.0.0"}, module, ""},
		{"v1.0.1", []string{"v1.0.0"}, module, ""},
		{"v1.1.0-rc.1", []string{"v1.0.0"}, module, ""},
		{"v1.1.0", []string{"v1.0.0"}, module + "/v2", "must be " + module + ", not"},
		{"v1.0.1", []string{"v1.0.0"}, module + "/v2", "must be " + module + ", not"},
		{"v0.2.0", []string{"v0.1.0"}, module + "/v2", "must be " + module + ", not"},
		{"v2.0.0", []string{"v1.0.0"}, module + "/v2", ""},
		{"v2.0.0-rc.1", []string{"v1.0.0"}, module + "/v2", ""},
		{"v2.0.0", []string{"v1.0.0"}, module, "must be " + module + "/v2, not"},
		{"v2.0.0-rc.1", []string{"v1.0.0"}, module, "must be " + module + "/v2, not"},
		{"v2.1.0", []string{"v1.0.0", "v2.0.0"}, module + "/v2", ""},
		{"v3.0.0", []string{"v2.0.0"}, module + "/v2", "must be " + module + "/v3, not"},
		{"v3.0.0", []string{"v2.0.0"}, module + "/v3", ""},
		{"v2.0.1", []string{"v2.0.0"}, module + "/v3", "must be " + module + "/v2, not"},
		{"v1.1.0", []string{"v1.0.0"}, module + "/v1", "no major version suffix"},
		{"v3.0.0", []string{"v1.0.0"}, module + "/v3", "skips versions"},
	}
	for _, c := range cases {
		err := Check(c.tag, c.existing, c.path)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("Check(%s) on %s = %v, want it accepted", c.tag, c.path, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("Check(%s) on %s = %v, want a refusal saying %q", c.tag, c.path, err, c.want)
		}
	}
}

// The go command's own rule: a final /vN with N 2 or more and no leading zero.
func TestAModulePathEndsInAMajorSuffixOrInNone(t *testing.T) {
	for path, want := range map[string]uint64{
		module: 0, module + "/v2": 2, module + "/v10": 10,
		"example.com/v2/sub": 0, "example.com/vendor": 0, "example.com/v": 0,
	} {
		prefix, major, err := PathMajor(path)
		if err != nil || major != want || (major >= 2) != (prefix != path) {
			t.Errorf("PathMajor(%s) = %q, %d, %v, want major %d", path, prefix, major, err, want)
		}
	}
	for _, path := range []string{module + "/v0", module + "/v1", module + "/v02", module + "/v2.0"} {
		if _, major, err := PathMajor(path); err == nil {
			t.Errorf("PathMajor(%s) = major %d, want it refused as no major version suffix", path, major)
		}
	}
}

func TestTheModulePathIsGoModsModuleDirective(t *testing.T) {
	for gomod, want := range map[string]string{
		"module " + module + "\n\ngo 1.27.2\n":                     module,
		"// a comment\nmodule " + module + "/v2 // the major\n":    module + "/v2",
		"module \"" + module + "\"\n":                              module,
		"go 1.27.2\nmodule `" + module + "`":                       module,
		"module (\n\t" + module + "/v2\n)\n\ngo 1.27.2\n":          module + "/v2",
		"module(\n\t// the major\n\t\"" + module + "/v2\"\n)\n":    module + "/v2",
		"module " + module + "\n\nrequire (\n\tmodule v1.0.0\n)\n": module,
	} {
		if got, err := ModulePath([]byte(gomod)); err != nil || got != want {
			t.Errorf("ModulePath(%q) = %q, %v, want %s", gomod, got, err, want)
		}
	}
	for _, gomod := range []string{
		"go 1.27.2\n", "// module " + module + "\n", "module\n", "module a b\n", "module \"a\n",
		"module (\n)\n", "module (\n\ta\n\tb\n)\n", "module (\n\ta\n", "module ( a )\n", "module (\n\ta b\n)\n",
		"module a\nmodule b\n", "module a\nmodule (\n\tb\n)\n",
	} {
		if got, err := ModulePath([]byte(gomod)); err == nil {
			t.Errorf("ModulePath(%q) = %q, want it refused", gomod, got)
		}
	}
	// The publish job reads this repository's own go.mod.
	b, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	path, err := ModulePath(b)
	if err != nil {
		t.Fatalf("ModulePath(go.mod) = %v", err)
	}
	if prefix, _, err := PathMajor(path); err != nil || prefix != module {
		t.Errorf("go.mod's module path %s splits to %q, %v, want %s below its major", path, prefix, err, module)
	}
}

// go.mod may declare its module in a block. A parser that took `(` for the
// path would see no major suffix and let a v1 tag through on a /v2 module.
func TestABlockModuleDirectiveIsHeldLikeALine(t *testing.T) {
	block := "module (\n\t" + module + "/v2\n)\n\ngo 1.27.2\n"
	cases := []struct {
		name, gomod, tag string
		want             string // empty when the tag is accepted
	}{
		{"a v1 tag on a /v2 block", block, "v1.1.0", "must be " + module + ", not " + module + "/v2"},
		{"a v2 tag on a /v2 block", block, "v2.0.0", ""},
		{"an empty block", "module (\n)\n", "v1.1.0", "empty module block"},
		{"two paths in a block", "module (\n\t" + module + "\n\t" + module + "/v2\n)\n", "v1.1.0", "2 module paths"},
	}
	for _, c := range cases {
		err := run(t.Context(), []string{"check", "-gomod", writeGoMod(t, c.gomod), c.tag}, strings.NewReader("v1.0.0\n"), &bytes.Buffer{})
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: check %s = %v, want it accepted", c.name, c.tag, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: check %s = %v, want a refusal saying %q", c.name, c.tag, err, c.want)
		}
	}
}

// A release is tagged with what next prints (RELEASING.md), so on the change
// that moves go.mod to the next major, next must print that major's first
// release.
func TestNextFollowsTheModulePathToItsMajor(t *testing.T) {
	existing := []string{"v1.0.0", "v1.1.0"}
	for _, bump := range []string{"minor", "patch"} {
		if got, err := Next(bump, existing, module+"/v2"); err != nil || got != "v2.0.0" {
			t.Errorf("Next(%s) on /v2 after v1.1.0 = %q, %v, want v2.0.0", bump, got, err)
		}
	}
	if got, err := Next("minor", existing, module); err != nil || got != "v1.2.0" {
		t.Errorf("Next(minor) after v1.1.0 = %q, %v, want v1.2.0", got, err)
	}
	if got, err := Next("minor", existing, module+"/v3"); err == nil {
		t.Errorf("Next(minor) on /v3 after v1.1.0 = %q, want it refused as skipping v2", got)
	}
	if got, err := Next("minor", []string{"v2.0.0"}, module); err == nil {
		t.Errorf("Next(minor) after v2.0.0 on a path without /v2 = %q, want it refused", got)
	}
}

// dist writes a goreleaser output directory for Verify.
func dist(t *testing.T, tag, version string, archives []string, listed []string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("metadata.json", map[string]string{"tag": tag, "version": version})
	arts := []artifact{
		{Name: "crewlet", Path: "dist/crewlet_linux_amd64_v1/crewlet", Goos: "linux", Goarch: "amd64", Type: "Binary"},
		{Name: "crewlet", Path: "dist/crewlet_darwin_arm64/crewlet", Goos: "darwin", Goarch: "arm64", Type: "Binary"},
		{Name: "checksums.txt", Path: "dist/checksums.txt", Type: "Checksum"},
	}
	for _, a := range archives {
		arts = append(arts, artifact{Name: a, Path: "dist/" + a, Type: "Archive"})
	}
	write("artifacts.json", arts)
	var sums bytes.Buffer
	for _, l := range listed {
		sums.WriteString(strings.Repeat("a", 64) + "  " + l + "\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "checksums.txt"), sums.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func reports(v string) func(string) (string, error) {
	return func(path string) (string, error) {
		if path != "dist/crewlet_linux_amd64_v1/crewlet" {
			return "", os.ErrNotExist
		}
		return "crewlet " + v + "\n", nil
	}
}

func TestVerifyHoldsTheBuildToItsTag(t *testing.T) {
	archives := []string{"crewlet_0.2.0_linux_amd64.tar.gz", "crewlet_0.2.0_darwin_arm64.tar.gz"}
	cases := []struct {
		name   string
		dir    string
		tag    string
		binary string
		want   string
	}{
		{"a release", dist(t, "v0.2.0", "0.2.0", archives, archives), "v0.2.0", "v0.2.0", ""},
		{"a snapshot", dist(t, "v0.1.0", "0.2.0-SNAPSHOT-abc", archives, archives), "", "v0.2.0-SNAPSHOT-abc", ""},
		{"another tag", dist(t, "v0.1.0", "0.1.0", archives, archives), "v0.2.0", "v0.1.0", "this run is for v0.2.0"},
		{"a stamp off the tag", dist(t, "v0.2.0", "0.2.1", archives, archives), "v0.2.0", "v0.2.1", "not the tag"},
		{"a dead stamp", dist(t, "v0.1.0", "0.2.0-SNAPSHOT-abc", archives, archives), "", "v0.0.0-20260101-abc", "did not land"},
		{"an archive unsummed", dist(t, "v0.2.0", "0.2.0", archives, archives[:1]), "v0.2.0", "v0.2.0", "does not list " + archives[1]},
		{"no archive", dist(t, "v0.2.0", "0.2.0", nil, nil), "v0.2.0", "v0.2.0", "no archive"},
	}
	for _, c := range cases {
		_, err := Verify(c.dir, c.tag, reports(c.binary))
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: Verify = %v, want it to pass", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: Verify = %v, want a failure saying %q", c.name, err, c.want)
		}
	}
}

// imageDist writes goreleaser's linux binaries, with the given bytes, and
// their artifacts.json, as VerifyImage reads them.
func imageDist(t *testing.T, binaries map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	arts := []artifact{{Name: "crewlet", Path: filepath.Join(dir, "crewlet_darwin_arm64"), Goos: "darwin", Goarch: "arm64", Type: "Binary"}}
	for arch, body := range binaries {
		path := filepath.Join(dir, "crewlet_linux_"+arch)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		arts = append(arts, artifact{Name: "crewlet", Path: path, Goos: "linux", Goarch: arch, Type: "Binary"})
	}
	b, err := json.Marshal(arts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "artifacts.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// imageSums writes the image context's sums as `sha256sum linux/*/crewlet`
// prints them.
func imageSums(t *testing.T, binaries map[string]string) string {
	t.Helper()
	var sums bytes.Buffer
	for arch, body := range binaries {
		sum := sha256.Sum256([]byte(body))
		fmt.Fprintf(&sums, "%s  linux/%s/crewlet\n", hex.EncodeToString(sum[:]), arch)
	}
	path := filepath.Join(t.TempDir(), "image.sha256")
	if err := os.WriteFile(path, sums.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A release's image is built from make image-context, not by goreleaser, so
// the image runs the archives' binary only while the two builds agree byte
// for byte; verify -image holds them to it.
func TestTheImageRunsTheBinariesTheArchivesCarry(t *testing.T) {
	both := map[string]string{"amd64": "amd64 build", "arm64": "arm64 build"}
	cases := []struct {
		name  string
		built map[string]string
		image map[string]string
		want  string
	}{
		{"the same builds", both, both, ""},
		{"another arm64 build", both, map[string]string{"amd64": "amd64 build", "arm64": "arm64 rebuilt"}, "linux/arm64/crewlet is"},
		{"no sum for a binary", both, map[string]string{"amd64": "amd64 build"}, "lists no linux/arm64/crewlet"},
		{"a sum for no binary", map[string]string{"amd64": "amd64 build"}, both, "linux/arm64/crewlet, which goreleaser did not build"},
		{"no linux binary", map[string]string{}, map[string]string{}, "no linux binary"},
	}
	for _, c := range cases {
		_, err := VerifyImage(imageDist(t, c.built), imageSums(t, c.image))
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: VerifyImage = %v, want it to pass", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: VerifyImage = %v, want a failure saying %q", c.name, err, c.want)
		}
	}
}

func TestEverySubcommandRefusesAMalformedCall(t *testing.T) {
	ctx := t.Context()
	for _, args := range [][]string{
		nil, {"tag"}, {"check"}, {"check", "a", "b"}, {"check", "-gomod"}, {"next"}, {"next", "-x", "minor"},
		{"verify"}, {"verify", "-x", "dist"}, {"verify", "-image"},
	} {
		if err := run(ctx, args, strings.NewReader("v0.1.0\n"), &bytes.Buffer{}); err == nil {
			t.Errorf("run(%q) succeeded, want the usage", args)
		}
	}
}

// The tags arrive as `git tag --list` prints them, one per line.
func TestTheExistingTagsAreReadFromStdin(t *testing.T) {
	ctx := t.Context()
	gomod := goMod(t, module)
	var out bytes.Buffer
	if err := run(ctx, []string{"next", "-gomod", gomod, "minor"}, strings.NewReader("v0.1.0\nv0.1.1\n"), &out); err != nil || out.String() != "v0.2.0\n" {
		t.Errorf("run(next minor) = %q, %v, want v0.2.0", out.String(), err)
	}
	if err := run(ctx, []string{"check", "-gomod", gomod, "v0.1.1"}, strings.NewReader("v0.1.0\nv0.1.1\nv0.1.2\n"), &out); err == nil {
		t.Error("run(check v0.1.1) after v0.1.2 succeeded, want it refused")
	}
}

// Every release job runs check and next from the checkout's root, so go.mod
// there is the tagged commit's; -gomod names another.
func TestCheckAndNextReadTheModulePathFromGoMod(t *testing.T) {
	ctx := t.Context()
	var out bytes.Buffer
	if err := run(ctx, []string{"check", "-gomod", goMod(t, module+"/v2"), "v2.0.0"}, strings.NewReader("v1.0.0\n"), &out); err != nil {
		t.Errorf("run(check v2.0.0) on /v2 = %v, want it accepted", err)
	}
	if err := run(ctx, []string{"check", "-gomod", goMod(t, module), "v2.0.0"}, strings.NewReader("v1.0.0\n"), &out); err == nil ||
		!strings.Contains(err.Error(), "must be "+module+"/v2") {
		t.Errorf("run(check v2.0.0) on a path without /v2 = %v, want it refused naming the path", err)
	}
	// The package directory holds no go.mod, so the default names a missing file.
	for _, args := range [][]string{{"check", "v1.1.0"}, {"next", "minor"}} {
		if err := run(ctx, args, strings.NewReader("v1.0.0\n"), &out); err == nil || !strings.Contains(err.Error(), "-gomod") {
			t.Errorf("run(%q) with no go.mod = %v, want a refusal naming -gomod", args, err)
		}
	}
}
