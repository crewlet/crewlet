package mailproof

import (
	"regexp"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/textcut"
)

// maxName is how much of a writer's name is handed on: as much as an address may take,
// which is enough for a name and too little for a letter.
const maxName = 254

// readWriter is what a message's header says of who wrote it: a result with the writer and
// with whoever else a reader may take for him, or one of the reasons there is no writer.
func readWriter(h mailtext.Header) (Result, Reason) {
	lines := h.All("From")
	if len(lines) == 0 {
		return Result{}, ReasonNoFrom
	}
	if len(lines) > 1 {
		return Result{}, ReasonSeveralFrom
	}
	list, err := mailtext.ParseAddresses(lines[0])
	switch {
	case err != nil:
		return Result{}, ReasonBrokenFrom
	case len(list) == 0:
		return Result{}, ReasonNoFrom
	case len(list) > 1:
		return Result{}, ReasonSeveralWriters
	}
	writer := list[0].Address
	return Result{
		Writer:  writer,
		Name:    textcut.Within(visible(list[0].Name), maxName),
		Shown:   another(writer, list[0].Name, lines[0]),
		Sender:  another(writer, addresses(h.All("Sender"))...),
		ReplyTo: another(writer, addresses(h.All("Reply-To"))...),
	}, ""
}

// addresses is what lines of addresses hold: the ones that a mail program reads there,
// quotes and all, and then each line as it stands, since it may be none that can be read.
func addresses(lines []string) (texts []string) {
	for _, line := range lines {
		list, _ := mailtext.ParseAddresses(line)
		for _, a := range list {
			texts = append(texts, a.Address.String())
		}
		texts = append(texts, line)
	}
	return texts
}

// written is an address as it is written in a text: a name without quotes (RFC 5322 section
// 3.2.3), an @, and labels with dots between them, of which the last begins with a letter.
var written = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(atom + `(?:\.` + atom + `)*@(?:[0-9A-Za-z]` + label + `\.)+[A-Za-z]` + label)
})

const (
	atom  = `[0-9A-Za-z!#$%&'*+/=?^_\x60{|}~-]+`
	label = `(?:[0-9A-Za-z-]{0,61}[0-9A-Za-z])?` // behind its first letter or digit, 63 in all
)

// another is the first address in texts that is not the writer's, wherever it is written
// out: in a name, in a comment, before a group, in wide letters or in an encoded word. What
// stands around it does not matter, since a person reads the one in "boss@example.org's
// office" too.
func another(writer mailtext.Address, texts ...string) mailtext.Address {
	for _, text := range texts {
		for _, word := range written().FindAllString(visible(norm.NFKC.String(mailtext.Words(text))), -1) {
			if strings.EqualFold(word, writer.String()) {
				continue
			}
			// A sign ahead of it may belong to it, and so may a quote or a bracket that
			// somebody put around it. Where more has grown onto it than an address can
			// hold, it is as much as one can.
			word = word[max(strings.IndexByte(word, '@')-mailtext.MaxLocal, 0):]
			word = strings.TrimLeftFunc(word, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
			word = written().FindString(word[:min(len(word), maxName)])
			if a, err := mailtext.ParseAddress(word); err == nil && a.Key() != writer.Key() {
				return a
			}
		}
	}
	return mailtext.Address{}
}

// visible is text without the characters that nobody sees, which can hide words from a
// person and show them to a program: those Unicode calls default ignorable, among them
// the ones without width, the tag letters and the turns of direction. It is on one line.
// The signs that stand around the engine's own remarks in a copy of an email, and those that
// look like them, are square brackets, as they are in such a copy (internal/email/mailread).
func visible(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\u27e6' || r == '\u301a':
			return '['
		case r == '\u27e7' || r == '\u301b':
			return ']'
		case unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp):
			return ' '
		case unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point):
			return -1
		}
		return r
	}, text))
}
