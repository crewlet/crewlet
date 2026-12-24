// Package textindex is the engine's own keyword search: an analyzer that turns
// a document into terms, a BM25 ranker over the inverted list those terms are
// stored in, and [Reading.Find], which asks the same of one text no index holds
// — whether it holds a query's every term, and where the first is — read as it
// is written or through a JSON text's escapes ([Reading]), and [Reading.FindIn]
// of one handed over in pieces, which [Reading.MayHold] says of a text whether
// any stretches cut from it could answer. [Reading.Finder] answers FindIn of a
// text handed over as it is read, holding a word and an escape of it at most,
// never the text.
//
// # Why the engine has one at all
//
// Doclet has to answer "what do we already know about
// this" over the company's own pages, and the store cannot. Turso ships no
// fts5, and `USING fts` is behind an experimental flag the driver refuses
// without it — [store.Capabilities] measures both once per process and reports
// them on every open, so this is measured on the build that ships rather than
// assumed. The alternatives were refusing knowledge search on the only driver
// this build has (which is not a knowledge base), embedding a search library
// (a second index format, its own file, its own corruption and backup story,
// on every node), or writing the ranking over tables the store already keeps
// well. This is the third.
//
// # What it is not
//
// It is not a search engine. There is no phrase query, no proximity, no
// fielded query language and no spelling correction, because the caller is an
// agent writing a keyword line and a person typing into a box, and every
// one of those features is a promise about a query grammar this seam
// deliberately does not have (see [knowledge.Query]: plain text, never a
// backend fragment). What it does have is the part that decides whether a
// result list is useful: finding a word in the form it was written in,
// whichever was typed, and term frequency saturation and length normalisation,
// which is what stops a 20 KB runbook outranking the one-paragraph page that
// is actually the answer.
//
// # A term and its forms
//
// A word as written, folded in case and accent, is a FORM, and what its
// spellings share is its TERM: the English stem of a form of plain letters
// ("deploys", "deployed" and "deployment" are "deploy"), and any other form
// itself, a digit in it included ("k8s"). A search matches a term in any form.
//
// A RANKED SEARCH COUNTS THE FORM TYPED IN FULL AND ANY OTHER AT A THIRD
// ([otherFormWeight]). A stemmer joins words that mean different things
// ("project" and "projection", "option" and "optional"), so counting every form
// alike ranks worse than exact words for the word a page uses. Measured over the
// docs of three projects, a heading searched for and its section wanted, as mean
// reciprocal rank: exact words .554, .785 and .866, every form alike .503, .748
// and .843, this .549, .783 and .855; with one word typed in another form, exact
// words .368, .588 and .686 and this .519, .748 and .829.
//
// A TERM A DOCUMENT HOLDS COUNTS HOWEVER LONG THE DOCUMENT ([presence]), which is
// BM25+. BM25 alone leaves a word in a document many times the average length
// next to nothing, so a reference table that lists the very name typed ranks
// below short pages that repeat one of its words.
//
// The stemmer is the published one with a short list of exceptions (stem.go): a
// search that ranks nothing ([Reading.Find], the index of changes' words) shows
// every form alike, so the joins that would mislead it most are parted.
//
// # Scripts written without spaces
//
// Chinese, Japanese, Thai, Lao, Khmer, Burmese and Korean words are not parted
// by spaces, or not from their particles, and telling them apart takes a
// dictionary per language. A run of such a script is instead read as each two
// neighbouring characters, so a query's pairs are found in any text that holds
// it. A character is a term of its own only where it stands alone: kept beside
// the pairs it would double the index, for queries of one character.
//
// # Names written whole
//
// A path, a metric, a setting or a work item's key is typed whole, and its
// words alone rank a page that repeats one of them beside the page that writes
// it. So a ranked search has one more kind of term: a NAME, two words or more
// each joined to the next by one of `. _ - / :` ([nameReader]), as it is
// written, beside the words it is made of.
//
// Measured over the docs of the same three projects, a name one to three of
// their sections write as code searched for, and one of those wanted: its words
// alone .776, .812 and .790, the name beside them .951, .912 and .911, and a
// heading ranks no worse. It is a tenth more rows of index.
//
// NOT IN A SEARCH THAT WANTS EVERY WORD ([Terms]): the name would be one more
// thing to hold, and "deploy pipeline" no answer to `deploy-pipeline`.
//
// # Where the SQL lives
//
// Not here. This package holds the analyzer and the arithmetic, as pure
// functions over values, so both are testable without a database and neither
// can be quietly changed by an index rebuild. [internal/search] owns the
// tables and the statements — its Indexer maintains the inverted list this
// package's arithmetic ranks.
//
// AN ANALYZER THAT CHANGES OWES EVERY INDEX A REBUILD: rows written by the one
// before are terms no query asks for. TestAChangedAnalyzerRebuildsItsIndexes
// goes red with the change and names what rebuilds them.
//
// # One tokenizer, a profile per corpus
//
// The index, the query side and [Reading.Find] run the same tokenizer, so a
// search of one text finds what a search through the index would; a second
// reading would be a second answer. The BM25 tuning is a named profile, not
// package-level numbers: K1 is 1.2 on both, and B splits (see [ProseProfile]
// and [ChatProfile]) because a knowledge base and a chat want opposite length
// normalisations. The zero profile scores nothing rather than ranking by a
// tuning nobody chose.
package textindex

import (
	"bytes"
	"cmp"
	"iter"
	"math"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// A Profile is one corpus's BM25 tuning, chosen by the index that ranks with
// it rather than baked into the arithmetic.
//
// The knowledge base and chat share one arithmetic; only their length
// distributions differ. A named string rather than a struct of numbers, so the
// zero value is INVALID: an unset struct would score with K1 = 0 and B = 0,
// ignoring term frequency and length.
type Profile string

const (
	// ProseProfile ranks documents somebody sat down to write: a page, a
	// runbook, a work item and its description.
	ProseProfile Profile = "prose"

	// ChatProfile ranks a company's chat, where the length distribution is
	// bimodal — one-line remarks and pasted blocks — and nothing in
	// between.
	ChatProfile Profile = "chat"
)

// Valid reports a profile this package has a tuning for.
//
// An unknown profile is a PROGRAMMING error rather than a value off the wire:
// a profile is chosen by the indexer in code and never decoded from a record,
// so the honest answer is to refuse it here and let the caller's own
// validation say so, rather than to fall back to a tuning nobody asked for.
func (p Profile) Valid() bool {
	_, _, ok := p.params()
	return ok
}

// params is the tuning itself, and the one place either number is written.
//
// TUNED TO THESE CORPORA, not copied from a paper's defaults.
func (p Profile) params() (k1, b float64, ok bool) {
	switch p {
	case ProseProfile:
		// K1 saturates term frequency: 1.2, low in the usual range,
		// because these documents repeat their subject; a higher K1
		// would rank by verbosity, not by query words covered.
		// B is length normalisation, 0 (ignore) to 1 (full): 0.75, the
		// standard value, kept deliberately. A short page that
		// mentions a term is usually ABOUT it, a long runbook usually
		// is not; toward 0 long pages crowd out the short answer,
		// toward 1 they bury the runbook that fits a broad query.
		return 1.2, 0.75, true
	case ChatProfile:
		// Prose's saturation, a MUCH WEAKER LENGTH PENALTY: the prose
		// argument inverts on a bimodal corpus ("ok" beside a pasted
		// stack trace). At 0.75 a two-token acknowledgement with the
		// query word outranks the paragraph that answers it; at 0.30
		// the substantive message wins while pasted logs still do not
		// beat a considered sentence. A test pins the reversal.
		return 1.2, 0.30, true
	}
	return 0, 0, false
}

// K1 is this profile's term-frequency saturation.
func (p Profile) K1() float64 { k1, _, _ := p.params(); return k1 }

// B is this profile's length normalisation.
func (p Profile) B() float64 { _, b, _ := p.params(); return b }

// An Entry is one term of a document, as an index keeps it beside the
// document's id.
type Entry struct {
	Term string

	// Freq is how many times the document holds the term, in any form.
	Freq int

	// Forms is which forms those were: each form and how many times it was
	// written, space-separated and sorted ("deployed 1 deploys 2"), or empty
	// where the term itself is the only one, as it is of most.
	//
	// ONE VALUE RATHER THAN A ROW FOR EACH FORM: the counts BM25 weighs by are
	// of documents, and a document with two forms of a term would be two.
	Forms string
}

// Analyze turns a document into its terms, sorted, and its length: how many
// words it holds. Its names are among the terms (package doc, "Names written
// whole") and add nothing to its length.
//
// The index and the query side read words through one tokenizer ([wordReader]).
//   - Case is folded, and an accent dropped.
//   - Words break on anything not a letter or digit (underscores too), keeping
//     "k8s" whole and splitting "deploy-pipeline".
//   - Stop words are NOT removed: a stop list makes titles like "The Why"
//     unfindable, and length normalisation already damps a common word.
//   - The forms of an English word are one term, and the text's own forms are
//     kept beside it (package doc, "A term and its forms").
func Analyze(text string) (entries []Entry, length int) {
	counts := map[string]int{}
	eachTerm(text, func(word []byte) {
		counts[string(word)]++
		length++
	}, func(name []byte) { counts[string(name)]++ })
	if len(counts) == 0 {
		return nil, 0
	}
	type written struct{ term, form string }
	forms := make([]written, 0, len(counts))
	for form := range counts {
		forms = append(forms, written{term: termString(form), form: form})
	}
	slices.SortFunc(forms, func(a, b written) int {
		return cmp.Or(strings.Compare(a.term, b.term), strings.Compare(a.form, b.form))
	})
	entries = make([]Entry, 0, len(forms))
	for i := 0; i < len(forms); {
		e := Entry{Term: forms[i].term}
		from := i
		for ; i < len(forms) && forms[i].term == e.Term; i++ {
			e.Freq += counts[forms[i].form]
		}
		if i-from > 1 || forms[from].form != e.Term {
			var b strings.Builder
			for _, w := range forms[from:i] {
				if b.Len() > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(w.form + " " + strconv.Itoa(counts[w.form]))
			}
			e.Forms = b.String()
		}
		entries = append(entries, e)
	}
	return entries, length
}

// A QueryTerm is one term a query asks for, and the forms of it the query
// typed, each once.
type QueryTerm struct {
	Term  string
	Forms []string
}

// Typed is how many of a document's occurrences of the term, its entry's freq
// and forms ([Entry]), are in a form the query typed: a [Posting]'s Typed.
func (t QueryTerm) Typed(freq int, forms string) int {
	if forms == "" {
		if slices.Contains(t.Forms, t.Term) {
			return freq
		}
		return 0
	}
	typed := 0
	for rest := forms; rest != ""; {
		form, after, _ := strings.Cut(rest, " ")
		count, next, _ := strings.Cut(after, " ")
		if slices.Contains(t.Forms, form) {
			times, _ := strconv.Atoi(count)
			typed += times
		}
		rest = next
	}
	return min(typed, freq)
}

// QueryTerms is a query's terms for a ranked search, its words' and its names',
// each once, in the order they were typed.
//
// A repeated query word does NOT count twice: typing a word again must not
// double its weight.
//
// THROUGH THE SAME READERS as [Analyze]: a second loop here would drift
// silently, a query for a word plainly in the document returning nothing.
func QueryTerms(query string) []QueryTerm {
	var out []QueryTerm
	hear := func(form []byte) {
		typed := string(form)
		term := termString(typed)
		i := slices.IndexFunc(out, func(q QueryTerm) bool { return q.Term == term })
		if i < 0 {
			i = len(out)
			out = append(out, QueryTerm{Term: term})
		}
		if !slices.Contains(out[i].Forms, typed) {
			out[i].Forms = append(out[i].Forms, typed)
		}
	}
	eachTerm(query, hear, hear)
	return out
}

// Terms is the terms of a text's words, each once, in the order they are
// written: what a search asks for, and keeps of its documents, where a text has
// to hold every word of the query, in whatever form ([Reading.Find]). It names
// no names (package doc, "Names written whole").
func Terms(text string) []string {
	var out []string
	seen := map[string]bool{}
	Plain.tokenize(text, func(form []byte, _ int) bool {
		if term := termString(string(form)); !seen[term] {
			seen[term] = true
			out = append(out, term)
		}
		return true
	})
	return out
}

// A Reading is how a text's words are read where a search asks the text itself
// ([Reading.Find], [Reading.FindIn], [Reading.MayHold]): as written ([Plain]),
// or through the escapes a JSON text writes its strings in ([JSON]). A query's
// own terms are always read as written ([Terms]).
//
// A READING, NOT A SECOND TOKENIZER: it decides only which character each byte
// is part of ([Reading.char]); what a word is is written once ([wordReader]).
//
// The zero Reading is no reading and finds nothing, so a caller that never
// chose one is not answered by a reading nobody chose.
type Reading string

const (
	// Plain reads a text's characters as it writes them: every letter and
	// digit is one, whatever comes before it.
	Plain Reading = "plain"

	// JSON reads a JSON text, or as much of one as was written, through
	// its string escapes as a JSON decoder does: `\n`, `\r`, `\t`, `\b`,
	// `\f` are the breaks they stand for, `\"`, `\\`, `\/` the characters
	// they escape, `\u` and four hex digits the character they name (a
	// surrogate pair as one character, a lone half as none of a word). A
	// backslash that opens none of those is itself.
	//
	// A JSON TEXT'S WORDS ARE ITS STRINGS': read as written, `"cd repo\ngit"`
	// has the word `ngit`. Offsets are those of the text as written.
	//
	// ONLY FOR A TEXT THAT IS JSON: a text that writes a backslash as itself
	// (a Windows path's `\new`, a regexp's `\d+`) loses the letter after it.
	JSON Reading = "json"
)

// Readings are every reading a text's words are read by.
var Readings = []Reading{Plain, JSON}

// Valid reports whether r is a reading this package reads by.
func (r Reading) Valid() bool { return slices.Contains(Readings, r) }

// Find reports where in text the earliest occurrence of any of terms begins —
// the byte offset of its first character, -1 where none occurs — and whether
// text holds every one of them. Terms are a query's as [Terms] makes them, and
// each is found only as a whole word of text as r reads it, in any of the
// term's forms, as [Analyze] makes terms: "deploy" is not in "redeployment",
// and is in "Deployed" and in "deploy-pipeline". No terms at all are found
// nowhere: (-1, false), as a query of no words matches nothing.
//
// THROUGH THE ONE TOKENIZER, for [QueryTerms]' reason: any other reading (a
// substring, another case rule) would match differently from a search through
// the index. And STREAMING: one pass, no word held past the comparison, a stop
// once every term has been seen, so mebibytes cost no allocation per word.
func (r Reading) Find(text string, terms []string) (first int, all bool) {
	return r.FindIn(func(yield func(int, string) bool) { yield(0, text) }, terms)
}

// FindIn is [Reading.Find] over a text handed over in pieces, in order, each
// with the byte offset in the text it begins at: first is an offset in the
// whole text. A word is read within one piece and never across two, each piece
// read from its first byte, so pieces are cut where no word runs on — the
// stretches a redaction left between the markers it wrote, say
// (internal/redact's OwnWords), which a reader of the redacted text is shown as
// its own words, apart from the marker's.
//
// IN PIECES RATHER THAN A COPY OF THE TEXT WITH THE GAPS BLANKED, which would
// be one more copy of a text that may run to mebibytes, made only to be
// scanned once.
func (r Reading) FindIn(pieces iter.Seq2[int, string], terms []string) (first int, all bool) {
	if len(terms) == 0 || !r.Valid() {
		return -1, false
	}
	asked := want(terms)
	seen := make([]bool, len(asked.terms))
	first, missing := -1, len(seen)
	for offset, piece := range pieces {
		r.tokenize(piece, func(form []byte, at int) bool {
			i := asked.find(form)
			if i < 0 {
				return true
			}
			if first < 0 {
				first = offset + at
			}
			if !seen[i] {
				seen[i] = true
				missing--
			}
			return missing > 0
		})
		if missing == 0 {
			break
		}
	}
	return first, missing == 0
}

// MayHold reports whether stretches cut from text could hold every one of
// terms, as [Reading.FindIn] reads stretches: whether what every form of each
// begins with ([needle]) is somewhere in the text's words. A caller asks before
// paying to cut the stretches (a redaction, say): false says FindIn finds not
// every term, true only that they are worth reading.
//
// A STRETCH CAN CUT A WORD SHORT, NEVER MAKE ONE UP. A form can be a stretch's
// whole word and only a piece of the text's: `deploy` before a redacted token,
// where the text reads `deployghp`. Find of the whole text misses it, so what
// the redaction hid would decide whether a hit is shown. MayHold thus reads the
// text's words whole, at any length and across scripts ([wordRun]). A [JSON]
// stretch can also begin inside an escape ([jsonMayHold]).
func (r Reading) MayHold(text string, terms []string) bool {
	switch {
	case len(terms) == 0:
		return false
	case r == JSON:
		return jsonMayHold(text, terms)
	case r != Plain:
		return false
	}
	missing := needlesOf(terms)
	r.runs(text, func(run []byte) bool {
		missing = slices.DeleteFunc(missing, func(n []byte) bool { return bytes.Contains(run, n) })
		return len(missing) > 0
	})
	return len(missing) == 0
}

// needlesOf is the [needle] of each of terms.
func needlesOf(terms []string) [][]byte {
	out := make([][]byte, len(terms))
	for i, term := range terms {
		out[i] = []byte(needle(term))
	}
	return out
}

// jsonMayHold is [Reading.MayHold] for [JSON]: whether each term's needle is
// inside a word some stretch of text reads, the stretch read from its first
// byte.
//
// A STRETCH CAN BEGIN INSIDE AN ESCAPE, where no word read from the text's
// start begins, and read what is left of the escape as written: after the
// backslash of `\ngit` it reads `ngit`, and at the second backslash of `\\` it
// reads the escape that backslash opens. Each such word begins with an OPENING
// and goes on as the word the text reads from where the opening ends. So words
// are read whole beside every opening and its following word; each opening is
// asked only for the needles that could begin inside it, followed a byte at a
// time. One pass. A stretch that ENDS inside an escape reads a word cut short.
func jsonMayHold(text string, terms []string) bool {
	h := newHeldTerms(terms)
	if h == nil {
		return false
	}
	var run wordRun
	for at := 0; at < len(text) && h.left > 0; {
		h.arrive(at)
		c, n := JSON.char(text[at:])
		if k := kindOf(c); k != gap {
			h.follow(run.add(c, k))
		} else {
			h.inRun(run.folded)
			run.end()
			h.endRun()
		}
		h.openings(text[at:], at, n)
		at += n
	}
	h.inRun(run.folded)
	return h.left == 0
}

// heldTerms is what [jsonMayHold] has found of its terms' needles, and what it
// follows on: for each needle not found yet, the lengths of its openings that an
// escape's opening ended in, each waiting on the word after the opening to say
// whether the rest of the needle follows — bit k of waiting[i] set where
// needles[i][:k] ended one. A needle is at most [MaxTermLength] bytes, so its
// waiting lengths fit one word of bits.
type heldTerms struct {
	needles [][]byte
	found   []bool
	waiting []uint64
	left    int

	// waits says some needle's waiting lengths are not empty, so a word's
	// bytes that nothing waits on cost no look at every needle.
	waits bool

	// later are openings whose word begins further on than the token that
	// read them: the escape a `\\`'s second backslash opens ends past the
	// `\\`, and its word goes on from there.
	later []laterOpening
}

// laterOpening is the waiting lengths an opening ended in, for each needle, from
// the byte offset at on, where the word after it begins.
type laterOpening struct {
	at      int
	waiting []uint64
}

// newHeldTerms is nothing found of terms yet, or nil where one of them is no
// term a stretch can read — empty, or longer than [MaxTermLength] — so the
// stretches cannot hold every one.
func newHeldTerms(terms []string) *heldTerms {
	for _, term := range terms {
		if term == "" || len(term) > MaxTermLength {
			return nil
		}
	}
	return &heldTerms{needles: needlesOf(terms), found: make([]bool, len(terms)),
		waiting: make([]uint64, len(terms)), left: len(terms)}
}

// find marks needle i found.
func (h *heldTerms) find(i int) {
	if !h.found[i] {
		h.found[i], h.waiting[i] = true, 0
		h.left--
	}
}

// inRun finds every needle run holds.
func (h *heldTerms) inRun(run []byte) {
	if len(run) == 0 {
		return
	}
	for i, n := range h.needles {
		if !h.found[i] && bytes.Contains(run, n) {
			h.find(i)
		}
	}
}

// follow goes on with every waiting needle through chars, the next bytes of the
// word being read: a waiting length goes on where its needle's next byte is the
// byte read, and a needle whose every byte has followed is found.
func (h *heldTerms) follow(chars []byte) {
	if !h.waits {
		return
	}
	h.waits = false
	for i, waiting := range h.waiting {
		wanted := h.needles[i]
		for _, c := range chars {
			if waiting == 0 {
				break
			}
			next := uint64(0)
			for w := waiting; w != 0; w &= w - 1 {
				k := bits.TrailingZeros64(w)
				switch {
				case wanted[k] != c:
				case k+1 == len(wanted):
					h.find(i)
				default:
					next |= 1 << (k + 1)
				}
			}
			waiting = next
			if h.found[i] {
				waiting = 0
			}
		}
		h.waiting[i] = waiting
		h.waits = h.waits || waiting != 0
	}
}

// endRun drops every waiting length: the word they waited on ended.
func (h *heldTerms) endRun() {
	if h.waits {
		clear(h.waiting)
		h.waits = false
	}
}

// arrive takes up the openings whose word begins at the byte offset at.
func (h *heldTerms) arrive(at int) {
	if len(h.later) == 0 {
		return
	}
	kept := h.later[:0]
	for _, o := range h.later {
		if o.at > at {
			kept = append(kept, o)
			continue
		}
		for i, waiting := range o.waiting {
			if !h.found[i] && waiting != 0 {
				h.waiting[i] |= waiting
				h.waits = true
			}
		}
	}
	h.later = kept
}

// openings reads the openings of the token text opens with, at the byte offset
// at and n bytes long, as [JSON] read it: after an escape it decodes, the
// escape's body as written, whose word goes on after the escape — but for a
// surrogate pair's high half, which a stretch begun inside it reads before the
// low half read alone, no character of a word; and after a `\\`, the character
// the escape its second backslash opens names, where that begins a word.
func (h *heldTerms) openings(text string, at, n int) {
	if n < 2 || text[0] != '\\' {
		return
	}
	var lead [utf8.UTFMax + 1]byte
	switch text[1] {
	case 'b', 'f', 'n', 'r', 't':
		h.waits = h.open(lowerASCII(lead[:0], text[1:2]), h.waiting) || h.waits
	case 'u':
		if n == 12 {
			h.open(lowerASCII(lead[:0], text[1:6]), nil)
			h.waits = h.open(lowerASCII(lead[:0], text[7:12]), h.waiting) || h.waits
			return
		}
		h.waits = h.open(lowerASCII(lead[:0], text[1:6]), h.waiting) || h.waits
	case '\\':
		c, m := jsonEscape(text[1:])
		if k := kindOf(c); m == 0 || k == gap || k == mark {
			return
		}
		waiting := make([]uint64, len(h.needles))
		if h.open(appendFolded(lead[:0], c), waiting) {
			h.later = append(h.later, laterOpening{at: at + 1 + m, waiting: waiting})
		}
	}
}

// open finds every needle not found yet that lead holds, and adds to into, for
// each other, the lengths of it lead ends in — where into is not nil, the word
// after lead being one a stretch can go on into — answering whether it added
// any.
func (h *heldTerms) open(lead []byte, into []uint64) bool {
	added := false
	for i, n := range h.needles {
		if h.found[i] {
			continue
		}
		if bytes.Contains(lead, n) {
			h.find(i)
			continue
		}
		if into == nil {
			continue
		}
		for k := 1; k < len(n) && k <= len(lead); k++ {
			if bytes.HasSuffix(lead, n[:k]) {
				into[i] |= 1 << k
				added = true
			}
		}
	}
	return added
}

// lowerASCII appends s to dst, its ASCII letters in lower case: an escape's
// body, whose letters and hex digits a stretch reads as a word's characters.
func lowerASCII(dst []byte, s string) []byte {
	for i := range len(s) {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		dst = append(dst, c)
	}
	return dst
}

// tokenize hands each word of text, as r reads its characters ([Reading.char])
// and a [wordReader] words of them, to yield as its form, in order, with the
// byte offset in text its first character is at; it stops where yield answers
// false. A form is bytes valid only until yield returns: a caller that keeps
// one copies it, and one that only compares it allocates nothing.
func (r Reading) tokenize(text string, yield func(form []byte, at int) bool) {
	var words wordReader
	for at := 0; at < len(text); {
		c, n := r.char(text[at:])
		if !words.read(c, at, yield) {
			return
		}
		at += n
	}
	words.end(yield)
}

// char is the character text opens with as r reads it, and how many bytes it
// is written in: a rune, or under [JSON] an escape ([jsonEscape]). A byte that
// begins no rune is [utf8.RuneError], one byte long, as a range over a string
// reads it.
func (r Reading) char(text string) (rune, int) {
	if r == JSON && text[0] == '\\' {
		if c, n := jsonEscape(text); n > 0 {
			return c, n
		}
	}
	return utf8.DecodeRuneInString(text)
}

// jsonEscape is the character the escape text opens with names, and how many
// bytes it is written in — or 0 where text opens with no escape a JSON string
// writes: a backslash and one of `"\/bfnrt`, or `\u` and four hex digits, two
// of those where the first is a surrogate pair's high half and the second its
// low, read as the one character they name. A lone half is
// [unicode.ReplacementChar], as a JSON decoder reads one.
func jsonEscape(text string) (rune, int) {
	if len(text) < 2 || text[0] != '\\' {
		return 0, 0
	}
	switch text[1] {
	case '"', '\\', '/':
		return rune(text[1]), 2
	case 'b':
		return '\b', 2
	case 'f':
		return '\f', 2
	case 'n':
		return '\n', 2
	case 'r':
		return '\r', 2
	case 't':
		return '\t', 2
	case 'u':
		high, ok := hexUnit(text[2:])
		switch {
		case !ok:
			return 0, 0
		case !utf16.IsSurrogate(high):
			return high, 6
		}
		if len(text) >= 12 && text[6] == '\\' && text[7] == 'u' {
			if low, ok := hexUnit(text[8:]); ok {
				if c := utf16.DecodeRune(high, low); c != unicode.ReplacementChar {
					return c, 12
				}
			}
		}
		return unicode.ReplacementChar, 6
	}
	return 0, 0
}

// hexUnit is the UTF-16 code unit the four hex digits text opens with write,
// and false where it opens with no four.
func hexUnit(text string) (rune, bool) {
	if len(text) < 4 {
		return 0, false
	}
	var unit rune
	for i := range 4 {
		var digit byte
		switch c := text[i]; {
		case '0' <= c && c <= '9':
			digit = c - '0'
		case 'a' <= c && c <= 'f':
			digit = c - 'a' + 10
		case 'A' <= c && c <= 'F':
			digit = c - 'A' + 10
		default:
			return 0, false
		}
		unit = unit<<4 | rune(digit)
	}
	return unit, true
}

// Posting is one query term's presence in one document.
type Posting struct {
	DocID string

	// Freq is how many times the document holds the term, in any form, and
	// Typed how many of those are in a form the query typed
	// ([QueryTerm.Typed]).
	Freq, Typed int

	// Length is the document's total token count, the |D| in the length
	// normalisation. Carried on the posting rather than looked up per
	// document so a scorer needs one query per term and no second pass.
	Length int
}

// Corpus is what scoring needs to know about the collection as a whole.
//
// Both fields come from the index's own counts. AvgLength of 0 is treated as
// 1 rather than dividing by zero: a corpus with no length data scores as
// though every document were average, which degrades to plain term-frequency
// ranking instead of returning nothing.
type Corpus struct {
	// Docs is how many documents the index holds.
	Docs int

	// AvgLength is the mean token count across them.
	AvgLength float64
}

// IDF is a term's inverse document frequency, in the BM25 form.
//
// The +0.5 smoothing and the +1 inside the logarithm are what keep this
// NON-NEGATIVE. The textbook form goes negative for a term more than half the
// corpus holds, which in a company wiki is the company's own name — and a
// negative weight means a document scores WORSE for containing a word the
// person searched for, which is indefensible to anyone reading the results.
func IDF(corpusDocs, termDocs int) float64 {
	if corpusDocs <= 0 || termDocs <= 0 {
		return 0
	}
	if termDocs > corpusDocs {
		// A posting count above the document count means the index is
		// mid-rebuild and one of the two reads saw the other half. Clamp
		// rather than produce a negative log: a search during a rebuild
		// should rank oddly, never invert.
		termDocs = corpusDocs
	}
	return math.Log(1 + (float64(corpusDocs)-float64(termDocs)+0.5)/(float64(termDocs)+0.5))
}

// otherFormWeight is what an occurrence of a term in a form the query did not
// type counts, against 1 for one it did. Over the docs the package doc's figures
// are from ("A term and its forms"), 0.2 ranks the word a page uses a little
// better and its other forms a little worse, and 0.4 the reverse.
const otherFormWeight = 0.3

// presence is what a term a document holds in any form adds beside its
// frequency's part, times the term's IDF: the δ of BM25+, at the 1 its authors
// give it (Lv and Zhai, "Lower-Bounding Term Frequency Normalization", 2011).
// Over the same docs, three words of a section's own text find it at a mean
// reciprocal rank of .812, .943 and .944, against .775, .893 and .910 without.
const presence = 1

// Score is one term's BM25 contribution to one document, under this profile.
//
// A caller sums this over the query's terms. Split per term rather than
// scored per document so the caller can stream postings term by term — which
// is how the index is stored, and what keeps a query from materialising the
// whole corpus.
//
// AN INVALID PROFILE SCORES NOTHING, deliberately: a zero-valued Profile is a
// caller that never chose a tuning, and ranking it with a default would hide
// that behind a result list nobody can tell from a tuned one. Nothing ranks,
// which the caller's own tests see immediately.
func (p Profile) Score(idf float64, posting Posting, c Corpus) float64 {
	k1, b, ok := p.params()
	if !ok || posting.Freq <= 0 || idf <= 0 {
		return 0
	}
	avg := c.AvgLength
	if avg <= 0 {
		avg = 1
	}
	length := float64(posting.Length)
	if length <= 0 {
		// A document with no recorded length: score it as average rather
		// than as infinitely short, which would rank it above everything.
		length = avg
	}
	tf := float64(posting.Typed) + otherFormWeight*float64(posting.Freq-posting.Typed)
	norm := k1 * (1 - b + b*length/avg)
	return idf * (tf*(k1+1)/(tf+norm) + presence)
}

// Snippet is the best window of body text for a hit, cut to limit bytes.
//
// It centres on the first query term the body contains: the opening shows the
// preamble. A WHOLE WORD, as [Reading.Find] finds one (how a search decided the
// hit): a piece of a longer word ("redeployment" for "deploy") could centre away
// from the real sentence. A body that holds none, a page found by its title
// alone, keeps its opening.
//
// Cut on a RUNE boundary and, where near, a word boundary. The limit is in
// bytes, a budget against a prompt billed in bytes on the wire.
func Snippet(body string, terms []string, limit int) string {
	return SnippetFrom(body, limit, func(folded string) int {
		at, _ := Plain.Find(folded, terms)
		return at
	})
}

// SnippetFrom is [Snippet] centred on the word first finds: first is handed
// body as the snippet is cut from it, its whitespace folded to single spaces,
// and answers the byte offset of the word to centre on in that, or -1 for
// none, which keeps the body's opening, as does an offset past the folded
// body's end: a caller that mistook which text it was handed loses the
// centring, never the answer.
//
// FOR A CALLER THAT DECIDED ITS HIT ON LESS THAN EVERY WORD OF THE BODY (the
// words a redaction leaves between its markers, [Reading.FindIn]), so the
// snippet shows the word the hit was found by: [Reading.Find] could centre on
// the same letters in a marker (`token` in `[REDACTED:github-token]`) and
// leave the word itself out.
func SnippetFrom(body string, limit int, first func(folded string) int) string {
	body = strings.Join(strings.Fields(body), " ")
	if body == "" || limit <= 0 {
		return ""
	}
	if len(body) <= limit {
		return body
	}
	start := 0
	if at := first(body); at > 0 && at < len(body) {
		// A third of the window before the match, so the term lands with
		// its own lead-in rather than at the very start of the snippet.
		start = at - limit/3
		if start < 0 {
			start = 0
		}
		for start > 0 && !utf8.RuneStart(body[start]) {
			start--
		}
	}
	end := start + limit
	if end >= len(body) {
		return trimToWord(body[start:], start > 0, false)
	}
	for end > start && !utf8.RuneStart(body[end]) {
		end--
	}
	return trimToWord(body[start:end], start > 0, true)
}

// trimToWord drops a partial word at each cut end and marks the elision.
//
// The ellipsis is added only where text was actually removed, so a snippet
// that happens to start at the document's start does not claim otherwise.
func trimToWord(s string, elideLeft, elideRight bool) string {
	if elideLeft {
		if at := strings.IndexByte(s, ' '); at >= 0 && at < len(s)-1 {
			s = s[at+1:]
		}
	}
	if elideRight {
		if at := strings.LastIndexByte(s, ' '); at > 0 {
			s = s[:at]
		}
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if elideLeft {
		s = "…" + s
	}
	if elideRight {
		s += "…"
	}
	return s
}
