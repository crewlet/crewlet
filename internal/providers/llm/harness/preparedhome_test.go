package harness

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// hermesAsInstalled is a doctor's entry whose `hermes` is a stand-in for the one its
// own installer puts on a machine, as measured on 0.23.3 and 1.0.8: a home has an
// environment of its own (installs), which `--version` only looks for and a start
// makes from the packages it fetches into the home's cache; offline is what it says
// where it cannot. `--version` looks for an update but where the home's settings say
// not to. did is what it was run with since the last call, in order.
func hermesAsInstalled(t *testing.T, offline string) (p *Provider, binary string, did func() []string) {
	t.Helper()
	log, start := shellword.Quote(filepath.Join(t.TempDir(), "log")), ""
	if offline != "" {
		start = "printf '%s\\n' " + shellword.Quote(offline) + " >&2; exit 1; "
	}
	p, binary = standInEntry(t, "hermes", `printf '%s\n' "$*" >> `+log+`
case "$*" in
--version)
  if [ ! -d "$HERMES_HOME/installs" ]; then echo 'hermes: no dependency environment is committed' >&2; exit 1; fi
  grep -q 'check: false' "$HERMES_HOME/config.yaml" || echo 'an update looked for' >> `+log+`
  echo 'Hermes Agent v0.23.3 (2026.9.24)' ;;
'--run-module this') `+start+`mkdir -p "$HERMES_HOME/installs" "$HERMES_HOME/cache/uv/wheels" ;;
status) echo 'signed in' ;;
*) exit 2 ;;
esac
`)
	return p, binary, func() []string {
		at := strings.Trim(log, "'")
		raw, _ := os.ReadFile(at) //nolint:gosec // the test's own log
		_ = os.Remove(at)
		return strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
}

// standInEntry is an entry of harness whose program is the shell script body, and
// that program.
func standInEntry(t *testing.T, harness, body string) (*Provider, string) {
	t.Helper()
	dir, bin := t.TempDir(), filepath.Join(t.TempDir(), harness)
	if err := programtest.WriteFile(bin, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { forgetWorkspace(dir) })
	p, err := New(Config{Key: "sub", Harness: harness, StateDir: dir, Timeout: time.Second, MaxConcurrent: 1,
		Overrides: map[string]any{"binary": bin}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p, bin
}

// A HARNESS THAT NAMES NO RELEASE IN A HOME IT HAS NOT PREPARED IS STARTED THERE AND
// ASKED AGAIN: Hermes from its own installer answered no doctor at all, so an install
// that runs was reported as one of no known release. Once for the home, which keeps
// what the start built and nothing it fetched; and the home has a seat home's
// settings, so no probe waits for an update to be looked for.
//
// Mutations, each red: ask once; start it whatever the first answer; leave what it
// fetched; give the home no settings.
func TestTheDoctorPreparesAHomeToReadTheRelease(t *testing.T) {
	t.Parallel()
	p, _, did := hermesAsInstalled(t, "")
	for _, want := range [][]string{{"--version", "--run-module this", "--version"}, {"--version"}} {
		version, failed, err := p.probeVersion(t.Context())
		if version != "Hermes Agent v0.23.3 (2026.9.24)" || failed != "" || err != nil {
			t.Fatalf("the probe read %q, failed as %q (%v)", version, failed, err)
		}
		if got := did(); !slices.Equal(got, want) {
			t.Errorf("hermes was run with %q, want %q", got, want)
		}
	}
	if _, err := os.Stat(p.probeHome() + "/.hermes/cache"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the probe's home keeps what the start fetched (%v)", err)
	}
}

// A HOME THAT CANNOT BE PREPARED IS SAID SO, by the start that failed and the
// harness's own words, never as a profile that does not match the build; and nothing
// is asked after it.
//
// Mutations, each red: report the first answer instead; ask again all the same; say
// it printed no version.
func TestTheDoctorSaysWhyAHomeCouldNotBePrepared(t *testing.T) {
	t.Parallel()
	const offline = "error: Failed to download `ruamel-yaml==0.18.16`"
	p, bin, did := hermesAsInstalled(t, offline)
	d := p.Diagnose(t.Context(), DiagnoseOptions{})
	i := slices.IndexFunc(d.Checks, func(c Check) bool { return c.Name == CheckVersion })
	if i < 0 {
		t.Fatal("the diagnosis has no version line")
	}
	want := "which release " + bin + " is could not be read: it says none in a home it has not prepared, and " +
		"preparing one failed: `" + bin + " --run-module this` exited 1 (it said: " + offline + ")"
	if got := d.Checks[i]; got.OK || got.Remedy != want {
		t.Errorf("the version line = %+v, want it failed as %q", got, want)
	}
	if got := did(); !slices.Equal(got, []string{"--version", "--run-module this"}) {
		t.Errorf("hermes was run with %q, want nothing after the start that failed", got)
	}
}

// A START THAT MAY HAVE A HOME TO PREPARE HAS THE TIME THAT TAKES, the doctor's, its
// runner's probe and the sign-in check alike: cut short, each would begin the home
// again. `--version` prepares none, and another harness's commands have what they had.
//
// Mutation: give any of the four the other limit.
func TestAStartThatMayPrepareItsHomeHasTheTimeItTakes(t *testing.T) {
	t.Parallel()
	hermes, _, _ := hermesAsInstalled(t, "")
	codex, _ := standInEntry(t, "codex", "echo 'codex-cli 0.171.0'\n")
	for _, tc := range []struct {
		p             *Provider
		version, want string
	}{
		{hermes, "Hermes Agent v0.23.3 (2026.9.24)",
			"--version 10s, --run-module this 5m10s, --version 10s, --run-module this 5m10s, status 5m10s"},
		{codex, "codex-cli 0.171.0", "--version 10s, app-server --help 10s, login status 10s"},
	} {
		var given []string
		tc.p.hooks = &captureHooks{limited: func(args []string, limit time.Duration) {
			given = append(given, strings.Join(args, " ")+" "+strings.TrimSuffix(limit.String(), "0s")+"0s")
		}}
		if version, failed, err := tc.p.probeVersion(t.Context()); version != tc.version || failed != "" || err != nil {
			t.Fatalf("the probe read %q, failed as %q (%v), want %q", version, failed, err, tc.version)
		}
		direct := DiagnoseOptions{ExecutorSeats: []string{"swe"}, ExecutorHarnesses: []string{tc.p.harness}, Cell: directCell}
		if _, problem := tc.p.executorRelease(t.Context(), direct, tc.version); problem != "" {
			t.Fatalf("%s: the runner's probe failed: %s", tc.p.harness, problem)
		}
		if status, err := tc.p.LoginStatus(t.Context()); err != nil || status.State != LoginSignedIn {
			t.Fatalf("%s: the sign-in check says %+v (%v)", tc.p.harness, status, err)
		}
		if got := strings.Join(given, ", "); got != tc.want {
			t.Errorf("%s was given %s, want %s", tc.p.harness, got, tc.want)
		}
	}
}

// WHAT A HARNESS SAID IS QUOTED WITHOUT A CREDENTIAL IT NAMED: the doctor's report is
// pasted into an issue, and a harness that is refused may print what it was refused with.
//
// Mutation: quote the lines as they stand.
func TestWhatAProbeSaidIsQuotedWithoutItsCredential(t *testing.T) {
	t.Parallel()
	said := lastLines("one\n\ntwo\nthree\nerror: refused with sk-ant-api03-"+strings.Repeat("Z", 40)+"\n", probeSaidLines)
	if !strings.HasPrefix(said, "two three error: refused with ") || strings.Contains(said, "ZZZZ") {
		t.Errorf("the probe's words are quoted as %q, want its last three lines and no key", said)
	}
}
