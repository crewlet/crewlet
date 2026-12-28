package engine

import (
	"context"
	"slices"
	"sync"
)

// THE LINE IN FRONT OF THE CHECKS' SLOTS. A model entry runs so many of its programs at
// once and no more (`max_concurrent`), and a run that waits there waits behind whoever came
// before it. Anybody can write to an agent, so a stranger who sends forty emails would have
// everybody else's wait. So a check takes its place here first, where who is asking counts
// before when they came, and only then goes to the program.

// checkRank is who a check is for, the lowest first.
type checkRank int

const (
	// checkFirst: an email that wants to leave, which somebody waits for, and one from the
	// company's own people.
	checkFirst checkRank = iota
	// checkKnown: a writer whom an agent has answered before, and a system the company listed.
	checkKnown
	// checkNew: a writer whom nobody has answered yet. THEIRS IS NEVER THE LAST FREE SLOT
	// where there are two, so what they send leaves room for one of the others at any time.
	checkNew
)

// checkSlots is one entry a check can go to, and how many may run on it at once.
type checkSlots struct {
	entry string
	slots int
}

// checkLine is that line on one node, for both models and over every revision, since a
// program that an earlier one started takes as much of the machine.
type checkLine struct {
	mu sync.Mutex
	// taken is how many checks run on each entry, and waiting who waits, in the order they
	// came.
	taken   map[string]int
	waiting []*checkWaiter
}

// checkWaiter is one check in the line: the entries it can go to, in the order it wants
// them, and where it is told which one it has a slot of.
type checkWaiter struct {
	rank  checkRank
	among []checkSlots
	got   chan string
}

// checkPlace is a check's slot of an entry. It holds one at a time.
type checkPlace struct {
	line  *checkLine
	rank  checkRank
	among []checkSlots
	entry string // "" while it holds none
}

// enter waits for a slot of one of among, the first with a free one, until ctx ends.
func (l *checkLine) enter(ctx context.Context, rank checkRank, among []checkSlots) (*checkPlace, error) {
	entry, err := l.take(ctx, rank, among)
	if err != nil {
		return nil, err
	}
	return &checkPlace{line: l, rank: rank, among: among, entry: entry}, nil
}

// at moves p to entry, one of those it entered the line for, and waits for a slot there
// where it has another one's: the entry it was at has failed, and the next is asked.
func (p *checkPlace) at(ctx context.Context, entry string) error {
	if p.entry == entry {
		return nil
	}
	p.leave()
	i := slices.IndexFunc(p.among, func(s checkSlots) bool { return s.entry == entry })
	got, err := p.line.take(ctx, p.rank, p.among[i:i+1])
	p.entry = got
	return err
}

// leave gives p's slot back, once however often it is called.
func (p *checkPlace) leave() {
	if p.entry == "" {
		return
	}
	p.line.mu.Lock()
	defer p.line.mu.Unlock()
	p.line.give(p.entry)
	p.entry = ""
}

// take is [checkLine.enter]'s wait: the entry that a slot was taken of.
func (l *checkLine) take(ctx context.Context, rank checkRank, among []checkSlots) (string, error) {
	w := &checkWaiter{rank: rank, among: among, got: make(chan string, 1)}
	l.mu.Lock()
	l.waiting = append(l.waiting, w)
	l.serve()
	l.mu.Unlock()
	select {
	case entry := <-w.got:
		return entry, nil
	case <-ctx.Done():
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if i := slices.Index(l.waiting, w); i >= 0 {
		l.waiting = slices.Delete(l.waiting, i, i+1)
	} else { // It got one in the same moment, which nobody uses.
		l.give(<-w.got)
	}
	return "", context.Cause(ctx)
}

// give puts a slot of entry back and hands it to whoever is next. Under mu.
func (l *checkLine) give(entry string) {
	if l.taken[entry]--; l.taken[entry] <= 0 {
		delete(l.taken, entry)
	}
	l.serve()
}

// serve hands every slot that is free to whoever may have it, the first rank first and in
// each rank whoever came first. Under mu.
func (l *checkLine) serve() {
	for rank := checkFirst; rank <= checkNew; rank++ {
		for i := 0; i < len(l.waiting); {
			w, entry := l.waiting[i], ""
			if w.rank == rank {
				entry = l.open(w)
			}
			if entry == "" {
				i++
				continue
			}
			if l.taken == nil {
				l.taken = map[string]int{}
			}
			l.taken[entry]++
			l.waiting = slices.Delete(l.waiting, i, i+1)
			w.got <- entry
		}
	}
}

// open is the first entry w can go to now, "" for none. Under mu.
func (l *checkLine) open(w *checkWaiter) string {
	entry, free, all := "", 0, 0
	for _, s := range w.among {
		left := max(s.slots-l.taken[s.entry], 0)
		if free, all = free+left, all+s.slots; entry == "" && left > 0 {
			entry = s.entry
		}
	}
	if w.rank == checkNew && all > 1 && free < 2 {
		return ""
	}
	return entry
}
