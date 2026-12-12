package redact

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// SettledTwoWays is [Settled] of text and what a loop resolving one hold a
// pass answers, the oracle [heldLines.settled]'s sweep is held to, the text's
// holds read once for both.
func SettledTwoWays(text string) (swept, looped int) {
	h, _ := holding(text)
	return h.settled(), h.settledByLoop()
}

// SettledByBoth is [Settled] of text, which it holds to the loop
// ([SettledTwoWays]): every text a test asks Settled about holds the sweep to
// the loop there too, for the cost of the loop alone.
func SettledByBoth(t testing.TB, text string) int {
	t.Helper()
	swept, looped := SettledTwoWays(text)
	if swept != looped {
		t.Errorf("Settled settled %d, and a hold a pass %d; the text's end:\n%q", swept, looped, text[max(0, len(text)-2000):])
	}
	return swept
}

// HeldTexts are the package's internal texts [Settled] is held to, for its
// external tests: every shape of [gutterShapes] and [seamShapes], and lines of
// each of [passwordKeyGroups].
func HeldTexts() map[string]string {
	texts := map[string]string{}
	for _, c := range append(gutterShapes(), seamShapes()...) {
		texts["gutter shape "+c.name] = c.text
	}
	for name, group := range passwordKeyGroups {
		texts[name] = linesOf(group, 8<<10, 256)
	}
	return texts
}

// settledByLoop is the loop [heldLines.settled] replaced: the keys' holds to
// their fixed point, which is the rewritable point, then every hold, a claim
// beside a block lowering the rewritable point, until no hold moves the
// settled point.
func (h heldLines) settledByLoop() int {
	whole, end := h.whole, len(h.whole)
	keys := func(settled int) (int, bool) {
		moved := false
		if h.open >= 0 && settled > lineStart(whole, h.open) {
			settled, moved = lineStart(whole, h.open), true
		}
		if h.back >= 0 && settled > lineStart(whole, h.back) {
			settled, moved = lineStart(whole, h.back), true
		}
		for _, s := range h.spans {
			if s[0] < settled && settled < s[1] {
				settled, moved = lineStart(whole, s[0]), true
			}
		}
		return settled, moved
	}
	settled := end
	for moved := true; moved; {
		settled, moved = keys(settled)
	}
	rewritable := settled
	for {
		var moved bool
		settled, moved = keys(settled)
		for _, v := range h.claims {
			if v.decided < settled {
				continue
			}
			ls := lineStart(whole, v.start)
			for _, s := range h.spans {
				if s[1] > ls && s[1] <= v.start {
					rewritable = min(rewritable, lineStart(whole, s[0]))
					if settled > lineStart(whole, s[0]) {
						settled, moved = lineStart(whole, s[0]), true
					}
				}
			}
		}
		for _, v := range h.holds {
			// A cut before the key's separator ends leaves no key, so an
			// unread hold reads the same past its separator alone.
			split := v.start < settled && settled < v.sepEnd
			if split || v.start < settled && v.decided >= settled && (!v.unread || v.decided >= rewritable) {
				settled, moved = lineStart(whole, v.start), true
			}
		}
		if !moved {
			return settled
		}
	}
}

// THE SWEEP SETTLES AT THE LARGEST LINE START NO BAR STANDS OVER, an unread
// hold's bar counted at the rewritable point of that line start (the package
// doc's "Settled in one pass"), and the claims' pairs are exactly the blocks
// ending on a claim's key's line before the key: each against a reading of
// every line start, over every configuration of up to three bars and a pair
// on three lines, and over random lines, bars, pairs, spans and claims.
//
// Mutation: wake no unread bar passed before a pair lowered the rewritable
// point, or wake one only once the point falls below its hi, or take a block
// ending at the key's line start as ending on it, and the sweep or the pairs
// come out otherwise.
func TestTheSweepSettlesWhereNoBarStandsAtItsRewritablePoint(t *testing.T) {
	t.Parallel()
	check := func(name string, h heldLines, bars, pairs []bar, r0 int) {
		t.Helper()
		end := len(h.whole)
		slices.SortFunc(bars, byHi)
		slices.SortFunc(pairs, byHi)
		want := end
		for {
			rw := r0
			for _, p := range pairs {
				if p.hi >= want {
					rw = min(rw, p.lo)
				}
			}
			if want == 0 || !slices.ContainsFunc(bars, func(b bar) bool { return b.lo < want && want <= b.hi && (!b.unread || b.hi >= rw) }) {
				break
			}
			want = lineStart(h.whole, want-1)
		}
		if got := h.sweep(bars, end, r0, pairs); got != want {
			t.Fatalf("%s: swept to %d, where the largest line start no bar stands over is %d: lines %q, bars %v, pairs %v, rewritable %d",
				name, got, want, h.whole, bars, pairs, r0)
		}
	}
	// An unread bar passed while the point stood above its hi, which a pair
	// then lowers the point to exactly: it stands, and the sweep falls past it.
	check("an unread bar's hi at the lowered point", heldLines{whole: strings.Repeat("xxx\n", 5)},
		[]bar{{lo: 13, hi: 20}, {lo: 1, hi: 16, unread: true}, {lo: 9, hi: 14}}, []bar{{lo: 16, hi: 10}}, 20)

	// Every bar and pair at every byte of three lines, at each rewritable
	// point: the boundaries where a hi meets a point line up here, where
	// random draws over longer texts all but never line up three of them.
	small := heldLines{whole: "x\nx\nx\n"}
	var each []bar
	for lo := range 7 {
		for hi := lo; hi < 7; hi++ {
			each = append(each, bar{lo: lo, hi: hi}, bar{lo: lo, hi: hi, unread: true})
		}
	}
	n := len(each)
	for i := range n + 1 {
		for j := i; j <= n; j++ {
			for k := j; k <= n; k++ {
				for p := -1; p < 4*7; p++ {
					for r0 := 0; r0 < 7; r0 += 2 {
						var bars, pairs []bar
						for _, x := range [3]int{i, j, k} {
							if x < n {
								bars = append(bars, each[x])
							}
						}
						if p >= 0 {
							pairs = []bar{{lo: 2 * (p / 7), hi: p % 7}}
						}
						check("three lines", small, bars, pairs, r0)
					}
				}
			}
		}
	}

	r := rand.New(rand.NewPCG(1666, 5))
	for trial := range 20000 {
		var b strings.Builder
		for range 1 + r.IntN(12) {
			b.WriteString(strings.Repeat("x", r.IntN(4)) + "\n")
		}
		h := heldLines{whole: b.String()}
		end := len(h.whole)
		at := func() int { return r.IntN(end + 1) }
		// hi is the line start at or after a point from lo half the time.
		upTo := func(lo int) int {
			hi := lo + r.IntN(end-lo+1)
			if r.IntN(2) == 0 && hi > 0 && h.whole[hi-1] != '\n' {
				hi += strings.IndexByte(h.whole[hi:], '\n') + 1
			}
			return hi
		}
		var bars, pairs []bar
		for range r.IntN(6) {
			lo := at()
			bars = append(bars, bar{lo: lo, hi: upTo(lo), unread: r.IntN(2) == 0})
		}
		for range r.IntN(3) {
			pairs = append(pairs, bar{lo: lineStart(h.whole, at()), hi: upTo(0)})
		}
		r0 := lineStart(h.whole, at())
		if r.IntN(3) == 0 {
			r0 = end
		}
		check("random lines", h, bars, pairs, r0)

		h.spans = nil
		for s := 0; s < end; {
			s0 := s + r.IntN(end-s)
			s1 := s0 + 1 + r.IntN(end-s0)
			h.spans = append(h.spans, [2]int{s0, s1})
			s = s1 + r.IntN(3)
		}
		h.claims = nil
		for range r.IntN(4) {
			start := at()
			h.claims = append(h.claims, valueHold{start: start, decided: start + r.IntN(end-start+1)})
		}
		var wantPairs []bar
		for _, v := range h.claims {
			ls := lineStart(h.whole, v.start)
			for _, s := range h.spans {
				if s[1] > ls && s[1] <= v.start {
					wantPairs = append(wantPairs, bar{lo: lineStart(h.whole, s[0]), hi: v.decided})
				}
			}
		}
		// Pairs of one hi may come in any order.
		byHiThenLo := func(a, b bar) int { return cmp.Or(byHi(a, b), cmp.Compare(a.lo, b.lo)) }
		got := h.claimPairs()
		if !slices.IsSortedFunc(got, byHi) {
			t.Fatalf("trial %d: pairs %v, not in descending hi", trial, got)
		}
		slices.SortFunc(got, byHiThenLo)
		slices.SortFunc(wantPairs, byHiThenLo)
		if !slices.Equal(got, wantPairs) {
			t.Fatalf("trial %d: pairs %v, where the blocks ending on a claim's key's line before the key make %v: lines %q, spans %v, claims %v",
				trial, got, wantPairs, h.whole, h.spans, h.claims)
		}
	}
}
