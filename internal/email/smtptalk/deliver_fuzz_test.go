package smtptalk

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"testing"
)

// answering is another server that says one thing after the other, whatever it is asked.
// It keeps what it said once it had seen the end of a message.
type answering struct {
	input
	answers [][]byte
	behind  []byte
}

func (a *answering) Read(into []byte) (int, error) {
	if len(a.answers) == 0 {
		return 0, io.EOF
	}
	count := copy(into, a.answers[0])
	said := a.answers[0][:count]
	if a.answers[0] = a.answers[0][count:]; len(a.answers[0]) == 0 {
		a.answers = a.answers[1:]
	}
	if _, message, asked := strings.Cut(a.heard.String(), "DATA\r\n"); asked && strings.HasSuffix("\r\n"+message, "\r\n.\r\n") {
		a.behind = append(a.behind, said...)
	}
	return count, nil
}

// aYes is a whole answer that begins with 250 in each line of it.
var aYes = regexp.MustCompile(`^(250-[^\n]*\n)*250( [^\n]*|\r*)\n`)

// FuzzDeliver has another server that answers anything, and any message. It holds Deliver
// to IT IS DELIVERED WHERE A 250 CAME BEHIND THE END OF THE MESSAGE, AND NOWHERE ELSE, to
// a result of the closed sets whose words can be printed, and to a message that a strict
// server reads as the one that was given, with nothing behind it.
func FuzzDeliver(f *testing.F) {
	const upToData = "220 a\r\n|250 b\r\n|250 c\r\n|250 d\r\n|354 e\r\n|"
	f.Add([]byte(upToData+"250 2.0.0 f\r\n"), []byte("Subject: x\r\n\r\n.\r\nHello.\r\n"))
	f.Add([]byte(upToData+"250-f\r\n250-|g\r\n25|0 h\r\n"), []byte(".\r\n"))
	f.Add([]byte(upToData+"251 f\r\n"), []byte("a\r\n"))
	f.Add([]byte(upToData+"550-f\r\n250 g\r\n"), []byte("\r\n"))
	f.Add([]byte(upToData+"250"), []byte("..\r\n\r\n"))
	f.Add([]byte(upToData+"250 f\r\n"), []byte("a\r\n."))
	f.Add([]byte(upToData+"250 f\r\n"), []byte("a\n.\r\n"))
	f.Add([]byte(upToData+"250 f\r\n"), []byte("a\r\n.\r\r\n"))
	f.Add([]byte("220 a\n|500 b\n|250 c\n|250 d\n|251 e\n|354 f\n250 g\n|250 h\n"), []byte("a\r\n"))
	f.Add([]byte("220 a\r\n|250-b\r\n250-PIPELINING\r\n250 STARTTLS\r\n|454 c\r\n|250 d\r\n|250 e\r\n|354 f\r\n|550 5.1.1 g\r\n"), []byte("a\r\n"))
	f.Add([]byte("220 a\r\n|250-b\r\n250 STARTTLS\r\n|220 c\r\n|250 d\r\n|354 e\r\n|250 f\r\n"), []byte("a\r\n"))
	f.Fuzz(func(t *testing.T, answers, message []byte) {
		if len(answers)+len(message) > 8<<10 {
			return // the other server is a slow one
		}
		conn := &answering{answers: bytes.Split(answers, []byte("|"))}
		conn.Reader = conn
		delivery := letter(t)
		delivery.Message = bytes.NewReader(message)
		got, err := Deliver(t.Context(), conn, delivery)
		_, said, _ := strings.Cut(conn.heard.String(), "DATA\r\n")
		sent, broken, ended := whole([]byte(said))
		if err != nil {
			bare := strings.ReplaceAll(string(message), "\r\n", "")
			good := bytes.HasSuffix(message, []byte("\r\n")) && !strings.ContainsFunc(bare, func(char rune) bool {
				return char == '\r' || char == '\n' || char == 0 || char > 0x7f
			})
			if good || ended || got != (Result{}) {
				t.Fatalf("Deliver gives %+v and %v for %q, and says %q", got, err, message, said)
			}
			return
		}
		if finished := got.Outcome == Delivered || got.Outcome == Unsure; finished || ended {
			end := strings.Index("\r\n"+said, "\r\n.\r\n") + len(".\r\n")
			if !ended || broken || !bytes.Equal(sent, message) || said[end:] != "" && said[end:] != "QUIT\r\n" {
				t.Fatalf("Deliver gives %+v for %q, and says %q", got, message, said)
			}
		}
		if yes := aYes.Match(conn.behind); yes != (got.Outcome == Delivered) {
			t.Fatalf("Deliver gives %+v, and behind the end of the message came %q", got, conn.behind)
		}
		if !got.Outcome.Valid() || !got.Step.Valid() || len(got.Text) > 500 || !printable(got.Text) || !printable(got.Enhanced) {
			t.Fatalf("Deliver gives %+v, which is no result", got)
		}
	})
}
