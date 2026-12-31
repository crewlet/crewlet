package executor

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/words"
)

// EVERY HOOK CODEX FINDS FOR A RUN IS RUN: the seat's own, which an earlier run wrote for itself,
// the image's, and the one this launch declares. Codex runs a hook only under a hash its
// configuration trusts, so the script has the note helper ask Codex for the hashes as the run
// starts and hands them back on the server's command line ([codexHooksAsk]; internal/notehelper's
// codexhooks.go). `codex exec`'s own flag for it is refused under --remote (measured on 0.180.0).
//
// SUCH A HOOK CAN KEEP THE BRIEF, A NOTE OR THE WHOLE RUN FROM THE MODEL, and the stream says
// nothing of it, or even a turn completed. The helper, a client of the run's thread, is told; the
// script puts its word into the stream after each turn ([codexHooksKept]), and a run whose work a
// hook stopped is no success ([codexEvents.Result]).

// codexHooksRoom is the most bytes of the setting that trusts a run's hooks, one argument of a
// command line, which Linux holds to 128 KiB: three quarters of it, some 400 hooks.
const codexHooksRoom = 96 << 10

// codexHooksAsk is the part of a Codex run's script that has the note helper's codex-hooks list
// the hooks Codex finds under the server's own arguments ("$@") and the launch's own hooks (hp,
// hj): hs is the setting that trusts them, hr `1` where one of somebody else's can keep something
// from the model, for which alone hj is declared. WHERE CODEX DOES NOT SAY within wait, an answer,
// the run goes on with the hooks its configuration trusts by itself, as the skip log says.
func codexHooksAsk(skipped string, wait time.Duration) string {
	raw, _ := json.Marshal(map[string]int{"wait_seconds": waitSeconds(wait), "room": codexHooksRoom}) // ints cannot fail to encode
	return fmt.Sprintf(`hs= hr=; printf '%%s\n' %s > "$rr/codex-hooks.json" || exit 1
"$rh" -adapter codex-hooks -config "$rr/codex-hooks.json" -- codex app-server "$@" ${hk:+-c "$hp"} ${hj:+-c "$hj"} \
  < /dev/null > "$rr/codex-hooks" &
%sif wait "$cpid"; then { IFS= read -r hs; IFS= read -r hr; } < "$rr/codex-hooks"
else hk=; printf 'crewlet: Codex did not say which hooks it has (above), so it runs only those its configuration trusts %%s\n' \
  'by itself, and not the one that hands a checkout cloned during the run its instructions and skills' >> %s; fi
[ -n "$hr" ] || hj=
`, shellword.Quote(string(raw)), codexAwaited, shellword.Quote(skipped))
}

// codexAwaited is the shell that waits for the script's newest background command (cpid), an end
// request meanwhile ending it and the run.
const codexAwaited = `cpid=$!
while kill -0 "$cpid" 2> /dev/null; do [ -z "$endasked" ] || { end "$cpid"; endbefore; }; sleep 0.1; done
`

// codexJoinWait bounds how long a new thread waits for the note helper ([codexJoinHook]): the ten
// seconds the helper itself tries to join it for (internal/notehelper's defaultPacing). And
// codexJoinLooks is that wait in looks a tenth of a second apart.
const (
	codexJoinWait  = 10 * time.Second
	codexJoinLooks = int(codexJoinWait / (100 * time.Millisecond))
)

// codexJoinHook is the app-server's `-c` override that declares a hook of the launch's own which
// holds a new thread's start until the note helper has joined it, or is over. ONLY A CLIENT OF THE
// THREAD IS TOLD of its hooks, and Codex refuses a client until the thread is on record, which is
// right before its SessionStart hooks run: without the wait the helper would hear nothing of a hook
// that refuses the brief (measured on 0.180.0, where a join in that wait took some 0.1 s).
func codexJoinHook(paths Paths) string {
	// AS `sh -c`, since Codex hands a hook's command to the shell $SHELL names, whichever it is.
	return fmt.Sprintf(`hooks.SessionStart=[{matcher="startup",hooks=[{type="command",command=%s,timeout=%d}]}]`,
		tomlString("sh -c "+shellword.Quote(codexJoinLoop(paths))), secs(codexJoinWait)*3/2)
}

// codexJoinLoop is that hook's command.
func codexJoinLoop(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`n=0; while [ ! -e %s ] && [ ! -e %s ] && [ ! -e %s ] && [ "$n" -lt %d ]; do n=$((n + 1)); sleep 0.1; done`,
		q(paths.CodexHelperJoined()), q(paths.CodexHelperLost()), q(paths.CodexHelperEnded()), codexJoinLooks)
}

// codexHookKeptEvent is the type of a line saying what a hook kept from the run's model
// (internal/notehelper's hookKept), and the kinds of what it kept: a turn's own prompt, a person's
// note, and the run, which it stopped.
const (
	codexHookKeptEvent = "crewlet.hook_kept"
	codexKeptPrompt    = "prompt"
	codexKeptNote      = "note"
	codexKeptRun       = "run"
)

// codexHooksKeptFile is what the helper writes at the end of each turn on the run's thread: those
// lines, then one that says `turn`. In the run's checkout state, so the gate empties it.
const codexHooksKeptFile = `"$rr/codex-hooks-kept"`

// codexHooksKept defines the script's `kept`, run once an exec is over: it puts into the stream
// what hooks kept from the model in the turn exec ran, and is true where that left the turn's
// prompt unasked or stopped the run, whatever exec's own status says. ONCE THE HELPER HAS SAID THE
// TURN IS OVER (more turns than kb, the count before it), which it hears as exec does: one that
// lives and never does has the time it tries a server for ([codexJoinWait]). `turned` sets tn to how
// many turns it has said are over; kd is how many of its lines the stream has.
var codexHooksKept = `kb=0; kd=0
turned() { tn=$(grep -c -x turn ` + codexHooksKeptFile + ` 2> /dev/null); ` + countHeld("tn") + ` || tn=0; }
kept() { [ -n "$hr" ] && [ -n "$hpid" ] || return 1; kn=0
  until turned; [ "$tn" -gt "$kb" ] || gone "$hpid" || [ "$kn" -ge ` + strconv.Itoa(codexJoinLooks) + ` ]; do kn=$((kn + 1)); sleep 0.1; done
  [ -s ` + codexHooksKeptFile + ` ] || return 1; kl=$(wc -l < ` + codexHooksKeptFile + ` | tr -d ' '); ` + countHeld("kl") + ` || return 1
  head -n "$kl" ` + codexHooksKeptFile + ` | tail -n +"$((kd + 1))" | grep -v -x turn > "$rr/codex-hooks-said"; kd=$kl
  cat "$rr/codex-hooks-said"
  grep -q -e '^{"type":"` + codexHookKeptEvent + `","kept":"` + codexKeptPrompt + `"' \
    -e '^{"type":"` + codexHookKeptEvent + `","kept":"` + codexKeptRun + `"' "$rr/codex-hooks-said"; }
`

// codexHookSaid is a hook that kept something from the model: its event, the file that declares
// it, and what it said, "" where it said nothing.
type codexHookSaid struct {
	Hook string `json:"hook"`
	File string `json:"file"`
	Said string `json:"said"`
}

// codexHooksNamed is by in a sentence, each hook's own words quoted (ADR-0040).
func codexHooksNamed(by []codexHookSaid) string {
	if len(by) == 0 {
		return "a hook Codex did not name"
	}
	named := make([]words.Said, len(by))
	for i, h := range by {
		name := "the " + h.Hook + " hook of " + h.File
		if h.Said != "" {
			name += " (it said " + strconv.Quote(h.Said) + ")"
		}
		named[i] = words.Said(name)
	}
	return words.And(named)
}

// The words of a run that did nothing, or stopped, over a hook, and of one a hook's refusal of a
// person's note ended part-way, each before the hook that did it.
const (
	codexBriefKeptWords  = "Codex asked its model nothing, so nothing worked on the brief, which a hook kept from it: "
	codexRunStoppedWords = "a hook stopped the run before its agent finished: "
	codexNoteCutWords    = "a hook kept a person's note from the model, which ended the turn its agent was working in, " +
		"and no later turn carried that work on: "
)

// hookKept takes a [codexHookKeptEvent]'s line, which follows the turn it is of.
func (d *codexEvents) hookKept(ev codexEvent) {
	by := codexHooksNamed(ev.By)
	switch ev.Kept {
	case codexKeptNote:
		// THE CUT FIRST: the report keeps an entry's head ([sandbox.BoundShells]).
		if ev.Cut {
			d.cut, by = by, "Codex ended the turn the note came into, before its agent finished; "+by
		}
		d.notesKept = append(d.notesKept, by)
		d.transcript.add(activityline.Words(activityline.TagNote, "a hook kept a person's note from the model: "+by))
	case codexKeptPrompt, codexKeptRun:
		opening := codexBriefKeptWords
		if ev.Kept == codexKeptRun {
			opening = codexRunStoppedWords
		}
		d.stopped, d.stoppedBy = opening+by, by
		d.transcript.add(activityline.Words(activityline.TagError, d.stopped))
	}
}

// turnFailedWords is said, a run's words of a turn that was to follow its answer and failed, with
// the hook that stopped it where one did.
func turnFailedWords(said, by string) string {
	if by == "" {
		return said
	}
	return strings.TrimSuffix(said, ")") + "; a hook stopped that turn: " + by + ")"
}

// notesKeptOn is res with the person's notes hooks kept from the run's model
// ([sandbox.Result.NotesKept]).
func (d *codexEvents) notesKeptOn(res sandbox.Result) sandbox.Result {
	res.NotesKept, res.NotesKeptMore = sandbox.BoundShells(d.notesKept)
	return res
}
