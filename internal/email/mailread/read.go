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
	decoded   int // the bytes of the parts that hold no others
	unwrapped int // and of the messages that were sent encoded in it
	members   int // the files in its archives
	unpacked  int // and the bytes of them
	hidden    int // the bytes of hidden text that the copy has

	// What may still be read of its pages and texts:
	page  int // bytes
	tags  int // tags and texts between them
	steps int // comparisons of an element with a rule of a style sheet

	files []File
	about []string         // what the copy says about each
	texts map[[32]byte]int // which of them has a text, by its SHA-256

	// addresses are where the links of the message lead. A line of a text names one by its
	// place here, which places knows.
	addresses []string
	places    map[string]int

	sections []section // the texts of the messages and of the files
	earlier  []section // what they quote
	left     int       // how many bytes of text were not read
}

func newReader() *reader {
	return &reader{
		signs: map[SignKind]*Sign{}, texts: map[[32]byte]int{}, places: map[string]int{},
		page: maxPage, tags: maxTags, steps: maxSteps,
	}
}

// Read takes a message apart: message is what came over SMTP, its lines ended by CRLF. It
// always returns, whatever stands in it, and what it returns passes [Message.Validate].
func Read(message []byte) Message {
	r := newReader()
	p := r.message(message, 0)
	if r.broken != "" {
		return Message{Broken: r.broken}
	}
	head, subjects := r.headerOf(p.header)
	r.letter(p, 0)
	if r.broken != "" {
		return Message{Broken: r.broken}
	}
	return Message{Text: r.copy(subjects), Header: head, Files: r.files, Signs: r.found()}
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
