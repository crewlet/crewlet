package mailcheck

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"
	"golang.org/x/text/unicode/norm"
)

// The signs around a remark of the engine's in a text, those of a reading copy. A text that
// has one, or one that looks like it, has a square bracket there ([plain]).
const (
	markOpen = "\u27e6"
	markShut = "\u27e7"
)

// plain is a text as a question has it: without a remark in it, since every remark there is
// the engine's, and without control characters, which some models refuse a question for.
func plain(text string) string {
	return strings.Map(func(c rune) rune {
		switch {
		case c == '\u27e6' || c == '\u301a':
			return '['
		case c == '\u27e7' || c == '\u301b':
			return ']'
		case unicode.IsControl(c) && c != '\n' && c != '\t':
			return ' '
		}
		return c
	}, strings.ToValidUTF8(text, "\ufffd"))
}

// escape is a character as JSON writes it. Many a program writes all of them so that are
// not ASCII, a currency sign among them, and some every slash of an address.
var escape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}(?:\\u[dD][c-fC-F][0-9a-fA-F]{2})?)`)
})

// unescaped is what a tool answered, with the characters there that JSON hides.
func unescaped(text string) string {
	if !strings.Contains(text, `\`) {
		return text
	}
	return escape().ReplaceAllStringFunc(text, func(e string) string {
		switch e[1] {
		case 'n', 'r':
			return "\n"
		case 'b', 'f', 't':
			return " "
		case 'u':
			var units []uint16
			for _, hex := range strings.Split(e[2:], `\u`) {
				unit, _ := strconv.ParseUint(hex, 16, 16) // four hex digits, by the pattern
				units = append(units, uint16(unit))
			}
			return string(utf16.Decode(units))
		}
		return e[1:]
	})
}

// span is a part of a text.
type span struct{ from, to int }

// link is an address in a text, on the web or of email.
type link struct {
	span
	key string // what two spellings of one address have in common
}

// links are the addresses in a text that a program makes a link of, with a scheme before
// them or without.
func links(text string) []link {
	var found []link
	for at := 0; at < len(text); {
		n := strings.IndexFunc(text[at:], endsAddress)
		if n < 0 {
			n = len(text) - at
		}
		if l, ok := linkIn(text[at : at+n]); ok {
			l.from, l.to = l.from+at, l.to+at
			found = append(found, l)
		}
		at += n
		_, size := utf8.DecodeRuneInString(text[at:])
		at += size
	}
	return found
}

// endsAddress is whether a character stands in no address: the ones that RFC 3986 leaves
// out (section 2), and quotes, brackets and stops of every other script.
func endsAddress(c rune) bool {
	switch c {
	case '"', '<', '>', '\\', '^', '`', '{', '|', '}':
		return true
	}
	return c <= ' ' || c >= utf8.RuneSelf && !unicode.IsLetter(c) && !unicode.IsMark(c) && !unicode.IsDigit(c)
}

// linkIn is the address in a run of signs without a space, if there is one.
func linkIn(run string) (link, bool) {
	scheme := strings.Index(run, "://")
	if scheme < 0 && strings.IndexByte(run, '.') < 0 {
		return link{}, false
	}
	from, begin := len(run)-len(strings.TrimLeft(run, "([*_~'.,:;!?-")), 0
	if scheme >= 0 {
		for from = scheme; from > 0 && isPlainLetter(run[from-1]); from-- {
		}
		begin = scheme + len("://")
	} else if begin = from; len(run)-from > len("mailto:") && strings.EqualFold(run[from:from+len("mailto:")], "mailto:") {
		begin += len("mailto:")
	}
	to := trimmed(run, begin)
	address := run[begin:to]
	end := strings.IndexAny(address+"/", "/?#")
	if scheme < 0 {
		host, _, _ := strings.Cut(address[strings.LastIndexByte(address[:end], '@')+1:end], ":")
		if !isHost(host) {
			return link{}, false
		}
	} else if from == scheme || address == "" {
		return link{}, false
	}
	// The name of a host is the same in capitals, and what stands behind it is not.
	key := strings.TrimPrefix(strings.ToLower(address[:end]), "www.") + strings.TrimRight(address[end:], "/")
	return link{span: span{from, to}, key: norm.NFKC.String(key)}, true
}

// trimmed is where the address ends that begins at a place of a run. A stop behind it is the
// sentence's, and so is a bracket that it does not open.
func trimmed(run string, begin int) int {
	address := run[begin:]
	round := strings.Count(address, ")") - strings.Count(address, "(")
	square := strings.Count(address, "]") - strings.Count(address, "[")
	to := len(run)
	for ; to > begin; to-- {
		switch c := run[to-1]; {
		case c == ')' && round > 0:
			round--
		case c == ']' && square > 0:
			square--
		case strings.IndexByte(".,:;!?*_~'", c) < 0:
			return to
		}
	}
	return to
}

// isHost is whether a word reads as the name of a host: names with dots between them, and
// behind the last one an ending that there is. "3.50", "e.g" and "here.It" have none.
func isHost(name string) bool {
	dot := strings.LastIndexByte(name, '.')
	if dot < 0 || strings.Contains("."+name+".", "..") || unicode.IsUpper(rune(name[dot+1])) && name != strings.ToUpper(name) ||
		strings.ContainsFunc(name, func(c rune) bool {
			return c != '.' && c != '-' && !unicode.IsLetter(c) && !unicode.IsMark(c) && !unicode.IsDigit(c)
		}) {
		return false
	}
	ending, known := publicsuffix.PublicSuffix(strings.ToLower(name))
	return known || strings.Contains(ending, ".")
}

func isPlainLetter(c byte) bool { return 'a' <= c|0x20 && c|0x20 <= 'z' }
