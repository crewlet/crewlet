package mailproof

import (
	"strings"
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
		Sender:  another(writer, h.All("Sender")...),
		ReplyTo: another(writer, h.All("Reply-To")...),
	}, ""
}

// another is the first address on lines that is not the writer's, wherever it stands: in a
// name, in a comment, before a group, in wide letters or in an encoded word. The lines are
// searched, not read, since one that is broken is shown to a person all the same.
func another(writer mailtext.Address, lines ...string) mailtext.Address {
	for _, line := range lines {
		text := visible(norm.NFKC.String(mailtext.Words(line)))
		// What is left between these may stand in an address (RFC 5322 section 3.2.3).
		for word := range strings.FieldsFuncSeq(text, func(r rune) bool {
			return r > '~' || r <= ' ' || strings.ContainsRune(`()<>[]:;\,"`, r)
		}) {
			if strings.EqualFold(word, writer.String()) {
				continue
			}
			// So may a quote or a bracket that somebody put around it.
			bare := strings.TrimFunc(word, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
			if a, err := mailtext.ParseAddress(bare); err == nil && a.Key() != writer.Key() {
				return a
			}
		}
	}
	return mailtext.Address{}
}

// visible is text without the characters that nobody sees, which can hide words from a
// person and show them to a program: those Unicode calls default ignorable, among them
// the ones without width, the tag letters and the turns of direction. It is on one line.
func visible(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp):
			return ' '
		case unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point):
			return -1
		}
		return r
	}, text))
}
