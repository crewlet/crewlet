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
// the lock Codex holds over it (internal/notehelper's codex-memories); stopped
// earlier, what the run learned waits for a later one and what it had asked for
// may be uncounted.

// codexMemoryWait is the bounds of that wait, the zero for none: the whole of
// it, and how long a log that says nothing takes the work for over where the lock
// alone cannot tell.
type codexMemoryWait struct{ bound, quiet time.Duration }

// codexMemoryBound is the lease Codex itself gives each of its memory's jobs
// (JOB_LEASE_SECONDS), past which another Codex takes the job for a dead one's:
// none it still counts as alive is cut. codexMemoryQuiet is past the longest a
// model takes to begin or go on with one reply; codexMemoryExit is room for the
// script to record how the wait ended before the engine's own bound.
const (
	codexMemoryBound = time.Hour
	codexMemoryQuiet = 2 * time.Minute
	codexMemoryExit  = 30 * time.Second
)

// codexMemoryWaits is the wait of a run of this build.
func codexMemoryWaits() codexMemoryWait {
	if !codexKeepsMemory() {
		return codexMemoryWait{}
	}
	return codexMemoryWait{bound: codexMemoryBound, quiet: codexMemoryQuiet}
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

// CodexMemories configures the note helper's two memory steps.
func (p Paths) CodexMemories() string { return p.WorkDir() + "/codex-memories.json" }

// CodexMemoryTurns is where those steps keep how each turn found the lock.
func (p Paths) CodexMemoryTurns() string { return p.WorkDir() + "/codex-memory-turns" }

// codexMemoriesConfig writes [Paths.CodexMemories], nothing without a wait.
func codexMemoriesConfig(paths Paths, wait codexMemoryWait) string {
	if wait == (codexMemoryWait{}) {
		return ""
	}
	dirs := make([]string, len(codexMemoryDirs))
	for i, dir := range codexMemoryDirs {
		dirs[i] = paths.CodexHome() + "/" + dir
	}
	raw, _ := json.Marshal(map[string]any{"socket": paths.CodexSocket(), "log": paths.CodexServerLog(), "dirs": dirs,
		"turns": paths.CodexMemoryTurns(), "bound_seconds": waitSeconds(wait.bound),
		"quiet_seconds": waitSeconds(wait.quiet)}) // strings and ints cannot fail to encode
	return fmt.Sprintf("rm -f %s; printf '%%s\\n' %s > %s\n", shellword.Quote(paths.CodexMemoryTurns()),
		shellword.Quote(string(raw)), shellword.Quote(paths.CodexMemories()))
}

// codexMemories is the note helper's step adapter on that file.
func codexMemories(paths Paths, adapter string) string {
	return shellword.Quote(paths.CodexNoteHelper()) + " -adapter " + adapter + " -config " +
		shellword.Quote(paths.CodexMemories())
}

// codexMemoriesWait is the wait itself, naming the run's thread, whose own
// configuration says whether Codex keeps a memory in it at all.
func codexMemoriesWait(paths Paths) string {
	return codexMemories(paths, "codex-memories") + ` -thread "$tid"`
}

// codexTurnDue readies the wait for the turn about to start.
func codexTurnDue(paths Paths, wait codexMemoryWait) string {
	if wait == (codexMemoryWait{}) {
		return ""
	}
	return codexMemories(paths, "codex-memories-due") + " < /dev/null; "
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

// codexPasses is the end of [codexRun] for a run whose last turn completed and
// which nothing stops: what its turns left is read into the stream (`answered`),
// the marker says only the memory is left ([Paths.Finishing]), and the server
// is held until it is done. WITHIN THE HARNESS'S STEP, since a poll takes a
// script past it for one that is ending ([harnessOver]). An end asked of the
// run meanwhile cuts the wait, said as that.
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
	// THE LAST TURN'S END IN ITS ROLLOUT, which a stopped server had written: this
	// one still runs, and writes it a moment after it said the turn is over.
	line(`thread || :; found; pw=; while [ -n "$r" ] && [ "${#pw}" -lt %d ] && tail -n 20 "$r" 2> /dev/null | grep -E '^[{]"timestamp":"[^"]*","ordinal":[0-9][0-9]*,"type":"event_msg","payload":[{]"type":"(task_started|task_complete|turn_aborted)"' | tail -n 1 | grep -q '"type":"task_started"'; do pw=x$pw; sleep 0.1; done`,
		codexTurnWritten)
	line(`settled; answered; cp=`)
	line(`trap 'end "$cp"; %s; exit 143' TERM`, strings.ReplaceAll(codexPassesEnded(paths, string(sandbox.PassCut)), "'", `'\''`))
	line(`printf '%%s\n' %s > %s.next && mv -f %s.next %s`, q(string(mark)), marker, marker, marker)
	line(`%s < /dev/null > %s & cp=$!; wait "$cp"`, codexMemoriesWait(paths), said)
	line(`case $(cat %s 2> /dev/null) in %s) mo=%s;; %s) mo=%s;; *) mo=%s;; esac`, said,
		memoriesSaidDone, sandbox.PassDone, memoriesSaidCrashed, sandbox.PassCrashed, sandbox.PassCut)
	line(`%s`, codexPassesEnded(paths, `"$mo"`))
	line(`fi`)
	return b.String()
}

// What codex-memories says of the wait (internal/notehelper): over, or its
// server gone; any other word is a wait that ended before it could tell.
const (
	memoriesSaidDone    = "done"
	memoriesSaidCrashed = "crashed"
)

// codexMemoryCounted is the part of a run's script that marks its figure where
// its memory was not known to be done, as the server is about to be stopped:
// a run that held for it has said so, and any other is looked at once.
func codexMemoryCounted(paths Paths, wait codexMemoryWait) string {
	if wait == (codexMemoryWait{}) {
		return ""
	}
	return fmt.Sprintf(`grep -q '"outcome":"%s"' %s 2> /dev/null || [ "$(%s -once < /dev/null)" = %s ] || printf '{"type":"%s"}\n'`+"\n",
		sandbox.PassDone, shellword.Quote(paths.PassesEnded()), codexMemoriesWait(paths),
		memoriesSaidDone, codexMemoryUncountedEvent)
}
