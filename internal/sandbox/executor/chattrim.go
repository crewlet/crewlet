package executor

import (
	"fmt"
	"sync"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A CHAT FILE IS TRIMMED BEFORE ITS NEWEST COMPACTION, NEVER PAST ITS RUN'S
// START (Qwen Code; measured on 0.28.4, docs/concepts/code-sandbox.md): the
// cut keeps line 1, which each restore reads, and every line from the
// compaction's own first on, its harness's boundary ([qwenBoundaryAwk]); a
// resume of it sent the request a resume of the whole file did, byte for
// byte, and so did one that kept any lines before the boundary too. So it
// leaves out only lines the session held before its run began
// ([trimStartVar]): a session the run began is never cut, and the lines the
// take checks as the run's start are restated over the cut copy ([trimCut]).

// chatTrimRecord is the cut of a chat file at src into dst ([recordTrimmer]):
// boundary, an awk program printing the line its newest compaction opens on
// (failing where there is none), finds B; the cut leaves out lines 2 to C =
// min(B-1, [trimStartVar]) and keeps the rest, where C is 2 or more, so a start
// below 2 lines, or none, cuts nothing and reads nothing; nor does a start or a
// B of ten digits or more ([countHeld]). It sets trp to the cut copy's first
// lines that held the run's start, `<lines> <crc> <bytes>` as
// [chatRunStartFrom] writes `from`, for the take to check in its place
// ([parseTrimMark]).
func chatTrimRecord(boundary, src, dst string) string {
	return fmt.Sprintf(`%[5]s && [ "$%[4]s" -ge 2 ] && trb=$(LC_ALL=C awk %[3]s %[1]s) && %[6]s && trc=$((trb - 1)) && `+
		`{ [ "$trc" -le "$%[4]s" ] || trc=$%[4]s; } && [ "$trc" -ge 2 ] && `+
		`{ head -n 1 %[1]s && tail -n "+$((trc + 1))" %[1]s; } > %[2]s && trl=$((%[4]s - trc + 1)) && `+
		`trp="$trl $(head -n "$trl" %[2]s | cksum)"`,
		src, dst, shellword.Quote(boundary), trimStartVar, countHeld(trimStartVar), countHeld("trb"))
}

// qwenCompressions are the openings of a Qwen Code 0.28.4 `chat_compression`
// record: its top-level fields in the order createBaseRecord writes them,
// its parent null or an id, its git branch where the run had one, through
// to its payload's brace, so no payload names one (measured).
var qwenCompressions = sync.OnceValue(func() []namedForm {
	var forms []namedForm
	for _, parent := range [][]string{{`","parentUuid":null,"sessionId":"`}, {`","parentUuid":"`, `","sessionId":"`}} {
		for _, branch := range [][]string{nil, {`","gitBranch":"`}} {
			pieces := append([]string{`{"uuid":"`}, parent...)
			pieces = append(pieces, `","timestamp":"`, `","type":"system","provenance":"system","cwd":"`,
				`","version":"`)
			pieces = append(pieces, branch...)
			pieces = append(pieces, `","subtype":"chat_compression","systemPayload":{`)
			forms = append(forms, namedForm{fmt.Sprint(len(forms)), lineForm{pieces: pieces}})
		}
	}
	return forms
})

// qwenBoundaryAwk prints the line Qwen Code 0.28.4's newest compaction opens
// on: its newest `chat_compression` record, each of which carries the whole
// history a resume rebuilds from (measured).
var qwenBoundaryAwk = sync.OnceValue(func() string {
	return lineFormsAwk(qwenCompressions()...) +
		`holds($0, "0") || holds($0, "1") || holds($0, "2") || holds($0, "3") { b = NR }
END { if (b) print b; exit !b }`
})

// trimRelease is the release Qwen Code's trim was measured on ([trimmer]):
// the one release a session continues on.
func (QwenCode) trimRelease() string { return qwenRelease() }

// trimRecord cuts a chat file before its newest compaction
// ([chatTrimRecord], [qwenBoundaryAwk]).
func (QwenCode) trimRecord(src, dst string) string {
	return chatTrimRecord(qwenBoundaryAwk(), src, dst)
}

var _ recordTrimmer = QwenCode{}
