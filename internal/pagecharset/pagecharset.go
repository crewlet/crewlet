// Package pagecharset reads a page as browsers do where its character set is in question. It says
// which set the page is in ([Find]), and what the bytes stand for in that set ([Decode]).
//
// It is for the pages and texts of an email (internal/email/mailread, internal/email/mailtext) and
// for what an agent opens (internal/research). ONE READER, because in another set a page has other
// words: two bytes that end a comment in one are a letter in the next, and a person sees what an
// agent or a check of the email was never told.
//
// BY WHAT CHROMIUM DOES, where that is more or less than HTML's standard says (section 13.2.3.2).
// It looks for a <meta> further into a page, and skips one that is quoted in a script. Where browsers
// guess from the letters of a page, each in its own way, nobody can say what a person sees, and
// [Reading.Named] tells that.
//
// A leaf over internal/pagetokens, golang.org/x/net and golang.org/x/text.
package pagecharset

import (
	"bytes"
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/htmlindex"
)

// blanks are those of HTML.
const blanks = " \t\r\n\f"

// Known is what the Encoding Standard calls the character set that browsers know by a name, or
// nothing where they know none, or show nothing of a page in it.
func Known(name string) string {
	name = strings.Trim(name, blanks)
	if strings.ContainsFunc(name, func(c rune) bool { return c <= ' ' || c > '~' }) {
		return "" // where the library would forgive more blanks than HTML has, and the sign for kelvin for a k
	}
	known, err := htmlindex.Get(name)
	if err != nil || known == encoding.Replacement {
		return ""
	}
	set, _ := htmlindex.Name(known)
	return set
}

// A Reading is in which character set a page is read, and what speaks against it.
type Reading struct {
	// Set is the one that browsers read the page in, as [Known] gives it. Where they only guess it
	// is the most likely one.
	Set string
	// Named is whether the set is named where every browser looks for it.
	Named bool
	// Other is the first name, of the page's header or in the page, that stands for another set by
	// which the page would read otherwise, or for none that browsers read. They don't go by it, but
	// another program may. UTF-8 and windows-1252 are as good as one here: in both of them each sign
	// of ASCII is itself.
	Other string
}

// Find says how browsers read a page whose header names the character set header, or none. What is
// beside the page counts for more than what it says itself ([given]), and its <meta> elements
// ([names]) for more than an XML declaration ([declared]).
//
// A page that says windows-1252 and is valid UTF-8 is read as that, though browsers don't. Many a
// program writes so, and it only spares the page's letters.
func Find(header string, page []byte) Reading {
	r := Reading{Set: given(header, page)}
	r.Named = r.Set != ""
	type word struct{ name, set string }
	var others []word // the first name for each other set, and the first that stands for none
	hear := func(name, set string, counts bool) {
		if counts && set != "" && !r.Named {
			r.Set, r.Named = set, true
		} else if !slices.ContainsFunc(others, func(w word) bool { return w.set == set }) {
			others = append(others, word{name, set})
		}
	}
	if header = strings.Trim(header, blanks); header != "" {
		hear(header, Known(header), false)
	}
	if !r.Named {
		for name, early := range names(page) {
			hear(name, inPage(name), early)
		}
		if name := declared(page); name != "" {
			hear(name, inPage(name), true)
		}
		if !r.Named {
			// A name that stands too late is most likely right all the same. In iso-2022-jp the
			// signs of ASCII are letters, and no browser guesses that one.
			late := slices.IndexFunc(others, func(w word) bool { return w.set != "" && w.set != "iso-2022-jp" })
			if r.Set = guess(page); r.Set != "utf-8" && late >= 0 {
				r.Set = others[late].set
			}
		}
		if r.Set == "windows-1252" && utf8.Valid(page) {
			r.Set = "utf-8"
		}
	}
	isAlike := len(others) > 0 && isPlain(page)
	asGood := []string{r.Set}
	if r.Set == "utf-8" || r.Set == "windows-1252" {
		asGood = []string{"utf-8", "windows-1252"}
	}
	for _, w := range others {
		if w.set == "" || !isAlike && !slices.Contains(asGood, w.set) {
			r.Other = w.name
			break
		}
	}
	return r
}

// FindText is the character set that a text is in whose header names the set header, or none. In
// what is no page a <meta> is a quote of one.
func FindText(header string, text []byte) string {
	return cmp.Or(given(header, text), inPage(declared(text)), guess(text))
}

// given is the character set of a text by what counts for more than its words: a mark of the byte
// order at its start, the name in its header, and that it begins like an XML declaration in UTF-16.
func given(header string, text []byte) string {
	begins := func(with string) bool { return bytes.HasPrefix(text, []byte(with)) }
	switch {
	case begins("\xef\xbb\xbf"):
		return "utf-8"
	case begins("\xfe\xff"):
		return "utf-16be"
	case begins("\xff\xfe"):
		return "utf-16le"
	case Known(header) != "":
		return Known(header)
	case begins("\x00<\x00?\x00x"):
		return "utf-16be"
	case begins("<\x00?\x00x\x00"):
		return "utf-16le"
	}
	return ""
}

// inPage is the character set that a page is in which calls it name itself. Two of them stand for
// another one there: who can read the name does not read UTF-16, and x-user-defined has no letters.
func inPage(name string) string {
	switch set := Known(name); set {
	case "utf-16be", "utf-16le":
		return "utf-8"
	case "x-user-defined":
		return "windows-1252"
	default:
		return set
	}
}

// declared is the name that an XML declaration has for the character set, or nothing. It is one at
// the very first byte alone, and browsers go by it in a page too.
func declared(text []byte) string {
	if !bytes.HasPrefix(text, []byte("<?xml")) {
		return ""
	}
	line, _, ends := bytes.Cut(text, []byte(">"))
	_, rest, _ := bytes.Cut(line, []byte("encoding"))
	value, ok := valueIn(string(rest))
	if !ends || !ok || !isQuoted(value) {
		return ""
	}
	name := inQuotes(value)
	if name != strings.Trim(name, blanks) {
		return "" // since here no blank is passed over
	}
	return name
}

// guess is the character set that a text is most likely in which names none: UTF-8 where most of
// its letters beyond ASCII read as that, which those of another set do by chance alone. So it may
// be cut in a letter, or quote a few from an older text.
func guess(text []byte) string {
	good, bad := 0, 0
	for len(text) > 0 {
		c, size := utf8.DecodeRune(text)
		if text = text[size:]; c == utf8.RuneError && size == 1 {
			bad++
		} else if size > 1 {
			good++
		}
	}
	if good < bad {
		return "windows-1252"
	}
	return "utf-8"
}

// isPlain is whether a page reads alike in every set that it can name: it is ASCII, without the
// three signs by which iso-2022-jp goes over to another alphabet.
func isPlain(page []byte) bool {
	return !slices.ContainsFunc(page, func(c byte) bool { return c >= utf8.RuneSelf || c == 0x0e || c == 0x0f || c == 0x1b })
}
