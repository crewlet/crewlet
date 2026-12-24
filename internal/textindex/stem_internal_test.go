package textindex

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// publishedStems are words of the Snowball project's own vocabulary with the stem it publishes for each: one
// that comes out otherwise with any one rule of the definition left out, and its irregular words.
//
//nolint:misspell // a stem is no word
const publishedStems = `
	able abl, accident accid, added add, adoption adopt, agencies agenc, agreed agre, aimlessly aimless,
	allowance allow, alternative altern, ambiguous ambigu, analogy analog, andes andes, animalized anim,
	animation anim, argument argument, arrival arriv, arsenal arsenal, artfulness art, assistant assist,
	atlas atlas, available avail, badly bad, bias bias, boxed box, by by, canning canning,
	capability capabl, capacity capac, caresses caress, certificate certif, civilization civil,
	comicality comic, community communiti, controll control, controller control, cosmos cosmos,
	cried cri, cry cri, disagreement disagr, dress dress, dying die, early earli, earring earring,
	edition edit, educational educ, elasticity elast, eligible elig, emergency emergenc, enjoy enjoy,
	equally equal, evening evening, evidence evid, exceed exceed, failing fail, falling fall, feed feed,
	filed file, fluently fluentli, gaps gap, gas gas, general general, gently gentl, geologist geolog,
	gracefully grace, happy happi, harness har, herring herring, hoping hope, hopping hop, howe howe,
	idly idl, inactive inact, inactivity inact, inimical inim, inning inning, internal internal,
	lateral lateral, liberalism liber, life life, lying lie, mechanism mechan, news news,
	occupancy occup, offing off, only onli, opener open, operate oper, operationally oper,
	operator oper, organization organiz, outing outing, pacific pacif, pasted paste,
	previously previous, proceed proceed, proportionally proport, region region, repeatedly repeat,
	rowed row, say say, seemingly seem, sing sing, singly singl, sized size, skies sky, skis ski,
	sky sky, succeed succeed, tell tell, temporizer tempor, tied tie, ties tie, troubled troubl,
	ugly ugli, unauthorized unauthor, universal universal, useful use, visibly visibl, yes yes,
	youth youth`

func stemmed(word string) string {
	var buf [MaxTermLength]byte
	return string(stem(&buf, []byte(word)))
}

// THE STEMMER IS THE PUBLISHED ONE, over words that each tell one of its rules from its absence. Its whole
// vocabulary, 42 634 words of letters, was compared once with this package's exceptions taken out, and agreed.
//
// Mutation: drop a row of an ending table, an opening or an irregular word, and a word goes red.
func TestTheStemmerIsThePublishedOne(t *testing.T) {
	t.Parallel()
	pairs := strings.Split(strings.TrimSpace(publishedStems), ",")
	if len(pairs) != 120 {
		t.Fatalf("read %d words, want the 120 of the sample", len(pairs))
	}
	for _, pair := range pairs {
		word, want, _ := strings.Cut(strings.TrimSpace(pair), " ")
		if got := stemmed(word); got != want {
			t.Errorf("the stem of %q is %q, want %q", word, got, want)
		}
	}
}

// THE EXCEPTIONS PART THE WORDS A COMPANY MEANS DIFFERENT THINGS BY AND JOIN THE ONES IT DOES NOT: each line is
// words of one term, no term on two lines.
//
// Mutation: drop an exception marked OURS, and a line loses a word or shares its term with another.
func TestTheExceptionsPartWhatMeansSomethingElse(t *testing.T) {
	t.Parallel()
	lines := []string{
		"account accounts accounting", "accountable accountability",
		"author authors", "authority authorities", "authorize authorized authorizing",
		"busy", "business businesses",
		"contain contains contained", "container containers",
		"conversation conversations", "conversion conversions",
		"custom customs", "customer customers",
		"depart departed", "department departments",
		"engine engines", "engineer engineers engineering",
		"identity identities", "identical identically", "identify identified identification",
		"import imports imported", "important importantly", "importance",
		"initial initially initiate", "initiative initiatives",
		"integrate integrated integration integrations", "integrity",
		"object objects", "objective objectives",
		"person persons", "personal personally",
		"position positions", "positive positively",
		"product products", "production productions", "productive",
		"respond responds responded", "response responses", "responsible responsibility responsibilities",
		"sever severity severe", "several",
		"terminate terminated termination", "terminal terminals",
		"notify notifies notified notifying notification notifications",
		"specify specified specification", "specific specifically",
		"create created creates creating creation creations", "creative",
		"fail fails failed failing failure failures",
		"cpu cpus", "gpu gpus", "vm vms", "pr prs", "cli clis", "crd crds", "api apis", "id ids", "url urls",
		"this", "thus", "bus", "class classes",
	}
	of := map[string]string{}
	for _, line := range lines {
		words := strings.Fields(line)
		term := stemmed(words[0])
		for _, word := range words[1:] {
			if got := stemmed(word); got != term {
				t.Errorf("%q is %q and %q is %q, want one term", word, got, words[0], term)
			}
		}
		if other, taken := of[term]; taken {
			t.Errorf("%q and %q are both %q, want two terms", other, line, term)
		}
		of[term] = line
	}
}

// EVERY WORD OF A TERM BEGINS WITH THE TERM'S NEEDLE, whatever its form: what MayHold may refuse a text by and
// the finders skip a word by. Held over words built of every ending the rules name, on random openings.
//
// Mutation: have needle answer the term itself, or leave out one of its ends, and a word goes red.
func TestEveryWordOfATermBeginsWithItsNeedle(t *testing.T) {
	t.Parallel()
	ends := []string{"ed", "ing", "edly", "ingly", "eed", "eedly", "s", "ies", "ied", "sses", "y", "e", "ying",
		"ification", "ll", "us"}
	for _, e := range append(append([]ending{}, derivedEndings...), nestedEndings...) {
		ends = append(ends, e.from)
	}
	ends = append(ends, lastEndings...)
	const consonants, vowels = "bcdfghjklmnpqrstvwxz", "aeiouy"
	random := rand.New(rand.NewPCG(3, 1))
	needles := map[string]bool{}
	for range 200_000 {
		var b strings.Builder
		for range random.IntN(6) {
			letters := consonants
			if random.IntN(20) < 9 {
				letters = vowels
			}
			b.WriteByte(letters[random.IntN(len(letters))])
		}
		for range 1 + random.IntN(3) {
			b.WriteString(ends[random.IntN(len(ends))])
		}
		word := b.String()
		word = word[:min(len(word), MaxTermLength-1)]
		term := stemmed(word)
		if term == "" || len(term) > len(word) {
			t.Fatalf("the stem of %q is %q, want one of its letters or more and no longer than it", word, term)
		}
		n := needle(term)
		if n == "" || !strings.HasPrefix(word, n) {
			t.Fatalf("%q is of the term %q, and does not begin with its needle %q", word, term, n)
		}
		needles[n] = true
	}
	if len(needles) < 50_000 {
		t.Errorf("the words made %d needles, too few to have tried the rules", len(needles))
	}
}
