package executor

import (
	"bytes"
	"debug/elf"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/notehelper/helpersource"
)

// EACH BOX ARCH GETS A STATIC LINUX EXECUTABLE OF ITS OWN ARCH: the build for
// amd64 is an x86-64 ELF and arm64's an AArch64 one, executable, with no
// interpreter, since a box's image promises no C library. It reads the builds
// TestMain made with helperbuild's recipe, so it holds the recipe's flags.
func TestEachBoxArchGetsAStaticLinuxNoteHelperOfItsOwnArch(t *testing.T) {
	t.Parallel()
	for arch, machine := range map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64} {
		bin, err := noteHelperBinary(linuxBuild(arch))
		if err != nil {
			t.Fatalf("%s: %v", arch, err)
		}
		f, err := elf.NewFile(bytes.NewReader(bin))
		if err != nil {
			t.Fatalf("%s: the note helper is not an ELF file: %v", arch, err)
		}
		if f.Machine != machine || f.OSABI != elf.ELFOSABI_NONE && f.OSABI != elf.ELFOSABI_LINUX || f.Type != elf.ET_EXEC {
			t.Errorf("%s: the note helper is %v %v %v, want a %v executable", arch, f.Machine, f.OSABI, f.Type, machine)
		}
		for _, p := range f.Progs {
			if p.Type == elf.PT_INTERP {
				t.Errorf("%s: the note helper names an interpreter, so it is not static", arch)
			}
		}
	}
	if _, err := noteHelperBinary(linuxBuild("riscv64")); !errors.Is(err, errNoHelperBuild) {
		t.Errorf("an arch with no build answered %v, want errNoHelperBuild", err)
	}
}

// A BOX IS HANDED THE BUILD OF THE MACHINE THAT IT SAYS IT IS, and one that runs none of
// them is refused rather than handed a program it cannot start.
//
// Mutation: hand every box the build of the engine's own machine.
func TestABoxIsHandedTheBuildOfItsOwnMachine(t *testing.T) {
	t.Parallel()
	for said, arch := range map[string]string{"Linux x86_64\n": "amd64", "Linux aarch64\n": "arm64"} {
		want, err := noteHelperBinary(linuxBuild(arch))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := BoxHelper(said); err != nil || !bytes.Equal(got, want) {
			t.Errorf("a box that says %q is handed %d bytes, %v; want the %d of %s", said, len(got), err, len(want), arch)
		}
	}
	for _, said := range []string{"Darwin arm64\n", "Linux riscv64\n", ""} {
		if got, err := BoxHelper(said); !errors.Is(err, errNoHelperBuild) || got != nil {
			t.Errorf("a box that says %q is handed %d bytes, %v", said, len(got), err)
		}
	}
}

// A BOX WITH NO UNAME IS ASKED ITS KERNEL'S ARCH WITH THE SHELL'S BUILTINS: a
// distroless image may have no uname and no cat, so the question runs here with
// no PATH at all, its kernel's file a fixture in [kernelArchFile]'s place, so
// every host and kernel answers alike. Mutation, red: read the arch with cat,
// or drop the fallback.
func TestABoxWithNoUnameIsAskedItsKernelsArchByTheShellAlone(t *testing.T) {
	t.Parallel()
	if n := strings.Count(noteHelperUname, kernelArchFile); n != 1 {
		t.Fatalf("the question names the kernel's file %d times, want once", n)
	}
	for machine, arch := range map[string]string{"x86_64": "amd64", "aarch64": "arm64"} {
		fixture := filepath.Join(t.TempDir(), "arch")
		if err := os.WriteFile(fixture, []byte(machine+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", strings.Replace(noteHelperUname, kernelArchFile, fixture, 1))
		cmd.Env = []string{"PATH=/nonexistent"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("the question with no PATH: %v (%q)", err, out)
		}
		if p, err := noteHelperPlatform(string(out)); err != nil || p != linuxBuild(arch) {
			t.Errorf("a kernel naming %s answered %q, read as %v (%v), want %v", machine, out, p, err, linuxBuild(arch))
		}
	}
}

// linuxBuild is the note helper's Linux platform of arch.
func linuxBuild(arch string) helperbuild.Platform {
	return helperbuild.Platform{OS: "linux", Arch: arch}
}

// THE FIRST DIRECTORY HOLDING THE BUILD WINS, in the order they are looked
// in: each one's own build is read while those before it hold none.
// Mutation, red: look in the directories from the last.
func TestTheNoteHelperIsReadFromTheFirstDirectoryHoldingIt(t *testing.T) {
	t.Parallel()
	search := helperSearch{dirs: []string{t.TempDir(), t.TempDir(), t.TempDir()}}
	for i, dir := range search.dirs {
		if err := os.WriteFile(filepath.Join(dir, helperbuild.File(linuxBuild("amd64"))), stamped(i), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i, dir := range search.dirs {
		_, got, err := findNoteHelper(linuxBuild("amd64"), search)
		if err != nil || string(got) != string(stamped(i)) {
			t.Fatalf("with directories %d on holding the build, read %q, %v; want directory %d's", i, got, err, i)
		}
		if err = os.Remove(filepath.Join(dir, helperbuild.File(linuxBuild("amd64")))); err != nil {
			t.Fatal(err)
		}
	}
}

// stamped is a stand-in build of this engine's source, told apart by n.
func stamped(n int) []byte {
	return []byte("\x7fELF " + helpersource.Digest() + " " + string(rune('a'+n)))
}

// A HELPER BUILT FROM OTHER SOURCE IS REFUSED, NAMING BOTH: the flags, configs
// and routes between engine and helper are one commit's, so a stale build
// found on disk must not run against this engine's bridge. One that names no
// source at all is refused the same way. Mutation, red: accept any helper read.
func TestAHelperBuiltFromOtherSourceIsRefusedNamingBoth(t *testing.T) {
	t.Parallel()
	other := helpersource.Prefix + strings.Repeat("ab", 32)
	for build, names := range map[string]string{"\x7fELF " + other + " x": other, "\x7fELF x": "no source it names"} {
		search := helperSearch{dirs: []string{t.TempDir()}}
		path := filepath.Join(search.dirs[0], helperbuild.File(linuxBuild("amd64")))
		if err := os.WriteFile(path, []byte(build), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := findNoteHelper(linuxBuild("amd64"), search)
		if err == nil || errors.Is(err, errNoHelperBuild) {
			t.Fatalf("a helper built from %s answered %v, want a refusal", names, err)
		}
		for _, want := range []string{path + " was built from " + names, "this engine from " + helpersource.Digest()} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal %q does not say %q", err, want)
			}
		}
	}
}

// A BUILD IS READ FROM WHAT IT RECORDED: a version, and a vcs.revision, which
// cmd/go records only for a build in a checkout. Mutations, red: look for
// another setting's key; read the version from anywhere but Main.
func TestABuildIsReadFromItsRecordedVersionAndRevision(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		info *debug.BuildInfo
		want engineBuild
	}{
		"no build info": {nil, engineBuild{}},
		"go run":        {&debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, engineBuild{version: "(devel)"}},
		"a release":     {&debug.BuildInfo{Main: debug.Module{Version: "v0.2.0"}}, engineBuild{version: "v0.2.0"}},
		"a checkout at a tag": {&debug.BuildInfo{
			Main:     debug.Module{Version: "v0.2.0"},
			Settings: []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: "0123abcd"}},
		}, engineBuild{version: "v0.2.0", fromVCS: true}},
		"a build setting other than the revision": {&debug.BuildInfo{
			Main:     debug.Module{Version: "v0.2.0"},
			Settings: []debug.BuildSetting{{Key: "vcs.time", Value: "2026-01-01T00:00:00Z"}},
		}, engineBuild{version: "v0.2.0"}},
	} {
		if got := buildOf(c.info); got != c.want {
			t.Errorf("%s: read as %+v, want %+v", name, got, c.want)
		}
	}
}

// AN ENGINE REQUIRES THE SOURCE ITS BUILD STAMPED, ELSE ITS RELEASE, ELSE
// REFUSES: a stamped engine (make, goreleaser, a test binary handed its
// helpers' digest) takes only a helper of its digest, even one stamped for a
// release; one `go install …@vX` built takes only vX's helpers, so v0.2.0 is
// not served by v0.2.0-rc.1's; and every other build (`go run`, a checkout's,
// a commit's pseudo-version, a stamp cut short) takes none, naming
// `make crewlet`. Mutations, red: prefer the release stamp; accept a checkout's
// build or a pseudo-version as a release; accept any stamp.
func TestAnEngineRequiresTheSourceItsBuildStampedElseItsReleaseElseRefuses(t *testing.T) {
	t.Parallel()
	digest := helpersource.Prefix + strings.Repeat("cd", 32)
	other := helpersource.Prefix + strings.Repeat("ab", 32)
	release := func(tag string) string { return helpersource.ReleaseStamp(tag) }
	tagged := engineBuild{version: "v0.2.0"}
	for _, c := range []struct {
		name, digest string
		build        engineBuild
		helper       string
		taken        bool
	}{
		{"stamped, the helper of its source", digest, tagged, digest, true},
		{"stamped, a helper of other source for its release", digest, tagged, other + release("v0.2.0"), false},
		{"a release, its own release's helper", "", tagged, other + release("v0.2.0"), true},
		{"a release, another release's helper", "", tagged, other + release("v0.2.0-rc.1"), false},
		{"a release, a helper of no release", "", tagged, other, false},
	} {
		want, err := requiredStamp(c.digest, c.build)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		err = carries("notehelper-linux-amd64", []byte("\x7fELF "+c.helper+" x"), want)
		if taken := err == nil; taken != c.taken {
			t.Errorf("%s: the helper is taken %t (%v), want %t", c.name, taken, err, c.taken)
		}
	}
	for name, c := range map[string]struct {
		digest string
		build  engineBuild
	}{
		"go run":                          {"", engineBuild{version: "(devel)"}},
		"no build info":                   {"", engineBuild{}},
		"go build in a checkout at a tag": {"", engineBuild{version: "v0.2.0", fromVCS: true}},
		"go build in a dirty checkout": {"", engineBuild{version: "v0.1.1-0.20261221151300-6b95aac069b1+dirty",
			fromVCS: true}},
		"go install at a commit":   {"", engineBuild{version: "v0.1.1-0.20261221151300-6b95aac069b1"}},
		"a stamp cut short":        {helpersource.Prefix + "cd", tagged},
		"a stamp of other letters": {helpersource.Prefix + strings.Repeat("CD", 32), tagged},
	} {
		if _, err := requiredStamp(c.digest, c.build); err == nil || !strings.Contains(err.Error(), "`make crewlet`") {
			t.Errorf("%s answered %v, want a refusal naming `make crewlet`", name, err)
		}
	}
}

// A NAMED DIRECTORY IS THE ONLY PLACE LOOKED, AND OTHERWISE THE ENGINE LOOKS
// BESIDE ITSELF, THEN IN THE IMAGE'S: whoever sets the variable means that
// build, so nothing found elsewhere stands in for it; a release archive's
// builds sit beside its binary, the image's under /usr/local/share/crewlet.
// Mutations, red: fall back past a named directory; swap the two others.
func TestANamedDirectoryIsTheOnlyPlaceLookedElseBesideTheEngineThenTheImage(t *testing.T) {
	named := t.TempDir()
	t.Setenv(helperbuild.DirEnv, named)
	if got := noteHelperSearch().dirs; strings.Join(got, "\n") != named {
		t.Errorf("with %s set the engine looks in %q, want %q alone", helperbuild.DirEnv, got, named)
	}
	t.Setenv(helperbuild.DirEnv, "")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	got, want := noteHelperSearch().dirs, []string{filepath.Dir(exe), "/usr/local/share/crewlet"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("with %s unset the engine looks in %q, want %q", helperbuild.DirEnv, got, want)
	}
}

// A MISSING BUILD REFUSES THE LAUNCH, SAYING WHERE IT LOOKED, IN WHAT ORDER,
// AND HOW TO GET ONE, and is never errNoHelperBuild, which several harnesses
// start without: an install missing its helper must not quietly run boxes
// without it. Mutations, red: answer errNoHelperBuild; drop the order.
func TestAMissingNoteHelperRefusesNamingWhereItLookedAndHowToGetIt(t *testing.T) {
	t.Setenv(helperbuild.DirEnv, "")
	unset := noteHelperSearch()
	unset.dirs = []string{t.TempDir(), t.TempDir()}
	named := t.TempDir()
	t.Setenv(helperbuild.DirEnv, named)
	for _, tc := range []struct {
		search helperSearch
		says   []string
	}{
		{unset, []string{"notehelper-linux-arm64 is not beside the engine (", "), nor then in " +
			"/usr/local/share/crewlet (CREWLET_NOTE_HELPER_DIR is unset)", "release archive", "make crewlet"}},
		{noteHelperSearch(), []string{"notehelper-linux-arm64 is not in " + named + ", which " +
			"CREWLET_NOTE_HELPER_DIR names, and while it is set the engine looks nowhere else", "unset " +
			"CREWLET_NOTE_HELPER_DIR for the engine to look beside itself, then in /usr/local/share/crewlet"}},
	} {
		_, _, err := findNoteHelper(linuxBuild("arm64"), tc.search)
		if err == nil {
			t.Fatal("no build anywhere answered a note helper")
		}
		if errors.Is(err, errNoHelperBuild) {
			t.Errorf("a missing build is errNoHelperBuild, which a harness starts without: %v", err)
		}
		for _, want := range append(tc.says, "linux/arm64") {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal %q does not say %q", err, want)
			}
		}
	}
}

// ANOTHER SERVER IS GIVEN EVERY BUILD THAT A BOX OF IT MAY NEED, and none where one is missing: it would find out with the first run that needs it.
//
// Mutations, each red: give this host's own alone; leave out one that is missing.
func TestAnotherServerIsGivenEveryNoteHelper(t *testing.T) {
	named := t.TempDir()
	t.Setenv(helperbuild.DirEnv, named)
	var want []string
	for _, p := range helperbuild.ForHost(runtime.GOOS, runtime.GOARCH) {
		if got, err := NoteHelpers(); err == nil {
			t.Fatalf("without the one of %s it gives %q", p, got)
		}
		path := filepath.Join(named, helperbuild.File(p))
		if err := os.WriteFile(path, stamped(0), 0o600); err != nil {
			t.Fatal(err)
		}
		want = append(want, path)
	}
	if got, err := NoteHelpers(); err != nil || !slices.Equal(got, want) {
		t.Errorf("it gives %q, %v, want %q", got, err, want)
	}
}
