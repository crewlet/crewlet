package mailread

import (
	"bytes"
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// param is one parameter of a line such as Content-Type, its name in lower case, and with
// all that stands behind the = as it is written.
type param struct{ name, value, written string }

type params []param

// parameters takes apart a line such as Content-Type: the word it begins with, in lower
// case, and the parameters behind it. Many a program forgets the quotes around a value
// with odd characters or spaces, so one without quotes goes on to the next semicolon.
func parameters(line string) (first string, ps params) {
	first, rest, _ := strings.Cut(line, ";")
	first = first[:strings.IndexAny(first+" ", " \t(")] // a comment may follow, or a semicolon is missing
	for rest != "" {
		at := strings.IndexAny(rest, "=;")
		if at < 0 {
			break
		}
		name := strings.ToLower(strings.TrimSpace(rest[:at]))
		if rest[at] == ';' {
			rest = rest[at+1:]
			continue
		}
		var value string
		written := strings.TrimLeft(rest[at+1:], " \t")
		value, rest = parameter(written)
		ps = append(ps, param{name, value, strings.TrimRight(strings.TrimSuffix(written[:len(written)-len(rest)], ";"), " \t")})
	}
	return strings.ToLower(first), ps
}

// parameter is the value that text begins with, and what stands behind the semicolon
// that ends it.
func parameter(text string) (value, rest string) {
	if !strings.HasPrefix(text, `"`) {
		value, rest, _ = strings.Cut(text, ";")
		return strings.TrimSpace(value), rest
	}
	var b strings.Builder
	for i := 1; i < len(text); i++ {
		c := text[i]
		if c == '"' {
			_, rest, _ = strings.Cut(text[i:], ";")
			break
		}
		// Before any other character a backslash is part of a path, which some programs send.
		if c == '\\' && i+1 < len(text) && (text[i+1] == '"' || text[i+1] == '\\') {
			i++
			c = text[i]
		}
		b.WriteByte(c)
	}
	return b.String(), rest
}

// others are the values that other programs read where this package reads value, if the way
// it is written leaves them a choice: of one without quotes what stands before a blank or a
// comment, and of one with quotes that end early, or with a backslash before a character that
// needs none, whatever such a program makes of those.
func (p *param) others() (values []string) {
	inside, quoted := strings.CutPrefix(p.written, `"`)
	switch {
	case !quoted:
		first := p.written[:strings.IndexAny(p.written+" ", " \t")]
		values = []string{first, first[:strings.IndexAny(first+"(", "(")]}
	case inside != p.value+`"` || strings.Contains(inside, `\`):
		plain, _, _ := strings.Cut(inside, `"`)
		values = []string{p.written, plain, strings.ReplaceAll(plain, `\`, "")}
	}
	return slices.DeleteFunc(values, func(v string) bool { return v == "" || v == p.value })
}

// all are the values that stand behind name.
func (ps params) all(name string) (values []string) {
	for _, p := range ps {
		if p.name == name {
			values = append(values, p.value)
		}
	}
	return values
}

// first is the first value of name, or nothing.
func (ps params) first(name string) string {
	return append(ps.all(name), "")[0]
}

// pieces is whether name is written the way of RFC 2231, whose names have a star.
func (ps params) pieces(name string) bool {
	return slices.ContainsFunc(ps, func(p param) bool { return strings.HasPrefix(p.name, name+"*") })
}

// readings are the names that programs may make of one: all of it, or what stands before a
// NUL in it.
func readings(name string) []string {
	if before, _, ok := strings.Cut(name, "\x00"); ok {
		return []string{name, before}
	}
	return []string{name}
}

// names is each way that a file's name is given behind name, decoded. Two programs may
// go by two of them, so none is passed over.
func (ps params) names(name string) (names []string) {
	type piece struct {
		place   int
		value   string
		encoded bool
	}
	var pieces []piece
	for _, p := range ps {
		star, ok := strings.CutPrefix(p.name, name+"*")
		if !ok {
			continue
		}
		star, encoded := strings.CutSuffix(star, "*")
		place, err := strconv.Atoi(cmp.Or(star, "0"))
		if err == nil {
			pieces = append(pieces, piece{place, p.value, encoded || star == ""})
		}
	}
	slices.SortStableFunc(pieces, func(a, b piece) int { return cmp.Compare(a.place, b.place) })
	var set string
	var whole []byte
	for i, p := range pieces {
		value := p.value
		if p.encoded {
			// The first one begins with its character set and its language.
			if head, rest, ok := strings.Cut(value, "'"); ok && i == 0 {
				if _, text, ok := strings.Cut(rest, "'"); ok {
					set, value = head, text
				}
			}
			value = unescaped(value)
		}
		whole = append(whole, value...)
	}
	if len(whole) > 0 {
		names = append(names, readings(mailtext.Decode(set, whole))...)
	}
	for _, value := range ps.all(name) {
		names = append(names, readings(mailtext.Decoded(value))...)
	}
	return names
}

// unescaped is text with its %41 read. What is no such number stays as it is.
func unescaped(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == '%' && i+2 < len(text) {
			if c, ok := hexed(text[i+1], text[i+2]); ok {
				b.WriteByte(c)
				i += 2
				continue
			}
		}
		b.WriteByte(text[i])
	}
	return b.String()
}

// hexed is the byte that two hexadecimal digits write.
func hexed(high, low byte) (byte, bool) {
	h, l := hexDigit(high), hexDigit(low)
	return byte(h<<4 | l), h >= 0 && l >= 0
}

func hexDigit(c byte) int {
	switch {
	case '0' <= c && c <= '9':
		return int(c - '0')
	case 'a' <= c|0x20 && c|0x20 <= 'f':
		return int(c|0x20-'a') + 10
	}
	return -1
}

// encoded is whether the bytes of the part are not the ones it was made of.
func (p *part) encoded() bool { return p.encoding == "base64" || p.encoding == "quoted-printable" }

// decoded is what stands in the part, and whether it was written as it should be.
func (p *part) decoded() (data []byte, clean bool) {
	switch p.encoding {
	case "base64":
		return fromBase64(p.raw)
	case "quoted-printable":
		return fromQuoted(p.raw)
	case "", "7bit", "8bit", "binary":
		return p.raw, true
	}
	return p.raw, false // RFC 2045, section 6.4: to be taken as bytes
}

// fromBase64 reads base64 as mail programs do: a character that it does not have is passed
// over, and what stands behind the padding, as where two texts were put together, is read as
// well.
func fromBase64(raw []byte) (data []byte, clean bool) {
	data = make([]byte, 0, len(raw)/4*3+3)
	clean = true
	var bits uint32
	var have int  // how many characters of a group of four are in bits
	var done bool // whether a group ended early
	for _, c := range raw {
		v := base64Digit(c)
		switch {
		case v >= 0:
			if done {
				clean, done = false, false
			}
			bits = bits<<6 | uint32(v)
			if have++; have == 4 {
				data = append(data, byte(bits>>16), byte(bits>>8), byte(bits))
				bits, have = 0, 0
			}
		case c == '=':
			data = append(data, partOfThree(bits, have)...)
			bits, have, done = 0, 0, true
		case c != '\r' && c != '\n' && c != ' ' && c != '\t':
			clean = false
		}
	}
	if have > 0 { // padding that was forgotten
		data, clean = append(data, partOfThree(bits, have)...), false
	}
	return data, clean
}

// partOfThree is the bytes that a group of fewer than four characters holds.
func partOfThree(bits uint32, have int) []byte {
	switch have {
	case 2:
		return []byte{byte(bits >> 4)}
	case 3:
		return []byte{byte(bits >> 10), byte(bits >> 2)}
	}
	return nil
}

func base64Digit(c byte) int {
	switch {
	case 'A' <= c && c <= 'Z':
		return int(c - 'A')
	case 'a' <= c && c <= 'z':
		return int(c-'a') + 26
	case '0' <= c && c <= '9':
		return int(c-'0') + 52
	case c == '+':
		return 62
	case c == '/':
		return 63
	}
	return -1
}

// fromQuoted reads quoted-printable. The standard library's reader refuses a line longer
// than its buffer, and text with it. An = that begins nothing stands for itself, and the
// blanks at the end of a line were put there on the way (RFC 2045, section 6.7).
func fromQuoted(raw []byte) (data []byte, clean bool) {
	data = make([]byte, 0, len(raw))
	clean = true
	keep := 0 // how much of data stays whatever follows: all but the blanks at its end
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; c {
		case '=':
			end := i + 1
			for end < len(raw) && (raw[end] == ' ' || raw[end] == '\t') {
				end++
			}
			if end == len(raw) || bytes.HasPrefix(raw[end:], crlf) { // the line goes on
				i = end + 1
			} else if b, ok := hexedAt(raw, i+1); ok {
				data = append(data, b)
				i += 2
			} else {
				data, clean = append(data, c), false
			}
			keep = len(data)
		case '\r', '\n':
			data = append(data[:keep], c)
			keep = len(data)
		case ' ', '\t':
			data = append(data, c)
		default:
			data = append(data, c)
			keep = len(data)
		}
	}
	return data[:keep], clean
}

func hexedAt(raw []byte, at int) (byte, bool) {
	if at+1 >= len(raw) {
		return 0, false
	}
	return hexed(raw[at], raw[at+1])
}
