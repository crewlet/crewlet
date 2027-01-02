package executor

import (
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// OPENCODE'S OWN MEMORY is a folder of files its agent keeps notes, documents and scripts in, behind 2.7.0's flag
// `home_memory`, which OpenCode ships off and nothing but a settings file turns on. ONCE A DAY ITS SERVER HAS AN
// AGENT TIDY IT UP ([sandbox.PassMemory]): read what the box's sessions said since, in a session of its own
// beside whatever works there, and write the folder anew. It starts as the server does, no run's client waits for
// it, and it is noted as done for the day before its agent has answered once: stopped with the run it started
// beside, it is lost until the next day's, which reads only what was said after (measured, 2.7.0).
//
// So a run whose answer stands holds its server for it, as Codex's does for Codex's memory ([codexPasses]), its
// answer out before. Its plugin crewlet.sessions tells which session it is, keeps the run's own tools and
// instructions from it, and says how it goes ([Paths.OpenCodePass]). 2.3.2 has none.

// openCodeFiles is where the set keeps that folder, and where a box whose data directory is its home's has it.
const openCodeFiles = ".local/share/opencode/files"

// openCodePassBound is the most a run holds for it. OpenCode gives it no end of its own, and a box nobody waits on
// needs some: the other harnesses' hour ([qwenPassBound], [codexMemoryBound]). openCodePassExit is room past it for
// the script to say what it spent before the engine's own bound.
const (
	openCodePassBound = time.Hour
	openCodePassExit  = 30 * time.Second
)

var _ finisher = OpenCode{}

// passBound implements [finisher].
func (OpenCode) passBound() time.Duration { return openCodePassBound + openCodePassExit }

// openCodeWorking is the plugin's word for one at work; each other is how it ended, a [sandbox.PassOutcome].
const openCodeWorking = "working"

// openCodePassed defines the script's `passed`: how a pass of this run's server ended, in `po` and for the engine
// ([memoryPassEnded]), one still at work being cut with that server or gone with it. Blank where there was none.
func openCodePassed(paths Paths) string {
	return fmt.Sprintf(`passed() { po=$(cat %s 2> /dev/null); [ "$po" != %s ] || { po=%s; ! gone "$spid" || po=%s; }; [ -z "$po" ] || { %s; }; }`+"\n",
		shellword.Quote(paths.OpenCodePass()), openCodeWorking, sandbox.PassCut, sandbox.PassCrashed, memoryPassEnded(paths, `"$po"`))
}

// openCodePass is the script's wait for it, where the run's answer stands and what it said,
// spent and carried is in the stream: the job is FINISHING ([memoryPassBegan]) until the plugin
// says the pass is over, its server ends, times.pass is out or an end is asked; then CLOSING
// again. The run's own sessions are read once more, for what any did meanwhile. What the pass
// spent is said as the server goes ([openCodeStops]), one cut with it included.
//
// THE SHELLS THE RUN LEFT END FIRST, as they would with its server, and QUIETLY: OpenCode tells
// an agent of one that ended, and the run's would go on from it.
func openCodePass(paths Paths, times openCodeTimes) string {
	q := shellword.Quote
	word, jobs := q(paths.OpenCodePass()), q(paths.OpenCodeOver()+".jobs")
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`if [ "$code" = 0 ] && [ -z "$endasked" ] && [ "$(cat %s 2> /dev/null)" = %s ]; then`, word, openCodeWorking)
	line(`  %s && rm -f %s`, memoryPassBegan(paths, times.pass+openCodePassExit), q(paths.Done()))
	line(`  [ -z "$over" ] || for id in $(grep -o '"id":"sh_[0-9A-Za-z]*"' %s 2> /dev/null | sed 's/.*:"//; s/"$//'); do`, jobs)
	line(`    bounded endshell %d e opencode api --server "$url" experimental.job.cancel --param id="$id" --param quiet=true > /dev/null 2>&1 || break`,
		secs(times.call))
	line(`  done`)
	line(`  wfrom=$(%s)`, times.clock)
	line(`  while [ "$(cat %s 2> /dev/null)" = %s ] && ! gone "$spid"; do`, word, openCodeWorking)
	line(`    crewlet_since wfrom; [ -z "$endasked" ] && [ "$ce" -lt %d ] || break`, secs(times.pass))
	line(`    sleep 1`)
	line(`  done`)
	line(`  reported; %s`, sayHarnessOver(paths))
	line(`fi`)
	line(`passed`)
	return b.String()
}
