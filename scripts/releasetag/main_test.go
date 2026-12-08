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
		err := Check(c.tag, existing)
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
	if err := Check("v0.2.0", []string{"v0.1.0", "v0.2.0"}); err != nil {
		t.Fatalf("Check(v0.2.0) with itself tagged = %v, want it accepted", err)
	}
}

func TestTheFirstReleaseIsOneStepFromNothing(t *testing.T) {
	if err := Check("v0.1.0", nil); err != nil {
		t.Errorf("Check(v0.1.0) with no tags = %v, want it accepted", err)
	}
	if err := Check("v0.4.0", nil); err == nil {
		t.Error("Check(v0.4.0) with no tags succeeded, want it refused as skipping versions")
	}
}

func TestNextIsAStepAfterTheNewestStableRelease(t *testing.T) {
	existing := []string{"v0.1.0", "v0.1.1", "v0.2.0-rc.1"}
	for bump, want := range map[string]string{"minor": "v0.2.0", "patch": "v0.1.2"} {
		got, err := Next(bump, existing)
		if err != nil || got != want {
			t.Errorf("Next(%s) = %q, %v, want %s", bump, got, err, want)
		}
		if err := Check(got, existing); err != nil {
			t.Errorf("the next %s release %s is refused by Check: %v", bump, got, err)
		}
	}
	if _, err := Next("major", existing); err == nil {
		t.Error("Next(major) succeeded, want it refused")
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
		nil, {"tag"}, {"check"}, {"check", "a", "b"}, {"next"}, {"next", "-x", "minor"},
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
	var out bytes.Buffer
	if err := run(ctx, []string{"next", "minor"}, strings.NewReader("v0.1.0\nv0.1.1\n"), &out); err != nil || out.String() != "v0.2.0\n" {
		t.Errorf("run(next minor) = %q, %v, want v0.2.0", out.String(), err)
	}
	if err := run(ctx, []string{"check", "v0.1.1"}, strings.NewReader("v0.1.0\nv0.1.1\nv0.1.2\n"), &out); err == nil {
		t.Error("run(check v0.1.1) after v0.1.2 succeeded, want it refused")
	}
}
