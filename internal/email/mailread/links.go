package mailread

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// maxHost is how long the name of a host may be (RFC 1035, section 2.3.4). Working out how
// a longer one is written takes time that grows with its square.
const maxHost = 253

// target is where a link leads.
type target struct {
	address string // empty where it leads nowhere, or to another place in the page
	host    string // in ASCII, or empty where there is none
}

// targetOf reads the address of a link as a browser does, which forgives much (the URL
// standard, section 4.4): \ for /, slashes that are missing or too many, line ends in the
// middle. What stands before an @ in it is not a host, whatever it looks like.
func targetOf(base, link string) target {
	link = strings.TrimFunc(link, func(c rune) bool { return c <= ' ' })
	link = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(link)
	if link == "" || link[0] == '#' {
		return target{}
	}
	scheme, rest, ok := cutScheme(link)
	if !ok {
		if from, err := url.Parse(base); err == nil && from.Host != "" {
			if to, err := from.Parse(strings.ReplaceAll(link, `\`, "/")); err == nil {
				return targetOf("", to.String())
			}
		}
		if len(link) < 2 || strings.Trim(link[:2], `/\`) != "" {
			return target{address: link}
		}
		scheme, rest = "https", link // as in //example.com
	}
	switch scheme {
	case "http", "https", "ftp":
		rest = strings.TrimLeft(rest, `/\`)
		end := strings.IndexAny(rest+"/", `/\?#`)
		host, port := rest[:end], ""
		host = host[strings.LastIndexByte(host, '@')+1:]
		if at := strings.LastIndexByte(host, ':'); at >= 0 && strings.Trim(host[at+1:], "0123456789") == "" {
			host, port = host[:at], host[at:]
		}
		host = hostOf(host)
		return target{scheme + "://" + host + port + rest[end:], host}
	case "mailto":
		to, _, _ := strings.Cut(unescaped(rest), "?")
		return target{link, hostOf(to[strings.LastIndexByte(to, '@')+1:])}
	case "blob", "data", "javascript", "vbscript": // it holds what it opens
		return target{address: cut(link, maxExample)}
	}
	return target{address: link}
}

// cutScheme cuts an address behind its scheme, which is returned in lower case.
func cutScheme(link string) (scheme, rest string, ok bool) {
	scheme, rest, ok = strings.Cut(link, ":")
	scheme = strings.ToLower(scheme)
	return scheme, rest, ok && scheme != "" && 'a' <= scheme[0] && scheme[0] <= 'z' &&
		strings.Trim(scheme, "abcdefghijklmnopqrstuvwxyz0123456789+-.") == ""
}

// hostOf is the name of a host as it is asked for: in ASCII and in lower case.
func hostOf(name string) string {
	name = strings.TrimSuffix(strings.ToLower(strings.ToValidUTF8(unescaped(name), "\ufffd")), ".")
	if plainASCII(name) || len(name) > maxHost {
		return name
	}
	if ascii, err := idna.Lookup.ToASCII(name); err == nil {
		return ascii
	}
	ascii, _ := idna.Punycode.ToASCII(name)
	return ascii
}

// site is the part of a host that one owner has: example.com of www.example.com, and all of
// an IP address.
func site(host string) string {
	if own, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil && strings.Trim(host, "0123456789.") != "" {
		return own
	}
	return host
}

// hostNamed is the host that a word names, or nothing. A word such as setup.sh names a
// file, and one such as here.It is the end of a sentence without a blank behind it.
func hostNamed(word string) string {
	word = strings.TrimFunc(word, func(c rune) bool { return unicode.IsPunct(c) || unicode.IsSymbol(c) })
	low := strings.ToLower(word)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		return targetOf("", word).host
	}
	name := word[strings.LastIndexByte(word, '@')+1:]
	name = name[:strings.IndexAny(name+"/", "/?#:")]
	dot := strings.LastIndexByte(name, '.')
	if dot < 0 || len(name) > maxHost || strings.Contains(name, "..") || strings.ContainsFunc(name, func(c rune) bool {
		return c != '.' && c != '-' && !unicode.IsLetter(c) && !unicode.IsDigit(c) && !unicode.IsMark(c)
	}) {
		return ""
	}
	end := strings.ToLower(name[dot+1:])
	if !strings.HasPrefix(low, "www.") && (end != name[dot+1:] && name != strings.ToUpper(name) || isFileToo(end)) {
		return ""
	}
	host := hostOf(name)
	suffix, known := publicsuffix.PublicSuffix(host)
	if !known && !strings.Contains(suffix, ".") || suffix == host {
		return ""
	}
	return host
}

// isFileToo is whether a file's name can end as a host's does.
func isFileToo(end string) bool {
	switch end {
	case "cc", "md", "mov", "pl", "ps", "py", "rs", "sh", "zip":
		return true
	}
	return false
}

// alphabets are those with letters that look like ones of another. No word is written in
// two of them.
var alphabets = []*unicode.RangeTable{
	unicode.Latin, unicode.Cyrillic, unicode.Greek, unicode.Armenian, unicode.Cherokee, unicode.Coptic, unicode.Georgian,
	unicode.Hebrew, unicode.Arabic,
}

// isMixed is whether one of the words between the dots of a host has letters of two
// alphabets.
func isMixed(host string) bool {
	for word := range strings.SplitSeq(host, ".") {
		var found *unicode.RangeTable
		for _, c := range word {
			for _, table := range alphabets {
				if !unicode.Is(table, c) {
					continue
				}
				if found != nil && found != table {
					return true
				}
				found = table
			}
		}
	}
	return false
}

// checkHosts counts the hosts with letters of several alphabets in a text that is seen.
func (s *sheet) checkHosts(text string) {
	if plainASCII(text) || !strings.Contains(text, ".") {
		return
	}
	for word := range strings.FieldsSeq(text) {
		if !plainASCII(word) && isMixed(word) {
			if host := hostNamed(word); host != "" {
				s.r.sign(SignMixedLetters, 1, s.r.name(word, maxExample))
			}
		}
	}
}

// link is where a start tag leads.
type link struct {
	target
	bare  string // what is compared with the words of the link
	place int    // in the addresses of the message
	mixed string // the host, where it has letters of several alphabets
}

// linkOf is where the address in an attribute of e leads.
func (w *walk) linkOf(e *start, attribute string) *link {
	if e.link == nil {
		address, _ := e.get(attribute)
		e.link = w.r.linkTo(targetOf(w.page.base, address))
	}
	return e.link
}

// linkTo notes where a link of the message leads.
func (r *reader) linkTo(to target) *link {
	l := &link{target: to}
	if l.address == "" {
		return l
	}
	address, _ := cleaned(l.address)
	address = strings.ReplaceAll(address, " ", "%20")
	l.bare = bare(address)
	if len(l.host) <= maxHost {
		if name, err := idna.Punycode.ToUnicode(l.host); err == nil && isMixed(name) {
			l.mixed = r.name(name, maxExample)
		}
	}
	var known bool
	if l.place, known = r.places[address]; !known {
		l.place = len(r.addresses)
		r.places[address] = l.place
		r.addresses = append(r.addresses, address)
	}
	return l
}

// leads writes where a link leads, behind the words of it that are seen. line is how many
// lines there were before them.
func (s *sheet) leads(to *link, words string, line int) {
	mark := s.linkMark(to, words)
	if mark == "" {
		return
	}
	if len(s.now) == 0 && len(s.lines) > line { // its words were a paragraph
		s.lines[len(s.lines)-1].text += " " + mark
		return
	}
	s.blank = true
	s.put(mark)
	s.blank = false
}

// linkMark is the remark about a link with these words, or nothing where the words are its
// address. What is odd about it is counted.
func (s *sheet) linkMark(to *link, words string) string {
	if to.address == "" {
		return ""
	}
	if to.mixed != "" {
		s.r.sign(SignMixedLetters, 1, to.mixed)
	}
	for word := range strings.FieldsSeq(words) {
		named := hostNamed(word)
		if named != "" && to.host != "" && site(named) != site(to.host) {
			s.r.sign(SignLinkElsewhere, 1, s.r.name(named+" opens "+to.host, maxExample))
			break
		}
	}
	if bare(strings.Join(strings.Fields(words), "")) == to.bare {
		return ""
	}
	return linkMark + strconv.Itoa(to.place) + markShut
}

// bare is an address without what does not change where it leads: how it begins, the case
// of its host, and a slash at its end. The case of what stands behind the host does.
func bare(address string) string {
	for _, scheme := range []string{"https://", "http://", "mailto:"} {
		if len(address) >= len(scheme) && strings.EqualFold(address[:len(scheme)], scheme) {
			address = address[len(scheme):]
			break
		}
	}
	host := strings.IndexAny(address+"/", "/?#")
	return strings.TrimSuffix(strings.ToLower(address[:host])+address[host:], "/")
}
