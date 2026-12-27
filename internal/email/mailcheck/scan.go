package mailcheck

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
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
