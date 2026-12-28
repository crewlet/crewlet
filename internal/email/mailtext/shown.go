package mailtext

import (
	"html"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Shown is what a program answered as a person would read it, or its words, numbers and links
// were not found: without the escapes of JSON, three deep, since one answer often stands in
// another, and without the entities and tags of a page. The links in its tags come back beside
// it.
func Shown(answer string) (text string, linked []Link) {
	for range 3 {
		bare := unescaped(answer)
		if bare == answer {
			break
		}
		answer = bare
	}
	return tag().ReplaceAllStringFunc(html.UnescapeString(answer), func(t string) string {
		linked = append(linked, Links(t)...)
		return " "
	}), linked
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

// IsUnseen is whether a sign takes no room where a text is shown, so that it can part a word
// that a person reads whole, or carry one past everybody's eyes. The soft hyphen is the first of
// them in Unicode. The signs around a number in Arabic have their category, and do show.
func IsUnseen(c rune) bool {
	return c >= 0xad && unicode.In(c, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) &&
		!unicode.Is(unicode.Prepended_Concatenation_Mark, c)
}

// IsNeeded is whether an unseen sign has a use behind another one: a joiner in an emoji or
// between letters from Arabic on, and the sign for how to draw what stands before it behind a
// symbol, or one of the few emoji that are none.
func IsNeeded(before, c rune) bool {
	switch c {
	case '\u200c', '\u200d':
		return 0x0600 <= before && before < 0x2000 || unicode.IsSymbol(before) || before == '\ufe0f'
	case '\ufe0e', '\ufe0f':
		return unicode.IsSymbol(before) || strings.ContainsRune("0123456789#*\u203c\u2049\u2139\u3030", before)
	}
	return false
}

// WithoutUnseen is text without the signs that nobody sees and nothing needs, and with a sign that
// says so for what is no character in it. They could carry past everybody's eyes what an agent
// knows.
func WithoutUnseen(text string) string {
	var before rune
	return strings.Map(func(c rune) rune {
		needless := IsUnseen(c) && !IsNeeded(before, c)
		if before = c; needless {
			return -1
		}
		return c
	}, strings.ToValidUTF8(text, string(utf8.RuneError)))
}

// MaxSubject is how many bytes of a subject the engine keeps and sends: a quarter of what a header
// line may hold (RFC 5322 section 2.1.1), and more than a mail program shows.
const MaxSubject = 255

// OneLine is text as the engine writes it into a header line: [WithoutUnseen], and with one blank for
// each line end, control character and run of blanks.
func OneLine(text string) string {
	return strings.Join(strings.FieldsFunc(WithoutUnseen(text), func(c rune) bool {
		return unicode.IsSpace(c) || unicode.IsControl(c)
	}), " ")
}
