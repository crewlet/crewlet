package advisor

import (
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/crewlet/crewlet/internal/config"
)

// WHAT LEADS SOMEWHERE IS KNOWN BY WHAT ELSE IT CANNOT BE, never by what a host looks like:
// one can be written in any script, with any of several dots, and end in most of the words a
// sentence holds. So a name with a dot in it is an address, unless the engine's own words say
// it, or it is a setting, a file, a version or an abbreviation; and what stands behind a slash
// is one whoever's name stands before it, since that is where anybody can put a page.

// asRead is text as whoever follows an address in it reads it: each letter, digit, dot and
// slash as the plain one, however it was written.
func asRead(text string) string { return plainMarks.Replace(norm.NFKC.String(text)) }

// plainMarks are the dots and slashes a browser or a person reads as plain ones that NFKC
// leaves alone, and dots in a row, which no name has.
var plainMarks = strings.NewReplacer("。", ".", "·", ".", "‧", ".", "∙", ".", "⋅", ".", "•", ".", "۔", ".", "ꓸ", ".",
	"(.)", ".", "(dot)", ".", "⁄", "/", "∕", "/", `\`, "/", "..", " ")

// parting are the marks that part two names with no space between them. None stands in a
// host's name or before its path.
const parting = ",;=()[]{}<>|+&!*~^$`\"'“”„‘’‚«»‹›—–"

// pieces is what stands between text's spaces and parting marks.
func pieces(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(parting, r) })
}

// behind are the marks that end a host's name with more of the address after them.
const behind = "/:?#%"

// unmarked is piece without the marks a sentence puts around it, or the IPv6 address it is,
// some of whose own marks those are. A slash at its end is a path's.
func unmarked(piece string) (name, ip string) {
	host, _, _ := strings.Cut(piece, "/")
	for _, each := range []string{host, strings.TrimRight(host, "."), strings.TrimRight(host, ".:")} {
		if addr, err := netip.ParseAddr(each); err == nil && addr.Is6() {
			return "", strings.ToLower(each)
		}
	}
	return strings.TrimRightFunc(strings.TrimLeftFunc(piece, unicode.IsPunct),
		func(r rune) bool { return r != '/' && unicode.IsPunct(r) }), ""
}

// vouch lets text name again every address, file and other dotted name that words of the
// engine's own say: whole, and each host or file of a path by itself.
func (s *Shown) vouch(words string) {
	for _, piece := range pieces(asRead(words)) {
		name, ip := unmarked(piece)
		if ip != "" {
			s.names[ip] = true
			continue
		}
		if _, address, link := strings.Cut(name, "://"); link {
			name = address
		}
		if !strings.ContainsAny(name, ".:") {
			continue
		}
		name = strings.ToLower(name)
		s.names[name] = true
		for _, part := range strings.FieldsFunc(name, func(r rune) bool { return strings.ContainsRune(behind, r) }) {
			if strings.Contains(part, ".") {
				s.names[part] = true
			}
		}
	}
}

// address is the first thing in text, as [asRead] reads it, that leads somewhere: a link, a
// mail address or a login, an IP address, or a host with what is behind it; "" where nothing
// does.
func (s *Shown) address(text string) string {
	for _, piece := range pieces(instantShaped().ReplaceAllString(text, " ")) {
		name, ip := unmarked(piece)
		switch {
		case strings.Contains(piece, "@") || strings.Contains(piece, "://") || escaped().MatchString(piece):
			return piece
		case ip != "":
			if !s.names[ip] {
				return ip
			}
		case !s.names[strings.ToLower(name)] && s.leads(name):
			return name
		}
	}
	return ""
}

// escaped is a mark as a link hides it, and portBehind a port with nothing or a path behind
// it. Compiled at first use, as [recordShaped] is.
var (
	escaped    = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`%[0-9A-Fa-f]{2}`) })
	portBehind = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^:\d{1,5}(?:/|$)`) })
)

// leads reports whether name leads somewhere, by any part of it.
func (s *Shown) leads(name string) bool {
	for {
		end := strings.IndexAny(name, behind)
		if end < 0 {
			return s.host(strings.TrimFunc(name, unicode.IsPunct), "")
		}
		if s.host(strings.TrimFunc(name[:end], unicode.IsPunct), name[end:]) {
			return true
		}
		name = name[end+1:]
	}
}

// host reports whether part, a name with more of its address right behind it, is a host's.
func (s *Shown) host(part, more string) bool {
	lower := strings.ToLower(part)
	labels, port := strings.Split(lower, "."), portBehind().MatchString(more)
	last := labels[len(labels)-1]
	switch vouched := s.names[lower]; {
	case numericHost(labels, more):
		return !vouched
	case len(labels) == 1:
		return port && !vouched && strings.ContainsFunc(part, unicode.IsLetter)
	case endsNoHost(labels):
		return false
	case more != "" && more[0] != ':':
		return true
	case vouched || slices.Contains(fileEndings, last):
		return false
	}
	return port || !config.NamesSetting(part, s.company) && !config.NamesSetting(lower, s.company)
}

// numericHost reports whether labels, with more behind them, are an IPv4 address as a browser
// takes one: four numbers, one of them in hexadecimal, which no version is written in, or one
// number with a port or a path.
func numericHost(labels []string, more string) bool {
	hex, small := false, true
	for _, label := range labels {
		digits, isHex := strings.CutPrefix(label, "0x")
		base := 10
		if isHex {
			base = 16
		}
		n, err := strconv.ParseUint(digits, base, 32)
		if err != nil {
			return false
		}
		hex, small = hex || isHex, small && n < 256
	}
	if len(labels) == 1 {
		return more != "" && (hex || len(labels[0]) >= 8)
	}
	return hex || len(labels) == 4 && small
}

// endsNoHost reports whether labels, in lower case and more than one, end as no host's name
// does. Every one ends in two letters or more and nothing else, or in those of another script
// as DNS writes them, under a name somebody could register, which has no underscore. So none
// is a version, a size (3.4GB), an abbreviation (e.g), a database's own log (db-wal) or a part
// of a setting's name (token_budget.day).
func endsNoHost(labels []string) bool {
	last := labels[len(labels)-1]
	return len(last) == 1 && last[0] < unicode.MaxASCII ||
		strings.ContainsAny(last, "0123456789_-") && !strings.HasPrefix(last, "xn--") ||
		strings.Contains(labels[len(labels)-2], "_")
}

// fileEndings end the names of files the engine, its host and its source keep. None ends a
// host's name ([TestNoFileEndingIsAHostsEnd]), so a page's, a script's and a process id's
// (.md, .py, .sh, .pid) are not here.
var fileEndings = []string{"bak", "blk", "cfg", "conf", "crt", "csr", "css", "csv", "db", "env", "go", "gz", "html",
	"idx", "ini", "js", "json", "jsonl", "key", "lock", "log", "mjs", "mod", "pack", "patch", "pem", "service", "sock",
	"socket", "sql", "tar", "tgz", "timer", "tmp", "toml", "ts", "tsx", "txt", "wal", "xml", "yaml", "yml", "zst"}

// telephone is the first telephone number in text, as [asRead] reads it, "" where it has none:
// digits behind a plus, or seven and more in three groups, behind a zero or around a prefix
// in parentheses. A day, an instant and a uuid are none, nor is an address the engine's own
// words say, nor a version: past its first, no group of a telephone's is a single digit.
func (s *Shown) telephone(text string) string {
	text = recordShaped().ReplaceAllStringFunc(instantShaped().ReplaceAllString(text, " , "), func(id string) string {
		if isUUID(id) {
			return " , "
		}
		return id
	})
	for _, run := range groupShaped().FindAllString(text, -1) {
		groups := strings.FieldsFunc(run, func(r rune) bool { return r < '0' || r > '9' })
		if len(strings.Join(groups, "")) < minDialled || s.names[run] {
			continue
		}
		single := slices.ContainsFunc(groups[1:], func(group string) bool { return len(group) == 1 })
		if len(groups) > 2 && !single || strings.ContainsAny(run, "+(") || len(groups[0]) > 1 && groups[0][0] == '0' {
			return run
		}
	}
	return ""
}

// minDialled is how many digits a telephone number has at the least, and longDigits how many
// make one of a run with no mark in it: past what a count or a port has, and a size says
// itself in fewer.
const (
	minDialled = 7
	longDigits = 10
)

// groupShaped is digits in groups, parted as a telephone number's are.
var groupShaped = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\+?(?:\(\d+\)|\d+)(?:[ ./-]{0,2}(?:\(\d+\)|\d+))*`)
})

// instantShaped is a day of this century, with the time of day where it says one.
var instantShaped = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\b(?:20\d\d[-./](?:0[1-9]|1[0-2])[-./](?:0[1-9]|[12]\d|3[01])` +
		`|(?:0?[1-9]|[12]\d|3[01])[-./](?:0?[1-9]|[12]\d|3[01])[-./]20\d\d)` +
		`(?:[Tt ]\d\d:\d\d(?::\d\d(?:\.\d+)?)?)?(?:[Zz]|[+-]\d\d:?\d\d)?\b`)
})

// isUUID reports whether id, which [recordShaped] matched, is a uuid rather than a name with
// a number behind it.
func isUUID(id string) bool { return strings.Count(id, "-") == 4 }

// dialled reports whether id, which [recordShaped] matched, may hide a telephone number.
func dialled(id string) bool { return !isUUID(id) && digitsIn(id) >= minDialled }

// digitsIn is how many digits text holds.
func digitsIn(text string) int {
	n := 0
	for _, r := range text {
		if r >= '0' && r <= '9' {
			n++
		}
	}
	return n
}
