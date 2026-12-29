package main

import (
	"bytes"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// A SUB-AGENT'S RESULT IS MATCHED BY ITS TEXT, never by its instant: Codex
// 0.171.0 writes a notification as its tool call returns, so a child re-tasked
// in the same response finished its second task before the notification of
// its first was written (measured), and a resumed child gets a fresh one. So
// a delivery (a notification, a v2 one's message, a wait_agent's or a list_agents'
// output) is read with the text it carried, and a child is delivered where one
// carried its newest task's last_agent_message ([rolloutRead.delivered]). All are
// JSON strings, a notification's and an output's inside another, decoded to their
// text as far as a line's head ([rolloutHead]) holds them.

// carried is a result's text as a rollout line holds it: whole where its
// closing quote was read, else the part before the line's head cut it.
type carried struct {
	text  string
	whole bool
}

// same reports whether c and o can be one result: equal where both are
// whole, else the cut one a prefix of the other, within it.
func (c carried) same(o carried) bool {
	switch {
	case c.whole && o.whole:
		return c.text == o.text
	case c.whole:
		return strings.HasPrefix(c.text, o.text)
	case o.whole:
		return strings.HasPrefix(o.text, c.text)
	}
	n := min(len(c.text), len(o.text))
	return c.text[:n] == o.text[:n]
}

// unquoted decodes the body of a JSON string from b, the bytes after its
// opening quote: to its closing quote, whole, or to b's end, cut, an escape
// the cut split dropped.
func unquoted(b []byte) carried {
	var sb strings.Builder
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case c == '"':
			return carried{sb.String(), true}
		case c != '\\':
			sb.WriteByte(c)
			continue
		case i+1 >= len(b):
			return carried{sb.String(), false}
		}
		i++
		switch b[i] {
		case 'n':
			sb.WriteByte('\n')
		case 't':
			sb.WriteByte('\t')
		case 'r':
			sb.WriteByte('\r')
		case 'b':
			sb.WriteByte('\b')
		case 'f':
			sb.WriteByte('\f')
		case 'u':
			r, size, ok := escapedRune(b[i+1:])
			if !ok {
				return carried{sb.String(), false}
			}
			sb.WriteRune(r)
			i += size
		default:
			sb.WriteByte(b[i])
		}
	}
	return carried{sb.String(), false}
}

// escapedRune is the rune a \u escape's hex digits at b's start spell, a
// surrogate pair's both halves read, and how many bytes it took; not ok
// where b ends inside it.
func escapedRune(b []byte) (rune, int, bool) {
	if len(b) < 4 {
		return 0, 0, false
	}
	v, err := strconv.ParseUint(string(b[:4]), 16, 16)
	if err != nil {
		return utf8.RuneError, 4, true
	}
	r := rune(v)
	if !utf16.IsSurrogate(r) {
		return r, 4, true
	}
	if len(b) < 10 {
		return 0, 0, false
	}
	if b[4] != '\\' || b[5] != 'u' {
		return utf8.RuneError, 4, true
	}
	lo, err := strconv.ParseUint(string(b[6:10]), 16, 16)
	if err != nil {
		return utf8.RuneError, 4, true
	}
	return utf16.DecodeRune(r, rune(lo)), 10, true
}

var (
	resultLastMessage = []byte(`"last_agent_message":"`)
	resultNullMessage = []byte(`"last_agent_message":null`)
	resultError       = []byte(`"error":{`)
	resultErrorText   = []byte(`"message":"`)
	resultOutput      = []byte(`"output":"`)
	resultMessaged    = []byte(`"text":"Message Type: FINAL_ANSWER\n`)
	// Each opens a status's text in what a line holds, decoded once: resultNotified
	// in a notification, {"agent_path":"<thread>","status":{"completed":"<text>"}};
	// resultWaited in a wait_agent's output, {"status":{"<thread>":{…}}}; and
	// resultListed in a list_agents', {"agents":[{"agent_name":"<path>",
	// "agent_status":{…}}]}.
	resultNotified = regexp.MustCompile(`"agent_path":"([0-9A-Za-z-]+)","status":(?:\{"([a-z_]+)":(?:(")|null))?`)
	resultWaited   = regexp.MustCompile(`"([0-9A-Za-z-]+)":\{"([a-z_]+)":(?:(")|null)`)
	resultListed   = regexp.MustCompile(`"agent_name":"([^"\\]+)","agent_status":\{"([a-z_]+)":(?:(")|null)`)
)

// taskEnd is how a rollout says its newest task ended (measured on 0.171.0 and
// 0.180.0): a task_complete line on a result's text; on none, empty
// (`"last_agent_message":null`) or failed (null beside an `"error":{…}`); or unread
// (none in its head). A turn_aborted line has it stopped. Open is one it started
// and says no end of.
type taskEnd int

const (
	endUnread taskEnd = iota
	endText
	endEmpty
	endFailed
	endAborted
	endOpen
)

// lastMessage is the text a task_complete line says its task ended on, a failed
// one's its error's, and how it ended ([taskEnd]).
func lastMessage(head []byte) (carried, taskEnd) {
	if bytes.Contains(head, resultNullMessage) {
		_, failure, failed := bytes.Cut(head, resultError)
		if !failed {
			return carried{}, endEmpty
		}
		_, text, _ := bytes.Cut(failure, resultErrorText)
		return unquoted(text), endFailed
	}
	_, text, ok := bytes.Cut(head, resultLastMessage)
	if !ok {
		return carried{}, endUnread
	}
	if c := unquoted(text); c != (carried{whole: true}) {
		return c, endText
	}
	return carried{}, endEmpty
}

// statusCompleted and statusErrored are the statuses a delivery of a task's
// end carries: a result's text or none (null, an empty answer), or an error.
const (
	statusCompleted = "completed"
	statusErrored   = "errored"
)

// deliveryOf is a delivery of status with c, its text where it has one.
func deliveryOf(status string, c carried) delivery {
	return delivery{status: status, result: c, text: c != (carried{whole: true})}
}

// notifiedResult is the child a notification line carried and its delivery, with
// no text where the status holds no string, null or a closed child's.
func notifiedResult(head []byte) (string, delivery, bool) {
	at := bytes.Index(head, rolloutNotified)
	if at < 0 {
		return "", delivery{}, false
	}
	text := unquoted(head[at:]).text
	m := resultNotified.FindStringSubmatchIndex(text)
	switch {
	case m == nil:
		return "", delivery{}, false
	case m[4] < 0:
		return text[m[2]:m[3]], delivery{}, true
	case m[6] < 0:
		return text[m[2]:m[3]], delivery{status: text[m[4]:m[5]]}, true
	}
	return text[m[2]:m[3]], deliveryOf(text[m[4]:m[5]], unquoted([]byte(text[m[1]:]))), true
}

// messagedErrors is what Codex writes ahead of the error in a v2 sub-agent's result:
// one that failed, or one its own guard stopped (0.180.0's source).
var messagedErrors = []string{"Agent errored: ", "Agent interrupted by Guardian: "}

// messagedResult is the v2 sub-agent an agent_message line hands the result of, by
// its path, and its delivery (measured): `Message Type: FINAL_ANSWER`, who to and
// from, then `Payload:` and the result, nothing for an empty one, an error behind
// Codex's own words. Not ok for another message.
func messagedResult(head []byte) (string, delivery, bool) {
	_, quoted, ok := bytes.Cut(head, resultMessaged)
	if !ok {
		return "", delivery{}, false
	}
	message := unquoted(quoted)
	envelope, payload, ok := strings.Cut(message.text, "\nPayload:\n")
	_, sender, named := strings.Cut(envelope, "\nSender: ")
	if !ok || !named {
		return "", delivery{}, false
	}
	d := deliveryOf(statusCompleted, carried{payload, message.whole})
	if slices.ContainsFunc(messagedErrors, func(words string) bool { return strings.HasPrefix(payload, words) }) {
		// WITH ITS TEXT TOO: an answer may open with those words.
		d.status = statusErrored
	}
	return sender, d, true
}

// toldResults is each child's delivery an output line carried: a wait_agent's, by
// its thread, or a list_agents', by its path. A status that holds neither a text
// nor null, of one still at work or stopped, is none.
func toldResults(head []byte) map[string]delivery {
	_, quoted, ok := bytes.Cut(head, resultOutput)
	if !ok {
		return nil
	}
	text := unquoted(quoted).text
	statuses := resultWaited
	switch {
	case strings.HasPrefix(text, `{"agents":[`):
		statuses = resultListed
	case !strings.HasPrefix(text, `{"status":{`):
		return nil
	}
	got := map[string]delivery{}
	for _, m := range statuses.FindAllStringSubmatchIndex(text, -1) {
		d := delivery{status: text[m[4]:m[5]]}
		if m[6] >= 0 {
			d = deliveryOf(d.status, unquoted([]byte(text[m[1]:])))
		}
		got[text[m[2]:m[3]]] = d
	}
	return got
}
