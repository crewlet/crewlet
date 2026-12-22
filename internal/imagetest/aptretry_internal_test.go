package imagetest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// mirrorSync is what apt printed on the run that turned #849 red again: an
// index served mid-sync, which `apt-get update` drops with a warning.
const mirrorSync = "W: Failed to fetch http://archive.ubuntu.com/ubuntu/dists/noble-updates/main/" +
	"binary-amd64/Packages.gz  File has unexpected size (1914364 != 1914997). Mirror sync in progress? [IP: 0 80]\n" +
	"W: Some index files failed to download. They have been ignored, or old ones used instead.\n" +
	"E: Unable to locate package openssh-server"

// fakeStep is a step that fails its first fails runs printing say, then
// prints "installed": a stand-in for the update and install a build runs. A
// shell reads it (`sh <file>`), never the kernel, which refuses a file this
// process wrote while a child forked meanwhile holds it open (ETXTBSY).
const fakeStep = `n=$(cat "$COUNT" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" >"$COUNT"
if [ "$n" -le "$FAILS" ]; then printf '%s\n' "$SAY"; exit 100; fi
echo installed
`

// A STEP THAT MEETS A MIRROR MID-SYNC RUNS AGAIN FROM EMPTY LISTS AND RECOVERS;
// any other failure ends at once, and one that stays mid-sync ends at the
// bound, each with apt's own output, every attempt's kept.
//
// Mutations: return on every failure, retry every failure, never empty the
// lists, or loop past the bound, and this fails.
func TestAStepThatMeetsAMirrorMidSyncRunsAgainAndRecovers(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "a Dockerfile's apt step runs under it", "install a POSIX sh")
	for _, c := range []struct {
		name, say    string
		fails, runs  int
		ok, emptied  bool
		attemptsSaid int
	}{
		{name: "mid_sync_once", say: mirrorSync, fails: 1, runs: 2, ok: true, emptied: true, attemptsSaid: 1},
		{name: "hash_sum_mismatch_once", say: "E: Failed to fetch x.deb  Hash Sum mismatch", fails: 1, runs: 2,
			ok: true, emptied: true, attemptsSaid: 1},
		{name: "another_failure", say: "E: Unable to locate package openssh-servr", fails: 1, runs: 1},
		{name: "mid_sync_throughout", say: mirrorSync, fails: aptAttempts + 1, runs: aptAttempts, emptied: true,
			attemptsSaid: aptAttempts - 1},
		{name: "fine", fails: 0, runs: 1, ok: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			lists := filepath.Join(dir, "lists")
			if err := os.MkdirAll(filepath.Join(lists, "partial"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(lists, "archive_dists_noble_Release"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			step := filepath.Join(dir, "step")
			if err := os.WriteFile(step, []byte(fakeStep), 0o600); err != nil {
				t.Fatal(err)
			}
			count := filepath.Join(dir, "count")
			cmd := exec.Command(sh, "-c", aptRetryText(lists, aptAttempts, 0)+`crewlet_apt_retry "$@"`, "sh", sh, step)
			cmd.Env = append(os.Environ(), "COUNT="+count, "FAILS="+strconv.Itoa(c.fails), "SAY="+c.say)
			out, err := cmd.CombinedOutput()

			if ok := err == nil; ok != c.ok {
				t.Fatalf("the step ended ok=%v (%v), want %v:\n%s", ok, err, c.ok, out)
			}
			var exit *exec.ExitError
			if !c.ok && (!errors.As(err, &exit) || exit.ExitCode() != 100) {
				t.Errorf("a failed step ended %v, want the step's own status 100", err)
			}
			ran, _ := os.ReadFile(count)
			if got := strings.TrimSpace(string(ran)); got != strconv.Itoa(c.runs) {
				t.Errorf("the step ran %s times, want %d:\n%s", got, c.runs, out)
			}
			if c.say != "" && strings.Count(string(out), c.say) != min(c.fails, c.runs) {
				t.Errorf("apt's output was kept %d times, want once a failed run (%d):\n%s",
					strings.Count(string(out), c.say), min(c.fails, c.runs), out)
			}
			if got := strings.Count(string(out), "crewlet_apt_retry: a mirror mid-sync"); got != c.attemptsSaid {
				t.Errorf("a retry was said %d times, want %d:\n%s", got, c.attemptsSaid, out)
			}
			left, err := os.ReadDir(lists)
			if err != nil {
				t.Fatal(err)
			}
			if emptied := len(left) == 0; emptied != c.emptied {
				t.Errorf("the lists were emptied=%v (%d left), want %v", emptied, len(left), c.emptied)
			}
		})
	}
}

// THE FRAGMENT A BUILD RUNS IS THE ONE THE CASE ABOVE RUNS, over apt's own
// lists, the bound and the first wait.
//
// Mutation: build AptRetry from other values, and this fails.
func TestTheFragmentABuildRunsIsTheOneTheCaseRuns(t *testing.T) {
	t.Parallel()
	if want := aptRetryText("/var/lib/apt/lists", aptAttempts, aptFirstWait); AptRetry != want {
		t.Errorf("AptRetry is\n%s\nwant\n%s", AptRetry, want)
	}
	for _, s := range []string{"rm -rf '/var/lib/apt/lists'/*", "w=15;", `"$n" -ge 5 ]`} {
		if !strings.Contains(AptRetry, s) {
			t.Errorf("AptRetry lacks %q:\n%s", s, AptRetry)
		}
	}
}
