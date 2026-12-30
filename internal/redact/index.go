package redact

import (
	"math"
	"math/bits"
)

// claimsChunk is how many entries a chunk of a [chunkedQueue] holds: small,
// since a queue takes up to two chunks more than it holds and a keys' stage
// keeps ten queues for each of its sources, and 64, so a place in the queue
// is a shift and a mask and a chunk's words take a bit each of a uint64
// ([sideHead]).
const claimsChunk = 64

// reachEvery is how many claims of a [claimList] share an entry of how far
// they reach: a search by reach reads that many at most past the entry it
// finds, and the entries take an eighth of a word's bytes.
const reachEvery = 16

// chunkedQueue holds entries in the order they are added, in chunks it never
// moves: the s-th entry ever added lies in chunk s/[claimsChunk], and a chunk
// goes once every entry in it is let go of, so the queue takes at most a
// chunk more than it holds at either end, and an entry is written once. Each
// chunk carries a head, H, about its entries. Entries [gone, end) are held.
type chunkedQueue[T, H any] struct {
	chunks           []*queueChunk[T, H]
	first, gone, end int
}

// queueChunk is a chunk of a [chunkedQueue], its head first, so that a head
// of no size takes no room.
type queueChunk[T, H any] struct {
	head H
	at   [claimsChunk]T
}

// claimQueue is a [chunkedQueue] whose chunks carry nothing more.
type claimQueue[T any] = chunkedQueue[T, struct{}]

// at is the s-th entry ever added, held.
func (q *chunkedQueue[T, H]) at(s int) *T {
	return &q.chunks[s/claimsChunk-q.first].at[s%claimsChunk]
}

// head is the head of the chunk the s-th entry ever added lies in, held.
func (q *chunkedQueue[T, H]) head(s int) *H {
	return &q.chunks[s/claimsChunk-q.first].head
}

// add holds v, the end-th entry.
func (q *chunkedQueue[T, H]) add(v T) {
	if q.end%claimsChunk == 0 {
		if len(q.chunks) == 0 {
			q.first = q.end / claimsChunk
		}
		q.chunks = append(q.chunks, new(queueChunk[T, H]))
	}
	*q.at(q.end) = v
	q.end++
}

// pop lets go of the last entry, held, and of its chunk where it was the
// chunk's first.
func (q *chunkedQueue[T, H]) pop() {
	q.end--
	if q.end%claimsChunk == 0 {
		q.chunks[len(q.chunks)-1] = nil
		q.chunks = q.chunks[:len(q.chunks)-1]
		return
	}
	var zero T
	*q.at(q.end) = zero
}

// len is how many entries the queue holds.
func (q *chunkedQueue[T, H]) len() int { return q.end - q.gone }

// dropTo lets go of every entry before s, and of each chunk that held only
// those.
func (q *chunkedQueue[T, H]) dropTo(s int) {
	q.gone = s
	n := min(s/claimsChunk-q.first, len(q.chunks))
	if n <= 0 {
		return
	}
	clear(q.chunks[:n])
	q.chunks, q.first = q.chunks[n:], q.first+n
}

// bytes is what the queue's chunks and their list take.
func (q *chunkedQueue[T, H]) bytes() int {
	return len(q.chunks)*sizeOf[queueChunk[T, H]]() + capBytes(q.chunks)
}

// claimWord is a password's, an AWS secret's or an address's claim in a claims index, in
// twelve bytes where its places are int32: its key's place, and where its
// separator ends and its value begins and ends past the key ([wordOpen] while
// still to come), and what it holds beside it ([sideNeeds]).
//
// A WORD SPANS FOUR BYTES AT LEAST, from its key to the next its source
// claims: a source reads on past each word's ends ([ruleStage.apply]), no two
// keys overlap (TestNoWordsKeysOverlap), and a key and its separator take four
// (TestEveryWordsKeyAndSeparatorTakeFourBytes).
type claimWord[O offset] struct {
	key  O
	to   [3]uint16
	side uint8
}

// wordOpen is a place of a [claimWord] still to come; seamNone a seam a
// [claimNear] or [claimAlso] holds none of.
const (
	wordOpen = math.MaxUint16
	seamNone = math.MinInt16
)

// What a [claimWord] holds beside it, a bit for each entry ([sideNeeds]): its
// seams in a [claimNear], or a [claimFar] where one lies further; its second
// range in a [claimAlso], or a [claimAlsoFar] where the range's seams lie
// further; or every place, alone, in a [claimWhole]. A SET, since an entry
// stays held once written, until the word takes its whole ([sideAfter]).
// Every combination is held to [claimsPerByte] by its word's span
// (TestEveryWordsEntriesFitItsSpan); the chunks' heads are counted apart
// ([claimsIndexBytes]).
const (
	sideNone uint8 = 0
	sideNear uint8 = 1 << (iota - 1)
	sideFar
	sideAlso
	sideAlsoFar
	sideWhole
	sides = iota - 1
)

// farReach is how far a [claimFar] holds a seam from its key, either way: past
// every seam, which a read finds within [MaxReach] of its key ([readValueAs],
// [gutterFrom], [pastMarkup]), and in twenty-one bits with its sign, so three
// fit a uint64.
const farReach = 1 << 20

// claimNear is a word's seams ([aValue]: the gutter's end, the ending's start
// and the opening's end) as places past its key, [seamNone] for none.
//
// ITS WORD SPANS FIVE BYTES AT LEAST: its key and separator, and one more. A
// read sets seams only below the key's line ([valueRead.decided]), as a value
// on that line, or a key, ends it without; so a gutter or an ending lies past
// a line break the read crossed ([lineAt]), and an opening past a byte of
// markup ([pastMarkup]), each before the next key.
type claimNear [3]int16

// claimFar is a word's seams as [claimNear] holds them, where one lies further
// from its key than an int16 reaches: each past its key plus [farReach], 0 for
// none, 21 bits of a uint64 held as two uint32, so the entry takes eight.
//
// ITS WORD SPANS FIVE BYTES AT LEAST, as a [claimNear]'s does, and spanned by
// a second range eight ([claimAlsoFar]).
type claimFar [2]uint32

// claimAlso is a word's second range and its seams, as places past its key,
// [seamNone] for none.
//
// ITS WORD SPANS SEVEN BYTES AT LEAST: its key and separator, and two ranges
// a byte each. Read as written, the second lies on a later piece than the
// first ([readValuePlain]), past an escaped break ([escapedOnly]): the readings
// differ only on a piece not past a real break ([valueRead.gutterIn]). Read
// both ways, the two lie a byte apart at least, or would be one
// ([unionReading]).
type claimAlso [5]int16

// claimAlsoFar is a word's second range, past its key, with its seams, where
// one lies further than an int16 reaches, as a [claimFar] holds them.
//
// A WORD WITH A SEAM THAT FAR AND A SECOND RANGE SPANS EIGHT BYTES AT LEAST:
// a [claimAlso]'s seven and one more. The reading the seam is of crossed a
// break to the line it decides by and its gutter, two bytes before its range
// at least ([valueRead.lines]), which only the plain reading's escaped break
// or the readings' gap can share; an ending that far lies past the word's
// last range on a line no key stands on, and an opening that far past the
// span of the word its source claimed before, 2^15 bytes long.
type claimAlsoFar struct {
	at    [2]int16
	seams claimFar
}

// claimWhole is every place of a word, as [claims.passwords] holds one,
// [openAt] for none.
//
// ITS WORD SPANS 2^15 BYTES AT LEAST: it holds its whole only where its
// separator, its value or its second range ends further past its key than
// the other entries reach, and its source claims no key before those end
// ([ruleStage.apply]); a seam lies within [farReach] ([sideNeeds]).
type claimWhole[O offset] [12]O

// sideHead is a chunk of a [claimList]'s words' directory of what they hold
// beside them: for each side queue, where in it the chunk's first word's
// entry would lie and a bit for each word holding one there, as two uint32
// so the head takes sixty bytes, a word's entry being the base and the count
// of the chunk's words before it that hold one ([claimList.sideAt]).
type sideHead struct {
	base   [sides]uint32
	lo, hi [sides]uint32
}

// claimList is one source's claims as an index reads them, each kind in a
// [claimQueue] in the order claimed: its tokens in the order they begin and
// its words in the order of their keys, what a word holds beside it in a
// queue of each kind, in the order of the words. A source's claims may
// overlap, never come out of that order ([claimSource]). A search by place
// stops where no earlier claim reaches it: for each [reachEvery] claims an
// entry holds how far they or any before them reach, a word's second by its
// separator alone ([reaching]). Only the last claim is ever open, and the
// entries hold none that is.
type claimList[O offset] struct {
	tokens     claimQueue[[2]O]
	words      chunkedQueue[claimWord[O], sideHead]
	tokenReach claimQueue[[2]O]
	wordReach  claimQueue[[2]O]
	near       claimQueue[claimNear]
	far        claimQueue[claimFar]
	also       claimQueue[claimAlso]
	alsoFar    claimQueue[claimAlsoFar]
	whole      claimQueue[claimWhole[O]]
}

// bytes is what the list's queues take.
func (l *claimList[O]) bytes() int {
	return l.tokens.bytes() + l.words.bytes() + l.tokenReach.bytes() + l.wordReach.bytes() +
		l.near.bytes() + l.far.bytes() + l.also.bytes() + l.alsoFar.bytes() + l.whole.bytes()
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

// addWord holds w, a word's claim, every place it holds none of [openAt]; a
// chunk the word opens notes where in each side queue its words' entries
// begin ([sideHead]).
func (l *claimList[O]) addWord(w [12]O) {
	s := l.words.end
	l.words.add(claimWord[O]{})
	if s%claimsChunk == 0 {
		h := l.words.head(s)
		for k, n := range l.sideEnds() {
			h.base[k] = uint32(n)
		}
	}
	*l.words.at(s) = l.encode(w, s, sideNone)
	l.grew(&l.wordReach, s, wordReach(w))
}

// setWord sets the word held last to w. One that comes to need its whole lets
// go of the entries it held beside it, the last of their queues: its whole
// holds every place they held, so a whole word holds nothing else
// ([sideAfter]).
func (l *claimList[O]) setWord(w [12]O) {
	s := l.words.end - 1
	cw := l.words.at(s)
	was := cw.side
	if rest := was &^ sideWhole; rest != sideNone && sideAfter(was, sideNeeds(w)) == sideWhole {
		l.unside(s, rest)
		was = sideNone
	}
	*cw = l.encode(w, s, was)
	l.grew(&l.wordReach, s, wordReach(w))
}

// sideAfter is what a word that held was beside it holds once it needs need
// ([sideNeeds]): its whole alone where it needs it, else both, as an entry
// stays held once written.
func sideAfter(was, need uint8) uint8 {
	if need&sideWhole != 0 {
		return sideWhole
	}
	return was | need
}

// unside lets go of the entries side names of the s-th word, the list's last,
// each the last of its queue.
func (l *claimList[O]) unside(s int, side uint8) {
	i, h := s%claimsChunk, l.words.head(s)
	for k := range sides {
		if side&(1<<k) == 0 {
			continue
		}
		if i < 32 {
			h.lo[k] &^= 1 << i
		} else {
			h.hi[k] &^= 1 << (i - 32)
		}
		switch uint8(1) << k {
		case sideNear:
			l.near.pop()
		case sideFar:
			l.far.pop()
		case sideAlso:
			l.also.pop()
		case sideAlsoFar:
			l.alsoFar.pop()
		}
	}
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

// sideNeeds is what w, a word's claim, holds beside it ([claimWord]): its
// whole alone where a place lies further from its key than its entries
// reach, else its seams near or far, never both, and its second range near
// or with its seams far, never both.
func sideNeeds[O offset](w [12]O) uint8 {
	reach := func(vs []O) uint8 {
		near, far := false, false
		for _, v := range vs {
			if v == openAt {
				continue
			}
			switch d := int(v) - int(w[0]); {
			case d > seamNone && d <= math.MaxInt16:
				near = true
			default:
				far = true
			}
		}
		if _, packs := packFar(w[0], vs); far && !packs {
			return sideWhole
		}
		switch {
		case far:
			return sideFar
		case near:
			return sideNear
		}
		return sideNone
	}
	for _, v := range w[1:4] {
		if d := int(v) - int(w[0]); v != openAt && (d < 0 || d >= wordOpen) {
			return sideWhole
		}
	}
	seams, ranges, also := reach(w[4:7]), reach(w[7:9]), reach(w[9:12])
	if seams == sideWhole || also == sideWhole || ranges&(sideFar|sideWhole) != 0 {
		return sideWhole
	}
	side := seams
	switch {
	case also == sideFar:
		side |= sideAlsoFar
	case also|ranges != sideNone:
		side |= sideAlso
	}
	return side
}

// encode is w, the s-th word, as the list holds it, the entries beside it it
// needs and has not (was) added.
func (l *claimList[O]) encode(w [12]O, s int, was uint8) claimWord[O] {
	need := sideNeeds(w)
	cw := claimWord[O]{key: w[0], side: was | need}
	for i := range cw.to {
		cw.to[i] = wordOpen
		if v := w[i+1]; v != openAt && cw.side&sideWhole == 0 {
			cw.to[i] = uint16(int(v) - int(w[0]))
		}
	}
	near := func(vs []O) (e [5]int16) {
		for i, v := range vs {
			e[i] = seamNone
			if v != openAt {
				e[i] = int16(int(v) - int(w[0]))
			}
		}
		return e
	}
	far := func(vs []O) claimFar {
		e, _ := packFar(w[0], vs)
		return e
	}
	switch {
	case need&sideWhole != 0:
		putSide(l, &l.whole, sideWhole, s, was, claimWhole[O](w))
		return cw
	case need&sideNear != 0:
		e := near(w[4:7])
		putSide(l, &l.near, sideNear, s, was, claimNear{e[0], e[1], e[2]})
	case need&sideFar != 0:
		putSide(l, &l.far, sideFar, s, was, far(w[4:7]))
	}
	switch {
	case need&sideAlso != 0:
		putSide(l, &l.also, sideAlso, s, was, claimAlso(near(w[7:12])))
	case need&sideAlsoFar != 0:
		e := near(w[7:9])
		putSide(l, &l.alsoFar, sideAlsoFar, s, was, claimAlsoFar{[2]int16{e[0], e[1]}, far(w[9:12])})
	}
	return cw
}

// packFar is vs, up to three places of a word whose key is at key, as a
// [claimFar] holds them, and whether each lies within its reach: one that
// does not would spill into its neighbour's bits, so [sideNeeds] holds the
// word whole.
func packFar[O offset](key O, vs []O) (claimFar, bool) {
	var p uint64
	for i, v := range vs {
		if v == openAt {
			continue
		}
		d := int(v) - int(key)
		if d <= -farReach || d >= farReach {
			return claimFar{}, false
		}
		p |= uint64(d+farReach) << (21 * i)
	}
	return claimFar{uint32(p), uint32(p >> 32)}, true
}

// putSide writes v, the s-th word's entry in q, its side queue of bit, over
// the one it holds where was has it, else as the queue's last, the word being
// the list's last ([sideHead]).
func putSide[O offset, T any](l *claimList[O], q *claimQueue[T], bit uint8, s int, was uint8, v T) {
	if was&bit != 0 {
		*q.at(l.sideAt(bit, s)) = v
		return
	}
	k, i := bits.TrailingZeros8(bit), s%claimsChunk
	h := l.words.head(s)
	if i < 32 {
		h.lo[k] |= 1 << i
	} else {
		h.hi[k] |= 1 << (i - 32)
	}
	q.add(v)
}

// sideEnds is where each side queue ends, in the order of their bits.
func (l *claimList[O]) sideEnds() [sides]int {
	return [sides]int{l.near.end, l.far.end, l.also.end, l.alsoFar.end, l.whole.end}
}

// sideAt is where in its side queue of bit the s-th word's entry lies, or
// would: the base its chunk's head notes and the count of the chunk's words
// before it holding one ([sideHead]), read from the queue's end, which lies
// less than 2^32 entries past.
func (l *claimList[O]) sideAt(bit uint8, s int) int {
	k, i := bits.TrailingZeros8(bit), s%claimsChunk
	h := l.words.head(s)
	held := uint64(h.lo[k]) | uint64(h.hi[k])<<32
	at := h.base[k] + uint32(bits.OnesCount64(held&(1<<i-1)))
	end := l.sideEnds()[k]
	return end - int(uint32(end)-at)
}

// word is the s-th word's claim, as [claims.passwords] holds one: [openAt]
// for a place still to come and for none.
func (l *claimList[O]) word(s int) [12]O {
	cw := l.words.at(s)
	if cw.side&sideWhole != 0 {
		return [12]O(*l.whole.at(l.sideAt(sideWhole, s)))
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
	near := func(at []O, e []int16) {
		for i, d := range e {
			if d != seamNone {
				at[i] = cw.key + O(d)
			}
		}
	}
	far := func(at []O, e claimFar) {
		p := uint64(e[0]) | uint64(e[1])<<32
		for i := range at {
			if v := int(p>>(21*i)) & (1<<21 - 1); v != 0 {
				at[i] = cw.key + O(v-farReach)
			}
		}
	}
	switch {
	case cw.side&sideNear != 0:
		e := l.near.at(l.sideAt(sideNear, s))
		near(w[4:7], e[:])
	case cw.side&sideFar != 0:
		far(w[4:7], *l.far.at(l.sideAt(sideFar, s)))
	}
	switch {
	case cw.side&sideAlso != 0:
		e := l.also.at(l.sideAt(sideAlso, s))
		near(w[7:9], e[:2])
		near(w[9:12], e[2:])
	case cw.side&sideAlsoFar != 0:
		e := l.alsoFar.at(l.sideAt(sideAlsoFar, s))
		near(w[7:9], e.at[:])
		far(w[9:12], e.seams)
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
	if cw.side&(sideAlso|sideAlsoFar|sideWhole) != 0 {
		w := l.word(s)
		return max(w[3], w[8]), w[3] == openAt
	}
	return cw.key + O(cw.to[2]), cw.to[2] == wordOpen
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
	var at [sides]int
	for k := range at {
		at[k] = l.sideEnds()[k]
		if s < l.words.end {
			at[k] = l.sideAt(1<<k, s)
		}
	}
	l.words.dropTo(s)
	l.wordReach.dropTo(s / reachEvery)
	l.near.dropTo(at[0])
	l.far.dropTo(at[1])
	l.also.dropTo(at[2])
	l.alsoFar.dropTo(at[3])
	l.whole.dropTo(at[4])
}

// shift moves every place the list holds by f, which keeps [openAt] and
// [runsOn] ([keyStage.rebase]), and answers how many claims it holds. Every
// entry but a whole holds its places past its word's key.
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
		w := l.whole.at(s)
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
