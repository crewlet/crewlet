package collect

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
)

// QuietFor is how long a collector deletes nothing once another company's was last where it works.
//
// THIRTY DAYS: a company that is stopped leaves no marks, and has to find its files there when it is started again.
// What waiting costs is the storage of files that nothing names.
const QuietFor = 30 * 24 * time.Hour

const (
	// marksKept is how many marks a company's collectors have in a store at a time, and marksApart how far apart at
	// least they leave them, however soon a pass that failed is tried again. So the oldest of them is an hour old or
	// more, in which every other company that runs left one.
	marksKept  = 3
	marksApart = CollectInterval / 2
)

// Marks keeps which marks the company's own collectors left in each object store ([coord.ObjectStores]).
type Marks interface {
	CollectorMarks(ctx context.Context) ([]coord.CollectorMarks, error)
	SetCollectorMarks(ctx context.Context, m coord.CollectorMarks) (coord.CollectorMarks, bool, error)
}

// Held is another company's collector that works where a pass does, for whose files' sake the pass deletes nothing.
type Held struct {
	// Left is when it was last there, and Until when this company's deletes again unless it comes back, both on the
	// store's own clock.
	Left  time.Time `json:"left"`
	Until time.Time `json:"until"`

	// Beside is whether both work there at the same time: it was there after one of this company's was. One that only
	// was there before is gone, or stopped, or is what this company was before it was restored from a backup.
	Beside bool `json:"beside"`
}

// guard leaves a mark of this company's in the store of a pass, and says for whose files' sake the pass is to delete
// nothing, nil for nobody's.
//
// A FILE THAT NONE OF THIS COMPANY'S ROWS NAMES MAY BE ANOTHER'S, where two keep theirs in one place, and a copy of a
// company that is made from its disks does so by itself. So each leaves marks for the other's to find, and knows its own
// by a record ([coord.CollectorMarks]), which a copy has only as it was when the copy was made. Nothing says which of
// the two is in the right, so both stop. The whole argument is in ADR-0027.
//
// THE MARKS ARE LISTED BEFORE THE RECORD IS READ, and one is recorded before it is left: what is listed and not recorded
// is another's.
func (c *Collector) guard(ctx context.Context, in objstore.Place, now time.Time) (*Held, error) {
	bucket, reached := in.Backend.(objstore.Marked)
	if !reached {
		return nil, nil // Nobody else's collector gets there.
	}
	if c.opts.Marks == nil {
		return nil, errors.New("objstore/collect: other companies may keep files in this object store, and the " +
			"collector was given nowhere to record its own marks")
	}
	left := map[uuid.UUID]time.Time{}
	if err := bucket.Marks(ctx, func(m objstore.Mark) error { left[m.ID] = m.Left; return nil }); err != nil {
		return nil, fmt.Errorf("objstore/collect: whether another company's collector works in the object store could not "+
			"be read, so nothing was deleted: %w", err)
	}
	every, err := c.opts.Marks.CollectorMarks(ctx)
	if err != nil {
		return nil, fmt.Errorf("objstore/collect: which marks in the object store are this company's could not be read, so "+
			"nothing was deleted: %w", err)
	}
	// ONE PLACE MAY GO BY TWO NAMES, as where a server gets another address: what this company left there under the
	// one it used before is its own too.
	ours, there := coord.CollectorMarks{Store: in.Name}, []uuid.UUID(nil) // Its marks that are in the store, the oldest first.
	for _, m := range every {
		if m.Store == in.Name {
			ours = m
		}
		for _, id := range m.Marks {
			if _, is := left[id]; is {
				there = append(there, id)
			}
		}
	}
	slices.SortStableFunc(there, func(a, b uuid.UUID) int { return left[a].Compare(left[b]) })
	held := heldBy(left, there, now)
	if n := len(there); n > 0 && now.Sub(left[there[n-1]]) < marksApart {
		return held, nil
	}
	// WHAT IT NEEDS NO MORE GOES FIRST, so a store that takes nothing away fails the pass before there are more of them each time.
	for ; len(there) >= marksKept; there = there[1:] {
		if err = bucket.Unmark(ctx, there[0]); err != nil {
			return nil, fmt.Errorf("objstore/collect: an old mark could not be taken out of the object store, so nothing "+
				"was deleted: %w", err)
		}
	}
	id := uuid.New()
	ours.Marks = recorded(ours.Marks, there, id)
	switch _, ok, setErr := c.opts.Marks.SetCollectorMarks(ctx, ours); {
	case setErr != nil:
		return nil, fmt.Errorf("objstore/collect: this company's next mark could not be recorded, so nothing was "+
			"deleted: %w", setErr)
	case !ok:
		return nil, errors.New("objstore/collect: another node of this company runs a pass, so nothing was deleted")
	}
	// A FULL STORE TAKES NO MARK, and no file of anybody's either, while what the pass deletes makes room for both.
	if err = bucket.Mark(ctx, id); err != nil && !errors.Is(err, objstore.ErrFull) {
		return nil, fmt.Errorf("objstore/collect: this company's mark could not be left in the object store, so nothing "+
			"was deleted: %w", err)
	}
	return held, nil
}

// heldBy is whoever left the last of the marks but there, which are the company's own, the oldest first: nil where that is
// [QuietFor] ago or nobody did.
func heldBy(left map[uuid.UUID]time.Time, there []uuid.UUID, now time.Time) *Held {
	var last time.Time
	for id, at := range left {
		if at.After(last) && !slices.Contains(there, id) {
			last = at
		}
	}
	until := last.Add(QuietFor)
	if last.IsZero() || !now.Before(until) {
		return nil
	}
	return &Held{Left: last, Until: until, Beside: len(there) > 0 && !last.Before(left[there[0]])}
}

// recorded is ours with id, which takes the place of the oldest that isn't there any more where the record is full.
func recorded(ours, there []uuid.UUID, id uuid.UUID) []uuid.UUID {
	next := slices.Clone(ours)
	for len(next) >= coord.MaxCollectorMarks {
		i := slices.IndexFunc(next, func(m uuid.UUID) bool { return !slices.Contains(there, m) })
		next = slices.Delete(next, i, i+1)
	}
	return append(next, id)
}

// log says that a pass kept so many objects that nothing names, for h's sake: a warning while both work there.
func (h *Held) log(ctx context.Context, kept int) {
	level, detail := slog.LevelInfo, "another company's collector was at this object store, or this company's own before "+
		"it was restored from a backup: nothing is deleted there until then, as those may still be its files"
	if h.Beside {
		level, detail = slog.LevelWarn, "another company, or a copy of this one, keeps its files in the same place, so "+
			"neither deletes any there: give one of them a bucket or a prefix of its own"
	}
	log.Log(ctx, level, "objects_held", "kept", kept, "left", h.Left, "until", h.Until, "beside", h.Beside,
		"detail", detail)
}
