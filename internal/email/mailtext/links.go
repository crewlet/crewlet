package mailtext

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
	"golang.org/x/text/unicode/norm"
)

// Link is an address in a text, on the web or of email, that a program may open for whoever
// clicks on it.
type Link struct {
	// From and To are where it stands in the text, in bytes.
	From, To int
	// Key is what two spellings of one address have in common: the host in lower case and in
	// ASCII, without a scheme or a www. before it, and what stands behind it letter for letter.
	Key string
}

// Links are the addresses in a text, in their order: whatever has a scheme before it, and each
// name that ends as a host's does (publicsuffix.org), with its port, its path and the name
// before its @. Stops and brackets around one are the sentence's, and one inside another is
// one of its own.
//
// Programs differ in what they make a link of, so this takes what any of them would: rather
// setup.sh, which is a file, than none in "evil.com's page".
func Links(text string) []Link {
	var found []Link
	for at := 0; at < len(text); {
		n := runLength(text[at:])
		if n == 0 {
			_, n = utf8.DecodeRuneInString(text[at:])
		} else if run := text[at : at+n]; strings.ContainsAny(run, ".:") {
			for _, l := range linksIn(run) {
				found = append(found, Link{at + l.From, at + l.To, l.Key})
			}
		}
		at += n
	}
	return found
}

// Unspaced is whether a sign belongs to a script that puts no space between two words. Thai is
// the first of them in Unicode.
func Unspaced(c rune) bool {
	return c >= 0x0e00 && unicode.In(c, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// runLength is how much of a text may belong to one address: up to a sign that stands in none,
// or to where words without spaces between them touch a word in ASCII.
func runLength(text string) int {
	var before rune
	for i, c := range text {
		if endsLink(c) || Unspaced(before) && isAlphanumeric(c) || isAlphanumeric(before) && Unspaced(c) {
			return i
		}
		before = c
	}
	return len(text)
}

// endsLink is whether a sign stands in no address: those that RFC 3986 leaves out (section 2),
// and the quotes, brackets and stops of every other script.
func endsLink(c rune) bool {
	return c <= ' ' || strings.ContainsRune("\"<>\\^`{|}\x7f", c) ||
		c >= utf8.RuneSelf && !unicode.IsLetter(c) && !unicode.IsMark(c) && !unicode.IsDigit(c)
}

// ends are signs that a name has in it, and not where it begins or ends.
const ends = ".-_"

// linksIn are the links in a run of signs that may all belong to one.
func linksIn(run string) []Link {
	var found []Link
	last := 0 // how far the links before it went
	for at := 0; at < len(run); {
		n := nameLength(run[at:])
		if n == 0 {
			_, n = utf8.DecodeRuneInString(run[at:])
			at += n
			continue
		}
		name := strings.TrimRight(run[at:at+n], ends)
		from := at + len(name) - len(strings.TrimLeft(name, ends))
		to := at + len(name)
		at += n
		host := from // behind the scheme
		switch behind := run[to:]; {
		case strings.HasPrefix(behind, "://"):
			host, to = to+len("://"), len(run)
		case strings.HasPrefix(behind, "@") || !isHost(run[from:to]):
			continue
		default:
			if from > last && run[from-1] == '@' { // of email, with the name before it
				if before := strings.TrimRightFunc(run[last:from-1], isLocal); last+len(before) < from-1 {
					from = last + len(before)
					host = from
				}
			}
			to += portLength(behind)
			if to < len(run) && strings.IndexByte("/?#", run[to]) >= 0 {
				to = len(run)
			}
		}
		// An address goes no further than to where another one begins in it.
		if inner := strings.Index(run[host:to], "://"); inner >= 0 {
			to = host + len(strings.TrimRightFunc(run[host:host+inner], isAlphanumeric))
		}
		address := withoutEnd(run[host:to])
		if key := keyOf(address); key != "" {
			found = append(found, Link{from, host + len(address), key})
		}
		at = max(at, to)
		last = at
	}
	return found
}

// portLength is how many signs a port takes that stands behind the name of a host.
func portLength(behind string) int {
	if !strings.HasPrefix(behind, ":") {
		return 0
	}
	if port := len(behind) - len(strings.TrimLeft(behind[1:], "0123456789")); port > 1 {
		return port
	}
	return 0
}

// nameLength is how much of a run may be the name of a host, which has no two dots in a row.
func nameLength(run string) int {
	dot := false
	for i, c := range run {
		if c == '.' && dot || c != '.' && c != '-' && c != '_' && !unicode.IsLetter(c) && !unicode.IsDigit(c) && !unicode.IsMark(c) {
			return i
		}
		dot = c == '.'
	}
	return len(run)
}

// isLocal is whether a sign may stand before the @ of an address, as it is written in a text.
func isLocal(c rune) bool { return c == '.' || isAtom(c) || c >= utf8.RuneSelf }

// isHost is whether a name has a dot in it, and behind the last one an ending that there is. An
// IP address without a scheme is a number to every program.
func isHost(name string) bool {
	dot := strings.LastIndexByte(name, '.')
	if dot < 0 || len(name) > maxDomain || strings.Trim(name[dot+1:], "0123456789") == "" {
		return false
	}
	ending, known := publicsuffix.PublicSuffix(asciiHost(name))
	return known || strings.IndexByte(ending, '.') >= 0
}

// asciiHost is a host as it is asked for. One that is longer than a name can be keeps its
// letters, since the time to encode one grows with the square of its length.
func asciiHost(name string) string {
	name = strings.ToLower(name)
	if len(name) > maxDomain || strings.IndexFunc(name, func(c rune) bool { return c >= utf8.RuneSelf }) < 0 {
		return name
	}
	ascii, _ := idna.Punycode.ToASCII(strings.ToLower(norm.NFKC.String(name)))
	return ascii
}

// keyOf is the [Link].Key of an address without its scheme.
func keyOf(address string) string {
	end := strings.IndexAny(address+"/", "/?#")
	return strings.TrimPrefix(asciiHost(address[:end]), "www.") + strings.TrimRight(address[end:], "/")
}

// withoutEnd is an address without the stops behind it, which are the sentence's, and without
// a bracket there that it does not open.
func withoutEnd(address string) string {
	round := strings.Count(address, ")") - strings.Count(address, "(")
	square := strings.Count(address, "]") - strings.Count(address, "[")
	for ; address != ""; address = address[:len(address)-1] {
		switch c := address[len(address)-1]; {
		case c == ')' && round > 0:
			round--
		case c == ']' && square > 0:
			square--
		case strings.IndexByte(".,:;!?*_~'", c) < 0:
			return address
		}
	}
	return ""
}
