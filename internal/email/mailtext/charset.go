package mailtext

import (
	"io"
	"mime"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/ianaindex"
)

// Decode is text, written in the character set called name, in UTF-8. It is always
// valid, and holds a replacement character for whatever could not be read.
func Decode(name string, text []byte) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || name == "us-ascii" || name == "ascii" {
		// A program that names ASCII, or nothing, and writes more than that
		// means one of two sets, and only text in the first one reads as it.
		if utf8.Valid(text) {
			return string(text)
		}
		return decoded(charmap.Windows1252, text)
	}
	if set, err := htmlindex.Get(name); err == nil && set != encoding.Replacement {
		return decoded(set, text)
	}
	if set, err := ianaindex.MIME.Encoding(name); err == nil && set != nil {
		return decoded(set, text)
	}
	return readable(text)
}

func decoded(set encoding.Encoding, text []byte) string {
	read, err := set.NewDecoder().Bytes(text)
	if err != nil {
		return readable(text)
	}
	return strings.ToValidUTF8(string(read), string(utf8.RuneError))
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
func Words(line string) string {
	line = legible(line)
	if text, err := words.DecodeHeader(line); err == nil {
		line = text
	}
	return tidy(line)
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
