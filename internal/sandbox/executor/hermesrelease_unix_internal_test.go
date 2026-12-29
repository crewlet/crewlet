//go:build unix

package executor

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// hermesAsInstalled is a stand-in for the `hermes` its own installer puts on a
// machine, as measured on 0.23.3 and 1.0.8. A home has an environment of its own
// (installs), which `--version` only looks for and a start makes, its files hard
// links to the packages in the home's cache/uv; a home with no packages would fetch
// them, and here there is no network ($OFFLINE, what it says of that). `--version`
// looks for an update but where the home's settings say not to. Each command is
// logged to $LOG with its home.
const hermesAsInstalled = `#!/bin/sh
log() { printf '%s %s\n' "$1" "$HERMES_HOME" >> "$LOG"; }
case "$*" in
--version)
  log asked
  if [ ! -f "$HERMES_HOME/installs/env" ]; then echo 'hermes: no dependency environment is committed' >&2; exit 1; fi
  grep -q 'check: false' "$HERMES_HOME/config.yaml" 2> /dev/null || log looked
  printf 'Hermes Agent v0.23.3 (2026.9.24)\nInstall: this\n' ;;
'--run-module this')
  log started
  if [ ! -f "$HERMES_HOME/cache/uv/wheel" ]; then cat "$OFFLINE" >&2; exit 1; fi
  mkdir -p "$HERMES_HOME/installs" && ln "$HERMES_HOME/cache/uv/wheel" "$HERMES_HOME/installs/env"; echo 'The Zen of Python' ;;
*) exit 2 ;;
esac
`

// noHermesPackages is script on a machine whose account has none of Hermes's
// packages, so a case copies nothing off the one it runs on.
func noHermesPackages(script string) string {
	return strings.ReplaceAll(script, hermesAccountPackages, "return 1\n")
}

// hermesInstalledIn is a new box home on a machine whose Hermes is
// [hermesAsInstalled], saying offline where it cannot fetch, and the home of the
// account that installed it. asked runs script there under argv, with that
// account's home in place of the machine's word for it, and answers what it
// printed, on either stream, how it ended and what hermes did, in order.
func hermesInstalledIn(t *testing.T, argv []string, offline string) (paths Paths, account string,
	asked func(script string) (out, said string, did []string, err error)) {
	t.Helper()
	paths, account = Paths{Home: t.TempDir()}, t.TempDir()
	log, words := filepath.Join(t.TempDir(), "log"), filepath.Join(t.TempDir(), "offline")
	putAt(t, words, offline)
	if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	writeHostProgram(t, paths.BinDir()+"/hermes", []byte(hermesAsInstalled), 0o700)
	return paths, account, func(script string) (string, string, []string, error) {
		t.Helper()
		if strings.Count(script, hermesAccountPackages) != 1 {
			t.Fatal("the script does not look for the account's packages once")
		}
		script = "PATH=" + shellword.Quote(paths.BinDir()) + ":\"$PATH\"; export PATH\n" +
			strings.Replace(script, hermesAccountPackages, "hvu="+shellword.Quote(account+"/.hermes/cache/uv")+"\n", 1)
		_ = os.Remove(log)
		at := filepath.Join(t.TempDir(), "script") // as a box runs a run's, which is past one argument's length
		putAt(t, at, script)
		cmd := exec.CommandContext(t.Context(), argv[0], append(slices.Clone(argv[1:]), at)...) //nolint:gosec // the script under test
		cmd.Env = append(os.Environ(), "HOME="+paths.Home, "HERMES_HOME="+paths.HermesHome(), "LOG="+log, "OFFLINE="+words)
		var said strings.Builder
		cmd.Stderr = &said
		out, err := cmd.Output()
		return string(out), said.String(), strings.Split(strings.TrimSpace(readAt(log)), "\n"), err
	}
}

// A HOME HERMES HAS NEVER STARTED IN IS PREPARED FOR ITS RELEASE TO BE READ, with
// no network where the account's own install left its packages: Hermes starts there
// once, then answers, and every read after asks alone. It is asked in a home of the
// question's own, so it looks for no update. The account's packages stay as they
// are, no file of the box's one of them, and neither their copy nor the question's
// home is left behind.
//
// Mutations, each red: read the release alone; ask in the run's home; copy no
// packages, or link them; leave the copy, or the question's home.
func TestAReadOfTheReleasePreparesAHomeHermesNeverStartedIn(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			paths, account, asked := hermesInstalledIn(t, sh.argv, "")
			packages := account + "/.hermes/cache/uv/wheel"
			putAt(t, packages, "a package")
			question, home := "asked "+paths.HermesReleaseHome(), paths.HermesHome()
			for _, want := range [][]string{{question, "started " + home, question}, {question}} {
				out, said, did, err := asked((Hermes{}).releaseShell(paths))
				if err != nil || out != "Hermes Agent v0.23.3 (2026.9.24)\nInstall: this\n" {
					t.Fatalf("the read printed %q (%v): %s", out, err, said)
				}
				if !slices.Equal(did, want) {
					t.Errorf("hermes ran as %q, want %q", did, want)
				}
			}
			env, err := os.Stat(home + "/installs/env")
			if err != nil {
				t.Fatalf("the home has no environment of its own: %v", err)
			}
			if theirs, err := os.Stat(packages); err != nil || os.SameFile(env, theirs) || readAt(packages) != "a package" {
				t.Errorf("the account's package reads %q (%v), a file of the box's: %v; want it theirs alone, as it was",
					readAt(packages), err, err == nil && os.SameFile(env, theirs))
			}
			for _, left := range []string{home + "/cache/uv", paths.HermesReleaseHome()} {
				if _, err := os.Lstat(left); err == nil {
					t.Errorf("the read leaves %s", left)
				}
			}
		})
	}
}

// hermesOffline is what Hermes 1.0.8 says where it cannot fetch what a new home
// needs, cut to the lines that matter here (measured).
const hermesOffline = "Preparing the isolated Hermes runtime…\n" +
	"  ✗ Installing Python dependencies failed; last 9 lines of output:\n" +
	"      error: Failed to download `ruamel-yaml==0.18.16`\n" +
	"        cause: failed to lookup address information: Temporary failure in name resolution\n" +
	"hermes: source-update completion failed: venv: uv sync exited 2: .6s\n" +
	"  cause: failed to lookup address information: Temporary failure in name resolution\n" +
	"hermes: no dependency environment is committed for this install; run `hermes pm repair`\n"

// A HOME HERMES CANNOT PREPARE IS SAID WITH THE CAUSE, not as a release the box
// lacks: a run ends before anything of its own is written, its error stream's last
// line naming what failed and Hermes's own words above it; a read by itself opens on
// that line, the one its asker quotes. What failed is the first line that says so,
// since Hermes's last only names a command to run; a `hermes` that says neither is
// quoted by its last.
//
// Mutations, each red: give the refusal the last line; keep what Hermes said out of
// a run's error stream; let either go on.
func TestAHomeHermesCannotPrepareIsSaidWithItsCause(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ says, cause string }{
		"no network": {hermesOffline, "error: Failed to download `ruamel-yaml==0.18.16`"},
		"a home it cannot write": {"hermes: source-update completion failed: [Errno 13] Permission denied: '/h/installs'\n" +
			"hermes: no dependency environment is committed for this install; run `hermes pm repair`\n",
			"hermes: source-update completion failed: [Errno 13] Permission denied: '/h/installs'"},
		"words of its own": {"Traceback (most recent call last):\nModuleNotFoundError: No module named 'yaml'\n\n",
			"ModuleNotFoundError: No module named 'yaml'"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sh := boxShellsHere(t)[0]
			paths, _, asked := hermesInstalledIn(t, sh.argv, tc.says)
			started := "started " + paths.HermesHome()
			out, said, did, err := asked((Hermes{}).releaseShell(paths))
			if first, _, _ := strings.Cut(said, "\n"); err == nil || out != "" || first != tc.cause || !slices.Contains(did, started) {
				t.Errorf("the read printed %q (%v), saying %q; want it to fail opening on %q", out, err, said, tc.cause)
			}
			_, said, did, err = asked(hermesScript(sandbox.RunRequest{}, Session{ID: "a-session"}, paths, hermesRunTimes()))
			lines := strings.Split(strings.TrimSpace(said), "\n")
			last := lines[len(lines)-1]
			if err == nil || !strings.HasSuffix(last, ": "+tc.cause) || !strings.Contains(last, "so the run does not start") {
				t.Errorf("the run ended %v, saying last %q; want it refused naming %q", err, last, tc.cause)
			}
			if !strings.Contains(said, strings.TrimSpace(tc.says)) {
				t.Errorf("the run says %q, without what Hermes said", said)
			}
			if !slices.Equal(did, []string{"asked " + paths.HermesReleaseHome(), started}) {
				t.Errorf("hermes ran as %q, want nothing after the start that failed", did)
			}
			if _, err := os.Lstat(paths.HermesHome() + "/plugins"); err == nil {
				t.Error("the refused run wrote its plugin into the Hermes home")
			}
		})
	}
}

// THE ACCOUNT'S PACKAGES ARE LOOKED FOR IN ITS HOME BY THE MACHINE'S WORD, whatever
// HOME says, which is the box's; and an account the machine names by nothing a
// tilde takes, or not at all, has none: no such name is run.
//
// Mutations, each red: read them at HOME; take any name.
func TestTheAccountsPackagesAreFoundByTheMachinesWord(t *testing.T) {
	t.Parallel()
	root, err := user.Lookup("root")
	if err != nil {
		t.Fatalf("the machine names no root: %v", err)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	for _, sh := range boxShellsAndTools(t) {
		for name, want := range map[string]string{"root": root.HomeDir + "/.hermes/cache/uv", "": "none", "1000": "none", "-1": "none",
			"a b": "none", "x$(touch " + ran + ")": "none", "x;touch " + ran: "none"} {
			script := "id() { printf '%s\\n' " + shellword.Quote(name) + "; }\nat() {\n" + hermesAccountPackages + "}\n" +
				`at && printf %s "$hvu" || printf none`
			cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", script)...) //nolint:gosec // the script under test
			cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
				t.Errorf("%s, an account named %q: its packages are at %q (%v), want %q", sh.name, name, out, err, want)
			}
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("an account's name was run as a command")
	}
}

// A READ OF HERMES'S RELEASE HAS THE TIME A FIRST START TAKES, and every other
// harness's a command's, since theirs starts nothing first.
//
// Mutation: give each the same.
func TestAReadOfHermessReleaseWaitsForAHomeToBePrepared(t *testing.T) {
	t.Parallel()
	for _, h := range []interface {
		Harness
		carrier
	}{Hermes{}, Codex{}, OpenCode{}} {
		box := &askedBox{home: t.TempDir()}
		if _, _, err := releaseIn(t.Context(), box, h, h); err == nil || box.asked == "" {
			t.Fatalf("%s: the box was asked %q (%v)", h.Name(), box.asked, err)
		}
		want := harnessVersionWait
		if h.Name() == HermesName {
			want += harnessprofile.PrepareWait
		}
		if box.given.TimeoutSec != want.Seconds() {
			t.Errorf("%s's release has %v s to be read in, want %v", h.Name(), box.given.TimeoutSec, want)
		}
	}
}
