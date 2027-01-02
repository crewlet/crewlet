package executor_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// harnessThatRan is a harness's program, which says in ran that it started and ends on SIGTERM.
func harnessThatRan(t *testing.T, ran string) string {
	t.Helper()
	at := filepath.Join(t.TempDir(), "harness")
	writeStandIn(t, at, "#!/bin/sh\n: > "+shellword.Quote(ran)+"\nexec sleep 30\n")
	return shellword.Quote(at)
}

// notHeld fails the case where file is there, and says why it may not be.
func notHeld(t *testing.T, file, why string) {
	t.Helper()
	if _, err := os.Stat(file); err == nil {
		t.Error(why)
	}
}

// A HARNESS IS SENT ITS ONE SIGTERM ONCE IT IS THE HARNESS, and not while the script's child
// has yet to become it, where the signal can be lost: the child here notes one that comes
// early, and goes on only once the script waits.
//
// Mutation: send it at once, or compare with nothing → red under every shell.
func TestAnEndWaitsUntilTheChildIsTheHarness(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p, dir := boxPaths(t), t.TempDir()
		q := func(name string) string { return shellword.Quote(filepath.Join(dir, name)) }
		ran := filepath.Join(dir, "ran")
		open, launch := executor.EndsAsItStarts(p, harnessThatRan(t, ran), "", sandbox.JobStopGrace)
		launch = cutInto(t, launch,
			cut{"|| exit 143; exec ", "|| exit 143; trap ': > " + q("early") + "' TERM; : > " + q("looked") +
				"; until [ -e " + q("go") + " ]; do command sleep 0.02; done; trap - TERM; exec "},
			cut{"exec 3<&-\n", "exec 3<&-\nuntil [ -e " + q("looked") + " ]; do command sleep 0.02; done; kill -USR1 $$\n"})
		said := shellRun(t, sh, open+"sleep() { : > "+q("go")+"; command sleep \"$@\"; }\n"+launch+"echo \"$endedas\"\n")
		if said != "asked\n" {
			t.Errorf("the harness's end is recorded as %q, want asked", said)
		}
		notHeld(t, filepath.Join(dir, "early"), "the SIGTERM came before the child was the harness")
	})
}

// A CHILD THAT NEVER BECOMES ITS COMMAND IS TOLD AND KILLED ALL THE SAME, the kill no later
// than the grace it would have had without the wait.
//
// Mutations, each red: wait without a bound; count the grace anew after the wait; skip the
// SIGTERM where the wait ran out.
func TestAnEndsWaitIsWithinItsGrace(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p, dir := boxPaths(t), t.TempDir()
		q := func(name string) string { return shellword.Quote(filepath.Join(dir, name)) }
		open, launch := executor.EndsAsItStarts(p, "sleep 30", "", sandbox.JobStopGrace)
		launch = cutInto(t, launch,
			cut{"|| exit 143; exec ", "|| exit 143; trap ': > " + q("told") + "' TERM; : > " + q("looked") +
				"; while :; do command sleep 0.02; done; exec "},
			cut{"exec 3<&-\n", "exec 3<&-\nuntil [ -e " + q("looked") + " ]; do command sleep 0.02; done; kill -USR1 $$\n"})
		said := shellRun(t, sh, open+"naps=0; sleep() { naps=$((naps+1)); command sleep 0.02; }\n"+launch+
			"echo \"$endedas after $naps\"\n")
		if want := "killed after " + strconv.Itoa(int(sandbox.JobStopGrace.Milliseconds()/100)) + "\n"; said != want {
			t.Errorf("a child that stays the shell's copy: %q, want %q", said, want)
		}
		if _, err := os.Stat(filepath.Join(dir, "told")); err != nil {
			t.Errorf("it was killed without a SIGTERM: %v", err)
		}
	})
}

// A HARNESS IS ENDED ONCE, AND RECORDED AS IT ENDED, wherever in its launch the request comes:
// before the script has its pid, once it has, after the launch's own look, and a second one
// just as that look ends it. The step that some scripts end with first, a harness's interrupt
// or a gateway's stop, is taken once too.
//
// Mutations, each red: end it again where it was ended; look whether it was ended in place of
// whether that was asked.
func TestAHarnessIsEndedOnceWhereverInItsLaunch(t *testing.T) {
	t.Parallel()
	const look = "[ -z \"$endasked\" ] || "
	for when, at := range map[string]string{"before its pid is kept": "harness=$!", "before the look": look, "after the look": "wait \"$harness\"; code=$?",
		"again as the look ends it": "harness=$!"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				p, dir := boxPaths(t), t.TempDir()
				up := shellword.Quote(filepath.Join(dir, "up"))
				// It ends by itself after a while, so that one nobody ends fails the case.
				deaf := "sh -c " + shellword.Quote("trap '' TERM; : > "+up+"; i=0; while [ $i -lt 400 ]; do sleep 0.02; i=$((i+1)); done")
				open, launch := executor.EndsAsItStarts(p, deaf, "steps=$((steps+1))", sandbox.JobStopGrace)
				launch = cutInto(t, launch, cut{at, "until [ -e " + up + " ]; do command sleep 0.02; done; kill -USR1 $$\n" + at})
				if when == "again as the look ends it" {
					launch = cutInto(t, launch, cut{look + "endharness", look + "{ kill -USR1 $$; endharness; }"})
				}
				said := shellRun(t, sh, open+"steps=0; sleep() { command sleep 0.02; }\n"+launch+
					"echo \"${endedas:-by itself} after $steps\"\n")
				if want := "killed after 1\n"; said != want {
					t.Errorf("a harness deaf to SIGTERM ended %q, want %q", said, want)
				}
			})
		})
	}
}

// A FILE LEFT BY AN EARLIER JOB'S END STOPS NO RUN: the script removes it before it can be
// asked to end itself.
//
// Mutation: leave it there → red.
func TestAnEarlierJobsEndStopsNoRun(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p := boxPaths(t)
		if err := os.WriteFile(p.EndAsked(), []byte("asked\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		open, launch := executor.EndsAsItStarts(p, "sh -c 'echo ran; exit 7'", "", sandbox.JobStopGrace)
		if said := shellRun(t, sh, open+launch+"echo \"$code ${endedas:-by itself}\"\n"); said != "ran\n7 by itself\n" {
			t.Errorf("the run after it came to %q, want its own harness's end", said)
		}
	})
}

// A CHILD THAT LOST THE SIGNAL STARTS NOTHING, a harness, a step before it or a harness that
// is a function of its script: it finds the job was asked to end. The loss is made, by a
// child that ignores SIGTERM until it looks, where nothing can tell the script to wait: a box
// with no cmp, as one with no /proc. And a step whose child is gone and reaped before the
// script first looks at it ends the run as asked all the same.
//
// Mutation: drop the look from any one of them, leave the file after the signal, or ask for
// the request only while a step's child is there → red.
func TestAChildThatLostTheSignalStartsNothing(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"harness", "step", "step gone first", "codexrun", "hermesrun"} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				p, dir := boxPaths(t), t.TempDir()
				q := func(name string) string { return shellword.Quote(filepath.Join(dir, name)) }
				ran := filepath.Join(dir, "ran")
				open, piece := executor.EndsAsItStarts(p, harnessThatRan(t, ran), "", sandbox.JobStopGrace)
				// Not `command sleep`: macOS's bash puts that in the place of a background
				// function's shell, and what stands after it never runs.
				deaf := "trap '' TERM; : > " + q("up") + "; until [ -e " + q("go") + " ]; do env sleep 0.02; done; "
				asked := "until [ -e " + q("up") + " ]; do command sleep 0.02; done; kill -USR1 $$\n"
				want := "asked 143\n"
				switch what {
				case "harness":
					piece = cutInto(t, piece, cut{"( [ ! -e ", "( " + deaf + "[ ! -e "}, cut{"exec 3<&-\n", "exec 3<&-\n" + asked})
				case "step":
					piece = cutInto(t, executor.StepBefore(p, harnessThatRan(t, ran)),
						cut{"( [ ! -e ", "( " + deaf + "[ ! -e "}, cut{"execs=$!\n", "execs=$!\n" + asked})
					want = ""
				case "step gone first":
					piece = cutInto(t, executor.StepBefore(p, harnessThatRan(t, ran)),
						cut{"( [ ! -e ", "kill -USR1 $$\n( [ ! -e "}, cut{"execs=$!\n", "execs=$!\nwait \"$cpid\"\n"})
					want = ""
				default:
					piece = executor.HeldRuns(p, ": > "+q("ran"))[what]
					_, launch, _ := strings.Cut(piece, "if [ -n \"$endasked\" ]")
					piece = strings.Replace(piece, launch, cutInto(t, launch, cut{"exec 3<&-\n", "exec 3<&-\n" + asked}), 1)
					piece = cutInto(t, piece, cut{"[ ! -e " + shellword.Quote(p.EndAsked()) + " ]",
						deaf + "[ ! -e " + shellword.Quote(p.EndAsked()) + " ]"})
				}
				job := startPieces(t, sh, open+"cmp() { return 1; }\nsleep() { : > "+q("go")+"; command sleep \"$@\"; }\n"+
					piece+"echo \"$endedas $code\"\n").wait()
				if job.stdout != want {
					t.Errorf("it ended %q, want %q\n%s", job.stdout, want, job.stderr)
				}
				if got := strings.TrimSpace(readIn(t, p.Home, ".crewlet/job-ended")); got != map[bool]string{true: "before", false: "asked"}[strings.HasPrefix(what, "step")] {
					t.Errorf("the job's end is recorded as %q", got)
				}
				notHeld(t, ran, "it ran all the same")
			})
		})
	}
}
