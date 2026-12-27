package smtptalk

import (
	"strconv"
	"strings"
)

// replyLine makes one line of an answer. The text is words of ours and of the door's,
// and is held to one line all the same: a line end in it would be a second answer, and
// every answer behind it would be taken for the one to an earlier question.
func replyLine(code int, enhanced, text string) []byte {
	line := strconv.Itoa(code)
	if enhanced != "" {
		line += " " + enhanced
	}
	return []byte(strings.TrimRight(clean(line+" "+text, maxReply-2), " ") + "\r\n")
}

// clean is the first characters of a text, in printable ASCII: a control character is
// a space, and any other one a question mark.
func clean(text string, most int) string {
	var out strings.Builder
	for _, char := range text {
		if out.Len() == most {
			break
		}
		switch {
		case char < ' ' || char == 0x7f:
			out.WriteByte(' ')
		case char > '~':
			out.WriteByte('?')
		default:
			out.WriteByte(byte(char))
		}
	}
	return out.String()
}

// printable reports whether a text is printable ASCII and nothing else.
func printable(text string) bool {
	for i := range len(text) {
		if text[i] < ' ' || text[i] > '~' {
			return false
		}
	}
	return true
}

// cutEnhanced takes an enhanced code (RFC 3463) off the front of a text. One of
// another class than the answer's own code is no code: RFC 2034 section 4 has the two agree.
func cutEnhanced(code int, text string) (enhanced, rest string) {
	word, rest, _ := strings.Cut(text, " ")
	class, tail, _ := strings.Cut(word, ".")
	subject, detail, _ := strings.Cut(tail, ".")
	if class != strconv.Itoa(code/100) || !shortNumber(subject) || !shortNumber(detail) {
		return "", text
	}
	return word, rest
}

// shortNumber reports whether a text is one to three digits.
func shortNumber(text string) bool {
	return len(text) >= 1 && len(text) <= 3 && strings.Trim(text, "0123456789") == ""
}
