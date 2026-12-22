package executor_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// holdWatcherAt stands in front of box's program, cp or mv, and holds the
// first one that writes to, the watcher's, until the script, its harness over,
// either waits for the watcher or writes to as well. It answers the directory
// it says so in: `holding` once the first is held.
//
// THE SECOND IS THEN MADE TO MEET THE FIRST at the worst point: it has looked
// at what stands at to, the first does its work, and it goes on. That is where
// GNU cp, told to create a file that was not there, answers "File exists", and
// mv finds its source gone. The script WAITS where it has probed six times for
// something it ended to go: a watcher killed outright is gone by the next.
func holdWatcherAt(t *testing.T, box sandbox.Sandbox, program, to string) string {
	t.Helper()
	p, held, q := executor.PathsFor(box), t.TempDir(), shellword.Quote
	found := func(name string) string {
		at, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		return q(at)
	}
	refused := ""
	if program == "cp" {
		refused = `[ -n "$was" ] || [ ! -e "$to" ] || { echo "cp: cannot create regular file '$to': File exists" >&2; exit 1; }` + "\n"
	}
	writeBoxStandIn(t, box, p.BinDir()+"/sleep", "#!/bin/sh\nh="+q(held)+"\n"+
		`if [ -e "$h/holding" ] && [ -s `+q(p.Done())+` ] && read -r _ script < `+q(p.JobScript())+` && [ "$PPID" = "$script" ]; then
  echo >> "$h/probes"; [ "$(wc -l < "$h/probes")" -lt 6 ] || : > "$h/waits"
fi
exec `+found("sleep")+` "$@"
`)
	writeBoxStandIn(t, box, p.BinDir()+"/"+program, "#!/bin/sh\nh="+q(held)+"\n"+
		`for to; do :; done
[ "$to" = `+q(to)+` ] || exec `+found(program)+` "$@"
if ( set -C; : > "$h/holding" ) 2> /dev/null; then
  until [ -e "$h/waits" ] || [ -e "$h/second" ]; do `+found("sleep")+` 0.01; done
  `+found(program)+` "$@"; code=$?; : > "$h/first"; exit "$code"
fi
was=; [ ! -e "$to" ] || was=1
: > "$h/second"; until [ -e "$h/first" ]; do `+found("sleep")+` 0.01; done
`+refused+`exec `+found(program)+` "$@"
`)
	return held
}

// A RUN THAT ENDS AS ITS WATCHER RECORDS ITS CONVERSATION'S ROOTS KEEPS THEM:
// the watcher's cp is over before the script records them itself, so neither
// finds the other's staging file. Without the record the conversation's next
// run would start a new one ([executorkeep.LossRootsWithheld]).
//
// Mutation: drop the watcher's trap, and its cp outlives it.
func TestAnAgyRunKeepsTheRootsItsWatcherWasRecordingAsItEnded(t *testing.T) {
	t.Parallel()
	const conversation = "0b5e0000-0000-4000-8000-0000000000b1"
	runner, box := standInBox(t, executor.NewAntigravityCLI(), nil)
	p := executor.PathsFor(box)
	given := filepath.Join(p.AgyGiven(), conversation)
	held := holdWatcherAt(t, box, "cp", given+".next")
	writeBoxStandIn(t, box, p.BinDir()+"/agy", "#!/bin/sh\n"+
		"case \"$1\" in --version) echo 1.5.30; exit 0;; esac\ncat > /dev/null\n"+
		`printf '{"event":"init","conversation_id":"`+conversation+`"}\n'`+"\n"+
		"until [ -e "+shellword.Quote(held)+"/holding ]; do sleep 0.01; done\n"+
		`printf '{"event":"result","result":{"conversation_id":"`+conversation+`","status":"SUCCESS","response":"done"}}\n'`+"\n")
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "begin", MCPServers: loadsBridge,
		RepoConfig: &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: repoconfig.AntigravityCLI}}})
	if res.SessionID != conversation {
		t.Fatalf("the run's conversation is %q (error %q), want %q", res.SessionID, res.Error, conversation)
	}
	if _, err := os.Stat(given); err != nil {
		t.Errorf("the run left no record of its conversation's roots (%v), its script saying:\n%s", err,
			boxFile(t, box, p.Err()))
	}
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
	held := holdWatcherAt(t, box, "mv", p.CodexRunStart())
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
