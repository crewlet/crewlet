package mailread

import (
	"slices"
	"strings"
)

// reader reads one message, and gathers what is in it and what is odd about it.
type reader struct {
	broken Reason
	signs  map[SignKind]*Sign

	// What was taken of the message so far:
	parts     int // its parts, those of nested messages with them
	unwrapped int // the bytes of the messages that were sent encoded in it
	members   int // the files in its archives
	locals    int // the names that stand before those files
	unpacked  int // and the bytes of them
	hidden    int // the bytes of hidden text that the copy has

	allowance     // what may still be read of its pages and texts,
	work      int // of its documents ([maxWork]),
	room      int // and the bytes of text that the copy may have of them

	files []File
	about []string // what the copy says about each

	// addresses are where the links of the message lead. A line of a text names one by its
	// place here, which places knows.
	addresses []string
	places    map[string]int

	sections []section // the texts of the messages and of the files
	earlier  []section // what they quote
	left     int       // how many bytes of text were not read
}

// allowance is what may still be read of the pages and texts of a message, all of them together.
type allowance struct {
	page  int // bytes
	tags  int // tags and texts between them
	steps int // comparisons of an element with a rule of a style sheet
}

func newReader() *reader {
	return &reader{
		signs: map[SignKind]*Sign{}, places: map[string]int{},
		allowance: allowance{page: maxPage, tags: maxTags, steps: maxSteps},
		work:      maxWork, room: MaxText,
	}
}

// Read takes a message apart: message is what came over SMTP, its lines ended by CRLF. It
// always returns, whatever stands in it, and what it returns passes [Message.Validate].
func Read(message []byte) Message { return newReader().read(message) }

func (r *reader) read(message []byte) Message {
	p := r.message(message, 0)
	if r.broken != "" {
		return Message{Broken: r.broken}
	}
	head, subjects := r.headerOf(p.header)
	r.letter(p, 0)
	if r.broken != "" {
		return Message{Broken: r.broken}
	}
	return Message{Text: r.copy(subjects), Header: head, Files: r.files, Notice: r.notice(p), Signs: r.found()}
}

// fail makes the message one that can't be read. The first reason stands.
func (r *reader) fail(reason Reason) {
	if r.broken == "" {
		r.broken = reason
	}
}

// sign counts something odd, count times. The first example of it that says anything is
// the one that is kept.
func (r *reader) sign(kind SignKind, count int, example string) {
	if count == 0 {
		return
	}
	s := r.signs[kind]
	if s == nil {
		s = &Sign{Kind: kind}
		r.signs[kind] = s
	}
	s.Count += count
	if s.Example == "" {
		s.Example = cut(strings.TrimSpace(example), maxExample)
	}
}

// found are the signs in the order of their kinds.
func (r *reader) found() (signs []Sign) {
	for _, kind := range signKinds {
		if s := r.signs[kind]; s != nil {
			signs = append(signs, *s)
		}
	}
	return slices.Clip(signs)
}
