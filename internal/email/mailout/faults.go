package mailout

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
)

const (
	// maxFaults is how many places one answer names. An agent that has more to change
	// writes the email anew.
	maxFaults = 10
	// maxLinks is how many links an email may have. Each is looked for in all that the
	// agent read, and a letter has a few of them.
	maxLinks = 50
	// beside is how much of a line is shown on each side of a secret, in bytes: some ten
	// words, by which an agent finds the place in a text of its own.
	beside = 60
)

// Faults is what keeps an email from its check, each as a sentence that tells the agent
// what to change: a password, a key or a token, known by its shape or because Crewlet
// holds it, and a link that stands in nothing the agent read. There are none where the
// email may go on.
//
// text is all that the agent wrote, the subject on a line of its own among it, and given is
// all that it read, the email it answers among it. held finds the secrets that Crewlet
// holds, and nil is none. A caller that could not read them can't ask.
func Faults(text string, given []email.Source, held *redact.Known) []string {
	text = plainText(text) // as it leaves: what is left out may cut a secret in two
	if len(text) > MaxText {
		return []string{fmt.Sprintf("The text has %d bytes, and an email holds %d. Shorten it.", len(text), MaxText)}
	}
	faults := secretFaults(text, held)
	found := links(text)
	if len(found) > maxLinks {
		faults = append(faults, fmt.Sprintf("The email has more than %d links. Leave in those that the receiver needs.", maxLinks))
		found = nil
	}
	read := make([]string, len(given))
	for i, source := range given {
		read[i] = unescaped.Replace(strings.ToLower(source.Text))
	}
	for _, link := range found {
		if !slices.ContainsFunc(read, func(text string) bool { return stands(link, text) }) {
			faults = append(faults, "The link "+textcut.Ellipsis(hidden(link, held), 4*beside)+" stands in nothing that you have read. "+
				"Take it out, or write the one that does, letter for letter. If you read it where Crewlet can't see, quote that place as a source.")
		}
	}
	return faults[:min(len(faults), maxFaults)]
}

// secretFaults is a sentence for each line of text with a secret in it. The agent finds
// the place by what stands around it, and nobody who reads the sentence gets the secret.
func secretFaults(text string, held *redact.Known) (faults []string) {
	// The engine's own mark, where the agent copied one, stands for no secret of this text.
	text = strings.ReplaceAll(text, redact.Marker, "[")
	for line := range strings.SplitSeq(hidden(text, held), "\n") {
		first, last := strings.Index(line, redact.Marker), strings.LastIndex(line, redact.Marker)
		if first < 0 {
			continue
		}
		place := strings.ToValidUTF8(line[max(first-beside, 0):min(last+2*beside, len(line))], "")
		faults = append(faults, "A password, a key or a token stands where the mark is in this line: "+place+
			"\nNobody gets one by email, so take it out. If it is none, say it in other words.")
	}
	return faults
}

// hidden is text with a mark in the place of each secret.
func hidden(text string, held *redact.Known) string {
	if held != nil {
		text = held.Replace(text, redact.Marker+"secret]")
	}
	return redact.Secrets(text)
}

// links is what a mail program may make a link of in text, each once and as it is written.
// It stops behind the first one that is too many.
func links(text string) (found []string) {
	for word := range strings.FieldsFuncSeq(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("<>\"\\^`{|}", r) || r > '~' && unicode.IsPunct(r)
	}) {
		if link := linkIn(word); link != "" && !slices.Contains(found, link) {
			if found = append(found, link); len(found) > maxLinks {
				break
			}
		}
	}
	return found
}

// linkIn is the link that a word is or has in it, or nothing.
func linkIn(word string) string {
	low := strings.Map(func(r rune) rune { // of the same length
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}, word)
	at := strings.Index(low, "://")
	for at > 0 && strings.IndexByte("abcdefghijklmnopqrstuvwxyz0123456789+-.", low[at-1]) >= 0 {
		at--
	}
	if at < 0 {
		at = strings.Index(low, "mailto:")
	}
	if at >= 0 {
		return withoutEnd(word[at:])
	}
	word = withoutEnd(strings.TrimLeftFunc(word, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }))
	if !namesHost(word) {
		return ""
	}
	return word
}

// withoutEnd is a link without the signs behind it that belong to the sentence around it. A
// bracket is one of them where it was opened before the link.
func withoutEnd(link string) string {
	open := map[byte]int{
		')': strings.Count(link, ")") - strings.Count(link, "("),
		']': strings.Count(link, "]") - strings.Count(link, "["),
	}
	for {
		link = strings.TrimRight(link, ".,:;!?'*")
		if link == "" || open[link[len(link)-1]] <= 0 {
			return link
		}
		open[link[len(link)-1]]--
		link = link[:len(link)-1]
	}
}

// namesHost is whether a word begins with the name of a host. One such as setup.sh names a
// file, and one such as here.It is the end of a sentence without a blank behind it. An
// email address is none: it opens nothing.
func namesHost(word string) bool {
	end := strings.IndexAny(word+"/", "/?#:")
	name, path := word[:end], word[end:]
	if !strings.Contains(name, ".") || strings.ContainsFunc(name, func(r rune) bool {
		return r != '.' && r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	}) {
		return false
	}
	low := strings.ToLower(name)
	if strings.HasPrefix(low, "www.") {
		return true
	}
	ending := name[strings.LastIndexByte(name, '.')+1:]
	if ending != strings.ToLower(ending) && name != strings.ToUpper(name) || path == "" && slices.Contains(alsoFiles, ending) {
		return false
	}
	suffix, known := publicsuffix.PublicSuffix(low)
	return suffix != low && (known || strings.Contains(suffix, "."))
}

// alsoFiles are the endings that a host's name and a file's share.
var alsoFiles = []string{"cc", "md", "mov", "pl", "ps", "py", "rs", "sh", "zip"}

// unescaped undoes what JSON and HTML write in the middle of a link.
var unescaped = strings.NewReplacer(`\/`, "/", `\u0026`, "&", "&amp;", "&")

// stands is whether link stands in text, which is in lower case and unescaped. Text may go
// on behind it, but not in the middle of a word: a shorter link opens the same site, and
// carries nothing there.
func stands(link, text string) bool {
	link = strings.ToLower(link)
	if at := strings.Index(link, "://"); at >= 0 {
		link = link[at+len("://"):]
	}
	link = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(link, "mailto:"), "www."), "/")
	for at := 0; ; at++ {
		next := strings.Index(text[at:], link)
		if next < 0 {
			return false
		}
		at += next
		before, _ := utf8.DecodeLastRuneInString(strings.TrimSuffix(text[:at], "www."))
		after, size := utf8.DecodeRuneInString(text[at+len(link):])
		if after == '.' || after == ':' { // as in example.com.evil.example, or before a port
			after, _ = utf8.DecodeRuneInString(text[at+len(link)+size:])
		}
		if before != '.' && !goesOn(before) && !goesOn(after) {
			return true
		}
	}
}

// goesOn is whether r is a part of the name or the word that stands beside it in a link.
func goesOn(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || strings.ContainsRune("-_~%+=@$", r)
}
