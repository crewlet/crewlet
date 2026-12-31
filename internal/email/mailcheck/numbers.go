package mailcheck

import (
	"hash/maphash"
	"iter"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// number is what stands in a text as one number, and has digits in it: a price, a date, a time,
// or a code such as 7K2F. Letters that touch the digits belong to it, since 5k is not 5.
type number struct {
	span
	before, behind string   // the letters, in lower case
	groups         []string // the digits, in ASCII, as the signs between them part them
	signs          []rune
}

// numbers are the numbers in a text that are written in digits, of whatever script.
func numbers(text string) iter.Seq[number] {
	return func(yield func(number) bool) {
		for at := 0; at < len(text); {
			c, size := utf8.DecodeRuneInString(text[at:])
			if digit(c) == "" {
				at += size
				continue
			}
			n := numberAt(text, at)
			if !yield(n) {
				return
			}
			at = n.to
		}
	}
}

// numberAt is the number whose first digit stands at from.
func numberAt(text string, from int) number {
	group, to := digits(text, from)
	n := number{groups: []string{group}}
	for {
		sign, size := utf8.DecodeRuneInString(text[to:])
		next, end := digits(text, to+size)
		if next == "" || !joins(sign, n.groups, n.signs, next) {
			break
		}
		n.groups, n.signs, to = append(n.groups, next), append(n.signs, sign), end
	}
	n.span = glued(text, from, to)
	n.before, n.behind = strings.ToLower(text[n.from:from]), strings.ToLower(text[to:n.to])
	return n
}

// digits is the run of digits that stands in text at a place, in ASCII, and its end.
func digits(text string, at int) (string, int) {
	var run []byte
	for at < len(text) {
		c, size := utf8.DecodeRuneInString(text[at:])
		d := digit(c)
		if d == "" {
			break
		}
		run = append(run, d...)
		at += size
	}
	return string(run), at
}

// digit is a sign in ASCII that a reader takes for a digit, or nothing where it is none.
func digit(c rune) string {
	switch {
	case '0' <= c && c <= '9':
		return string(c)
	case unicode.IsDigit(c):
		// Each script has its ten in a row, zero first, and where the ten of several stand
		// behind each other, as the letters of mathematics do, it is still so.
		zero := c
		for unicode.IsDigit(zero - 1) {
			zero--
		}
		return string('0' + (c-zero)%10)
	case unicode.Is(unicode.No, c): // a small one, or one in a circle
		if plain := norm.NFKC.String(string(c)); strings.Trim(plain, "0123456789") == "" {
			return plain
		}
	}
	return ""
}

// joins is whether sign stands inside a number, between what was read of it and next.
func joins(sign rune, groups []string, signs []rune, next string) bool {
	switch sign {
	case '.', ',', '\'', '\u2019', '\u066b', '\u066c', ':':
		return true
	case ' ', '\u00a0', '\u2009', '\u202f': // a space does so between thousands only
		return len(next) == 3 && (len(signs) == 0 && len(groups[0]) <= 3 || len(signs) > 0 && signs[len(signs)-1] == sign)
	}
	return false
}

// glued is where a number begins and ends with the letters and digits that touch it. Letters of
// a script without capitals don't belong to it, since such a script puts no space around a
// number. Neither does the T between a date and a time, or the x of 2x24.50.
func glued(text string, from, to int) span {
	belongs := func(c rune) bool { return unicode.IsUpper(c) || unicode.IsLower(c) || digit(c) != "" }
	between := func(c, beyond rune) bool { return (c == 'T' || c == 'x') && digit(beyond) != "" }
	at := span{from, to}
	for at.from > 0 {
		c, size := utf8.DecodeLastRuneInString(text[:at.from])
		beyond, _ := utf8.DecodeLastRuneInString(text[:at.from-size])
		if !belongs(c) || at.from == from && between(c, beyond) {
			break
		}
		at.from -= size
	}
	for at.to < len(text) {
		c, size := utf8.DecodeRuneInString(text[at.to:])
		beyond, _ := utf8.DecodeRuneInString(text[at.to+size:])
		if !belongs(c) || at.to == to && between(c, beyond) {
			break
		}
		at.to += size
	}
	return at
}

// readings are the ways to read groups of digits as one number, the likeliest first: 1.200 is
// 1200 to most writers, and 1.2 to one who weighs something. A date is several numbers, and so
// has none.
func readings(groups []string, signs []rune) []string {
	last := len(groups) - 1
	if last > 0 && signs[0] == ':' {
		if len(groups[0]) <= 2 && len(groups[1]) == 2 {
			return []string{unpadded(groups[0]) + ":" + groups[1]} // a time, to the minute
		}
		return nil
	}
	var found []string
	if isGrouped(groups, signs) {
		found = append(found, unpadded(strings.Join(groups, "")))
	}
	if last > 0 && strings.ContainsRune(".,\u066b", signs[last-1]) && isGrouped(groups[:last], signs[:last-1]) {
		whole := unpadded(strings.Join(groups[:last], ""))
		found = append(found, strings.TrimSuffix(whole+"."+strings.TrimRight(groups[last], "0"), "."))
	}
	return found
}

// isGrouped is whether groups of digits are one whole number, with a sign before each three of
// them, or before each two but the last three, as India writes it.
func isGrouped(groups []string, signs []rune) bool {
	last := len(groups) - 1
	if last == 0 {
		return true
	}
	if len(groups[0]) > 3 || groups[0][0] == '0' || len(groups[last]) != 3 ||
		slices.ContainsFunc(signs, func(s rune) bool { return s != signs[0] }) {
		return false
	}
	return !slices.ContainsFunc(groups[1:last], func(g string) bool { return len(g) != 2 && len(g) != 3 })
}

func unpadded(group string) string {
	if short := strings.TrimLeft(group, "0"); short != "" {
		return short
	}
	return "0"
}

// known are the numbers and links that stand in some texts.
type known struct {
	keys map[string]bool
	// among are the only ones that are kept, where it is set: those of the email, which is
	// short, and not all that somebody wrote for months.
	among map[string]bool
	links map[uint64]string // the keys of the links that are looked for, by their digests
	to    mailtext.Address  // [known.and]
}

// knownIn are the numbers and links of some texts.
func knownIn(texts ...string) known {
	k := known{keys: map[string]bool{}, links: map[uint64]string{}}
	for _, text := range texts {
		k.add(text)
	}
	return k
}

// and is k with the address that the email goes to, which stands in a text whole or not at all: as a link it
// may be less than that ([mailtext.Address.StandsIn]).
func (k known) and(to mailtext.Address) known {
	k.keys[to.Key()] = true
	k.to, _ = mailtext.ParseAddress(to.Key()) // in small letters, which finds it in any case
	return k
}

// within is a set that is empty yet, and takes up no others than those of k.
func (k known) within() known {
	return known{keys: map[string]bool{}, among: k.keys, links: k.links, to: k.to}
}

func (k known) put(key string) {
	if k.among == nil || k.among[key] {
		k.keys[key] = true
	}
}

// add takes up what stands in a text that bears something out. Nobody can tell in which way a
// number of it was meant, so each way counts.
func (k known) add(text string) {
	k.addTo(text)
	for line := range strings.Lines(text) {
		for n := range numbers(line) {
			k.addNumber(n)
			for _, part := range n.parts() {
				if !k.addNumber(part) {
					for _, group := range part.groups { // a date
						k.put(unpadded(group))
					}
				}
			}
		}
		k.addLinks(mailtext.Links(line))
	}
}

// addTo takes up the address that the email goes to, where a text has it.
func (k known) addTo(text string) {
	if k.to.StandsIn(text) {
		k.put(k.to.Key())
	}
}

// addLinks takes up links, and with each of them those that it begins with ([beginnings]).
func (k known) addLinks(links []mailtext.Link) {
	for _, l := range links {
		k.addTo(l.Key)
		if k.among == nil {
			k.put(l.Key)
			k.links[maphash.String(digests, l.Key)] = l.Key
			continue
		}
		for digest := range beginnings(l.Key) {
			if key, asked := k.links[digest]; asked {
				k.put(key)
			}
		}
	}
}

// hasLink is whether a link is among those that were taken up, or begins with one of them.
func (k known) hasLink(l mailtext.Link) bool {
	for digest := range beginnings(l.Key) {
		if key, asked := k.links[digest]; asked && k.keys[key] {
			return true
		}
	}
	return false
}

// addNumber takes up each way to read a number, with the letters that touch it and without
// them, and says whether there is one.
func (k known) addNumber(n number) bool {
	isCode := strings.ContainsFunc(n.before+n.behind, func(c rune) bool { return digit(c) != "" })
	found := readings(n.groups, n.signs)
	for _, reading := range found {
		k.put(n.before + reading + n.behind)
		if !isCode {
			k.put(reading)
		}
	}
	return isCode || len(found) > 0
}

// parts are the numbers that n may be in a table or a list, where a comma or a space stands
// between two of them.
func (n number) parts() []number {
	var found []number
	part := number{before: n.before, groups: []string{n.groups[0]}}
	for i, sign := range n.signs {
		if sign == ',' || unicode.IsSpace(sign) {
			found, part = append(found, part), number{}
		} else {
			part.signs = append(part.signs, sign)
		}
		part.groups = append(part.groups, n.groups[i+1])
	}
	part.behind = n.behind
	return append(found, part)
}

// has is whether a number of an email stands in the texts, the letters that touch it included:
// as the likeliest way to read it, or, where it is several numbers, with each of those.
func (k known) has(n number) bool {
	if found := readings(n.groups, n.signs); len(found) > 0 {
		return k.keys[n.before+found[0]+n.behind]
	}
	return !slices.ContainsFunc(n.groups, func(g string) bool { return !k.keys[unpadded(g)] })
}
