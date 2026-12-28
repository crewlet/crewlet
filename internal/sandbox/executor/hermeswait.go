package executor

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/shellword"
)

// hermesWaitEvent and hermesBackEvent are the lines of a run's stream that say Hermes
// waits for an address on the way to a model that takes no connection, and that the wait
// is over, each around what the run's plugin wrote (hermes_plugin.py's _Waits):
// SINCE A WAIT IS HOURS LONG BY DEFAULT (`agent.offline_wait_minutes`), and
// Hermes says it in no stream of its own. Crewlet sets no bound to it.
const (
	hermesWaitEvent = "crewlet.model_wait"
	hermesBackEvent = "crewlet.model_back"
)

// hermesWaited is what of either line is read: the address, when Hermes began to wait and
// for how many minutes at most, or how many seconds it waited.
type hermesWaited struct {
	At      string `json:"at"`
	Since   int64  `json:"since"`
	Minutes int64  `json:"minutes"`
	Seconds int64  `json:"seconds"`
}

// hermesNewLines is the shell that leaves a function where file has no line past those
// count holds as added to the stream, each a shell word; else od is how many are, and on
// how many file has.
func hermesNewLines(file, count string) string {
	return fmt.Sprintf(`[ -s %[1]s ] || return 0; od=$(cat %[2]s 2> /dev/null); %[3]s || od=0; on=$(wc -l < %[1]s | tr -d ' '); `+
		`%[4]s && [ "$on" -gt "$od" ] || return 0`, file, count, countHeld("od"), countHeld("on"))
}

// hermesWaits is the shell that shows a run's waits as they come: define, its `waited`,
// which adds what the plugin wrote since; start and stop, the [watcher] that does so beside
// the client, and once more after it.
//
// ONE WRITE, AFTER A LINE'S END OF ITS OWN: the client may be writing to the same file. COUNTED
// ONCE IT IS WRITTEN, so a watcher ended between the two says a line again, which is read once
// ([hermesEvents.waits]), and never leaves one out.
func hermesWaits(paths Paths) (define, start, stop string) {
	file, count := shellword.Quote(paths.HermesWaits()), shellword.Quote(paths.HermesWaitsAdded())
	define = fmt.Sprintf(`wwp=
waited() { %s; wl=$(sed -n "$((od + 1)),${on}p" %s); printf '\n%%s\n' "$wl"; echo "$on" > %s; }
`, hermesNewLines(file, count), file, count)
	start, stop = watcher("wwp", `while ! gone $$; do waited; `+watcherPoll+`; done`)
	return define, start, stop + "waited\n"
}

// waits shows one of the two lines. A LINE SAID TWICE IS READ ONCE ([hermesWaits]).
func (d *hermesEvents) waits(kind string, line json.RawMessage) {
	var w hermesWaited
	said := kind + string(line)
	if json.Unmarshal(line, &w) != nil || w.At == "" || said == d.waitSaid {
		return
	}
	d.waitSaid = said
	d.sayWords()
	words := fmt.Sprintf("%s takes connections again after %s, so Hermes goes on", w.At, time.Duration(w.Seconds)*time.Second)
	if kind == hermesWaitEvent {
		words = fmt.Sprintf("waiting for the model: %s has taken no connection since %s. Hermes waits up to %s and goes on by itself "+
			"once it does", w.At, time.Unix(w.Since, 0).UTC().Format("2006-01-02 15:04 UTC"),
			config.DurationWords(time.Duration(w.Minutes)*time.Minute))
	}
	d.transcript.add(activityline.Words(activityline.TagNote, words))
}
