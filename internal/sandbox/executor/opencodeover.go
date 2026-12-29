package executor

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"fmt"

	"github.com/crewlet/crewlet/internal/shellword"
)

// openCodeOverPlugin is opencode_over.js, which says when a run is over though
// a background shell still runs ([openCodeOver]). Written as its directory's
// `index` module ([Paths.OpenCodeOverPlugin], [openCodeSteerEntry]).
//
//go:embed opencode_over.js
var openCodeOverPlugin []byte

// asksHold implements [holdAsker]: the plugin asks, where the run has a hold route.
func (OpenCode) asksHold() {}

// openCodeOverOptions is the plugin's options: where it leaves its word, the count
// of requests with its cap, zero for none, and, for a run that asks at hold (a
// reference, "" for none), the note helper it asks through (hold-stdio), the
// box's record of its tries, the id its notes are admitted under but for each
// one's number, and how long a note may go unheard ([holdUnheard]).
//
// AN ID OF THE JOB'S OWN, random and in [openCodeSteerIDs]'s form: a session
// outlives its job, so another job's note of the same number is another note,
// and one never delivered is cancelled as a person's is.
func openCodeOverOptions(paths Paths, hold string, maxTurns int) map[string]any {
	options := map[string]any{"file": paths.OpenCodeOver(), "count": paths.OpenCodeCount(), "cap": maxTurns}
	if hold == "" {
		return options
	}
	job := make([]byte, 12)
	rand.Read(job) //nolint:errcheck // never fails (crypto/rand)
	options["hold"], options["helper"], options["tries"] = hold, paths.OpenCodeNoteHelper(), paths.HoldTries()
	options["unheardMs"] = holdUnheard.Milliseconds()
	options["notes"] = "msg_" + hex.EncodeToString(job)
	return options
}

// openCodeJobsEvent is the type of the line a run's script adds where it ended
// the client: the jobs the server listed then, background shells and, where the
// engine ended the run, subagents.
const openCodeJobsEvent = "crewlet.jobs"

// openCodeShellEvent is the type of the lines the plugin keeps, one for each
// shell that ended, a foreground command's too, and the run's script adds once
// its client is gone: `{"type":…,"shell":"sh_…","status":"exited","exit":3}`,
// no exit for one a signal ended (measured on 2.3.2).
const openCodeShellEvent = "crewlet.shell"

// openCodeUnheardEvent is the type of a line the plugin keeps beside those, one for
// each subagent whose end no turn told the main agent, by its session:
// `{"type":…,"session":"ses_…"}` (opencode_over.js, NO TURN ON WORK THAT ENDED).
const openCodeUnheardEvent = "crewlet.unheard"

// openCodeOver is [overWatch]'s condition and stop for an OpenCode run, and what
// the script adds after, how each shell ended first ([openCodeShellEvent]): the
// plugin says the run is over ([Paths.OpenCodeOver]) and still does as it is
// taken, the stream holds the main agent's last step, so its answer is printed,
// and the server lists no job but shells, as another kind tells the plugin nothing
// — unless the engine ended the run, or the plugin holds a turn that keeps the
// client waiting. That call is held to bound, in seconds, and ended with the watcher.
//
// THE CLIENT IS KILLED, NEVER ASKED TO END: asked, it stops each shell, and
// OpenCode tells the main agent of each, one more request whose answer is lost
// with it (measured on 2.3.2). The run's status is then what the client's would
// be: 0, or 1 with the error it prints as it exits, which the plugin wrote.
func openCodeOver(paths Paths, bound int) (over, stop, after string) {
	q := shellword.Quote
	word, taken, jobs := q(paths.OpenCodeOver()), q(paths.OpenCodeOver()+".ended"), q(paths.OpenCodeOver()+".jobs")
	ends := q(paths.OpenCodeOver() + ".shells")
	over = fmt.Sprintf(`{ trap 'kill "$oc" 2> /dev/null; unbound; exit' TERM; read -r ov told 2> /dev/null < %[1]s &&
    { [ "$ov" = - ] || grep -F '"type":"step_finish"' %[2]s | grep -qF "\"messageID\":\"$ov\""; } &&
    bounded jobs %[5]d e opencode api --server "$url" experimental.job.list --param sessionID="$sid" --param descendants=true > %[3]s 2> /dev/null &&
    { [ -n "$told" ] || { grep -q '"kind":"shell"' %[3]s && ! tr ',{' '\n\n' < %[3]s | grep '"kind":' | grep -qv '"kind":"shell"'; }; } &&
    { [ -z "$os" ] || mv -f %[1]s %[4]s 2> /dev/null; }; }`, word, q(OpenCode{}.Output(paths).Stdout), jobs, taken, bound)
	// A SUBAGENT STILL AT WORK IS INTERRUPTED once the client is gone, before the
	// usage is read, or the server goes on spending for it. Its end wakes the agent
	// that began it for one request, so that is cut too: a nested one by the second
	// round, the main agent last (measured on 2.3.2, where an interrupt of the idle
	// main agent alone stops nothing).
	after = fmt.Sprintf(`[ ! -f %[5]s ] || grep '}$' %[5]s
if [ -n "$over" ]; then
  printf '{"type":"%[1]s","answer":'; tr -d '\n' < %[2]s; printf '}\n'
  subs=$(grep -o '"childSessionID":"ses_[0-9A-Za-z]*"' %[2]s | sed 's/.*:"//; s/"$//')
  if [ -n "$subs" ]; then
    for id in $subs - $subs - "$sid"; do
      if [ "$id" = - ]; then sleep 1; continue; fi
      bounded substop %[4]d e opencode api --server "$url" session.interrupt --param sessionID="$id" > /dev/null 2>&1
    done
  fi
  sed 1d %[3]s; ! grep -q '"type":"error"' %[3]s || code=1
fi
`, openCodeJobsEvent, jobs, taken, bound, ends)
	return over, `kill -KILL "$harness"`, after
}
