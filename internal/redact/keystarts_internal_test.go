package redact

import (
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"testing"
)

// keyStartTexts are texts of a keyed rule's keys at line starts, written in
// every way the key's match reads differently cut at its line's end: each
// separator and its two-byte forms, quotes, spaces and breaks after
// it, a line that runs past [MaxReach] with its separator or a key at the
// bound, and the pieces at random.
func keyStartTexts(r *rand.Rand) map[string]string {
	pieces := []string{"pwd", "PWD", "passwd", "password", "=", ":", "==", ":=", "=>", `"`, `'`, "*", `\n`, `\r\n`,
		"\n", " ", "\t", "x", `\`, "-", `\"`, "[REDACTED:password]"}
	var random strings.Builder
	for random.Len() < 2<<10 {
		random.WriteString(pieces[r.IntN(len(pieces))])
	}
	var cut strings.Builder
	for _, tail := range []string{"=", "==", "=>", ":=", " ", `\n`, "x"} {
		// The key's separator, or a key, at the bound of a line that runs
		// past it: the line read to the bound ends inside the match.
		cut.WriteString(`\n` + "pwd" + strings.Repeat(" ", MaxReach-4) + tail + "= x" + `\n`)
		cut.WriteString(`\n` + strings.Repeat("y", MaxReach-2) + "pwd" + tail + `\n`)
	}
	return map[string]string{
		"keys dense on one line":          strings.Repeat(`pwd=\n`, 64),
		"keys dense on real lines":        strings.Repeat("pwd=\n", 64),
		"two-byte separators at breaks":   strings.Repeat(`pwd:\n=pwd=\n>pwd=\r\nPWD==\n`, 16),
		"quoted keys":                     strings.Repeat(`"pwd"=\n'pwd':\n\"pwd\"=\n`, 16),
		"keys with values and trails":     strings.Repeat(`pwd= \n  x\npwd=\n\npassword:   \n`, 16),
		"lines past the bound":            cut.String(),
		"the pieces at random":            random.String(),
		"keys in a logged string":         `{"m":"` + strings.Repeat(`pwd=\n`, 64) + `"}` + "\n",
		"keys ending the text unbroken":   strings.Repeat(`pwd=\n`, 64) + "pwd=",
		"a key's trail ending the text":   strings.Repeat(`pwd=\n`, 64) + `pwd= \n`,
		"a key's separator at text's end": strings.Repeat(`pwd=\n`, 64) + "pwd:",
	}
}

// keyLineStarts are where text's lines start, as [breakWithin] reads breaks.
func keyLineStarts(text string) []int {
	starts := []int{0}
	for at := 0; ; {
		_, next := breakWithin(text, at, len(text))
		if next < 0 || next > len(text) {
			return starts
		}
		starts, at = append(starts, next), next
	}
}

// A KEY READ AT A LINE START IS THE ONE A FRESH READ FINDS: over texts of keys
// at line starts cut every way ([keyStartTexts]), [keyAtLine] asked of each
// line to its break, the bound and the text's end, in order, again and at
// random, answers what [keyedIndex] does; the rule's search from each line
// start and a byte before it finds what [keyedNext] does, of a string and of
// bytes, both deriving the match from the line held and reading it again (each
// counted, both reached); and a decision loop decides with a record as without.
//
// Mutation: hold a line by its start alone, derive a match without asking
// whether the line held shows its end, take a match cut at the bound for the
// text's, or end a match cut at a break at the break, and an answer differs.
func TestAKeyReadAtALineStartIsTheOneAFreshReadFinds(t *testing.T) {
	t.Parallel()
	var derived, reread atomic.Int64
	t.Cleanup(func() {
		t.Logf("the search derived %d held keys' matches and read %d again", derived.Load(), reread.Load())
		if derived.Load() == 0 || reread.Load() == 0 {
			t.Errorf("the search derived %d held matches and read %d again, want both sides reached",
				derived.Load(), reread.Load())
		}
	})
	for name, s := range keyStartTexts(rand.New(rand.NewPCG(2511, 11))) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(2511, uint64(len(s))))
			b := []byte(s)
			type ask struct{ p, e int }
			var asks []ask
			for _, p := range keyLineStarts(s) {
				end, _ := breakWithin(s, p, len(s))
				if end < 0 {
					end = len(s)
				}
				asks = append(asks, ask{p, end}, ask{p, min(len(s), p+MaxReach)}, ask{p, len(s)})
			}
			again, random := []ask{}, []ask{}
			for _, a := range asks {
				again = append(again, a, a)
				random = append(random, asks[r.IntN(len(asks))])
			}
			k := passwordRule()
			for order, queries := range map[string][]ask{"in order": asks, "each asked again": again,
				"at random": random} {
				var str, byt lineStarts
				for _, q := range queries {
					want := keyedIndex(k, s[q.p:q.e])
					if got := keyAtLine(&str, s, q.p, q.e, keyBelow); got != want {
						t.Fatalf("asked %s: the string's record read the line [%d,%d) as %d, afresh %d", order,
							q.p, q.e, got, want)
					}
					if got := keyAtLine(&byt, b, q.p, q.e, keyPastBreak); got != want {
						t.Fatalf("asked %s: the bytes' record read the line [%d,%d) as %d, afresh %d", order,
							q.p, q.e, got, want)
					}
					for _, from := range []int{q.p, max(0, q.p-1)} {
						switch keyHeldSide(&str, s, from) {
						case "derived":
							derived.Add(1)
						case "read again":
							reread.Add(1)
						}
						ws, we, wf := keyedNext(k, s, from)
						if gs, ge, gf := keyedNextIn(k, s, from, &str); gs != ws || ge != we || gf != wf {
							t.Fatalf("asked %s: from %d the string's record found %d-%d %v, afresh %d-%d %v", order,
								from, gs, ge, gf, ws, we, wf)
						}
						if gs, ge, gf := keyedNextIn(k, b, from, &byt); gs != ws || ge != we || gf != wf {
							t.Fatalf("asked %s: from %d the bytes' record found %d-%d %v, afresh %d-%d %v", order,
								from, gs, ge, gf, ws, we, wf)
						}
					}
				}
			}
			decidesAsAfresh(t, s)
		})
	}
}

// keyHeldSide is which side of [keyAt]'s check the search takes from i, where
// c holds a key beginning there: "derived" off the line held, or "read again".
func keyHeldSide(c *lineStarts, text string, i int) string {
	if _, ok := keyAt(c, text, i); ok {
		return "derived"
	}
	for _, h := range c.keys.at {
		if h.set && h.p == i && h.i == 0 {
			return "read again"
		}
	}
	return ""
}

// decidesAsAfresh has a decision loop over text, as [rule.nextAlso]'s, decide
// with one record for the text what it decides with none, at every decision.
func decidesAsAfresh(t *testing.T, text string) {
	t.Helper()
	password := rules()[len(rules())-1]
	var seen textReads
	var prior [][2]int
	for from := 0; from <= len(text); {
		key, v, found := decideReadIn(password, text, from, prior, &seen)
		wkey, wv, wfound := decideReadIn(password, text, from, prior, nil)
		if found != wfound || key != wkey || fmt.Sprintf("%+v", v) != fmt.Sprintf("%+v", wv) {
			t.Fatalf("from %d the record decided %v %v %+v, afresh %v %v %+v", from, found, key, v, wfound, wkey, wv)
		}
		if !found {
			return
		}
		if v.to > v.from {
			prior = append(prior, [2]int{v.from, v.to})
			from = v.to
			continue
		}
		from = beyond(text, key[0])
	}
}

// A KEY AT A LINE START IS READ ONCE: over a line of keys with no real break,
// each named by none, the rule's search, the read of the line below a key and
// a value's stop at its break each ask for every key ([keyStarts]), and
// [Secrets] and a [Stream] read each key afresh once, against three times
// with no record. COUNTED, NOT TIMED. Not parallel: it sets keyAsked.
//
// Mutation: never answer from the record, and the fresh reads triple; hold
// one line, not two, and each key is read twice.
func TestAKeyAtALineStartIsReadOnce(t *testing.T) {
	const keys = 1 << 10 / 6
	text := strings.Repeat(`pwd=\n`, keys)
	asked := map[keyAsker]int{}
	fresh := 0
	keyAsked = func(by keyAsker, read bool) {
		asked[by]++
		if read {
			fresh++
		}
	}
	defer func() { keyAsked = nil }()
	for _, read := range []struct {
		name string
		run  func()
	}{
		{"Secrets", func() { _ = Secrets(text) }},
		{"a stream", func() {
			s := NewStream(io.Discard)
			_, _ = io.WriteString(s, text)
			_ = s.Close()
		}},
	} {
		clear(asked)
		fresh = 0
		read.run()
		for by, what := range map[keyAsker]string{keyFound: "the rule's search", keyBelow: "the line below a key",
			keyPastBreak: "a value's stop at a break"} {
			if asked[by] < keys-2 {
				t.Errorf("%s: %s asked for %d of %d keys, want each", read.name, what, asked[by], keys)
			}
		}
		if fresh > keys+2 {
			t.Errorf("%s read %d keys afresh for %d keys at line starts, want each once", read.name, fresh, keys)
		}
	}
}

// decideAll is a decision loop over text, as a rule stage's: each decision
// from where the last one's value, or its key, ends.
func decideAll(r rule, text []byte, seen *textReads) {
	for from := 0; from <= len(text); {
		key, v, found := decideReadIn(r, text, from, nil, seen)
		if !found {
			return
		}
		from = max(v.to, beyond(text, key[0]))
	}
}

// A DECISION LOOP'S RECORD OF ITS TEXT STAYS ON ITS STACK: a loop that keeps
// one ([textReads]) over keys with values and keys naming none allocates
// nothing at all, the record included, so it costs a rule stage nothing per
// decision. The loop touches no sync.Pool, so the count holds under -race,
// whose pools drop items at random. COUNTED, NOT TIMED.
//
// Mutation: hand the record's address on through a function value, or keep a
// pointer to it beside the text a read hands on, and the loop allocates it.
func TestADecisionLoopsRecordOfItsTextStaysOnItsStack(t *testing.T) {
	password := rules()[len(rules())-1]
	text := []byte(strings.Repeat(`pwd=\n`, 16) + strings.Repeat("pwd=x\n", 16))
	afresh := testing.AllocsPerRun(16, func() { decideAll(password, text, nil) })
	kept := testing.AllocsPerRun(16, func() {
		var seen textReads
		decideAll(password, text, &seen)
	})
	t.Logf("a decision loop allocated %v times keeping its record, %v reading afresh", kept, afresh)
	if kept != 0 {
		t.Errorf("a decision loop keeping its record allocated %v times, want none: the record left its stack", kept)
	}
}
