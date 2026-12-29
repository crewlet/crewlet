package mailtext

import (
	"slices"
	"strings"
)

// Failure is what a status code says of an email that did not arrive. The list is closed, so
// that whoever is told of it reads the engine's words and never a mail server's.
type Failure string

// The failures.
const (
	// NoSuchAddress is an address that nobody has, so no agent writes there first any more.
	NoSuchAddress Failure = "no_such_address"
	// InboxFull is an inbox without room for more.
	InboxFull Failure = "inbox_full"
	// RefusedAsSpam is an email that the other side takes for spam, or that another rule of
	// its own is against: most servers say both with one code.
	RefusedAsSpam Failure = "refused_as_spam"
	// Unsaid is every other code, and none.
	Unsaid Failure = "unsaid"
)

// Failures is every [Failure].
var Failures = []Failure{NoSuchAddress, InboxFull, RefusedAsSpam, Unsaid}

// Valid reports one of [Failures].
func (f Failure) Valid() bool { return slices.Contains(Failures, f) }

// CutStatus takes a status code (RFC 3463), such as 5.1.1, off the front of a text, with the
// space behind it. Where none stands there the code is empty and the text stays whole.
func CutStatus(text string) (code, rest string) {
	word, rest, _ := strings.Cut(text, " ")
	class, tail, _ := strings.Cut(word, ".")
	subject, detail, _ := strings.Cut(tail, ".")
	if len(class) != 1 || !shortNumber(class) || !shortNumber(subject) || !shortNumber(detail) {
		return "", text
	}
	return word, rest
}

// shortNumber reports whether a text is one to three digits, which is what RFC 3463 has
// between two dots.
func shortNumber(text string) bool {
	return len(text) >= 1 && len(text) <= 3 && strings.Trim(text, "0123456789") == ""
}

// FailureOf is what a status code says of an email that did not arrive.
func FailureOf(code string) Failure {
	switch code {
	case "5.1.1", // no such mailbox
		"5.1.2",  // no such domain
		"5.1.3",  // no such address can be
		"5.1.6",  // moved, nobody knows where to
		"5.1.10": // the domain takes no mail at all (RFC 7505)
		return NoSuchAddress
	case "5.2.2", "4.2.2": // the second one where a server tried until it gave up
		return InboxFull
	}
	// Only the ones for good: a 4.7 is mostly a server that wants an email brought again.
	if strings.HasPrefix(code, "5.7.") {
		return RefusedAsSpam
	}
	return Unsaid
}
