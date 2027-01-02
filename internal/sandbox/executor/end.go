package executor

import (
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/browser/boxhelper"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A RUN ENDS ON REQUEST (package doc, "A run ends on request"), because a
// session packed from a job still working holds a half-recorded step, in files
// its harness may still append to.
//
// SIGUSR1, NOT SIGTERM. SIGTERM is a teardown's: it reaches every process of
// the job at once, and an OpenCode script answers it by exporting its login
// beside a server going away ([OpenCode.Script]). An end needs that server
// alive, so its signal goes only to the script (internal/sandbox's endjob.go),
// and exec resets the trap, so the harness never inherits it. A script of an
// older build records no pid and is never asked: the read kills its job.

// jobScriptProtocol is the version of the end protocol a run's script records
// beside its pid ([Paths.JobScript]): a reader that does not know the version
// asks nothing of the script.
const jobScriptProtocol = 1

// goneFunction defines the script's `gone PID`: true where PID runs no more,
// though its parent has not reaped it yet, which `kill -0` takes for running.
// It reads the process's stat as internal/procgroup does: over (X), or a
// zombie with no thread left, is gone; a zombie whose main thread alone has
// exited is not. Where it reads none, `kill -0` is asked again: the process went
// in between, or it is live and cannot be read there, which is never gone. With
// no /proc, a darwin host's direct box, ps's state: a zombie is gone. No box
// without /proc runs busybox, whose ps reads /proc itself and would say nothing,
// which leaves `kill -0`'s answer.
const goneFunction = `gone() { ! kill -0 "$1" 2> /dev/null || if [ -r /proc/self/stat ]; then { read -r _gone_st < /proc/"$1"/stat; } 2> /dev/null || { ! kill -0 "$1" 2> /dev/null; return; }; set -- ${_gone_st##*) }; case "$1" in [Xx]) true;; Z) case "${18}" in 0|1) true;; *) false;; esac;; *) false;; esac; else case "$(ps -o stat= -p "$1" 2> /dev/null)" in Z*) true;; *) false;; esac; fi; }
`

// endFunction defines the script's `end PID [again]`: SIGTERM, up to stop for
// PID to go, then SIGKILL; 1 where it had to kill, 0 where PID went or was none.
// Every stop goes through it ([launchHarness], [openCodeStops]).
//
// An empty PID is tested, not left to `kill`: busybox ash, Alpine's sh, answers
// `kill ""` and `kill -0 ""` with success, so an end with no process would wait
// out the whole bound.
//
// `again` re-sends SIGTERM each probe while `kill -0` still finds PID, since the
// first can be lost on a process forked while its parent trapped SIGTERM
// ([openCodeStops]' exporter); a pid reaped and reused within one 0.1 s probe
// is the one residual. The first waits for a child that execs ([becomesCommand]).
func endFunction(stop time.Duration) string {
	return fmt.Sprintf(`end() { [ -n "$1" ] || return 0; i=0; while [ "$1" = "${execs:-}" ] && [ "$i" -lt %d ] && cmp -s "/proc/$$/cmdline" "/proc/$1/cmdline" 2> /dev/null; do sleep 0.1; i=$((i+1)); done; kill "$1" 2> /dev/null || return 0; while kill -0 "$1" 2> /dev/null && [ "$i" -lt %d ]; do sleep 0.1; i=$((i+1)); [ -z "$2" ] || { kill -0 "$1" 2> /dev/null && kill "$1" 2> /dev/null; }; done; if kill -0 "$1" 2> /dev/null; then kill -9 "$1" 2> /dev/null; return 1; fi; return 0; }
`, int(min(becomesCommand, stop/2)/(100*time.Millisecond)), int(stop/(100*time.Millisecond)))
}

// becomesCommand is the longest an `end` holds its one SIGTERM for the script's execs
// to become its command ([asCommand]): an exec takes milliseconds, and a second leaves
// the harness most of its grace, which the wait is part of, and it goes out all the same
// then. ONE SENT SOONER CAN BE LOST, and a second could interrupt a harness's own
// shutdown. Until its exec the child's command line is the script's.
//
// WITHOUT /proc, OR WITHOUT cmp, nothing tells, and [asCommand]'s look alone stands:
// enough under dash, bash and busybox. mksh can lose the signal between the look and
// the exec, and the harness is then killed once its grace is over.
const becomesCommand = time.Second

// asCommand is command, a simple one with its redirections and no assignment before
// it, as the script's background child runs it with the exports given: NOT AT ALL ONCE
// THE JOB WAS ASKED TO END ([Paths.EndAsked]), since a SIGTERM that meets the child
// after its fork can be lost, and the command would then run on. The handler leaves the
// file before it signals, so a child that lost the signal finds it. Its pid is the
// command's, and the script's execs ([endFunction]).
func asCommand(command string, paths Paths, exports ...string) string {
	var b strings.Builder
	for _, assigned := range exports {
		b.WriteString("export " + assigned + "; ")
	}
	return "( " + b.String() + unlessAsked(paths) + "; exec " + command + " )"
}

// unlessAsked ends the shell that runs it where the job was asked to end, as SIGTERM
// would: what a function the script runs in the background does once its own trap is
// set ([launchFunction]).
func unlessAsked(paths Paths) string {
	return "[ ! -e " + shellword.Quote(paths.EndAsked()) + " ] || exit 143"
}

// watcher is the two parts of a run's script around its harness that run loop
// beside it, writing what the harness reports as it runs: start, which leaves
// the loop's pid in the variable pid, and stop, before the script writes the
// same itself. A loop polls by [watcherPoll], and ENDS ONLY WHEN TOLD OR WITH
// ITS SCRIPT ([watcherIdle]): the shell reaps one that ended by itself, and stop
// would then signal whatever has its pid since.
//
// SIGTERM ENDS IT BETWEEN TWO COMMANDS, so none it was waiting for outlives it:
// a shell killed outright leaves its cp or mv to meet the script's own on the
// same staging file, which then fails, or to put an older one back over it.
// TOLD AGAIN until it goes, since one forked while the script traps SIGTERM can
// lose the first ([endFunction]).
func watcher(pid, loop string) (start, stop string) {
	return "( trap exit TERM; " + loop + " ) & " + pid + "=$!\n", `end "$` + pid + `" again; ` + pid + "=\n"
}

// watcherPoll waits [spawnedRecordsPoll] out in a [watcher]'s loop. A `wait`,
// which SIGTERM ends at once, the sleep left to run out: a sleep waited for as
// a command would hold every run's end up to a second.
const watcherPoll = "sleep " + spawnedRecordsPoll + " & wait $!"

// watcherIdle is what a [watcher]'s loop does once it has written all it is for.
const watcherIdle = "while ! gone $$; do " + watcherPoll + "; done"

// endPrologue opens every run's script: the protocol's variables — endasked (a
// request came), endhalted (the harness's end is under way), harness (its pid
// while it runs), endedas (for [Paths.JobEnded]), execs (the newest child that
// execs) — and its browser relay's ([relayPrologue]), then [endFunction], the
// handler endask (records the request, in [Paths.EndAsked] too, and ends the harness
// while it runs), that file's removal, since an earlier job's would stop this one, the
// trap, and only then the pid published as `1 <pid>` ([Paths.JobScript]), moved into
// place whole: a request sent through it always meets the handler, never SIGUSR1's
// default, which kills. Then [startRefused], [heldRefresh], [heldStands] and `gone`.
//
// Every name is the protocol's own, apart from the one-letter variables the
// scripts already keep (s, k, w, h, d, a, b, c, i, z, v).
func endPrologue(paths Paths, stop time.Duration) string {
	next := shellword.Quote(paths.JobScript() + ".next")
	return "endasked= endhalted= harness= endedas= execs=\n" + relayPrologue() + endFunction(stop) +
		`endask() { endasked=1; printf 'asked\n' 2> /dev/null > ` + shellword.Quote(paths.EndAsked()) + `; [ -z "$harness" ] || endharness; }
rm -f ` + shellword.Quote(paths.EndAsked()) + `
trap endask USR1
` + fmt.Sprintf(`printf '%d %%s\n' "$$" > %s && mv -f %s %s
`, jobScriptProtocol, next, next, shellword.Quote(paths.JobScript())) + startRefused(paths) +
		heldRefresh(paths) + heldStands(paths) + goneFunction
}

// putOnSignal is the shell by which a teardown's signal runs put, a function the
// script's EXIT trap runs, until the script traps signals to end its harness
// first. BY NAME, never through that trap: dash and busybox, killed by a signal,
// run no EXIT trap, and mksh, exiting on one, runs it and exits 0.
func putOnSignal(put string) string {
	return fmt.Sprintf("trap 'trap - EXIT; %[1]s; exit 143' TERM; trap 'trap - EXIT; %[1]s; exit 130' INT; "+
		"trap 'trap - EXIT; %[1]s; exit 129' HUP\n", put)
}

// startRefused is the shell ending a script whose start failed and put the
// home back meanwhile ([Paths.JobRefused]), read only once the script is
// published. With no exit trap: that put-back is the start's, and two of one
// hold at once could write the home's own from a copy the other just removed.
func startRefused(paths Paths) string {
	return "[ ! -e " + shellword.Quote(paths.JobRefused()) + ` ] || { echo "crewlet: this run's start failed before its ` +
		`script began, and the box home's own files were put back, so it was not started: launch it again" >&2; ` +
		"trap - EXIT; exit 1; }\n"
}

// endHarness is the `endharness` a script's handler runs to end its harness
// while it runs: SIGUSR1 ignored from here on, so a second request interrupts
// neither the wait nor the pack; ONCE, whoever calls it, the handler or the
// launch's own look ([launched]), since a second end would take the first step
// again and record as asked a harness it had killed; the end recorded as
// asked; before anything else, the job's browser relay, while it is still the
// relay, sent SIGTERM, so it goes within its own bound while the harness ends,
// never after it ([relayStep]); then, where a script has one (OpenCode's
// interrupt through its own server, Hermes's gateway stop), the step that
// settles what the harness is doing; then the harness ended within the grace,
// and recorded as killed where it had to be.
func endHarness(first string) string {
	if first != "" {
		first += "; "
	}
	return `endharness() { trap '' USR1; [ -z "$endhalted" ] || return 0; endhalted=1 endedas=asked; relaying && kill "$relay" 2> /dev/null; ` +
		first + `end "$harness" || endedas=killed; }
`
}

// harnessOver is what [Paths.Done] holds from the harness's end to the
// wrapper's, whose exit code then replaces it: the script has a bound from
// there ([sandbox.JobClosing]).
const harnessOver = "harness-over"

// sayHarnessOver is the shell that says the script's harness is over.
func sayHarnessOver(paths Paths) string {
	return "echo " + harnessOver + " > " + shellword.Quote(paths.Done())
}

// isDone reports whether marker, what [Paths.Done] holds, is the wrapper's.
func isDone(marker []byte) bool {
	said := strings.TrimSpace(string(marker))
	return said != "" && said != harnessOver
}

// askSession is the line that records that the harness is asked for its session
// ([Paths.SessionAsked]). One that cannot be written stops nothing: the run then
// counts for nothing against its session.
func askSession(paths Paths) string {
	return "printf 'asked\\n' 2> /dev/null > " + shellword.Quote(paths.SessionAsked()) + " || :\n"
}

// endBefore is the part of a script with steps of its own before its harness starts
// that ends it there for an end request, by its function `endbefore`, one that came by
// now included: recorded as `before` ([launchHarness]).
func endBefore(paths Paths) string {
	return "endbefore() { endedas=before; " + strings.TrimSuffix(recordEnded(paths), "\n") + "; exit 143; }\n" +
		`[ -z "$endasked" ] || endbefore` + "\n"
}

// awaited is the shell that runs command, a simple one with its redirections, in the
// background (cpid, [asCommand]) and waits for it, an end request meanwhile ending it;
// then, where the job was asked to end, ended, the script's word on that, if any.
//
// ASKED ONCE THE WAIT IS OVER: a child that found the job asked to end is gone at once, and
// a shell reaps it unasked, so that the wait may never see it. Its 143 would then read as a
// step that failed.
func awaited(command, ended string, paths Paths) string {
	script := asCommand(command, paths) + " &\ncpid=$! execs=$!\n" +
		`while kill -0 "$cpid" 2> /dev/null; do [ -z "$endasked" ] || { end "$cpid"; break; }; sleep 0.1; done` + "\n"
	if ended != "" {
		script += `[ -z "$endasked" ] || ` + ended + "\n"
	}
	return script
}

// launchHarness runs harness (its command line) under the end protocol, leaving
// its exit status in code. A request before the launch starts nothing: code
// 143, as SIGTERM leaves, recorded as `before`. Otherwise the harness runs in
// the BACKGROUND, since a shell defers a trap until its foreground command
// returns, and is ended at once if a request came while it started. Its stdin,
// the script's own, is handed over as fd 3: an asynchronous command's is
// /dev/null unless redirected. A trapped signal makes `wait` return at once,
// above 128, so after an end it waits again for the real status (dash repeats
// it; bash answers 127 and the first stands, so bash reports 138 for a real 127
// interrupted in the same instant). The end is recorded ([recordEnded]) once
// the harness is over, before the pack, so it stands even if the pack is killed.
func launchHarness(harness string, paths Paths) string { return launchWatched(harness, "", paths) }

// launchFunction is [launchWatched] of a function of the script's, which stays a shell
// and runs the harness under a SIGTERM trap of its own: it asks [unlessAsked] once that
// stands, and an end waits for no exec of it.
func launchFunction(function, watch string, paths Paths) string {
	return launched(function, "", watch, paths)
}

// launchWatched is [launchHarness] with watch, a command of the script's own,
// run once the harness has started and before it is waited for: a check of
// what the harness reported as it started, which may end it ([claudeGuard]). exports
// are the assignments of the harness's alone ([asCommand]).
// It runs in the script itself, so an end request still meets the handler.
// The job's browser relay starts just before the harness and is ended once
// the harness is over ([relayStep]); a request before the launch starts none.
func launchWatched(harness, watch string, paths Paths, exports ...string) string {
	return launched(asCommand(harness, paths, exports...), " execs=$!", watch, paths)
}

// launched is the launch of harness, as the script's child runs it, with noted beside the
// line that keeps its pid.
func launched(harness, noted, watch string, paths Paths) string {
	start, stop := relayStep(paths)
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`if [ -n "$endasked" ]; then code=143 endedas=before`)
	line(`else`)
	line(`rm -f %s`, shellword.Quote(paths.Done()))
	b.WriteString(start + askSession(paths))
	line(`exec 3<&0`)
	line(`%s <&3 3<&- &`, harness)
	line(`harness=$!%s`, noted)
	line(`exec 3<&-`)
	line(`[ -z "$endasked" ] || endharness`)
	if watch != "" {
		line(`%s`, watch)
	}
	line(`wait "$harness"; code=$?`)
	line(`if [ -n "$endhalted" ]; then wait "$harness" 2> /dev/null; again=$?; [ "$again" = 127 ] || code=$again; fi`)
	line(`harness=`)
	line(`%s`, sayHarnessOver(paths))
	b.WriteString(stop)
	line(`fi`)
	b.WriteString(recordEnded(paths))
	return b.String()
}

// relayStep is the job's browser relay beside its harness, start and stop
// (internal/browser/screen's package doc). start runs it in the background on
// the wiring the run's start wrote ([Paths.BrowserRelay]); a continuing run's
// on the one for the session its gate chose by k, which every gate sets, the
// other removed first, and none where that one is missing. The subshell execs
// node, so $relay is the relay's own pid, kept with its start time, and it
// holds neither the brief's stdin nor fd 3. stop ends it at the script's grace
// once the harness is over, while it is still the relay ([relayPrologue]): its
// own bound is under the grace, and an end request has TERMed it already
// ([endHarness]). A relay whose script went any other way leaves by itself.
func relayStep(paths Paths) (start, stop string) {
	q := shellword.Quote
	run := func(wiring string) string {
		return "( " + boxhelper.RelayScript(paths.Home, wiring) + " ) < /dev/null >> " + q(paths.BrowserRelayLog()) +
			" 2>&1 & relay=$!; relayat=$(relayborn)"
	}
	one, continued, fresh := paths.BrowserRelay(), paths.BrowserRelayContinued(), paths.BrowserRelayFresh()
	start = fmt.Sprintf(`if [ -s %[1]s ]; then rm -f %[2]s %[3]s; %[4]s
elif [ "$k" = yes ]; then rm -f %[3]s; [ ! -s %[2]s ] || { %[5]s; }
else rm -f %[2]s; [ ! -s %[3]s ] || { %[6]s; }
fi
`, q(one), q(continued), q(fresh), run(one), run(continued), run(fresh))
	return start, "relaying && end \"$relay\"; relay= relayat=\n"
}

// relayPrologue opens a script that starts its job's browser relay
// ([relayStep]): relay, the relay's pid while it runs, and relayat, the
// start time the kernel gave that pid, in clock ticks; relayborn, the start
// time it reports for $relay now; and relaying, whether $relay is still the
// relay, clearing both where it is not. A relay that left on its own is
// reaped at the script's next wait, and its pid is then any new process's to
// take, long after the relay's tick, so the script signals it only while
// relaying says so, as hermes.go's endgw signals its gateway. /proc answers
// it: a relay runs only beside a box's browser, in a container box, whose
// kernel is Linux.
func relayPrologue() string {
	return `relay= relayat=
relayborn() { { read -r relaystat < /proc/"$relay"/stat; } 2> /dev/null || return 1; set -- ${relaystat##*) }; printf '%s\n' "${20}"; }
relaying() { [ -n "$relay" ] && [ -n "$relayat" ] && [ "$(relayborn)" = "$relayat" ] || { relay= relayat=; return 1; }; }
`
}

// recordEnded is the line that records how the job was ended
// ([Paths.JobEnded]), where it was: written beside and moved into place whole.
func recordEnded(paths Paths) string {
	next := shellword.Quote(paths.JobEnded() + ".next")
	return fmt.Sprintf(`[ -z "$endedas" ] || { printf '%%s\n' "$endedas" > %s && mv -f %s %s; }
`, next, next, shellword.Quote(paths.JobEnded()))
}
