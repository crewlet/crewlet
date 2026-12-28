package door

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
	"golang.org/x/text/unicode/norm"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// oddities say for a model what a sign of mailread is.
var oddities = map[mailread.SignKind]string{
	mailread.SignNotShown:      "text that a style keeps off the page",
	mailread.SignTransparent:   "text without color",
	mailread.SignTiny:          "text in letters of a pixel or two",
	mailread.SignNoRoom:        "text in a box that has no room",
	mailread.SignOffPage:       "text that was moved off the page",
	mailread.SignSameColor:     "text in the color of what is behind it",
	mailread.SignCovered:       "text in a file that something was put over",
	mailread.SignDeleted:       "text in a file that its writer deleted and left in it",
	mailread.SignLinkElsewhere: "a link that names another site than it opens",
	mailread.SignNoWidth:       "characters that nobody sees",
	mailread.SignDirection:     "characters or styles that turn the direction of a text",
	mailread.SignTagLetters:    "letters in a form that is never shown",
	mailread.SignMixedLetters:  "a site whose name has letters of several alphabets",
	mailread.SignOtherLetters:  "text in a file that shows other letters than the file says they are",
	mailread.SignUnknownSet:    "text in a character set that nobody knows",
	mailread.SignContradiction: "a plain text that says other things than the page beside it",
	mailread.SignSecondSubject: "a second subject",
	mailread.SignBrokenPart:    "a part that is not written as it should be",
	mailread.SignBrokenLine:    "a header line that can't be read",
}

// What is said of an email that a signature alone proves. IT HOLDS ON A COPY THAT ANYBODY SENDS
// ON, to whomever he likes and whenever, and what gives that away is on lines that it may not be
// over. Many an honest one is like that too, so none of these is a no.
const (
	// openText: whoever has such an email can show of the words that were signed what he
	// likes, of an answer to him only what it quotes of his.
	openText = "a signature that leaves open how the text is divided and encoded, so whoever sent it on could choose which words show"
	openTo   = "a signature that leaves open to whom it was written, so whoever sent it on could write the company there"
	openDate = "a signature that leaves open when it was written, so it may be an old email that somebody sent on"
	oldDate  = "a signature from more than two weeks ago, so it may be an old email that somebody sent on"
	notToUs  = "To and Cc name nobody at the company"
)

// longAgo is how old an email is that nobody has only just written. Other servers try for five
// days to bring one (RFC 5321, section 4.5.4.1), and no more than that is a matter of days.
const longAgo = 14 * 24 * time.Hour

// isFromOwn is whether SPF proves the writer: a server that his own domain lists brought the
// email. Otherwise a signature alone does.
func isFromOwn(p mailproof.Result) bool { return p.SPF.Proves() == mailproof.Yes }

// facts are what is odd about an email, in the engine's words and with an example of the
// email's own. None decides anything here: they are for the check. A listed writer is one whose
// domain the company named itself, so it passes for nobody, however much it looks like its own.
//
// THEY SAY THE SAME WHEN THE EMAIL IS BROUGHT AGAIN, or its word would be none about it any
// more. So of the server that brings it there is only whether it has a name and whether SPF
// proves the writer by it, and of the time only whether the email is from long ago.
func facts(p mailproof.Result, helo string, m mailread.Message, own []string, isListed bool) []email.Fact {
	var list []email.Fact
	say := func(name, value string) { list = append(list, email.Fact{Name: name, Value: value}) }
	if !isListed && resembles(p.Writer.Domain(), own) {
		say("a writer whose domain looks like one of the company's own", p.Writer.Domain())
	}
	for _, other := range []struct {
		name    string
		address mailtext.Address
	}{
		{"another address in the writer's name", p.Shown},
		{"a Sender line with another address than the writer's", p.Sender},
		{"a Reply-To line with another address than the writer's", p.ReplyTo},
	} {
		if !other.address.IsZero() {
			say(other.name, other.address.String())
		}
	}
	open := func(line mailproof.Line) bool { return slices.Contains(p.Unproven, line) }
	us := func(list []mailread.Recipient) bool {
		return slices.ContainsFunc(list, func(r mailread.Recipient) bool { return within(r.Address.Domain(), own) })
	}
	switch to, cc := us(m.Header.To), us(m.Header.Cc); {
	case to && !open(mailproof.LineTo) || cc && !open(mailproof.LineCc):
	case to || cc:
		say(openTo, "")
	case len(m.Header.To)+len(m.Header.Cc) < mailread.MaxRecipients: // or some more may be named
		say(notToUs, "")
	}
	switch date := m.Header.Date; {
	case isFromOwn(p):
	case date.IsZero() || open(mailproof.LineDate):
		say(openDate, "")
	case time.Since(date) > longAgo:
		say(oldDate, "")
	}
	if open(mailproof.LineContentType) || open(mailproof.LineContentTransferEncoding) {
		say(openText, "")
	}
	if _, err := mailtext.ParseDomain(helo); err != nil {
		say("a mail server that gives itself no proper name", "")
	}
	for _, s := range m.Signs {
		name, known := oddities[s.Kind]
		if !known {
			name = strings.ReplaceAll(string(s.Kind), "_", " ")
		}
		if s.Count > 1 {
			name = fmt.Sprintf("%s, %d times", name, s.Count)
		}
		say(name, s.Example)
	}
	return list
}

// longName is how many letters a name needs before one that is nearly it, or holds it, is
// taken for it: most shorter ones are a letter away from some other word.
const longName = 5

// resembles is whether domain, which is none of own and below none, looks like one of them
// to somebody who reads over it: the name with one letter more, less or other, with signs
// that look like it, with another ending, or as a part of a longer one.
func resembles(domain string, own []string) bool {
	if within(domain, own) {
		return false
	}
	// What it ends in is nobody's own, and says nothing about whom it passes for.
	suffix, _ := publicsuffix.PublicSuffix(domain)
	labels := strings.Split(plain(strings.TrimSuffix(domain, "."+suffix)), ".")
	for _, o := range own {
		name, _, _ := strings.Cut(mailtext.Registered(strings.ToLower(o)), ".")
		name = plain(name)
		whole := strings.ReplaceAll(name, "-", "")
		for _, label := range labels {
			joined := strings.ReplaceAll(label, "-", "")
			if joined == whole || slices.Contains(strings.Split(label, "-"), name) {
				return true
			}
			if len(whole) >= longName && (strings.Contains(joined, whole) || isNear(joined, whole)) {
				return true
			}
		}
	}
	return false
}

// lookalikes are signs that one reads as others: the letters of Cyrillic and Greek that
// have the shape of Latin ones, and digits and pairs that pass for a letter.
var lookalikes = strings.NewReplacer(
	"\u0430", "a", "\u0441", "c", "\u0501", "d", "\u0435", "e", "\u04bb", "h", "\u0456", "l", "\u0458", "j",
	"\u043e", "o", "\u0440", "p", "\u051b", "q", "\u0455", "s", "\u051d", "w", "\u0445", "x", "\u0443", "y",
	"\u03b1", "a", "\u03b9", "l", "\u03bd", "v", "\u03bf", "o", "\u03c1", "p", "\u03c5", "u",
	"0", "o", "1", "l", "i", "l", "3", "e", "4", "a", "5", "s", "7", "t", "rn", "m", "vv", "w",
)

// plain is a domain as one reads it who doesn't look twice: without accents, and with one
// sign for all that look like it.
func plain(domain string) string {
	if read, err := idna.Punycode.ToUnicode(domain); err == nil {
		domain = read
	}
	return lookalikes.Replace(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFKD.String(domain)))
}

// isNear is whether one letter more, less or other, or two that changed places, make a of b.
func isNear(a, b string) bool {
	x, y := []rune(a), []rune(b)
	for len(x) > 0 && len(y) > 0 && x[0] == y[0] {
		x, y = x[1:], y[1:]
	}
	for len(x) > 0 && len(y) > 0 && x[len(x)-1] == y[len(y)-1] {
		x, y = x[:len(x)-1], y[:len(y)-1]
	}
	return len(x) <= 1 && len(y) <= 1 || len(x) == 2 && len(y) == 2 && x[0] == y[1] && x[1] == y[0]
}
