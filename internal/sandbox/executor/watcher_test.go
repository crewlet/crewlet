package executor_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// holdWatcherAt stands in front of box's mv and holds the first that moves a
// file to to, the watcher's, until the script, its harness over, either waits
// for the watcher or moves one there as well. It answers the directory it says
// so in: `holding` once the first is held.
//
// THE SECOND IS THEN MADE TO MEET THE FIRST at the worst point: it has begun,
// the first moves the file both were given, and it goes on. The script WAITS
// where it has probed six times for something it ended to go: a watcher killed
// outright is gone by the next.
func holdWatcherAt(t *testing.T, box sandbox.Sandbox, to string) string {
	t.Helper()
	p, held, q := executor.PathsFor(box), t.TempDir(), shellword.Quote
	found := func(name string) string {
		at, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		return q(at)
	}
	writeBoxStandIn(t, box, p.BinDir()+"/sleep", "#!/bin/sh\nh="+q(held)+"\n"+
		`if [ -e "$h/holding" ] && [ -s `+q(p.Done())+` ] && read -r _ script < `+q(p.JobScript())+` && [ "$PPID" = "$script" ]; then
  echo >> "$h/probes"; [ "$(wc -l < "$h/probes")" -lt 6 ] || : > "$h/waits"
fi
exec `+found("sleep")+` "$@"
`)
	writeBoxStandIn(t, box, p.BinDir()+"/mv", "#!/bin/sh\nh="+q(held)+"\n"+
		`for to; do :; done
[ "$to" = `+q(to)+` ] || exec `+found("mv")+` "$@"
if ( set -C; : > "$h/holding" ) 2> /dev/null; then
  until [ -e "$h/waits" ] || [ -e "$h/second" ]; do `+found("sleep")+` 0.01; done
  `+found("mv")+` "$@"; code=$?; : > "$h/first"; exit "$code"
fi
: > "$h/second"; until [ -e "$h/first" ]; do `+found("sleep")+` 0.01; done
exec `+found("mv")+` "$@"
`)
	return held
}

// AN AGY RUN THAT ENDS AS ITS WATCHER NAMES ITS CONVERSATION'S ROOTS KEEPS THEM
// and says nothing was lost: the watcher's mv is over before the script looks
// for the roots itself.
//
// Mutation: drop the watcher's trap, and its mv outlives it.
func TestAnAgyRunKeepsTheRootsItsWatcherWasNamingAsItEnded(t *testing.T) {
	t.Parallel()
	const conversation = "0b5e0000-0000-4000-8000-0000000000b1"
	runner, box := standInBox(t, executor.NewAntigravityCLI(), nil)
	p := executor.PathsFor(box)
	given := filepath.Join(p.AgyGiven(), conversation)
	held := holdWatcherAt(t, box, given)
	writeBoxStandIn(t, box, p.BinDir()+"/agy", "#!/bin/sh\n"+
		"case \"$1\" in --version) echo 1.5.30; exit 0;; esac\ncat > /dev/null\n"+
		`printf '{"event":"init","conversation_id":"`+conversation+`"}\n'`+"\n"+
		"until [ -e "+shellword.Quote(held)+"/holding ]; do sleep 0.01; done\n"+
		`printf '{"event":"result","result":{"conversation_id":"`+conversation+`","status":"SUCCESS","response":"done"}}\n'`+"\n")
	if _, res := runToEnd(t, runner, box, agyRootless()); res.SessionID != conversation {
		t.Fatalf("the run's conversation is %q (error %q), want %q", res.SessionID, res.Error, conversation)
	}
	said := boxFile(t, box, p.Err())
	if _, err := os.Stat(given); err != nil || strings.Contains(said, "could not record") {
		t.Errorf("the run's record of its conversation's roots: %v; want it kept and nothing said, the script said:\n%s",
			err, said)
	}
}

// AN AGY RUN THAT CANNOT WRITE ITS ROOTS DOES NOT START, and says so: agy would
// open a conversation no record says the roots of, which the next run could
// only leave for a new one.
//
// Mutation: write the roots once agy has named its conversation, or start all
// the same, and agy runs.
func TestAnAgyRunThatCannotWriteItsRootsDoesNotStart(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": agyGivenHarness})
	home := box.Home()
	plantFile(t, filepath.Join(home, "next-id"), "0b5e0000-0000-4000-8000-0000000000b2")
	plantFile(t, executor.PathsFor(box).AgyGiven(), "a file where the records' directory goes")
	_, res := runToEnd(t, runner, box, agyRootless())
	if res.Success || !strings.Contains(res.Error, "could not record which repositories") {
		t.Errorf("the run read success %v, error %q; want it refused over its roots", res.Success, res.Error)
	}
	if _, err := os.Stat(filepath.Join(home, "observed.argv")); !os.IsNotExist(err) {
		t.Errorf("agy was started with no record of its roots (%v)", err)
	}
}

// agyRootless is an Antigravity CLI run that trusts no checkout.
func agyRootless() sandbox.RunRequest {
	return sandbox.RunRequest{Brief: "begin", MCPServers: loadsBridge, RepoConfig: &sandbox.RepoConfigLaunch{
		RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: repoconfig.AntigravityCLI}}}
}

// A CODEX RUN THAT ENDS AS ITS WATCHER NAMES ITS THREAD STILL REPORTS IT: the
// watcher's mv is over before the script names the thread itself, so it never
// takes the script's staging file, on whose mv the report waits.
//
// Mutation: drop the watcher's trap, and its mv outlives it.
func TestACodexRunReportsTheThreadItsWatcherWasNamingAsItEnded(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	if err := os.WriteFile(filepath.Join(record, "block"), nil, 0o600); err != nil {
		t.Fatalf("arm the stand-in: %v", err)
	}
	p := executor.PathsFor(box)
	held := holdWatcherAt(t, box, p.CodexRunStart())
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(held, "holding"), "the watcher to name the thread")
	waitForFile(t, filepath.Join(record, "working"), "the stand-in to work")
	askEnd(t, runner, box, handle)
	awaitOver(t, runner, box, handle, 15*time.Second, "the end was asked")
	if got := boxFile(t, box, p.SessionReport()); got != codexStandInThread+"\n" {
		t.Errorf("the session report holds %q, want the thread; the script said:\n%s", got, boxFile(t, box, p.Err()))
	}
}
