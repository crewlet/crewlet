package textindex

import (
	"slices"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// MinTermLength is the shortest word kept, in bytes.
//
// Two, so "go", "ci", "k8s" and "s3" survive while single letters do not.
// A one-letter word matches nearly every document and carries no signal,
// and the posting list for "a" over a company's whole wiki is the largest
// single row set in the index for the least benefit of any term in it. A
// character of Chinese is three bytes, and one standing alone is a word.
const MinTermLength = 2

// MaxTermLength bounds a word, in bytes.
//
// Sixty-four. Past that a "word" is a base64 blob, a stack frame, a minified
// line or a URL with a session in it — content that appears once, is never
// searched for, and would otherwise put one posting row per occurrence into
// a table every query scans. Longer words are TRUNCATED rather than dropped,
// so a long identifier still matches its own prefix rather than vanishing.
const MaxTermLength = 64

// maxMarks is the most marks one letter keeps. Seven: no script writes more on
// one, a text can stack thousands, and two characters that each keep seven are
// [MaxTermLength] bytes, so a word of an unspaced script is never cut.
const maxMarks = MaxTermLength/(2*utf8.UTFMax) - 1

// kind is what a character is to the words of a text.
type kind uint8

const (
	// gap is no character of a word, and ends the one before it.
	gap kind = iota
	// mark is written on the letter before it. It goes on with that letter's
	// word and begins none.
	mark
	// spaced is a letter or digit of a script that writes a space between two
	// words: a run of them is one word.
	spaced
	// unspaced is a letter of a script that writes none between two words, so
	// a run of them is read as each two that stand together.
	unspaced
)

// kindOf is what c is to the words of a text.
func kindOf(c rune) kind {
	switch {
	case c < utf8.RuneSelf:
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
			return spaced
		}
		return gap
	case unicode.IsMark(c):
		return mark
	case !unicode.IsLetter(c) && !unicode.IsDigit(c):
		return gap
	case isUnspaced(c):
		return unspaced
	}
	return spaced
}

// isUnspaced reports a letter or digit of a script written without a space
// between two words, or, as Korean is, with a word's particles joined to it.
// A kana's length and voicing marks are letters of no script, so are named.
func isUnspaced(c rune) bool {
	switch {
	case c < 0x0E00: // Thai is the first of them.
		return false
	case c == 'ー', c == 'ｰ', c == 'ﾞ', c == 'ﾟ':
		return true
	}
	return unicode.In(c, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul,
		unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// appendFolded appends c, a letter or a digit, as all its spellings are read:
// in lower case, a Latin or Greek letter without its accent, and a ligature, a
// full-width letter or digit or a styled one as the plain ones it stands for.
// It appends at most [utf8.UTFMax] bytes.
func appendFolded(dst []byte, c rune) []byte {
	if c < utf8.RuneSelf {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		return append(dst, byte(c))
	}
	from := len(dst)
	dst = appendPlain(dst, c)
	parts := norm.NFKD.Properties(dst[from:]).Decomposition()
	first, _ := utf8.DecodeRune(parts)
	if kindOf(first) != spaced || first >= utf8.RuneSelf && !unicode.In(first, unicode.Latin, unicode.Greek) {
		return dst
	}
	dst = dst[:from]
	for len(parts) > 0 {
		part, n := utf8.DecodeRune(parts)
		if kindOf(part) == spaced {
			dst = appendPlain(dst, part)
		}
		parts = parts[n:]
	}
	return dst
}

// appendPlain appends c in lower case, and a letter that names are written with
// or without, where it holds no accent to lose, as what stands for it: "Søren"
// is "Soren", and "Łukasz" "Lukasz". A sigma that ends a word is a sigma.
func appendPlain(dst []byte, c rune) []byte {
	switch c = unicode.ToLower(c); c {
	case 'ß':
		return append(dst, "ss"...)
	case 'æ':
		return append(dst, "ae"...)
	case 'œ':
		return append(dst, "oe"...)
	case 'þ':
		return append(dst, "th"...)
	case 'ø':
		return append(dst, 'o')
	case 'đ', 'ð':
		return append(dst, 'd')
	case 'ł':
		return append(dst, 'l')
	case 'ħ':
		return append(dst, 'h')
	case 'ŧ':
		return append(dst, 't')
	case 'ı':
		return append(dst, 'i')
	case 'ς':
		c = 'σ'
	}
	return utf8.AppendRune(dst, c)
}

// keepsMark reports a mark its word is not the same without: a vowel sign of
// Hindi, a tone of Thai. One a writer leaves out at will is dropped: an accent
// or an Arabic vowel point, which no one script owns, and a Hebrew point.
func keepsMark(c rune) bool { return !unicode.In(c, unicode.Inherited, unicode.Hebrew) }

// A wordReader is THE ONE READING OF WHAT A WORD IS, a character at a time:
// [Reading.tokenize] runs it over a text it holds whole and a [Finder] over one
// handed to it in pieces, and both hear the same words. It carries the word in
// progress and nothing else of the text.
//
// A word is a run of letters and digits with the marks on them, folded; in an
// unspaced script it is each two characters that stand together, or one that
// stands alone. A run ends where the other kind of script begins, so
// "Kubernetes集群" is "kubernetes" and "集群".
type wordReader struct {
	// kind is what the word in progress is written in, gap where there is none.
	kind kind
	// decided says the word in progress ran past [MaxTermLength] and was handed
	// over cut there, so the rest of it is passed.
	decided bool
	// marks is how many the last letter has kept.
	marks int
	// at is where the word in progress begins, and n its bytes in buf.
	at, n int
	// second is where an unspaced word's second character begins in buf, 0
	// while it has one, and secondAt where that is written.
	second, secondAt int
	buf              [MaxTermLength + utf8.UTFMax]byte
}

// read reads c, written at the byte offset at, and hands yield the word it
// ends, if any, with the offset that began at. It answers false where yield did.
func (w *wordReader) read(c rune, at int, yield func(form []byte, at int) bool) bool {
	k := kindOf(c)
	switch {
	case k == gap:
		return w.end(yield)
	case k == mark:
		if w.kind == gap || w.decided || w.marks == maxMarks || !keepsMark(c) {
			return true
		}
		w.marks++
		w.n += utf8.EncodeRune(w.buf[w.n:], c)
		return w.cut(yield)
	case k != w.kind:
		if !w.end(yield) {
			return false
		}
		w.kind, w.at = k, at
	case w.second > 0:
		// THE TWO BEFORE C ARE WHOLE, no mark of theirs left to come: they are a
		// word, and the second of them begins the next.
		if !yield(w.buf[:w.n], w.at) {
			return false
		}
		w.n = copy(w.buf[:], w.buf[w.second:w.n])
		w.at, w.second = w.secondAt, 0
	}
	if w.decided {
		return true
	}
	if k == unspaced && w.n > 0 {
		w.second, w.secondAt = w.n, at
	}
	w.marks = 0
	w.n = len(appendFolded(w.buf[:w.n], c))
	return w.cut(yield)
}

// cut hands over a word in progress that has run past [MaxTermLength], cut
// there: nothing after it changes what the word is read as.
func (w *wordReader) cut(yield func(form []byte, at int) bool) bool {
	if w.n <= MaxTermLength {
		return true
	}
	w.decided = true
	return yield(truncateTerm(w.buf[:w.n]), w.at)
}

// end ends the word in progress and hands it over, where there is one of
// [MinTermLength] not handed over yet.
func (w *wordReader) end(yield func(form []byte, at int) bool) bool {
	held := w.kind != gap && !w.decided && w.n >= MinTermLength
	form := w.buf[:w.n]
	w.kind, w.decided, w.marks, w.n, w.second = gap, false, 0, 0, 0
	return !held || yield(form, w.at)
}

// truncateTerm cuts a long word at a rune boundary.
//
// A plain slice at MaxTermLength splits a multi-byte rune, and the invalid
// UTF-8 that produces is substituted by the JSON encoder and read back as a
// replacement character — so the query side would analyze the same word to a
// different term and never match it. (internal/textcut carries the general
// form of this rule; it is inlined here because this cut appends nothing and
// the two must not drift into needing each other.)
func truncateTerm(form []byte) []byte {
	cut := MaxTermLength
	for cut > 0 && !utf8.RuneStart(form[cut]) {
		cut--
	}
	return form[:cut]
}

// A wordRun is a text's word characters one after the other, whatever they are
// written in, each folded as a [wordReader] folds it. So every word read in any
// stretch of a text, one the stretch cuts short among them, is a piece of one
// of the text's runs, at any length.
type wordRun struct {
	folded []byte
	marks  int
}

// add goes on with c, of the kind k and no gap, and answers what a word c goes
// on with gains by it. A mark begins no run, so one before any letter is
// answered and not kept.
func (u *wordRun) add(c rune, k kind) []byte {
	from := len(u.folded)
	if k != mark {
		u.marks = 0
		u.folded = appendFolded(u.folded, c)
		return u.folded[from:]
	}
	if u.marks == maxMarks || !keepsMark(c) {
		return nil
	}
	u.marks++
	u.folded = utf8.AppendRune(u.folded, c)
	added := u.folded[from:]
	if from == 0 {
		u.folded = u.folded[:0]
	}
	return added
}

// end ends the run.
func (u *wordRun) end() { u.folded, u.marks = u.folded[:0], 0 }

// runs hands each run of text's word characters, as r reads them, to yield,
// with the byte offset its first is written at, and stops where yield answers
// false. A run's bytes are valid only until yield returns.
func (r Reading) runs(text string, yield func(run []byte, at int) bool) {
	var run wordRun
	start := 0
	for at := 0; at < len(text); {
		c, n := r.char(text[at:])
		if k := kindOf(c); k != gap {
			if len(run.folded) == 0 {
				start = at
			}
			run.add(c, k)
		} else {
			if len(run.folded) > 0 && !yield(run.folded, start) {
				return
			}
			run.end()
		}
		at += n
	}
	if len(run.folded) > 0 {
		yield(run.folded, start)
	}
}

// termOf is the term a form belongs to, written over buf where it is another
// word: the English stem of a form of plain letters, and any other form itself.
// So is one cut at [MaxTermLength], whose end is not its word's.
func termOf(buf *[MaxTermLength]byte, form []byte) []byte {
	if len(form) >= MaxTermLength {
		return form
	}
	for _, c := range form {
		if c < 'a' || 'z' < c {
			return form
		}
	}
	return stem(buf, form)
}

// termString is [termOf] of a form held as a string.
func termString(form string) string {
	var buf [MaxTermLength]byte
	if term := termOf(&buf, []byte(form)); string(term) != form {
		return string(term)
	}
	return form
}

// wanted is the terms a search asks a text for, each once, and what every form
// of each begins with, so a word is stemmed only where it may be one of them.
type wanted struct{ terms, needles []string }

func want(terms []string) wanted {
	w := wanted{terms: slices.Clone(terms), needles: make([]string, 0, len(terms))}
	slices.Sort(w.terms)
	w.terms = slices.Compact(w.terms)
	for _, term := range w.terms {
		w.needles = append(w.needles, needle(term))
	}
	return w
}

// find is which of the terms form is a form of, -1 for none.
func (w *wanted) find(form []byte) int {
	var buf [MaxTermLength]byte
	var term []byte
	for i, opening := range w.needles {
		if !hasPrefix(form, opening) {
			continue
		}
		if term == nil {
			term = termOf(&buf, form)
		}
		if string(term) == w.terms[i] {
			return i
		}
	}
	return -1
}
