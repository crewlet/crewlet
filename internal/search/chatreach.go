package search

import "context"

// What reading a word's list costs a chat search, and how far back a list too long to
// read whole is read. THE UNIT IS ONE POSTING READ, about a microsecond with weighing it.
const (
	// chatSeekCost is what finding one costs that does not follow the last read:
	// a message's, or the first of a room's.
	chatSeekCost = 4

	// chatPassCost is how many are passed by for one read: another speaker's, and
	// those of a stretch that held too many.
	chatPassCost = 2
)

// chatReach is a word's list and how much of it a search may read.
type chatReach struct {
	// bound is what reading it may cost, tries what looking for how far back may beside
	// that, and docs how many postings it holds.
	bound, tries, docs int64

	// first and last are the lowest and the highest number it holds, or either
	// further out ([chatWord]), and floor the lowest it may be read from.
	first, last, floor int64

	// rooms is how many rooms hold some of it: reading any stretch of it is as many
	// seeks.
	rooms int64

	// read reads the stretch from one number to before another, unless that costs more
	// than a most.
	read func(ctx context.Context, from, to, most int64) (chatStretch, error)

	// before is the highest number the list holds under another, zero with none.
	before func(ctx context.Context, doc int64) (int64, error)
}

// chatStretch is what reading a stretch of a list came to: how many postings it holds and
// what they cost, or, of one that costs too much and is not read, what finding so did.
type chatStretch struct {
	postings, cost int64
	tooMuch        bool
}

// back reads the list from its newest back, and answers the number it was read from, what
// that cost, never more than the bound, and what looking for how far did beside.
//
// BY STRETCHES OF NUMBERS, until three quarters of the bound are spent. AS MANY NUMBERS AS
// MAY STILL BE READ ALWAYS FIT, whatever they hold: the first stretch is that wide, and
// tells how often the word is said of late, and none is narrower. Each other is as wide as
// would cost seven eighths of what is left, by the one before it or by all that is left of
// the list, whichever says less; one that costs too much is tried again at half its width,
// and an empty one followed by the list's next number down, past years of nothing. Once
// looking has cost more than it may, a stretch that is sure to fit is the last.
func (l chatReach) back(ctx context.Context) (from, cost, beside int64, err error) {
	oldest := max(l.floor, l.first)
	at, left := l.last+1, l.bound
	var width, read int64
	if l.docs <= l.bound {
		width = at - oldest
	}
	for at > oldest && left > l.bound/4 {
		last := beside > l.tries
		if last {
			width = left
		}
		width = min(max(width, left), at-oldest)
		got, err := l.read(ctx, at-width, at, left)
		if err != nil {
			return 0, 0, 0, err
		}
		beside += chatSeekCost * l.rooms
		if got.tooMuch {
			beside += got.cost
			width /= 2
			continue
		}
		at, left, read = at-width, left-got.cost, read+got.postings
		if last {
			break
		}
		near := width * left / max(1, got.cost)
		if got.postings == 0 && at > oldest {
			next, err := l.before(ctx, at)
			if err != nil {
				return 0, 0, 0, err
			}
			beside += chatSeekCost * l.rooms
			at = max(oldest, next+1)
		}
		width = min(near, (at-l.first)*left/max(1, l.docs-read)) * 7 / 8
	}
	return at, l.bound - left, beside, nil
}
