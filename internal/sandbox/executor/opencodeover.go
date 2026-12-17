package executor

import (
	_ "embed"
	"fmt"

	"github.com/crewlet/crewlet/internal/shellword"
)

// openCodeOverPlugin is opencode_over.js, which says when a run is over though
// a background shell still runs ([openCodeOver]). Written as its directory's
// `index` module ([Paths.OpenCodeOverPlugin], [openCodeSteerEntry]).
//
//go:embed opencode_over.js
var openCodeOverPlugin []byte

// openCodeJobsEvent is the type of the line a run's script adds where it ended
// the client: the jobs the server listed then, each a background shell.
const openCodeJobsEvent = "crewlet.jobs"

// openCodeOver is [overWatch]'s condition and stop for an OpenCode run, and
// what the script adds after: the plugin says the run is over
// ([Paths.OpenCodeOver]) and still does as it is taken, the stream holds the
// main agent's last step, so its answer is printed, and the server lists no job
// but shells, since another kind tells the plugin nothing. That call is held to
// bound, in seconds, and ended with the watcher.
//
// THE CLIENT IS KILLED, NEVER ASKED TO END: asked, it stops each shell, and
// OpenCode tells the main agent of each, one more request whose answer is lost
// with it (measured on 2.3.2). The run's status is then what the client's would
// be: 0, or 1 with the error it prints as it exits, which the plugin wrote.
func openCodeOver(paths Paths, bound int) (over, stop, after string) {
	q := shellword.Quote
	word, taken, jobs := q(paths.OpenCodeOver()), q(paths.OpenCodeOver()+".ended"), q(paths.OpenCodeOver()+".jobs")
	over = fmt.Sprintf(`{ trap 'kill "$oc" 2> /dev/null; unbound; exit' TERM; read -r ov 2> /dev/null < %[1]s &&
    { [ "$ov" = - ] || grep -F '"type":"step_finish"' %[2]s | grep -qF "\"messageID\":\"$ov\""; } &&
    bounded jobs %[5]d e opencode api --server "$url" experimental.job.list --param sessionID="$sid" --param descendants=true > %[3]s 2> /dev/null &&
    grep -q '"kind":"shell"' %[3]s && ! tr ',{' '\n\n' < %[3]s | grep '"kind":' | grep -qv '"kind":"shell"' &&
    { [ -z "$os" ] || mv -f %[1]s %[4]s 2> /dev/null; }; }`, word, q(OpenCode{}.Output(paths).Stdout), jobs, taken, bound)
	after = fmt.Sprintf(`if [ -n "$over" ]; then
  printf '{"type":"%s","answer":'; tr -d '\n' < %s; printf '}\n'
  sed 1d %[3]s; ! grep -q '"type":"error"' %[3]s || code=1
fi
`, openCodeJobsEvent, jobs, taken)
	return over, `kill -KILL "$harness"`, after
}
