package redact

import (
	"bytes"
	"fmt"
	"io"
	"testing"
)

// A KEYS' STAGE HOLDS A FULL LEAD AND DECIDES IT AT ITS END: its claims lie in
// what it holds of the text, its input at its bound, and at most [MaxReach]
// before it, kept by a word whose value reaches past its floor
// ([claimsBound]). Built so, a claim every five bytes, or one with a seam
// every six, alternately in each source, the stage holds every one in no more
// than the index's term, and Close and a flush's decideHeld decide it all.
// Close closes the claims first, so the stage meets the lead with no text to
// come; its input refuses a byte past its bound, so no step more joins it.
//
// Mutation: count the bound a hold, a stage's step or [MaxReach] short.
func TestAKeysStageHoldsAFullLeadAndDecidesItAtTheEnd(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		span  int
		seams bool
		end   string
	}{{5, false, "Close"}, {6, true, "Close"}, {6, true, "decideHeld"}} {
		name := fmt.Sprintf("a claim every %d bytes, seams %v, then %s", c.span, c.seams, c.end)
		k, out, handed := fullLead(c.span, c.seams)
		if k.missed != nil || k.added != handed {
			t.Fatalf("%s: the stage took %d of %d claims and stopped with %v", name, k.added, handed, k.missed)
		}
		if held, term := indexBytes(k), claimsIndexBytes(claimsCap); held > term {
			t.Errorf("%s: the index takes %d bytes, past its term of %d", name, held, term)
		}
		if !refusesAByte(&k.in) {
			t.Errorf("%s: the input took a byte past its bound of %d", name, k.in.bound)
		}
		lead := k.arrived - k.floor
		if c.end == "Close" {
			k.close()
		} else {
			k.decideHeld()
		}
		if k.missed != nil || out.n != int64(lead) {
			t.Errorf("%s: wrote %d of the lead's %d bytes and stopped with %v", name, out.n, lead, k.missed)
		}
	}
}

// fullLead is a keys' stage at the most its bound counts, a claim every span
// bytes, each with a seam where seams: a word whose value reaches past the
// floor keeps [MaxReach] of claims below it, and past the floor the stage's
// input is at its bound with claims over all of it, alternately in each
// source, open and ended. It answers how many claims it was handed.
func fullLead(span int, seams bool) (*keyStage, *endSink, int) {
	k := newPipeline(&endSink{}, true, holdBytes()).keys
	out := &endSink{w: io.Discard}
	k.to = out
	floor := MaxReach
	text := bytes.Repeat([]byte(":pwd=\n"), (floor+k.in.bound)/6+1)
	k.in.add(text[:floor])
	k.in.release(floor)
	k.in.add(text[floor : floor+k.in.bound])
	k.arrived = floor + k.in.bound
	handed := 0
	word := func(src *claimSource, at, end int, open bool) {
		var s [6]int
		if seams {
			s[0] = at + 1
		}
		handed++
		if open {
			src.valued([3]int{at, at + 4, -1}, end, s, [2]int{}, nil)
			src.endWord(-1, end)
			return
		}
		src.valued([3]int{at, at + 4, end}, end, s, [2]int{}, nil)
	}
	first := k.sources[0]
	first.valued([3]int{0, 4, floor + 1}, floor-1, [6]int{1}, [2]int{}, nil)
	handed++
	for at := span; at+span < floor; at += span {
		word(first, at, at+span-1, handed%2 == 1)
	}
	for _, s := range k.sources {
		s.release(floor)
	}
	k.floor, k.pos, k.read = floor, floor, floor
	for at := floor + 2; at+span <= k.arrived; at += span {
		word(k.sources[handed%len(k.sources)], at, at+span-1, handed%2 == 1)
	}
	return k, out, handed
}

// indexBytes is what k's sources' claims take, as [Stream.Retained] counts
// them.
func indexBytes(k *keyStage) int {
	n := 0
	for _, s := range k.sources {
		n += s.list.bytes() + s.runs.bytes()
	}
	return n
}

// refusesAByte reports whether f refuses a byte past what it holds.
func refusesAByte(f *feed) (refused bool) {
	defer func() { refused = recover() != nil }()
	f.reserve(1)
	return false
}
