package logging

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/redact"
)

// A LIBRARY'S LINE IS NOT THE ENGINE'S. The standard library's log package is
// where net/http and other libraries write what they could not return, and
// [install] routes it to the engine's log through [libraryLines] rather than
// verbatim, as slog would. Such a line quotes what a peer sent as freely as its
// library likes: net/http's line about an unsolicited answer on an idle
// connection repeats the answer's first bytes, which a peer may fill with a
// credential it was sent. So a line the bridge knows is rewritten to a fixed
// sentence with no payload ([libraryKnown]). Any other has its white space and
// control characters collapsed and every quoted span, where a library puts what
// a peer sent, dropped; what is left, which a library may still have written a
// peer's words into unquoted, is redacted as every record is and only then cut
// to [libraryLineBytes].

// libraryEvent is the event a library's line is logged under, its words in
// the line attribute.
const libraryEvent = "library_line"

// libraryLineBytes caps a library's line as it is logged.
const libraryLineBytes = 512

// libraryKnown are the lines a library writes that the bridge knows, by their
// start, each rewritten to a fixed sentence.
var libraryKnown = []struct{ start, said string }{
	{"Unsolicited response received on idle HTTP channel",
		"an HTTP peer sent an unsolicited response on an idle connection"},
}

// quotedSpan is a span a library quoted with %q, closed or cut short.
var quotedSpan = regexp.MustCompile(`"(?:[^"\\]|\\.)*(?:"|$)`)

// libraryLines is the standard log package's output once a logger is
// installed: each line one record at info, through h.
type libraryLines struct{ h slog.Handler }

func (w libraryLines) Write(p []byte) (int, error) {
	ctx := context.Background()
	if !w.h.Enabled(ctx, slog.LevelInfo) {
		return len(p), nil
	}
	r := slog.NewRecord(time.Now(), slog.LevelInfo, libraryEvent, 0)
	r.AddAttrs(slog.String("line", librarySaid(string(p))))
	return len(p), w.h.Handle(ctx, r)
}

// librarySaid is a library's line as the engine logs it.
func librarySaid(line string) string {
	for _, known := range libraryKnown {
		if strings.HasPrefix(line, known.start) {
			return known.said
		}
	}
	line = strings.Join(strings.FieldsFunc(line, func(c rune) bool {
		return unicode.IsSpace(c) || unicode.IsControl(c)
	}), " ")
	line = redact.Secrets(quotedSpan.ReplaceAllString(line, `"[quoted]"`))
	if len(line) > libraryLineBytes {
		cut := libraryLineBytes
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		line = line[:cut] + "..."
	}
	return line
}
