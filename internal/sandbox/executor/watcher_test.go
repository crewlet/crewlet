package executor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// holdWatcherAt puts [executor.HeldMove]'s stand-ins in box, the second mv to to
// meeting the first in its midst, and answers the directory they say so in.
func holdWatcherAt(t *testing.T, box sandbox.Sandbox, to string) string {
	t.Helper()
	p, held := executor.PathsFor(box), t.TempDir()
	for name, script := range executor.HeldMove(t, p, held, to, false) {
		writeBoxStandIn(t, box, p.BinDir()+"/"+name, script)
	}
	return held
}

// A WATCHER LEAVES ITS POLL AT ONCE, under every sh a box may have: it is gone
// while the sleep it polls by still runs, so stopping one holds no run's end
// up. That sleep is a program of its own, as a box's is: within a function the
// shell would take the signal anyway.
//
// Mutation: poll by a plain sleep, and end has to kill the watcher.
func TestAWatcherLeavesItsPollAtOnce(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		run := startPieces(t, sh, `sleep() { if [ "$1" = 0.1 ]; then command sleep 0.1; else sh -c ': > polls; until [ -e over ]; do sleep 0.1; done'; fi; }
`+executor.Watcher("wpid", 10*time.Second)+`until [ -e polls ]; do sleep 0.1; done
end "$wpid" again || echo killed
: > over
`).wait()
		if run.code != 0 || run.stdout != "" {
			t.Errorf("exit %d, %q: want the watcher gone on SIGTERM; it said:\n%s", run.code, run.stdout, run.stderr)
		}
	})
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
// Mutations, each red: write the roots once agy has named its conversation, or
// start all the same, and agy runs; set the EXIT trap only after them, and the
// run directory, which holds the run's server settings, stays.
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
	left, err := box.Exec(t.Context(), `ls -d "${TMPDIR:-/tmp}"/crewlet-agy-run 2> /dev/null; :`, sandbox.ExecOptions{})
	if err != nil || left.Stdout != "" {
		t.Errorf("the refused start left its run directory: %q (%v)", left.Stdout, err)
	}
}

// AN AGY RUN THAT NAMES NO CONVERSATION LEAVES NO ROOTS BEHIND: its file is one
// nothing will ever read.
//
// Mutation: remove the run directory alone as the run ends, and the file stays.
func TestAnAgyRunThatNamesNoConversationLeavesNoRoots(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewAntigravityCLI(), map[string]string{
		"agy": "#!/bin/sh\ncase \"$1\" in --version) echo 1.5.30; exit 0;; esac\ncat > /dev/null\nexit 1\n"})
	runToEnd(t, runner, box, agyRootless())
	entries, err := os.ReadDir(executor.PathsFor(box).AgyGiven())
	if err != nil || len(entries) != 0 {
		t.Errorf("the records left are %v (%v), want none", entries, err)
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
