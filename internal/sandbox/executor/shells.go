package executor

import (
	"encoding/json"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// shellNamesAwk is the awk functions a runner's shells judge names a shell
// with, from a command its harness's record holds as a JSON string's body:
// cut(s) is s's first line (to its first `\n` escape), never ending
// mid-escape, so the line the judge prints stays JSON; past 800 bytes, it is
// cut there with the word the cut fell in (a credential's head, say, which
// the redactor would no longer know) and those before it, an ellipsis
// marking it, so the stream's line stays small and every word
// [sandbox.BoundShells] redacts is whole.
const shellNamesAwk = `function trail(s,   n) { n = 0; while (n < length(s) && substr(s, length(s) - n, 1) == "\\") n++; return n }
function cut(s,   i, t, long) {
	i = index(s, "\\n"); if (i) s = substr(s, 1, i - 1)
	long = length(s) > 800
	if (long) { s = substr(s, 1, 800); sub(/ *[^ ]*$/, "", s) }
	if (match(s, /\\u[0-9A-Fa-f]?[0-9A-Fa-f]?[0-9A-Fa-f]?$/)) { t = substr(s, 1, RSTART - 1); if (trail(t) % 2 == 0) s = t }
	if (trail(s) % 2 == 1) s = substr(s, 1, length(s) - 1)
	return long ? s "…" : s
}
`

// shellsSeen is a run's shells that ended with it, as its script's lines name
// them, `{"stopped":N,"names":[…]}` per thread's record: the first
// [sandbox.MaxShellsNamed] names, kept across its records, and how many in all.
type shellsSeen struct {
	names   []string
	stopped int
}

// line adds one session's line.
func (s *shellsSeen) line(raw []byte) {
	var l struct {
		Stopped int      `json:"stopped"`
		Names   []string `json:"names"`
	}
	if json.Unmarshal(raw, &l) != nil || l.Stopped < len(l.Names) {
		return
	}
	s.stopped += l.Stopped
	for _, name := range l.Names {
		if len(s.names) < sandbox.MaxShellsNamed {
			s.names = append(s.names, name)
		}
	}
}

// on is res with its shells named ([sandbox.BoundShells]), the rest counted.
func (s *shellsSeen) on(res sandbox.Result) sandbox.Result {
	kept, more := sandbox.BoundShells(s.names)
	res.ShellsStopped, res.ShellsStoppedMore = kept, more+s.stopped-len(s.names)
	return res
}
