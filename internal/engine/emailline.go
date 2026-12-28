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
	// checkKnown: a writer whom an agent has answered before, and a system or a site that the
	// company listed.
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

// checkWaiter is one check in the line.
type checkWaiter struct {
	rank checkRank
	// among is every entry of its model that can be asked, in the order it wants them, and only
	// the one of them that it moves on to, "" for a check that goes to any.
	among []checkSlots
	only  string
	// got is where it is told which one it has a slot of.
	got chan string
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
	p := &checkPlace{line: l, rank: rank, among: among}
	if err := p.take(ctx, ""); err != nil {
		return nil, err
	}
	return p, nil
}

// at moves p to entry, one of those it entered the line for, and waits for a slot there
// where it has another one's: the entry it was at has failed, and the next is asked.
func (p *checkPlace) at(ctx context.Context, entry string) error {
	if p.entry == entry {
		return nil
	}
	return p.take(ctx, entry)
}

// leave gives p's slot back, once however often it is called.
func (p *checkPlace) leave() {
	p.line.mu.Lock()
	defer p.line.mu.Unlock()
	p.give()
}

// take waits until p has a slot of the entry called only, or of any where that is "".
//
// THE SLOT IT HAS GOES BACK IN THE SAME STEP, with p in front of whoever waits of its rank, since it
// came before them. So a new writer's check, which leaves as many slots as it takes, doesn't wait
// until all the others have had theirs.
func (p *checkPlace) take(ctx context.Context, only string) error {
	l, w := p.line, &checkWaiter{rank: p.rank, among: p.among, only: only, got: make(chan string, 1)}
	l.mu.Lock()
	if only == "" {
		l.waiting = append(l.waiting, w)
	} else {
		l.waiting = slices.Insert(l.waiting, 0, w)
	}
	p.give()
	l.mu.Unlock()
	select {
	case p.entry = <-w.got:
		return nil
	case <-ctx.Done():
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if i := slices.Index(l.waiting, w); i >= 0 {
		l.waiting = slices.Delete(l.waiting, i, i+1)
	} else { // It got one in the same moment, which nobody uses.
		p.entry = <-w.got
		p.give()
	}
	return context.Cause(ctx)
}

// give puts back the slot p has, if any, and hands every free one to whoever is next. Under mu.
func (p *checkPlace) give() {
	l := p.line
	if p.entry != "" {
		if l.taken[p.entry]--; l.taken[p.entry] <= 0 {
			delete(l.taken, p.entry)
		}
		p.entry = ""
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

// open is the first entry w can go to now, "" for none. HOW MANY SLOTS ARE FREE IS COUNTED OVER THE
// WHOLE MODEL, also for a check that moves on to one entry of it: of a fleet of entries with one
// slot each, new writers would have the last one otherwise. Under mu.
func (l *checkLine) open(w *checkWaiter) string {
	entry, free, all := "", 0, 0
	for _, s := range w.among {
		left := max(s.slots-l.taken[s.entry], 0)
		free, all = free+left, all+s.slots
		if entry == "" && left > 0 && (w.only == "" || w.only == s.entry) {
			entry = s.entry
		}
	}
	if w.rank == checkNew && all > 1 && free < 2 {
		return ""
	}
	return entry
}
