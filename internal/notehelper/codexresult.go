package main

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// A SUB-AGENT'S RESULT IS MATCHED BY ITS TEXT, never by its instant: Codex
// 0.171.0 writes a notification as its tool call returns, so a child re-tasked
// in the same response finished its second task before the notification of
// its first was written (measured), and a resumed child gets a fresh one. So
// a delivery (a notification, a wait_agent's output) is read with the text it
// carried, and a child is delivered where one carried its newest task's
// last_agent_message ([rolloutRead.delivered]). Both are JSON strings, a
// notification's and an output's inside another, decoded to their text as far
// as a line's head ([rolloutHead]) holds them.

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
	resultOutput      = []byte(`"output":"`)
	// resultNotified and resultWaited open a status's text in a notification
	// and a wait_agent's output, each decoded once: {"agent_path":"<thread>",
	// "status":{"completed":"<text>"}} and {"status":{"<thread>":{…}}}.
	resultNotified = regexp.MustCompile(`"agent_path":"([0-9A-Za-z-]+)","status":(?:\{"([a-z_]+)":(?:(")|null))?`)
	resultWaited   = regexp.MustCompile(`"([0-9A-Za-z-]+)":\{"([a-z_]+)":(?:(")|null)`)
)

// taskEnd is how a task_complete line says its task ended (measured on
// 0.171.0): on a result's text; on none, empty (`"last_agent_message":null`)
// or failed (null beside an `"error":{…}`); or unread (none in its head).
type taskEnd int

const (
	endUnread taskEnd = iota
	endText
	endEmpty
	endFailed
)

// lastMessage is the text a task_complete line says its task ended on, and
// how it ended ([taskEnd]).
func lastMessage(head []byte) (carried, taskEnd) {
	switch {
	case bytes.Contains(head, resultNullMessage) && bytes.Contains(head, resultError):
		return carried{}, endFailed
	case bytes.Contains(head, resultNullMessage):
		return carried{}, endEmpty
	}
	at := bytes.Index(head, resultLastMessage)
	if at < 0 {
		return carried{}, endUnread
	}
	return unquoted(head[at+len(resultLastMessage):]), endText
}

// statusCompleted and statusErrored are the statuses a delivery of a task's
// end carries: a result's text or none (null, an empty answer), or an error.
const (
	statusCompleted = "completed"
	statusErrored   = "errored"
)

// notifiedResult is the child a notification line carried, its status and
// its result: none (no text) where the status holds no string, null or a
// closed child's.
func notifiedResult(head []byte) (string, string, carried, bool, bool) {
	at := bytes.Index(head, rolloutNotified)
	if at < 0 {
		return "", "", carried{}, false, false
	}
	text := unquoted(head[at:]).text
	m := resultNotified.FindStringSubmatchIndex(text)
	switch {
	case m == nil:
		return "", "", carried{}, false, false
	case m[4] < 0:
		return text[m[2]:m[3]], "", carried{}, false, true
	case m[6] < 0:
		return text[m[2]:m[3]], text[m[4]:m[5]], carried{}, false, true
	}
	return text[m[2]:m[3]], text[m[4]:m[5]], unquoted([]byte(text[m[1]:])), true, true
}

// waited is a child's status and result a wait_agent's output carried, and
// whether it carried a text (not null).
type waited struct {
	status string
	result carried
	text   bool
}

// waitedResults is each child's status and result a wait_agent's output
// line carried.
func waitedResults(head []byte) map[string]waited {
	at := bytes.Index(head, resultOutput)
	if at < 0 {
		return nil
	}
	text := unquoted(head[at+len(resultOutput):]).text
	if !strings.HasPrefix(text, `{"status":{`) {
		return nil
	}
	got := map[string]waited{}
	for _, m := range resultWaited.FindAllStringSubmatchIndex(text, -1) {
		w := waited{status: text[m[4]:m[5]]}
		if m[6] >= 0 {
			w.result, w.text = unquoted([]byte(text[m[1]:])), true
		}
		got[text[m[2]:m[3]]] = w
	}
	return got
}
