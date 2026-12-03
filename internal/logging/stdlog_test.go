package logging

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"strings"
	"testing"
)

// A LIBRARY'S LINE CARRIES NO PEER'S QUOTED BYTES INTO THE LOG: net/http's line
// about an unsolicited answer on an idle connection, which quotes the answer,
// is logged as a fixed sentence, and any other line written through the
// standard log package has its quoted spans dropped, is redacted and is one
// line of at most libraryLineBytes. Mutation: leave the log package routed as
// slog.SetDefault routes it, verbatim, and the peer's bytes reach the log.
func TestALibrarysLineCarriesNoPeersQuotedBytes(t *testing.T) {
	t.Cleanup(func() { Configure(slog.LevelInfo, FormatConsole, io.Discard) })
	const secret = "opaque0123456789abcdefOPAQUE4567"
	for name, tc := range map[string]struct {
		write func()
		says  string
	}{
		"net/http's unsolicited answer": {func() {
			log.Printf("Unsolicited response received on idle HTTP channel starting with %q; err=%v",
				[]byte("HTTP/1.1 200 OK\r\nAuthorization: Bearer "+secret+"\r\n\r\n"), nil)
		}, libraryKnown[0].said},
		"a quoted span": {func() {
			log.Printf("http2: bogus greeting %q from %s", "Bearer "+secret+"\n\x00", "peer")
		}, `http2: bogus greeting "[quoted]" from peer`},
		"a quote cut short": {func() {
			log.Print(`proxy said "` + secret)
		}, `proxy said "[quoted]"`},
		"a long line": {func() {
			log.Print(strings.Repeat("word ", 400) + "\n\tend")
		}, "word word"},
	} {
		var out bytes.Buffer
		install(settings{level: slog.LevelInfo, format: FormatJSON, console: &out})
		tc.write()
		text := out.String()
		var record struct{ Msg, Line string }
		_ = json.Unmarshal([]byte(text), &record)
		if strings.Contains(text, secret) || !strings.Contains(record.Line, tc.says) {
			t.Errorf("%s: logged %q, want it to say %q and nothing of the peer's", name, text, tc.says)
		}
		if strings.Count(strings.TrimSpace(text), "\n") != 0 || len(text) > libraryLineBytes+256 {
			t.Errorf("%s: logged %d bytes over several lines, want one bounded line: %q", name, len(text), text)
		}
		if record.Msg != libraryEvent {
			t.Errorf("%s: logged %q, want the %s event", name, text, libraryEvent)
		}
	}
}
