package mailtext

import (
	"io"
	"mime"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/ianaindex"

	"github.com/crewlet/crewlet/internal/pagecharset"
)

// Decode is text, written in the character set called name, in UTF-8. It is always
// valid, and holds a replacement character for whatever could not be read.
//
// Without a name, or in ASCII by its name, it may be in one of two sets: a program that says so and
// writes more than that means one of them, and only text in the first one, UTF-8, reads as it.
func Decode(name string, text []byte) string {
	name = strings.TrimSpace(name)
	if isASCII(name) {
		if utf8.Valid(text) {
			return string(text)
		}
		name = "windows-1252"
	}
	if set := pagecharset.Known(name); set != "" {
		return pagecharset.Decode(set, text)
	}
	set := elsewhere(name)
	if set == nil {
		return readable(text)
	}
	read, err := set.NewDecoder().Bytes(text)
	if err != nil {
		return readable(text)
	}
	return strings.ToValidUTF8(string(read), string(utf8.RuneError))
}

// Knows is whether [Decode] reads the character set called name. Of text in one that it
// does not, only what is ASCII is left.
func Knows(name string) bool {
	name = strings.TrimSpace(name)
	return isASCII(name) || pagecharset.Known(name) != "" || elsewhere(name) != nil
}

// isASCII is whether a name says no more than that a text is in ASCII, as no name does.
func isASCII(name string) bool {
	return name == "" || strings.EqualFold(name, "us-ascii") || strings.EqualFold(name, "ascii")
}

// elsewhere is a character set that mail programs know and browsers don't, such as those of DOS.
func elsewhere(name string) encoding.Encoding {
	set, err := ianaindex.MIME.Encoding(name)
	if err != nil {
		return nil
	}
	return set
}

// readable is what of a text in an unknown set is known all the same: its ASCII.
func readable(text []byte) string {
	var b strings.Builder
	for _, c := range text {
		if c < utf8.RuneSelf {
			b.WriteByte(c)
		} else {
			b.WriteRune(utf8.RuneError)
		}
	}
	return b.String()
}

// words reads the encoded words of a header line (`=?utf-8?q?...?=`) in every set that
// [Decode] does, so a name in a set nobody knows never costs the address beside it.
var words = &mime.WordDecoder{CharsetReader: func(set string, from io.Reader) (io.Reader, error) {
	text, err := io.ReadAll(from)
	if err != nil {
		return nil, err
	}
	return strings.NewReader(Decode(set, text)), nil
}}

// Words is a header line that is free text, such as Subject, as a person reads it: on
// one line, its encoded words decoded, and its control characters taken out.
func Words(line string) string { return tidy(Decoded(line)) }

// Decoded is a header line with its encoded words decoded, and with the control
// characters that stand in it, which [Words] takes out: whoever reads a file's name has to
// see a NUL, since many programs end the name there.
func Decoded(line string) string {
	line = legible(line)
	if text, err := words.DecodeHeader(line); err == nil {
		return text
	}
	return line
}

// legible is a header line in UTF-8. Older programs write other sets into one as they
// are, with no word about it.
func legible(line string) string {
	if utf8.ValidString(line) {
		return line
	}
	return Decode("", []byte(line))
}

// tidy is text on one line without control characters.
func tidy(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(text, string(utf8.RuneError))))
}
