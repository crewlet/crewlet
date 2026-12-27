package mailread

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// token is one token of a style sheet (CSS Syntax, section 4).
type token struct {
	kind tokenKind
	text string  // a name, what stands in quotes, or the unit of a number, in lower case and % for a share
	raw  string  // a number as it is written
	n    float64 // and what it is
}

// tokenKind is what a token is. One that is a single character, such as a colon or a brace,
// has that as its kind.
type tokenKind byte

const (
	tokenEnd      tokenKind = iota
	tokenBlank              // one or more
	tokenName               // such as display
	tokenFunction           // a name and the bracket that it opens
	tokenAt                 // @ and a name
	tokenHash               // # and a name
	tokenDigits             // # and what is no name, because it begins with a digit
	tokenNumber             // with or without a unit
	tokenString             // what stands in quotes
	tokenAddress            // url(...) without quotes
	tokenBad                // a string or an address that is none
	tokenOpen               // <!--
	tokenShut               // -->
)

// scanner reads the tokens of a style, one after the other. It takes them as browsers do:
// a line that they drop and this one reads would show in the copy what no person sees.
type scanner struct {
	css string
	at  int
}

// next is the next token. Behind the last one all are of the kind [tokenEnd].
func (s *scanner) next() token {
	for strings.HasPrefix(s.css[s.at:], "/*") {
		end := strings.Index(s.css[s.at+2:], "*/")
		if end < 0 {
			s.at = len(s.css)
			break
		}
		s.at += 2 + end + 2
	}
	if s.at == len(s.css) {
		return token{}
	}
	from, c := s.at, s.css[s.at]
	switch {
	case isCSSBlank(c):
		s.blanks()
		return token{kind: tokenBlank}
	case c == '"' || c == '\'':
		return s.quoted()
	case s.beginsNumber(from):
		return s.number()
	case strings.HasPrefix(s.css[from:], "-->"):
		s.at += len("-->")
		return token{kind: tokenShut}
	case strings.HasPrefix(s.css[from:], "<!--"):
		s.at += len("<!--")
		return token{kind: tokenOpen}
	case s.beginsName(from):
		return s.named()
	}
	s.at++
	switch {
	case c == '#' && s.beginsName(s.at):
		return token{kind: tokenHash, text: s.name()}
	case c == '#' && s.inName(s.at):
		return token{kind: tokenDigits, text: s.name()}
	case c == '@' && s.beginsName(s.at):
		return token{kind: tokenAt, text: lowered(s.name())}
	}
	return token{kind: tokenKind(c)}
}

// skip reads on to the end of the block that t began. Any other token is one by itself.
func (s *scanner) skip(t token) {
	var open []tokenKind // the brackets that have to come, the next one last
	for t.kind != tokenEnd {
		switch t.kind {
		case '(', tokenFunction:
			open = append(open, ')')
		case '[':
			open = append(open, ']')
		case '{':
			open = append(open, '}')
		default:
			if len(open) > 0 && t.kind == open[len(open)-1] {
				open = open[:len(open)-1]
			}
		}
		if len(open) == 0 {
			return
		}
		t = s.next()
	}
}

func isCSSBlank(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

func (s *scanner) blanks() {
	for s.at < len(s.css) && isCSSBlank(s.css[s.at]) {
		s.at++
	}
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// isNameByte is whether c may stand in a name as it is. A NUL stands for a character that is
// none, and is one of a name as all are that are not ASCII.
func isNameByte(c byte) bool {
	return 'a' <= c|0x20 && c|0x20 <= 'z' || isDigit(c) || c == '-' || c == '_' || c >= utf8.RuneSelf || c == 0
}

// escapes is whether a backslash stands at a place that begins a character written in
// another way.
func (s *scanner) escapes(at int) bool {
	return at+1 < len(s.css) && s.css[at] == '\\' && s.css[at+1] != '\n' && s.css[at+1] != '\r' && s.css[at+1] != '\f'
}

// inName is whether what stands at a place can go on a name.
func (s *scanner) inName(at int) bool {
	return at < len(s.css) && isNameByte(s.css[at]) || s.escapes(at)
}

// beginsName is whether a name begins at a place: not with a digit, nor with a hyphen that a
// digit or nothing follows.
func (s *scanner) beginsName(at int) bool {
	if strings.HasPrefix(s.css[at:], "--") {
		return true
	}
	if strings.HasPrefix(s.css[at:], "-") {
		at++
	}
	return s.inName(at) && !isDigit(s.css[at]) && s.css[at] != '-'
}

func (s *scanner) beginsNumber(at int) bool {
	if s.css[at] == '+' || s.css[at] == '-' {
		at++
	}
	if at < len(s.css) && s.css[at] == '.' {
		at++
	}
	return at < len(s.css) && isDigit(s.css[at])
}

// name is the name that begins here, with its escapes read.
func (s *scanner) name() string {
	from := s.at
	for s.at < len(s.css) && isNameByte(s.css[s.at]) {
		s.at++
	}
	if !s.escapes(s.at) {
		return s.css[from:s.at]
	}
	var b strings.Builder
	b.WriteString(s.css[from:s.at])
	for s.inName(s.at) {
		if s.css[s.at] == '\\' {
			b.WriteRune(s.escaped())
			continue
		}
		b.WriteByte(s.css[s.at])
		s.at++
	}
	return b.String()
}

// escaped is the character that stands here behind a backslash, as a number or as it is (CSS
// Syntax, section 4.3.7).
func (s *scanner) escaped() rune {
	s.at++
	from := s.at
	for s.at < min(from+6, len(s.css)) && hexDigit(s.css[s.at]) >= 0 {
		s.at++
	}
	if s.at == from {
		c, size := utf8.DecodeRuneInString(s.css[from:])
		s.at += size
		return c
	}
	n, err := strconv.ParseUint(s.css[from:s.at], 16, 32)
	if strings.HasPrefix(s.css[s.at:], "\r\n") {
		s.at += 2
	} else if s.at < len(s.css) && isCSSBlank(s.css[s.at]) { // one, which ends the number
		s.at++
	}
	if err != nil || n == 0 || n > utf8.MaxRune {
		return utf8.RuneError
	}
	return rune(n)
}

// named is a token that begins with a name: that alone, a function, or an address.
func (s *scanner) named() token {
	name := s.name()
	if !strings.HasPrefix(s.css[s.at:], "(") {
		return token{kind: tokenName, text: name}
	}
	s.at++
	name = lowered(name)
	from := s.at
	if s.blanks(); name != "url" || s.at < len(s.css) && (s.css[s.at] == '"' || s.css[s.at] == '\'') {
		s.at = from
		return token{kind: tokenFunction, text: name}
	}
	for ; s.at < len(s.css); s.at++ {
		switch c := s.css[s.at]; {
		case c == ')':
			s.at++
			return token{kind: tokenAddress}
		case isCSSBlank(c):
			if s.blanks(); s.at < len(s.css) && s.css[s.at] != ')' {
				return s.badAddress()
			}
			s.at--
		case s.escapes(s.at):
			s.escaped()
			s.at--
		case c == '"' || c == '\'' || c == '(' || c == '\\' || c < ' ' || c == 0x7f:
			return s.badAddress()
		}
	}
	return token{kind: tokenAddress}
}

// badAddress reads on to the bracket that ends an address which is none.
func (s *scanner) badAddress() token {
	for s.at < len(s.css) {
		if s.escapes(s.at) {
			s.escaped()
			continue
		}
		s.at++
		if s.css[s.at-1] == ')' {
			break
		}
	}
	return token{kind: tokenBad}
}

// quoted is a string. One that a line ends before its quote is none.
func (s *scanner) quoted() token {
	quote := s.css[s.at]
	s.at++
	from := s.at
	var b strings.Builder
	for s.at < len(s.css) {
		c := s.css[s.at]
		switch {
		case c == quote:
			s.at++
			if b.Len() == 0 {
				return token{kind: tokenString, text: s.css[from : s.at-1]}
			}
			return token{kind: tokenString, text: b.String() + s.css[from:s.at-1]}
		case c == '\n' || c == '\r' || c == '\f':
			return token{kind: tokenBad}
		case c != '\\':
			s.at++
			continue
		}
		b.WriteString(s.css[from:s.at])
		switch {
		case s.escapes(s.at):
			b.WriteRune(s.escaped())
		case strings.HasPrefix(s.css[s.at+1:], "\r\n"): // the string goes on in the next line
			s.at += 3
		default:
			s.at = min(len(s.css), s.at+2)
		}
		from = s.at
	}
	return token{kind: tokenString, text: b.String() + s.css[from:]}
}

// number is a number with the unit behind it.
func (s *scanner) number() token {
	from := s.at
	digits := func() {
		for s.at < len(s.css) && isDigit(s.css[s.at]) {
			s.at++
		}
	}
	if s.css[s.at] == '+' || s.css[s.at] == '-' {
		s.at++
	}
	digits()
	if s.at+1 < len(s.css) && s.css[s.at] == '.' && isDigit(s.css[s.at+1]) {
		s.at++
		digits()
	}
	// 1e3px has an exponent, and 1em a unit.
	if rest := s.css[s.at:]; len(rest) > 1 && rest[0]|0x20 == 'e' {
		if at := 1; isDigit(rest[at]) || len(rest) > 2 && (rest[at] == '+' || rest[at] == '-') && isDigit(rest[at+1]) {
			s.at += 2
			digits()
		}
	}
	n, err := strconv.ParseFloat(s.css[from:s.at], 64)
	if err != nil { // it is larger than any
		n = math.Copysign(math.MaxFloat32, n)
	}
	t := token{kind: tokenNumber, n: n}
	switch {
	case s.at < len(s.css) && s.css[s.at] == '%':
		s.at++
		t.text = "%"
	case s.beginsName(s.at):
		t.text = lowered(s.name())
	}
	t.raw = s.css[from:s.at]
	return t
}

// lowered is text with the letters of ASCII in lower case, which is how CSS and HTML compare
// their own words. No other character becomes one of them, as the sign for kelvin would.
func lowered(text string) string {
	for i := range len(text) {
		if 'A' <= text[i] && text[i] <= 'Z' {
			return string(lower([]byte(text)))
		}
	}
	return text
}
