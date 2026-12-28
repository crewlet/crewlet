package mailout

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// How long a line may be, without its CRLF.
const (
	// maxLine is what a line should keep to (RFC 5322 section 2.1.1).
	maxLine = 78
	// maxEncoded is what one with an encoded word in it has to (RFC 2047 section 2), and
	// one in quoted-printable (RFC 2045 section 6.7).
	maxEncoded = 76
	// maxWord is what an encoded word may have by itself (RFC 2047 section 2).
	maxWord = 75
)

// unstructured is text, which is on one line, as the value of the header line called name.
func unstructured(name, text string) string {
	if !isPlain(text) {
		return encoded(name, text)
	}
	return strings.TrimPrefix(fold(name+": "+text), name+": ")
}

// mailbox is an address with the name that somebody has beside it, as the value of the
// header line called name.
func mailbox(name, called string, address mailtext.Address) string {
	shown := `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(called) + `"`
	if !isPlain(called) || len(name+": "+shown) > maxLine {
		shown = encoded(name, called)
	}
	last := name + ": " + shown
	last = last[strings.LastIndexByte(last, '\n')+1:]
	gap := " "
	if len(last+gap+"<>"+address.String()) > maxEncoded {
		gap = "\r\n "
	}
	return shown + gap + "<" + address.String() + ">"
}

// isPlain is whether text can stand on a header line as it is: its signs are visible ASCII
// and blanks, and a reader would not take a part of it for an encoded word. One that is
// decoded says something else to the receiver than the check has read.
func isPlain(text string) bool {
	return !strings.Contains(text, "=?") && !strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' })
}

// encoded is text in encoded words (RFC 2047), each on a line of its own and with whole
// characters in it. The first one stands behind the name of the header line. The standard
// library's encoder knows no lines, and leaves a text of plain signs as it is, also one that
// looks like an encoded word.
func encoded(name, text string) string {
	const begin, end = "=?utf-8?q?", "?="
	var out strings.Builder
	out.WriteString(begin)
	room := min(maxWord, maxEncoded-len(name+": ")) - len(begin+end)
	for _, r := range text {
		sign := string(r)
		switch {
		case r == ' ':
			sign = "_"
		case (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9'):
			sign = escaped(sign) // so it can stand before an address too (section 5, rule 3)
		}
		if len(sign) > room {
			out.WriteString(end + "\r\n " + begin)
			room = maxWord - len(begin+end)
		}
		out.WriteString(sign)
		room -= len(sign)
	}
	return out.String() + end
}

// fold breaks a header line at its blanks, so that a line is longer than it should be only
// where a word is. Whoever puts it together again has the same line.
func fold(line string) string {
	var out strings.Builder
	at := 0
	for i, word := range strings.Split(line, " ") {
		switch {
		case i == 0:
		case i == 1 || at+len(" "+word) <= maxLine: // something stands behind the name at once
			out.WriteString(" ")
			at++
		default:
			out.WriteString("\r\n ")
			at = 1
		}
		out.WriteString(word)
		at += len(word)
	}
	return out.String()
}

// quotedPrintable writes text (RFC 2045 section 6.7). Each LF ends a line, and no line gets
// longer than it may.
func quotedPrintable(out *strings.Builder, text string) {
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		for at := 0; line != ""; {
			sign, size := printable(line, at == 0)
			if at+len(sign) >= maxEncoded { // the = that says that the line goes on takes one
				out.WriteString("=\r\n")
				at = 0
				continue
			}
			out.WriteString(sign)
			at, line = at+len(sign), line[size:]
		}
		out.WriteString("\r\n")
	}
}

// printable is the first character of rest, which has size bytes, as quoted-printable has
// it. A dot and "From " are encoded where a line begins with them, since some servers
// change such a line (RFC 2049 section 3, rule 8). The standard library's writer lets both
// stand.
func printable(rest string, begins bool) (sign string, size int) {
	r, size := utf8.DecodeRuneInString(rest)
	sign = rest[:size]
	blank := r == ' ' || r == '\t'
	if r == '=' || r > '~' || r < ' ' && !blank || blank && size == len(rest) ||
		begins && (r == '.' || strings.HasPrefix(rest, "From ")) {
		return escaped(sign), size
	}
	return sign, size
}

// escaped is each byte of text as both encodings write one that can't stand there itself.
func escaped(text string) string {
	var out strings.Builder
	for i := range len(text) {
		fmt.Fprintf(&out, "=%02X", text[i])
	}
	return out.String()
}
