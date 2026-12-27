package mailcheck

import (
	"html"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// The signs around a remark of the engine's in a text, those of a reading copy. A text that
// has one, or one that looks like it, has a square bracket there ([plain]).
const (
	markOpen = "\u27e6"
	markShut = "\u27e7"
)

// plain is a text as a question has it. There is no remark in it, since every remark there is
// the engine's, and no control character, which some models refuse a question for. What nobody
// sees is gone too, since it parts a word, a price or a host that a person reads whole.
func plain(text string) string {
	return strings.Map(func(c rune) rune {
		switch {
		case c == '\u27e6' || c == '\u301a':
			return '['
		case c == '\u27e7' || c == '\u301b':
			return ']'
		case isUnseen(c):
			return -1
		case unicode.IsControl(c) && c != '\n' && c != '\t':
			return ' '
		}
		return c
	}, strings.ToValidUTF8(text, "\ufffd"))
}

// isUnseen is whether a sign takes no room where a text is shown. The soft hyphen is the first
// of them in Unicode.
func isUnseen(c rune) bool {
	return c >= 0xad && unicode.In(c, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// unseenIn is how many signs of a text nobody sees, and what those say that are letters: a
// model reads Unicode's tag letters, and no program shows them. What an emoji needs, or an
// alphabet whose letters change where they touch, is not counted.
func unseenIn(text string) (count int, said string) {
	var letters strings.Builder
	var before rune
	for _, c := range text {
		if isUnseen(c) && !isNeeded(before, c) {
			count++
			if letter := c - 0xe0000; ' ' <= letter && letter <= '~' {
				letters.WriteRune(letter)
			}
		}
		before = c
	}
	return count, letters.String()
}

// isNeeded is whether an unseen sign has a use behind another one: a joiner in an emoji or
// between letters from Arabic on, and the sign for how to draw what stands before it behind a
// symbol, or one of the few emoji that are none.
func isNeeded(before, c rune) bool {
	switch c {
	case '\u200c', '\u200d':
		return 0x0600 <= before && before < 0x2000 || unicode.IsSymbol(before) || before == '\ufe0f'
	case '\ufe0e', '\ufe0f':
		return unicode.IsSymbol(before) || strings.ContainsRune("0123456789#*\u203c\u2049\u2139\u3030", before)
	}
	return false
}

// escape is a character as JSON writes it. Many a program writes all of them so that are
// not ASCII, a currency sign among them, and some every slash of an address.
var escape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}(?:\\u[dD][c-fC-F][0-9a-fA-F]{2})?)`)
})

// tag is a tag of a page, and no address in such brackets, as in "Tom <tom@example.com>".
var tag = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)</?[a-z][a-z0-9:-]*(?:\s[^<>]*)?/?>`)
})

// legible is what a tool answered as a person would read it, or its words, numbers and links
// were not found: without the escapes of JSON, three deep, since one answer often stands in
// another, and without the entities and tags of a page. The links in its tags come back beside
// it.
func legible(text string) (shown string, linked []mailtext.Link) {
	for range 3 {
		bare := unescaped(text)
		if bare == text {
			break
		}
		text = bare
	}
	text = tag().ReplaceAllStringFunc(html.UnescapeString(text), func(t string) string {
		linked = append(linked, mailtext.Links(t)...)
		return " "
	})
	return plain(text), linked
}

// unescaped is a text with the characters in it that JSON hides.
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
