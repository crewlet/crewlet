package textindex

import "strings"

// The English stemmer: Porter2, the Snowball project's, written from its published definition
// (https://snowballstem.org/algorithms/english/stemmer.html), with this package's exceptions to it, each
// marked OURS: a company's writing keeps apart words the definition joins ("product" and "production",
// "engine" and "engineer"), and joins ones it parts ("VM" and "VMs", "notify" and "notification").

// stem is the English stem of word, which is lower-case ASCII letters, written over buf. It is never
// longer than word, and word begins with its [needle].
func stem(buf *[MaxTermLength]byte, word []byte) []byte {
	if s := irregular(word); s != "" {
		return append(buf[:0], s...)
	}
	w := append(buf[:0], word...)
	if len(w) < 3 {
		return w
	}
	// A CONSONANT Y, one that opens the word or follows a vowel, is written in upper case meanwhile.
	for i, c := range w {
		if c == 'y' && (i == 0 || isVowel(w[i-1])) {
			w[i] = 'Y'
		}
	}
	// The regions a suffix may go from: r1 begins after the first consonant that follows a vowel, and r2
	// after the first that does within r1.
	r1 := regionAfter(w, 0)
	for _, opening := range wholeOpenings {
		if hasPrefix(w, opening) {
			r1 = len(opening)
			break
		}
	}
	r2 := regionAfter(w, r1)

	w = withoutPast(withoutPlural(w), r1)
	if n := len(w) - 1; n > 1 && (w[n] == 'y' || w[n] == 'Y') && !isVowel(w[n-1]) {
		w[n] = 'i'
	}
	// OURS: "notification" is "notify", as "notified" is; the definition ends it at "notif".
	if k := len(w) - len("ification"); k >= r1 && hasSuffix(w, "ification") {
		w = w[:k+len("ifi")]
	}
	w = rewritten(w, derivedEndings, r1, r2)
	w = rewritten(w, nestedEndings, r1, r2)
	w = withoutEnding(w, r2)
	switch n := len(w) - 1; {
	case w[n] == 'e' && (n >= r2 || n >= r1 && !endsShort(w[:n])),
		w[n] == 'l' && n >= r2 && n > 0 && w[n-1] == 'l':
		w = w[:n]
	}
	for i, c := range w {
		if c == 'Y' {
			w[i] = 'y'
		}
	}
	return w
}

// needle is what every word whose stem is term begins with: term, less an end a stem writes otherwise than
// its word does ("happi" for "happy", "hope" for "hoping", "tie" for "tying", "capabl" for "capability").
func needle(term string) string {
	n := len(term) - 1
	switch {
	case n < 1:
		return term
	case n > 1 && term[n] == 'e' && term[n-1] == 'i':
		return term[:n-1]
	case term[n] == 'i', term[n] == 'e', term[n] == 'y', term[n] == 'l' && term[n-1] == 'b':
		return term[:n]
	}
	return term
}

// irregular is the stem of a word the rules would get wrong, and "" for any other.
func irregular(word []byte) string {
	switch string(word) {
	case "skis":
		return "ski"
	case "skies":
		return "sky"
	case "idly":
		return "idl"
	case "gently":
		return "gentl"
	case "ugly":
		return "ugli"
	case "early":
		return "earli"
	case "only":
		return "onli"
	case "singly":
		return "singl"
	case "sky", "news", "howe", "atlas", "cosmos", "bias", "andes":
		return string(word)
	// OURS: "this" is no plural, though withoutPlural would read one, and the rest are parted from their family.
	case "this":
		return "this"
	case "cpus":
		return "cpu"
	case "gpus":
		return "gpu"
	case "creation", "creations":
		return "creat"
	case "failure", "failures":
		return "fail"
	}
	return ""
}

// wholeOpenings are the openings no suffix is taken from within: r1 begins after one.
var wholeOpenings = []string{
	"gener", "commun", "arsen", "past", "univers", "later", "emerg", "organ", "inter",
	// OURS: "production" is not "product", nor "customer" "custom", nor "important" "import".
	"accounta", "author", "business", "container", "conversi", "customer", "depart", "engineer",
	"identic", "importan", "initiativ", "integrit", "objectiv", "person", "posit", "product",
	"responsi", "several", "terminal",
}

// withoutPlural is w without a plural's ending.
func withoutPlural(w []byte) []byte {
	n := len(w)
	switch {
	case hasSuffix(w, "sses"), n > 4 && (hasSuffix(w, "ies") || hasSuffix(w, "ied")):
		return w[:n-2]
	case hasSuffix(w, "ies"), hasSuffix(w, "ied"):
		return w[:n-1]
	case w[n-1] != 's', hasSuffix(w, "us"), hasSuffix(w, "ss"):
		return w
	// OURS is the second: a word that opens with two consonants is an abbreviation's plural ("VMs", "PRs",
	// "CLIs"), which the definition, looking for a vowel before the s, leaves as it is.
	case hasVowel(w[:n-2]), !isVowel(w[0]) && !isVowel(w[1]):
		return w[:n-1]
	}
	return w
}

// withoutPast is w without a past tense's or a present participle's ending, or an adverb's made of one.
func withoutPast(w []byte, r1 int) []byte {
	for _, end := range [...]string{"eedly", "eed"} {
		if !hasSuffix(w, end) {
			continue
		}
		k := len(w) - len(end)
		switch string(w[:k]) {
		case "proc", "exc", "succ":
			return w
		}
		if k < r1 {
			return w
		}
		return append(w[:k], "ee"...)
	}
	for _, end := range [...]string{"ingly", "edly", "ing", "ed"} {
		if !hasSuffix(w, end) {
			continue
		}
		base := w[:len(w)-len(end)]
		if end == "ing" {
			switch string(base) {
			case "inn", "out", "cann", "herr", "earr", "even":
				return w
			}
			if len(base) == 2 && base[1] == 'y' { // "dying" is "die"
				return append(base[:1], "ie"...)
			}
		}
		if !hasVowel(base) {
			return w
		}
		return restored(base, r1)
	}
	return w
}

// restored is a word its past ending was taken from, with the e the ending dropped put back ("rated",
// "hoping") or the consonant it doubled taken off ("stopped").
func restored(w []byte, r1 int) []byte {
	n := len(w)
	switch {
	case hasSuffix(w, "at"), hasSuffix(w, "bl"), hasSuffix(w, "iz"):
		return append(w, 'e')
	case n > 1 && w[n-1] == w[n-2] && strings.IndexByte("bdfgmnprt", w[n-1]) >= 0:
		if n == 3 && strings.IndexByte("aeo", w[0]) >= 0 { // "add", "egg", "off"
			return w
		}
		return w[:n-1]
	case r1 >= n && endsShort(w):
		return append(w, 'e')
	}
	return w
}

// ending is a suffix and what is written in its place.
type ending struct{ from, to string }

// The endings of words made from others, each list the longest first.
var (
	derivedEndings = []ending{
		{"ational", "ate"}, {"fulness", "ful"}, {"iveness", "ive"}, {"ization", "ize"}, {"ousness", "ous"},
		{"biliti", "ble"}, {"lessli", "less"}, {"tional", "tion"},
		{"alism", "al"}, {"aliti", "al"}, {"ation", "ate"}, {"entli", "ent"}, {"fulli", "ful"},
		{"iviti", "ive"}, {"ogist", "og"}, {"ousli", "ous"},
		{"abli", "able"}, {"alli", "al"}, {"anci", "ance"}, {"ator", "ate"}, {"enci", "ence"}, {"izer", "ize"},
		{"bli", "ble"}, {"ogi", "og"}, {"li", ""},
	}
	nestedEndings = []ending{
		{"ational", "ate"}, {"tional", "tion"},
		{"alize", "al"}, {"ative", ""}, {"icate", "ic"}, {"iciti", "ic"},
		{"ical", "ic"}, {"ness", ""}, {"ful", ""},
	}
	lastEndings = []string{
		"ement", "able", "ance", "ence", "ible", "ment",
		"ant", "ate", "ent", "ion", "ism", "iti", "ive", "ize", "ous", "al", "er", "ic",
	}
)

// rewritten is w with the first of endings it has written as its other half, where the ending lies within r1
// and what stands before it allows: an l before ogi, a letter an adverb is made on before li, and all of
// ative within r2.
func rewritten(w []byte, endings []ending, r1, r2 int) []byte {
	for _, e := range endings {
		if !hasSuffix(w, e.from) {
			continue
		}
		k := len(w) - len(e.from)
		switch {
		case k < r1,
			e.from == "ogi" && !hasSuffix(w[:k], "l"),
			e.from == "li" && (k == 0 || strings.IndexByte("cdeghkmnrt", w[k-1]) < 0),
			e.from == "ative" && k < r2:
			return w
		}
		return append(w[:k], e.to...)
	}
	return w
}

// withoutEnding is w without the first of lastEndings it has, where that lies within r2, and an ion after an
// s or a t.
func withoutEnding(w []byte, r2 int) []byte {
	for _, end := range lastEndings {
		if !hasSuffix(w, end) {
			continue
		}
		k := len(w) - len(end)
		if k < r2 || end == "ion" && !hasSuffix(w[:k], "s") && !hasSuffix(w[:k], "t") {
			return w
		}
		return w[:k]
	}
	return w
}

// regionAfter is where w's letters go on after the first consonant that follows a vowel, read from the
// letter at i on, and w's end where none does.
func regionAfter(w []byte, i int) int {
	for i < len(w) && !isVowel(w[i]) {
		i++
	}
	for i < len(w) && isVowel(w[i]) {
		i++
	}
	return min(i+1, len(w))
}

// endsShort reports a word that ends in a short syllable, which an e after it was dropped from: a vowel and
// a consonant that are the whole word, or a vowel between two consonants, the last none of w, x and Y.
func endsShort(w []byte) bool {
	n := len(w)
	switch {
	case hasSuffix(w, "past"):
		return true
	case n < 2, isVowel(w[n-1]), !isVowel(w[n-2]):
		return false
	case n == 2:
		return true
	}
	return !isVowel(w[n-3]) && strings.IndexByte("wxY", w[n-1]) < 0
}

func isVowel(c byte) bool {
	switch c {
	case 'a', 'e', 'i', 'o', 'u', 'y':
		return true
	}
	return false
}

func hasVowel(w []byte) bool {
	for _, c := range w {
		if isVowel(c) {
			return true
		}
	}
	return false
}

func hasPrefix(w []byte, s string) bool { return len(w) >= len(s) && string(w[:len(s)]) == s }

func hasSuffix(w []byte, s string) bool { return len(w) >= len(s) && string(w[len(w)-len(s):]) == s }
