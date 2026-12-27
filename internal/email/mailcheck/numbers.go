package mailcheck

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// number is what stands in a text as one number: a price, a date, a time, or a code that
// has digits in it.
type number struct {
	span
	// whole is what it comes to, in every way that one can read it: 1.200 is 1200 to one
	// writer and 1.2 to another.
	whole []string
	// parts are the numbers in it where it is several, as a date is. A number stands
	// somewhere if one reading of it does, or all of its parts.
	parts []string
}

// numbers are the numbers in a text that are written in digits, of whatever script. Of a
// source everything is wanted that may be a number in it, and of an email no numbers that
// only count the lines of a list.
func numbers(text string, source bool) []number {
	var found []number
	for at := 0; at < len(text); {
		c, size := utf8.DecodeRuneInString(text[at:])
		if !unicode.IsDigit(c) {
			at += size
			continue
		}
		n := numberAt(text, at, source)
		if len(n.whole)+len(n.parts) > 0 && (source || !countsLines(text, n)) {
			found = append(found, n)
		}
		at = n.to
	}
	return found
}

// numberAt is the number whose first digit stands at from. It may turn out to be none, and
// then it says only where to go on.
func numberAt(text string, from int, source bool) number {
	group, to := digits(text, from)
	groups, signs := []string{group}, []rune(nil)
	for {
		sign, size := utf8.DecodeRuneInString(text[to:])
		next, end := digits(text, to+size)
		if next == "" || !joins(sign, groups, signs, next) {
			break
		}
		groups, signs, to = append(groups, next), append(signs, sign), end
	}
	n := number{span: span{from, to}}
	n.whole, n.parts = readings(groups, signs, source)
	// Letters that touch the digits belong to them: EUR49 is an amount, INV2291 a name.
	begin, end := glued(text, from, to)
	if begin == from && end == to {
		return n
	}
	code := strings.ToLower(text[begin:end])
	beside := strings.ContainsFunc(text[begin:from]+text[to:end], unicode.IsDigit)
	switch {
	case beside: // as in 7K2F, which is no number
		n = number{whole: []string{code}}
	case len(groups) == 1 && len(group) == 1: // as in CO2, which is a word
		n = number{}
	default:
		n.whole = append(n.whole, code)
	}
	n.span = span{begin, end}
	return n
}

// digits is the run of digits that stands in text at a place, in ASCII, and its end.
func digits(text string, at int) (string, int) {
	var run []byte
	for at < len(text) {
		c, size := utf8.DecodeRuneInString(text[at:])
		if !unicode.IsDigit(c) {
			break
		}
		run = append(run, digit(c))
		at += size
	}
	return string(run), at
}

// digit is a digit of any script in ASCII: each script has its ten in a row, zero first.
func digit(c rune) byte {
	if c < utf8.RuneSelf {
		return byte(c)
	}
	for _, r := range unicode.Digit.R16 {
		if rune(r.Lo) <= c && c <= rune(r.Hi) {
			return '0' + byte((c-rune(r.Lo))%10)
		}
	}
	for _, r := range unicode.Digit.R32 {
		if rune(r.Lo) <= c && c <= rune(r.Hi) {
			return '0' + byte((c-rune(r.Lo))%10)
		}
	}
	return '0'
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

// readings are what groups of digits with signs between them come to.
func readings(groups []string, signs []rune, source bool) (whole, parts []string) {
	last := len(groups) - 1
	if last > 0 && signs[0] == ':' && len(groups[0]) <= 2 && len(groups[1]) == 2 {
		return []string{unpadded(groups[0]) + ":" + groups[1]}, nil // a time, to the minute
	}
	if isGrouped(groups, signs) {
		whole = append(whole, unpadded(strings.Join(groups, "")))
	}
	if last > 0 && strings.ContainsRune(".,\u066b", signs[last-1]) && (last == 1 || signs[last-1] != signs[0]) &&
		isGrouped(groups[:last], signs[:last-1]) {
		before, behind := unpadded(strings.Join(groups[:last], "")), strings.TrimRight(groups[last], "0")
		whole = append(whole, strings.TrimSuffix(before+"."+behind, "."))
	}
	if len(whole) == 0 || strings.ContainsFunc(string(signs), unicode.IsSpace) || source && slices.Contains(signs, ',') {
		for _, g := range groups {
			parts = append(parts, unpadded(g))
		}
	}
	return whole, parts
}

// isGrouped is whether groups of digits are one whole number, with a sign before each three
// of them, or before each two but the last three, as India writes it.
func isGrouped(groups []string, signs []rune) bool {
	last := len(groups) - 1
	if last == 0 {
		return true
	}
	if len(groups[0]) > 3 || len(groups[last]) != 3 || signs[0] == ':' ||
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

// glued is the run of letters and digits around a number. Letters of a script without
// capitals don't belong to it, since such a script puts no space around a number, and
// neither does the T between a date and a time.
func glued(text string, from, to int) (begin, end int) {
	belongs := func(c rune) bool {
		return unicode.IsUpper(c) || unicode.IsLower(c) || unicode.IsDigit(c) || c == '_'
	}
	begin, end = from, to
	for begin > 0 {
		c, size := utf8.DecodeLastRuneInString(text[:begin])
		if before, _ := utf8.DecodeLastRuneInString(text[:begin-size]); !belongs(c) || begin == from && c == 'T' && unicode.IsDigit(before) {
			break
		}
		begin -= size
	}
	for end < len(text) {
		c, size := utf8.DecodeRuneInString(text[end:])
		if behind, _ := utf8.DecodeRuneInString(text[end+size:]); !belongs(c) || end == to && c == 'T' && unicode.IsDigit(behind) {
			break
		}
		end += size
	}
	return begin, end
}

// countsLines is whether a number does no more than count a line of a list.
func countsLines(text string, n number) bool {
	line := text[strings.LastIndexByte(text[:n.from], '\n')+1 : n.from]
	return n.to-n.from <= 3 && strings.Trim(line, " \t>*-(") == "" &&
		(strings.HasPrefix(text[n.to:], ". ") || strings.HasPrefix(text[n.to:], ") "))
}
