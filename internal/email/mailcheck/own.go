package mailcheck

import (
	"hash/maphash"
	"iter"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// Own tells what the agent of a run said itself from what it read, one call of a tool after
// another. Nobody's own words bear out what they say, and many a tool gives back what it was
// given. The zero value is a run that has read nothing yet.
//
// WHAT STOOD SOMEWHERE BEFORE THE AGENT WROTE IT IS NOT ITS OWN: a link that a search found and
// that it opens then, a passage that it copies, the address of whom it answers.
//
// A text comes back as its own where all its words do, one behind the other, and are enough for
// a passage ([inARow]). A shorter one is most often what the agent asked about, and a part of a
// longer one stands in other texts too. A LINK DOES HOWEVER SHORT IT IS, or one that it made up
// would count as read once any tool has repeated it, and WHATEVER THE TOOL PUT BEHIND IT ([beginnings]).
// So does a longer address that begins with one that the agent guessed: to count, it has to be quoted.
type Own struct {
	// To is whom the agent writes to, whose address may be of its own choice. IT IS LOOKED FOR AS THE RULE
	// ABOUT IT DOES ([mailtext.Address.StandsIn]) and not as a link, which is less than an address may be:
	// before the @ of secret|a@example.org a link has the a alone.
	To    mailtext.Address
	hasTo bool // whether it stood in what the agent read

	read  []string        // the words of all that it read
	links map[uint64]bool // and the links in that, by the digest of their keys
	kept  said            // what it gave to tools that may show it to others again
}

// said are texts by their words, links by the digest of their keys, and whether [Own].To is among them.
type said struct {
	texts []string
	links map[uint64]bool
	to    bool
}

// ownMark stands in the place of what the agent wrote itself.
const ownMark = "[as the agent wrote it]"

// Read notes something that the agent has read, and none of its calls gave back.
func (o *Own) Read(text string) { o.note(spell(text)) }

func (o *Own) note(s spelled) {
	if o.links == nil {
		o.links = map[uint64]bool{}
	}
	o.hasTo = o.hasTo || o.To.StandsIn(s.text)
	o.read = append(o.read, s.keys)
	for _, l := range slices.Concat(s.links, s.tagged) {
		o.links[maphash.String(digests, l.Key)] = true
	}
}

// Answer is what a tool gave back, without what the agent had said itself: in this call, or in
// one before it to a tool that may keep what it is given, as this one does where keeps says so.
// Where there is something of that in it, it comes back as a person reads it.
func (o *Own) Answer(given iter.Seq[string], keeps bool, answer string) string {
	now := said{links: map[uint64]bool{}}
	for text := range given {
		s := spell(text)
		now.to = now.to || !o.hasTo && (o.To.StandsIn(text) || o.To.StandsIn(s.text))
		if s.halves >= 2*inARow && !slices.ContainsFunc(o.read, func(r string) bool { return strings.Contains(r, s.keys) }) {
			now.texts = append(now.texts, s.keys)
		}
		for _, l := range slices.Concat(s.links, s.tagged, withoutScheme(s.text)) {
			var its []uint64 // a tool may give a link back without what stood right behind it
			for digest := range beginnings(l.Key) {
				if its = append(its, digest); o.links[digest] {
					its = its[:0] // that far the agent had read it
				}
			}
			for _, digest := range its {
				now.links[digest] = true
			}
		}
	}
	back := spell(answer)
	rest, some := back.without(o.kept, now)
	if (now.to || o.kept.to) && (o.To.StandsIn(answer) || o.To.StandsIn(rest)) {
		rest, some = o.To.Without(rest, ownMark), true
	}
	if some {
		answer = rest
		back = spell(rest)
	}
	o.note(back)
	if keeps {
		o.kept.add(now)
	}
	return answer
}

func (s *said) add(more said) {
	s.to = s.to || more.to
	for _, words := range more.texts {
		if !slices.Contains(s.texts, words) {
			s.texts = append(s.texts, words)
		}
	}
	if s.links == nil {
		s.links = map[uint64]bool{}
	}
	maps.Copy(s.links, more.links)
}

// withoutScheme are the words of a text that a tool makes a link of by the scheme that it puts
// before them, as of a page on a host whose name does not look like one.
func withoutScheme(text string) (links []mailtext.Link) {
	for _, word := range strings.Fields(text) {
		word = strings.TrimLeftFunc(word, func(c rune) bool { return !unicode.IsLetter(c) && !unicode.IsDigit(c) })
		if strings.ContainsAny(word, "./:") && !strings.Contains(word, "://") {
			links = append(links, mailtext.Links("https://"+word)...)
		}
	}
	return links
}

// spelled is a text word by word, so that two are alike whatever stands between their words: the
// lines, the quotes, the tags, the links.
type spelled struct {
	text   string // as a person reads it
	keys   string // its words, with a blank before each and behind the last
	halves int    // how many words that are, by the halves of [word]
	at     []spelledWord
	links  []mailtext.Link // in text
	tagged []mailtext.Link // in its tags
}

// spelledWord is where a word stands in the text and begins in its keys, and how many links
// stand before it.
type spelledWord struct {
	span
	key, links int
}

// deepest is how often a text is made readable at most: as often as one of a page stands in the
// answer of a program that stands in another one's.
const deepest = 3

func spell(raw string) spelled {
	s := spelled{text: raw}
	for i := range deepest {
		if i > 0 && !strings.ContainsAny(s.text, `\&<`) {
			break
		}
		shown, tagged := legible(s.text)
		if shown == s.text {
			break
		}
		s.text, s.tagged = shown, append(s.tagged, tagged...)
	}
	s.links = mailtext.Links(s.text)
	var keys strings.Builder
	from := 0
	for i := range len(s.links) + 1 {
		to, next := len(s.text), len(s.text)
		if i < len(s.links) {
			to, next = s.links[i].From, s.links[i].To
		}
		for w := range words(s.text[from:to]) {
			s.at = append(s.at, spelledWord{span{from + w.from, from + w.to}, keys.Len(), i})
			s.halves += w.halves
			keys.WriteByte(' ')
			keys.WriteString(w.key)
		}
		from = next
	}
	keys.WriteByte(' ')
	s.keys = keys.String()
	return s
}

// wordAt is the first word that begins at a place in the keys, or behind it.
func (s *spelled) wordAt(key int) int {
	i, _ := slices.BinarySearchFunc(s.at, key, func(w spelledWord, key int) int { return w.key - key })
	return i
}

// without is the text with a mark in the place of what the agent said in it, and whether there
// was anything of that. A link that isn't the agent's stays, also in the middle of its words, and
// so does what a tool put right behind one that is. A link of a tag stands behind the text.
func (s *spelled) without(own ...said) (text string, some bool) {
	// ownPart is how much of a link the agent said: the longest one of its own that it begins with.
	ownPart := func(l mailtext.Link) (end int) {
		for digest, to := range beginnings(l.Key) {
			if slices.ContainsFunc(own, func(o said) bool { return o.links[digest] }) {
				end = to
			}
		}
		return end
	}
	mine := make([]bool, len(s.at))
	for _, o := range own {
		for _, words := range o.texts {
			for from := 0; ; {
				at := strings.Index(s.keys[from:], words)
				if at < 0 {
					break
				}
				first := from + at
				from = first + len(words) - 1 // the blank behind it is the next word's too
				for i := s.wordAt(first); i < s.wordAt(from); i++ {
					mine[i] = true
				}
			}
		}
	}
	var edits []edit
	for i := 0; i < len(mine); i++ {
		if !mine[i] {
			continue
		}
		part := s.at[i].span
		for ; i+1 < len(mine) && mine[i+1]; i++ {
			if between := s.links[s.at[i].links:s.at[i+1].links]; slices.ContainsFunc(between, func(l mailtext.Link) bool { return ownPart(l) < len(l.Key) }) {
				break
			}
			part.to = s.at[i+1].to
		}
		edits = append(edits, edit{part, ownMark})
	}
	within := 0
	for _, l := range s.links {
		for within < len(edits) && edits[within].to <= l.From {
			within++
		}
		if end := ownPart(l); end > 0 && (within == len(edits) || edits[within].from > l.From) {
			behind := l.Key[end:]
			if slices.ContainsFunc(mailtext.Links(behind), func(l mailtext.Link) bool { return ownPart(l) > 0 }) {
				behind = "" // where another of its own stands
			}
			edits = slices.Insert(edits, within, edit{span{l.From, l.To}, ownMark + behind})
		}
	}
	text = apply(s.text, edits)
	for _, l := range s.tagged {
		if ownPart(l) > 0 {
			some = true
		} else {
			text += "\nhttps://" + l.Key
		}
	}
	return text, some || len(edits) > 0
}
