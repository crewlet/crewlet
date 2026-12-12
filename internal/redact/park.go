package redact

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// StageBuffers is a bounded free list of [StageSet]s, the buffers a [Stream]'s
// stages read from, for streams kept between writes: one resumed with a set
// for each advance and parked after it holds only its content between them
// (the package doc's "A stream's memory is its stages' windows"). At most n
// sets ever exist, each filled by the first advance through it and kept, so
// advances allocate no stage buffer in steady state, and one beyond n waits
// for a set ([StageBuffers.Take]). Not a sync.Pool, which bounds nothing and
// keeps an idle buffer for two collections.
type StageBuffers struct {
	mu   sync.Mutex
	free []*StageSet
	// waiting are the takes waiting for a set, in the order they came, and
	// first those of [StageBuffers.TakeFirst]: a set given back goes to the
	// first of first, else of waiting ([StageBuffers.give]).
	waiting, first []chan *StageSet
}

// StageSet is one set of a stream's stage buffers, taken from its
// [StageBuffers], lent to a stream by [Stream.Resume] and given back by
// [Stream.Park].
type StageSet struct {
	list *StageBuffers
	// bufs are the stages' inputs' buffers, in [pipeline.feeds]' order,
	// and carry the pipeline's carried piece's ([pipeline.feed]).
	bufs  [][]byte
	carry []byte
}

// NewStageBuffers is a free list of n sets, n at least one: none is allocated
// until an advance writes through it, so a list no stream uses costs nothing.
func NewStageBuffers(n int) *StageBuffers {
	if n < 1 {
		panic(fmt.Sprintf("redact: a free list of %d stage-buffer sets lends nothing; it needs one at least", n))
	}
	b := &StageBuffers{free: make([]*StageSet, n)}
	for i := range b.free {
		b.free[i] = &StageSet{list: b}
	}
	return b
}

// Take is a free set, waited for while none is until ctx ends, when it
// answers ctx's error. A free set is taken even where ctx has ended. Takes
// are served in the order they came, so no stream's advances starve behind
// another's: a set given back goes to the longest waiting, and a take finds
// none free while any waits.
func (b *StageBuffers) Take(ctx context.Context) (*StageSet, error) {
	return b.take(ctx, &b.waiting)
}

// TakeFirst is [StageBuffers.Take] served before every take of Take's
// waiting, in the order the takes of TakeFirst came among themselves: for a
// read a deadline hangs on (a turn cap's count), which bounds how many such
// reads wait and how many sets each takes, so the takes behind them still
// meet a bound (internal/sandbox/executor's firstBatches).
func (b *StageBuffers) TakeFirst(ctx context.Context) (*StageSet, error) {
	return b.take(ctx, &b.first)
}

// take is a free set, or one waited for in line, a take of b's.
func (b *StageBuffers) take(ctx context.Context, line *[]chan *StageSet) (*StageSet, error) {
	b.mu.Lock()
	if n := len(b.free); n > 0 {
		set := b.free[n-1]
		b.free = b.free[:n-1]
		b.mu.Unlock()
		return set, nil
	}
	got := make(chan *StageSet, 1)
	*line = append(*line, got)
	b.mu.Unlock()
	select {
	case set := <-got:
		return set, nil
	case <-ctx.Done():
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if i := slices.Index(*line, got); i >= 0 {
		*line = slices.Delete(*line, i, i+1)
		return nil, fmt.Errorf("redact: waiting for a free set of stage buffers: %w", ctx.Err())
	}
	// Given a set as ctx ended: it is this take's.
	return <-got, nil
}

// give hands set to the longest waiting take of [StageBuffers.TakeFirst],
// else of [StageBuffers.Take], or keeps it free.
func (b *StageBuffers) give(set *StageSet) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, line := range []*[]chan *StageSet{&b.first, &b.waiting} {
		if len(*line) > 0 {
			got := (*line)[0]
			*line = slices.Delete(*line, 0, 1)
			got <- set
			return
		}
	}
	b.free = append(b.free, set)
}

// StageSetBytes is the most one [StageSet] holds: every rule's and claims
// stage's input at its bound, the keys' stage's at its own and the hold
// ([holdBytes]), and a carried piece, each in the runtime's whole 8 KiB pages.
// A set's buffers are the stages' own while a stream writes through it, so
// n sets in use hold n times this beside what their streams keep.
var StageSetBytes = sync.OnceValue(func() int {
	n := pages(pieceBytes)
	for _, most := range stageSlots() {
		n += pages(most)
	}
	return n
})

// stageSlots is the most each of a set's buffers for a stage's input may hold,
// in [pipeline.feeds]' order: the stage's bound in the pipeline every stream
// builds, at [holdBytes]. [StageSetBytes] counts each at it, so a set keeps
// no buffer past it, which a stream holding more would make ([feed.park]).
var stageSlots = sync.OnceValue(func() []int {
	var most []int
	for _, f := range newPipeline(&endSink{}, true, holdBytes()).feeds() {
		most = append(most, f.bound)
	}
	return most
})

// pages is n bytes in the runtime's whole 8 KiB pages, as it allocates a
// buffer larger than 32 KiB.
func pages(n int) int {
	const page = 8 << 10
	return (n + page - 1) / page * page
}

// Resume lends s set's buffers to write through until [Stream.Park]: what its
// stages hold is copied into them, and they grow into no buffer of their own
// but the keys' stage's hold, which set keeps once parked. It panics where s
// holds a set already.
func (s *Stream) Resume(set *StageSet) {
	if s.set != nil {
		panic("redact: a stream resumed while it holds a set of stage buffers")
	}
	s.set = set
	if s.p != nil {
		defer func() { s.contained(recover()) }()
		s.p.lend(set)
	}
}

// Park has s let go of its stages' buffers between writes, each stage keeping
// only what it holds, in a buffer of that size ([Stream.Retained]), and gives
// back the set it was resumed with, if any. A later write without a set
// allocates its stages' buffers again, as a stream never parked does.
func (s *Stream) Park() {
	if s.p != nil {
		s.p.park(s.set)
	}
	if set := s.set; set != nil {
		s.set = nil
		set.list.give(set)
	}
}

// lend has every stage read from set's buffers, each allocated where set has
// none large enough: at the stage's bound, the keys' stage's at its own bytes
// unless it holds more.
func (p *pipeline) lend(set *StageSet) {
	feeds := p.feeds()
	if n := len(feeds) - len(set.bufs); n > 0 {
		set.bufs = append(set.bufs, make([][]byte, n)...)
	}
	for i, f := range feeds {
		f.lend(&set.bufs[i])
	}
	if cap(set.carry) < pieceBytes {
		set.carry = make([]byte, 0, pieceBytes)
	}
	p.carry = append(set.carry[:0], p.carry...)
}

// park has every stage keep only what it holds, set, if not nil, keeping
// each buffer a stage read from, the larger where a stage outgrew it, but
// none past what [StageSetBytes] counts it at.
func (p *pipeline) park(set *StageSet) {
	slots := stageSlots()
	for i, f := range p.feeds() {
		var slot *[]byte
		most := 0
		if set != nil {
			slot = &set.bufs[i]
		}
		if i < len(slots) {
			most = slots[i]
		}
		f.park(slot, most)
	}
	if set != nil && cap(p.carry) > cap(set.carry) && cap(p.carry) <= pieceBytes {
		set.carry = p.carry[:0]
	}
	p.carry = clipped(p.carry)
}

// lend has the feed read from *slot, allocated where it is smaller than the
// buffer the feed would grow into for what it holds, never past [feedMost]
// ([feed.reserve]).
func (f *feed) lend(slot *[]byte) {
	held := f.end - f.base + f.staged
	want := f.bound
	if f.grow > 0 && held <= f.grow {
		want = f.grow
	}
	if cap(*slot) < want {
		if want > feedMost {
			panic(&pastBound{n: want - held, held: held, bound: feedMost})
		}
		*slot = make([]byte, want)
	}
	buf := (*slot)[:cap(*slot)]
	copy(buf, f.buf[f.off:f.off+held])
	f.buf, f.off = buf, 0
}

// park has the feed keep only what it holds, *slot, where slot is not nil,
// keeping the buffer it read from where it is the larger, and dropping
// whichever it keeps where that is past most bytes, so a set never holds more
// than it is counted at ([stageSlots]).
func (f *feed) park(slot *[]byte, most int) {
	if slot != nil {
		if cap(f.buf) > cap(*slot) {
			*slot = f.buf[:cap(f.buf)]
		}
		if cap(*slot) > most {
			*slot = nil
		}
	}
	f.buf, f.off = clipped(f.buf[f.off:f.off+f.end-f.base+f.staged]), 0
}

// clipped is a copy of b in a buffer of its size, as the runtime rounds it,
// or nil where b is empty.
func clipped(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return append([]byte(nil), b...)
}

// Retained is what s holds, in bytes: its text (the stages' inputs, a live
// stream's text past its settled point, the head it redacts whole) and its
// entries (edits, claims, values, blocks) at their capacities, and its own
// structure, with [streamBound]'s accounting of each. Parked, it is what s
// keeps between writes; while s holds a set, the set's buffers count too.
func (s *Stream) Retained() int {
	n := sizeOf[Stream]() + cap(s.head)
	if l := s.live; l != nil {
		n += sizeOf[live]() + cap(l.raw.text)
	}
	if e := s.end; e != nil {
		n += sizeOf[endSink]()
		if m := e.pieces; m != nil {
			n += sizeOf[pieceMap]() + cap(m.buf) + capBytes(m.raw.edits)
		}
	}
	if s.p != nil {
		n += s.p.retained()
	}
	return n
}

// retained is what p's stages hold ([Stream.Retained]): each room the claims
// stages share counted once ([ruleStage.hand]).
func (p *pipeline) retained() int {
	n := sizeOf[pipeline]() + cap(p.carry) + capBytes(p.sources)
	var rooms []*[]edit
	var walk func(s sink)
	walk = func(s sink) {
		switch st := s.(type) {
		case *ruleStage:
			n += sizeOf[ruleStage]() + cap(st.in.buf) + len(st.run.head) + len(st.run.w.pending) +
				capBytes(st.prior) + capBytes(st.outEdits)
			if st.handed != nil && !containsRoom(rooms, st.handed) {
				rooms = append(rooms, st.handed)
				n += sizeOf[[]edit]() + capBytes(*st.handed)
			}
			if st.raw != nil {
				n += sizeOf[rawMap]() + capBytes(st.raw.edits)
			}
			if c := st.src; c != nil {
				n += sizeOf[claimSource]() + c.list.bytes() + c.runs.bytes()
			}
			walk(st.to)
		case fanout:
			n += capBytes(st)
			for _, r := range st {
				walk(r)
			}
		}
	}
	walk(p.rules)
	if k := p.keys; k != nil {
		walk(p.claims)
		n += sizeOf[keyStage]() + cap(k.in.buf) + capBytes(k.pending) + capBytes(k.forward) +
			capBytes(k.closed) + capBytes(k.early) + capBytes(k.beginsEarly) + capBytes(k.decided) +
			capBytes(k.handing)
		var early *decidedEarly
		if errors.As(k.missed, &early) {
			n += sizeOf[decidedEarly]()
		}
	}
	return n
}

// containsRoom reports whether rooms holds room.
func containsRoom(rooms []*[]edit, room *[]edit) bool {
	for _, r := range rooms {
		if r == room {
			return true
		}
	}
	return false
}
