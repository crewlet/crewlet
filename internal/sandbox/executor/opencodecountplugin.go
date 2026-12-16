package executor

import (
	_ "embed"
	"fmt"
)

// openCodeCountPlugin is opencode_count.js, which counts an OpenCode run's
// model requests off its server's own events, for its turn cap where it has one
// ([openCodeCountCounter]). Written as its directory's `index` module
// ([Paths.OpenCodeCountPlugin], [openCodeSteerEntry]).
//
//go:embed opencode_count.js
var openCodeCountPlugin []byte

// keptCounters implements [countersKept]: the count plugin's counter beside
// the stream. The stream shows the main session's steps alone, never a
// subagent's (measured on 2.3.2: 4 of 7 with a subagent's 3) nor a
// compaction's summary requests; the plugin counts each request the server
// answered, every session's, one retried after a 429 or a 500 once (measured:
// 7 for 7, 17 for 17 with two subagents and a 429, 6 for 6 beside a 429 and a
// 500, 3 for 3 with a refused compaction's two attempts), about 0.1 s after the
// answer. So the count is their larger, live and at collection. A request the
// server never answered is in neither.
func (OpenCode) keptCounters() []keptCounter { return []keptCounter{openCodeCountCounter{}} }

// openCodeCountLostEvent is the line the script adds to the stream where the
// plugin ended the server for its count ([Paths.OpenCodeCountLost]): the run
// is never a success.
const openCodeCountLostEvent = "crewlet.count_lost"

// openCodeCountLostWords is the run's error where its count was lost.
const openCodeCountLostWords = "the plugin counting this run's model requests for its round cap could not write " +
	"its count and ended OpenCode's server, so the run was ended: its requests could no longer be counted"

// openCodeCountCounter is the count plugin's counter.
type openCodeCountCounter struct{}

func (openCodeCountCounter) counterPath(paths Paths) string { return paths.OpenCodeCount() }

// unarmed implements [keptCounter]: a capped run whose plugin never wrote its
// counter had nothing counting its requests.
func (openCodeCountCounter) unarmed(turnCap int) string {
	return fmt.Sprintf("this run had a turn cap of %d model requests, and the plugin that counts them for it "+
		"never loaded, so its requests were not counted", turnCap)
}
