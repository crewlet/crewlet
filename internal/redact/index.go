package redact

import "math"

// claimsChunk is how many entries a chunk of a [claimQueue] holds: small,
// since a queue takes up to two chunks more than it holds and a keys' stage
// keeps seven queues for each of its sources, and a power of two, so a
// place in the queue is a shift and a mask.
const claimsChunk = 64

// reachEvery is how many claims of a [claimList] share an entry of how far
// they reach: a search by reach reads that many at most past the entry it
// finds, and the entries take an eighth of a word's bytes.
const reachEvery = 16

// claimQueue holds entries in the order they are added, in chunks it never
// moves: the s-th entry ever added lies in chunk s/[claimsChunk], and a chunk
// goes once every entry in it is let go of, so the queue takes at most a
// chunk more than it holds at either end, and an entry is written once.
// Entries [gone, end) are held.
type claimQueue[T any] struct {
	chunks           []*[claimsChunk]T
	first, gone, end int
}

// at is the s-th entry ever added, held.
func (q *claimQueue[T]) at(s int) *T {
	return &q.chunks[s/claimsChunk-q.first][s%claimsChunk]
}

// add holds v, the end-th entry.
func (q *claimQueue[T]) add(v T) {
	if q.end%claimsChunk == 0 {
		if len(q.chunks) == 0 {
			q.first = q.end / claimsChunk
		}
		q.chunks = append(q.chunks, new([claimsChunk]T))
	}
	*q.at(q.end) = v
	q.end++
}

// len is how many entries the queue holds.
func (q *claimQueue[T]) len() int { return q.end - q.gone }

// dropTo lets go of every entry before s, and of each chunk that held only
// those.
func (q *claimQueue[T]) dropTo(s int) {
	q.gone = s
	n := min(s/claimsChunk-q.first, len(q.chunks))
	if n <= 0 {
		return
	}
	clear(q.chunks[:n])
	q.chunks, q.first = q.chunks[n:], q.first+n
}

// bytes is what the queue's chunks and their list take.
func (q *claimQueue[T]) bytes() int {
	return len(q.chunks)*sizeOf[[claimsChunk]T]() + capBytes(q.chunks)
}

// claimWord is a password's or an AWS secret's claim in a claims index, in
// twelve bytes where its places are int32: its key's place, and where its
// separator ends and its value begins and ends past the key ([wordOpen] while
// still to come). A word whose seams lie near its key holds them in a
// [claimSeams], and one with a second range or a place out of reach in a
// [claimWhole] ([claimList.encode]).
type claimWord[O offset] struct {
	key  O
	to   [3]uint16
	side uint8
}

// wordOpen is a place of a [claimWord] still to come; seamNone a seam a
// [claimSeams] holds none of.
const (
	wordOpen = math.MaxUint16
	seamNone = math.MinInt16
)

// What a [claimWord] holds beside it, each bit an entry: its seams in a
// [claimSeams], every place in a [claimWhole]. A SET, since an entry stays
// held once written ([claimList.encode]), and its bytes are counted while it
// is ([sideBytes]).
const (
	sideNone  uint8 = 0
	sideSeams uint8 = 1 << (iota - 1)
	sideWhole
)

// claimSeams is the seams of the seq-th word of a [claimList] ([aValue]: the
// gutter's end, the ending's start and the opening's end), each past its key
// or [seamNone].
type claimSeams struct {
	seq uint32
	at  [3]int16
}

// claimWhole is every place of the seq-th word of a [claimList], as
// [claims.passwords] holds one, [openAt] for none.
type claimWhole[O offset] struct {
	seq uint32
	w   [12]O
}

// claimList is one source's claims as an index reads them, each kind in a
// [claimQueue] in the order claimed: its tokens in the order they begin and
// its words in the order of their keys. A source's claims may overlap, never
// come out of that order ([claimSource]). A search by place stops where no
// earlier claim reaches it: for each [reachEvery] claims an entry holds how
// far they or any before them reach, a word's second by its separator alone
// ([reaching]). Only the last claim is ever open, and the entries hold none
// that is.
type claimList[O offset] struct {
	tokens     claimQueue[[2]O]
	words      claimQueue[claimWord[O]]
	tokenReach claimQueue[[2]O]
	wordReach  claimQueue[[2]O]
	seams      claimQueue[claimSeams]
	whole      claimQueue[claimWhole[O]]
}

// bytes is what the list's queues take.
func (l *claimList[O]) bytes() int {
	return l.tokens.bytes() + l.words.bytes() + l.tokenReach.bytes() + l.wordReach.bytes() + l.seams.bytes() + l.whole.bytes()
}

// none is a reach no place lies at or before: below every place an index
// holds, [openAt] among them.
func none[O offset]() [2]O { return [2]O{openAt, openAt} }

// spanReach is how far t, a token's stretch, reaches: [runsOn] while open.
func spanReach[O offset](t [2]O) [2]O {
	if t[1] == openAt {
		return [2]O{runsOn, runsOn}
	}
	return [2]O{t[1], t[1]}
}

// wordReach is how far w, a word's claim, reaches: its places' furthest, and
// its separator's end, each [runsOn] while what it is decided by is still to
// come.
func wordReach[O offset](w [12]O) [2]O {
	if w[1] == openAt {
		return [2]O{runsOn, runsOn}
	}
	if w[3] == openAt {
		return [2]O{runsOn, w[1]}
	}
	most := w[1]
	for _, v := range w {
		if v != openAt {
			most = max(most, v)
		}
	}
	return [2]O{most, w[1]}
}

// addToken holds t, a token's stretch, its end [openAt] while to come.
func (l *claimList[O]) addToken(t [2]O) {
	l.tokens.add(t)
	l.grew(&l.tokenReach, l.tokens.end-1, spanReach(t))
}

// endToken sets the end of the token held last.
func (l *claimList[O]) endToken(end O) {
	t := l.tokens.at(l.tokens.end - 1)
	t[1] = end
	l.grew(&l.tokenReach, l.tokens.end-1, spanReach(*t))
}

// addWord holds w, a word's claim, every place it holds none of [openAt].
func (l *claimList[O]) addWord(w [12]O) {
	s := l.words.end
	l.words.add(l.encode(w, s, sideNone))
	l.grew(&l.wordReach, s, wordReach(w))
}

// setWord sets the word held last to w.
func (l *claimList[O]) setWord(w [12]O) {
	s := l.words.end - 1
	cw := l.words.at(s)
	*cw = l.encode(w, s, cw.side)
	l.grew(&l.wordReach, s, wordReach(w))
}

// grew counts r, how far the s-th claim reaches, in its entry of reach, which
// it opens where none is open yet: an entry holds no reach still to come,
// which only the last claim has.
func (l *claimList[O]) grew(reach *claimQueue[[2]O], s int, r [2]O) {
	if reach.end == s/reachEvery {
		prev := none[O]()
		if reach.len() > 0 {
			prev = *reach.at(reach.end - 1)
		}
		reach.add(prev)
	}
	e := reach.at(s / reachEvery)
	for i := range e {
		if r[i] != runsOn {
			e[i] = max(e[i], r[i])
		}
	}
}

// sideNeeds is what w, a word's claim, holds beside it ([claimWord]).
func sideNeeds[O offset](w [12]O) uint8 {
	side := sideNone
	for i := 1; i <= 3; i++ {
		if d := int(w[i]) - int(w[0]); w[i] != openAt && (d < 0 || d >= wordOpen) {
			return sideWhole
		}
	}
	for _, v := range w[4:7] {
		if v == openAt {
			continue
		}
		if d := int(v) - int(w[0]); d <= seamNone || d > math.MaxInt16 {
			return sideWhole
		}
		side = sideSeams
	}
	for _, v := range w[7:] {
		if v != openAt {
			return sideWhole
		}
	}
	return side
}

// encode is w, the s-th word, as the list holds it, its side entries added
// where it needs one it has not (was): a word that came to need its whole
// keeps its seams', which its whole's stand for.
func (l *claimList[O]) encode(w [12]O, s int, was uint8) claimWord[O] {
	cw := claimWord[O]{key: w[0], side: was | sideNeeds(w)}
	for i := range cw.to {
		cw.to[i] = wordOpen
		if v := w[i+1]; v != openAt && cw.side&sideWhole == 0 {
			cw.to[i] = uint16(int(v) - int(w[0]))
		}
	}
	switch {
	case cw.side&sideWhole != 0:
		if was&sideWhole != 0 {
			sideAt(&l.whole, s, func(e *claimWhole[O]) uint32 { return e.seq }).w = w
		} else {
			l.whole.add(claimWhole[O]{uint32(s), w})
		}
	case cw.side&sideSeams != 0:
		e := claimSeams{seq: uint32(s), at: [3]int16{seamNone, seamNone, seamNone}}
		for i, v := range w[4:7] {
			if v != openAt {
				e.at[i] = int16(int(v) - int(w[0]))
			}
		}
		if was&sideSeams != 0 {
			*sideAt(&l.seams, s, func(e *claimSeams) uint32 { return e.seq }) = e
		} else {
			l.seams.add(e)
		}
	}
	return cw
}

// sideAt is the entry of q, a side queue in the order of the words', that
// belongs to the s-th word, which holds one.
func sideAt[T any](q *claimQueue[T], s int, seq func(*T) uint32) *T {
	lo, hi := q.gone, q.end
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if int32(seq(q.at(m))-uint32(s)) < 0 {
			lo = m + 1
		} else {
			hi = m
		}
	}
	return q.at(lo)
}

// word is the s-th word's claim, as [claims.passwords] holds one: [openAt]
// for a place still to come and for none.
func (l *claimList[O]) word(s int) [12]O {
	cw := l.words.at(s)
	if cw.side&sideWhole != 0 {
		return sideAt(&l.whole, s, func(e *claimWhole[O]) uint32 { return e.seq }).w
	}
	w := [12]O{cw.key}
	for i := 1; i < len(w); i++ {
		w[i] = openAt
	}
	for i, d := range cw.to {
		if d != wordOpen {
			w[i+1] = cw.key + O(d)
		}
	}
	if cw.side&sideSeams != 0 {
		for i, d := range sideAt(&l.seams, s, func(e *claimSeams) uint32 { return e.seq }).at {
			if d != seamNone {
				w[4+i] = cw.key + O(d)
			}
		}
	}
	return w
}

// reach is how far the s-th word reaches ([wordReach]), read from its record
// where it holds nothing beside it, as a search reads every word it passes.
func (l *claimList[O]) reach(s int) [2]O {
	cw := l.words.at(s)
	switch {
	case cw.side != sideNone:
		return wordReach(l.word(s))
	case cw.to[0] == wordOpen:
		return [2]O{runsOn, runsOn}
	}
	named := cw.key + O(cw.to[0])
	if cw.to[2] == wordOpen {
		return [2]O{runsOn, named}
	}
	most := max(named, cw.key+O(cw.to[2]))
	if cw.to[1] != wordOpen {
		most = max(most, cw.key+O(cw.to[1]))
	}
	return [2]O{most, named}
}

// ends is where the s-th word's value and second range end, the later, and
// whether its value is still to come ([claimSource.release]).
func (l *claimList[O]) ends(s int) (O, bool) {
	cw := l.words.at(s)
	if cw.side&sideWhole == 0 {
		return cw.key + O(cw.to[2]), cw.to[2] == wordOpen
	}
	w := l.word(s)
	return max(w[3], w[8]), w[3] == openAt
}

// key is where the s-th word's key begins.
func (l *claimList[O]) key(s int) O { return l.words.at(s).key }

// dropTokens lets go of the tokens before s.
func (l *claimList[O]) dropTokens(s int) {
	l.tokens.dropTo(s)
	l.tokenReach.dropTo(s / reachEvery)
}

// dropWords lets go of the words before s, and of what they held beside
// them.
func (l *claimList[O]) dropWords(s int) {
	l.words.dropTo(s)
	l.wordReach.dropTo(s / reachEvery)
	dropSide(&l.seams, s, func(e *claimSeams) uint32 { return e.seq })
	dropSide(&l.whole, s, func(e *claimWhole[O]) uint32 { return e.seq })
}

// shift moves every place the list holds by f, which keeps [openAt] and
// [runsOn] ([keyStage.rebase]), and answers how many claims it holds.
func (l *claimList[O]) shift(f func(O) O) int {
	for s := l.tokens.gone; s < l.tokens.end; s++ {
		t := l.tokens.at(s)
		t[0], t[1] = f(t[0]), f(t[1])
	}
	for s := l.words.gone; s < l.words.end; s++ {
		w := l.words.at(s)
		w.key = f(w.key)
	}
	for s := l.whole.gone; s < l.whole.end; s++ {
		w := &l.whole.at(s).w
		for i := range w {
			w[i] = f(w[i])
		}
	}
	for _, q := range [...]*claimQueue[[2]O]{&l.tokenReach, &l.wordReach} {
		for s := q.gone; s < q.end; s++ {
			e := q.at(s)
			e[0], e[1] = f(e[0]), f(e[1])
		}
	}
	return l.tokens.len() + l.words.len()
}

// dropSide lets go of the entries of q, a side queue, that belong to words
// before s.
func dropSide[T any](q *claimQueue[T], s int, seq func(*T) uint32) {
	g := q.gone
	for g < q.end && int32(seq(q.at(g))-uint32(s)) < 0 {
		g++
	}
	q.dropTo(g)
}

// reaching is the first of the claims [from, to) of a queue, from its first
// held, whose entries of reach are reach, that, or one before it, reaches
// past at by the i-th of how far each reaches (r), or to. The entries count
// claims let go of, which a search may start earlier for, and the claims read
// past an entry do not: none of the claims held it passes then reaches past
// at, and so none takes anything there ([claims.covers]).
func reaching[O offset](at, from, to int, reach *claimQueue[[2]O], i, base int, r func(s int) [2]O) int {
	if from >= to {
		return to
	}
	lo, hi := max(from/reachEvery, reach.gone), (to-1)/reachEvery+1
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if int(reach.at(m)[i])+base <= at {
			lo = m + 1
		} else {
			hi = m
		}
	}
	b := min(lo, (to-1)/reachEvery)
	run := none[O]()[i]
	if b > reach.gone {
		run = reach.at(b - 1)[i]
	}
	for s := max(from, b*reachEvery); s < to; s++ {
		v := r(s)[i]
		if v == runsOn || int(max(run, v))+base > at {
			return s
		}
		run = max(run, v)
	}
	return to
}
