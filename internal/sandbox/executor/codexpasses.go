package executor

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// CODEX WRITES ITS MEMORY BESIDE A RUN'S TURNS and goes on after the last, so a
// run whose memory is kept holds its server until that is done
// ([sandbox.PassMemory]), its answer out before. The note helper tells when, by
// Codex's own record of the work (internal/notehelper's codex-memories); stopped
// earlier, what the run learned waits for a later one and what it had asked for
// may be uncounted.

// codexMemoryWait is the bounds of that wait, the zero for none: the whole of
// it, how long none of the work is claimed before it is over, and how long
// claimed work goes on beside a log that says nothing.
type codexMemoryWait struct{ bound, settle, quiet time.Duration }

// codexMemoryBound is the lease Codex itself gives each of its memory's jobs
// (JOB_LEASE_SECONDS), past which another Codex takes the job for a dead one's:
// none it still counts as alive is cut. codexMemorySettle is past what comes
// before a claim: a few reads of its databases, the claim in the second the turn
// starts (measured, 0.171.0 on an API key), and on a ChatGPT sign-in one request
// for the plan's limits, not measured, which the rest is for. codexMemoryQuiet is past the five minutes Codex
// waits on a silent reply (DEFAULT_STREAM_IDLE_TIMEOUT_MS) before it asks again;
// codexMemoryExit is room for the script to record how the wait ended before the
// engine's own bound.
const (
	codexMemoryBound  = time.Hour
	codexMemorySettle = 30 * time.Second
	codexMemoryQuiet  = 6 * time.Minute
	codexMemoryExit   = 30 * time.Second
)

// codexMemoryWaits is the wait of a run of this build.
func codexMemoryWaits() codexMemoryWait {
	if !codexKeepsMemory() {
		return codexMemoryWait{}
	}
	return codexMemoryWait{bound: codexMemoryBound, settle: codexMemorySettle, quiet: codexMemoryQuiet}
}

var _ finisher = Codex{}

// passBound implements [finisher].
func (Codex) passBound() time.Duration { return codexMemoryWaits().pass() }

// pass is the most the engine gives the pass a run waits w in, 0 for no wait.
func (w codexMemoryWait) pass() time.Duration {
	if w == (codexMemoryWait{}) {
		return 0
	}
	return w.bound + codexMemoryExit
}

// codexMemoryUncountedEvent is the line a run's script adds where Codex's memory
// was not known to be done as the server was stopped. A REQUEST CUT BEFORE ITS
// ANSWER BEGAN leaves nothing in the server's log (measured on 0.171.0), so the
// figure is marked for the run rather than read off a request.
const codexMemoryUncountedEvent = "crewlet.memory_uncounted"

// CodexMemories configures the note helper's wait.
func (p Paths) CodexMemories() string { return p.WorkDir() + "/codex-memories.json" }

// CodexMemoryTurns is where the script says when each turn began.
func (p Paths) CodexMemoryTurns() string { return p.WorkDir() + "/codex-memory-turns" }

// codexMemorySeen is where the wait says what it saw for the take ([codexSeen]).
func (p Paths) codexMemorySeen() string { return p.WorkDir() + "/codex-memory-seen.json" }

// codexMemoriesConfig writes [Paths.CodexMemories], nothing without a wait.
func codexMemoriesConfig(paths Paths, wait codexMemoryWait) string {
	if wait == (codexMemoryWait{}) {
		return ""
	}
	raw, _ := json.Marshal(map[string]any{"socket": paths.CodexSocket(), "log": paths.CodexServerLog(),
		"home": paths.CodexHome(), "dirs": codexMemoryDirs, "stores": codexMemoryStores,
		"turns": paths.CodexMemoryTurns(), "seen": paths.codexMemorySeen(), "bound_seconds": waitSeconds(wait.bound),
		"settle_seconds": waitSeconds(wait.settle),
		"quiet_seconds":  waitSeconds(wait.quiet)}) // strings and ints cannot fail to encode
	return fmt.Sprintf("rm -f %s %s; printf '%%s\\n' %s > %s\n", shellword.Quote(paths.CodexMemoryTurns()),
		shellword.Quote(paths.codexMemorySeen()), shellword.Quote(string(raw)), shellword.Quote(paths.CodexMemories()))
}

// codexMemoriesWait is the note helper's wait on that file, naming the run's
// thread, by which Codex records whose work is whose.
func codexMemoriesWait(paths Paths) string {
	return shellword.Quote(paths.CodexNoteHelper()) + " -adapter codex-memories -config " +
		shellword.Quote(paths.CodexMemories()) + ` -thread "$tid"`
}

// codexWorkEnded is the note helper's step that ends the commands the run left
// running, and says whether a sub-agent of it still works.
func codexWorkEnded(paths Paths) string {
	q := shellword.Quote
	return q(paths.CodexNoteHelper()) + " -adapter codex-end-work -socket " + q(paths.CodexSocket()) +
		" -thread-file " + q(paths.CodexThread())
}

// codexTurnDue says when the turn about to start began.
func codexTurnDue(paths Paths, wait codexMemoryWait) string {
	if wait == (codexMemoryWait{}) {
		return ""
	}
	return openCodeClock + " >> " + shellword.Quote(paths.CodexMemoryTurns()) + "; "
}

// codexTurnWritten is how many tenths of a second a held run waits for Codex to
// write its last turn's end: five seconds, for a line that follows at once.
const codexTurnWritten = 50

// codexPassesEnded writes [Paths.PassesEnded] whole, outcome a shell word.
func codexPassesEnded(paths Paths, outcome string) string {
	ended := shellword.Quote(paths.PassesEnded())
	return fmt.Sprintf(`printf '{"v":%d,"passes":[{"pass":"%s","outcome":"%%s"}]}\n' %s > %s.next && mv -f %s.next %s`,
		passesEndedVersion, sandbox.PassMemory, outcome, ended, ended, ended)
}

// codexPasses is the end of [codexRun] for a run whose answer stands and which
// nothing stops: what its turns left is read into the stream (`answered`), the
// marker says only the memory is left ([Paths.Finishing]), and the server is held
// until it is done. NOTHING ELSE OF THE RUN GOES ON MEANWHILE: its commands are
// ended first, then its note helper, and one with a sub-agent at work is not held,
// its server stopped as ever. WITHIN THE HARNESS'S STEP, since a poll takes a
// script past it for one that is ending ([harnessOver]). An end asked of the run
// meanwhile cuts the wait.
func codexPasses(paths Paths, wait codexMemoryWait) string {
	if wait == (codexMemoryWait{}) {
		return ""
	}
	q := shellword.Quote
	marker, said := q(paths.Finishing()), q(paths.CodexMemoryTurns()+".said")
	mark, _ := json.Marshal(finishingMarker{V: markerVersion, Code: new(0), Passes: []sandbox.HarnessPass{sandbox.PassMemory},
		BoundS: waitSeconds(wait.pass())}) // strings and ints cannot fail to encode
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`if [ "$c" = 0 ] && [ ! -s %s ] && [ ! -e %s ] && [ ! -e %s ]; then`, q(paths.CodexCapFired()),
		q(paths.CodexHelperLost()), q(paths.CodexHelperEnded()))
	line(`thread || :; %s < /dev/null > %s & cp=$!; wait "$cp"; cp=`, codexWorkEnded(paths), said)
	line(`if [ "$(cat %s 2> /dev/null)" = %s ]; then`, said, workSaidOver)
	// THE LAST TURN'S END IN ITS ROLLOUT, which a stopped server had written: this
	// one still runs, and writes it a moment after it said the turn is over.
	line(`found; pw=; while [ -n "$r" ] && [ "${#pw}" -lt %d ] && crpast "$before" "$r" 2> /dev/null | grep -E '^[{]"timestamp":"[^"]*","ordinal":[0-9][0-9]*,"type":"event_msg","payload":[{]"type":"(task_started|task_complete|turn_aborted)"' | tail -n 1 | grep -q '"type":"task_started"'; do pw=x$pw; sleep 0.1; done`,
		codexTurnWritten)
	line(`settled; answered; cp=`)
	// THE NOTE HELPER GOES HERE, nothing being left to hand the run: one that died
	// as it is held would be told as lost, and fail a run that answered. Its guard
	// first, as at the run's end ([codexScript]).
	line(`end "$gpid"; end "$hpid"`)
	line(`trap 'end "$cp"; %s; exit 143' TERM`, strings.ReplaceAll(codexPassesEnded(paths, string(sandbox.PassCut)), "'", `'\''`))
	line(`printf '%%s\n' %s > %s.next && mv -f %s.next %s`, q(string(mark)), marker, marker, marker)
	line(`%s < /dev/null > %s & cp=$!; wait "$cp"`, codexMemoriesWait(paths), said)
	line(`case $(cat %s 2> /dev/null) in %s) mo=%s;; %s) mo=%s;; *) mo=%s;; esac`, said,
		memoriesSaidDone, sandbox.PassDone, memoriesSaidCrashed, sandbox.PassCrashed, sandbox.PassCut)
	line(`%s`, codexPassesEnded(paths, `"$mo"`))
	line(`fi`)
	line(`fi`)
	return b.String()
}

// codexHelperForgotten is the part of a run's script that forgets its note helper
// and its guard where the hold ended them ([codexPasses]): the script ends what
// they name again as it closes, up to an hour later, when another process may have
// the number.
func codexHelperForgotten(paths Paths, wait codexMemoryWait) string {
	if wait == (codexMemoryWait{}) {
		return ""
	}
	return "[ ! -e " + shellword.Quote(paths.Finishing()) + " ] || gpid= hpid=; "
}

// What codex-memories says of the wait (internal/notehelper): over, or its
// server gone; any other word is a wait that ended before it could tell. And
// what codex-end-work says where nothing of the run's still runs.
const (
	memoriesSaidDone    = "done"
	memoriesSaidCrashed = "crashed"
	workSaidOver        = "over"
)

// codexMemoryCounted is the part of a run's script that marks its figure where
// its memory was not known to be done, as the server is about to be stopped:
// a run that held for it has said so, and any other is looked at once, but for
// one whose server is gone. mj says that it was judged ([codexMemoryCut]).
func codexMemoryCounted(paths Paths, wait codexMemoryWait) string {
	if wait == (codexMemoryWait{}) {
		return ""
	}
	return fmt.Sprintf(`%s || { ! gone "$apid" && [ "$(%s -once < /dev/null)" = %s ]; } || printf '{"type":"%s"}\n'; mj=1`+"\n",
		codexMemoryDone(paths), codexMemoriesWait(paths), memoriesSaidDone, codexMemoryUncountedEvent)
}

// codexMemoryDone is whether the run held for its memory until that was done.
func codexMemoryDone(paths Paths) string {
	return fmt.Sprintf(`grep -q '"outcome":"%s"' %s 2> /dev/null`, sandbox.PassDone, shellword.Quote(paths.PassesEnded()))
}

// codexMemoryCut is [codexMemoryCounted] for a script torn down, its server
// stopped already: a run with a turn begun is marked unless its memory was done,
// or it was judged before.
func codexMemoryCut(paths Paths, wait codexMemoryWait) string {
	if wait == (codexMemoryWait{}) {
		return ":"
	}
	return fmt.Sprintf(`[ -n "${mj-}" ] || [ ! -e %s ] || %s || printf '{"type":"%s"}\n'`,
		shellword.Quote(paths.CodexMemoryTurns()), codexMemoryDone(paths), codexMemoryUncountedEvent)
}
