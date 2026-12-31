package statelog

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// filePlace is what one replicated file says of a log: the checkpoint its rows stand at, and
// what of the log they lack below it.
type filePlace struct {
	row     cursorRow
	found   bool
	leftOut map[uint32]LeftOut

	deferred Deferral
	hasDefer bool

	// unread is why the file couldn't say, which leaves the rest zero.
	unread error
}

// placeIn reads what the file tx is on says of this runner's log.
func (r *Runner) placeIn(ctx context.Context, tx *sql.Tx) (p filePlace, err error) {
	if p.row, p.found, err = r.tables.readCursor(ctx, tx); err != nil {
		return p, err
	}
	if p.leftOut, err = r.tables.readLeftOut(ctx, tx); err != nil {
		return p, err
	}
	p.deferred, p.hasDefer, err = r.tables.oldestDeferred(ctx, tx)
	return p, err
}

// TakePlaces has every runner stand where db's rows do, a replicated file that nobody else can
// read yet: once they can, a wait for a position is answered by the rows it is about. CALLED
// WITH THE LOOPS STOPPED, and it needs no broker; what does follows ([Runner.Rejoined]).
//
// ONE LOG THE FILE CAN'T SPEAK FOR HOLDS UP NO OTHER: it alone answers nothing ([Runner.Lost]) and
// claims no place. ALL ARE READ BEFORE ONE MOVES, so a file that speaks for none, or a context that
// ended, is an error and leaves every runner as it was.
func TakePlaces(ctx context.Context, db ReadEstate, runners []*Runner) error {
	places := make([]filePlace, len(runners))
	if err := db.Read(ctx, func(tx *sql.Tx) error {
		var unread error
		silent := 0
		for i, r := range runners {
			p, err := r.placeIn(ctx, tx)
			if err != nil {
				err = fmt.Errorf("statelog: read where the replicated file stands on %s: %w", r.spec.Name, err)
				if ctx.Err() != nil {
					return err
				}
				p, unread, silent = filePlace{unread: err}, cmp.Or(unread, err), silent+1
			}
			places[i] = p
		}
		if silent == len(runners) {
			return unread // nil where there are none
		}
		return nil
	}); err != nil {
		return err
	}
	for i, r := range runners {
		r.takePlace(places[i])
		if why := places[i].unread; why != nil {
			r.sayUnplaced(ctx, why)
		}
	}
	return nil
}

// RowsPlace is what the replicated file says of where its rows have one log.
type RowsPlace struct {
	Checkpoint Checkpoint
	Found      bool

	// Unread is why the checkpoint's row can't say, which leaves both above zero and says NOTHING
	// of the rows: they are neither empty nor at the log's beginning.
	Unread error

	// Newest is then the newest record the rows name ([NewestConsumed]), and Named whether they
	// name one that can be read. NO PLACE ON ITS OWN: it is kept in the same damaged file, whose
	// later names may be gone, so whoever judges by it weighs what other places say beside it.
	Newest ConsumedRecord
	Named  bool

	// Unnamed is why those names can't be read, nil where they were: rows that name none consumed no record.
	Unnamed error
}

// PlaceOf reads where db's rows have d's log. ONE ROW THAT CAN'T BE READ IS AN ANSWER
// ([RowsPlace.Unread]), and an error that nothing could be asked: no file is open, or ctx ended.
func PlaceOf(ctx context.Context, db ReadEstate, d Domain) (RowsPlace, error) {
	var out RowsPlace
	var err error
	if out.Checkpoint, out.Found, err = CheckpointOf(ctx, db, d.Stream().Name); err == nil {
		return out, nil
	}
	if ctx.Err() != nil || errors.Is(err, store.ErrNoEstate) {
		return RowsPlace{}, err
	}
	out = RowsPlace{Unread: err}
	if !d.ClaimsIdentity() {
		return out, nil // its rows name no record
	}
	if out.Newest, out.Named, err = NewestConsumed(ctx, db, d); err != nil {
		if ctx.Err() != nil {
			return RowsPlace{}, err
		}
		out.Newest, out.Named, out.Unnamed = ConsumedRecord{}, false, err
		out.Unread = errors.Join(out.Unread, err)
	}
	return out, nil
}

// Unplaced has a runner that is being started stand nowhere, since the file can't say where its
// rows do, for why. Its loop goes on asking the file ([Runner.loadCursor]).
func (r *Runner) Unplaced(ctx context.Context, why error) {
	r.takePlace(filePlace{unread: why})
	r.sayUnplaced(ctx, why)
}

// sayUnplaced is the line of a log that the file can't place.
func (r *Runner) sayUnplaced(ctx context.Context, why error) {
	r.logger.ErrorContext(ctx, "statelog_place_unread",
		"domain", r.domain.Name(), "stream", r.spec.Name, "error", why.Error(),
		"detail", "this node's replicated database can't say how far its rows have this log, so it takes its "+
			"copy of this domain out of service and its operations go to the other data nodes; the "+
			"other logs go on, and the applier goes on trying to read it")
}

// takePlace is [Runner.loadCursor] ahead of the loop, over a file that may be another one: a log
// it holds no checkpoint of stands at its beginning, not where the last file's rows did.
func (r *Runner) takePlace(p filePlace) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p.unread != nil {
		// NO VERDICT IS TOUCHED, as none is reached on such a place ([Stance.Unread]): the load
		// that reads the row judges each again.
		if r.unplaced == nil && r.rows > 0 {
			r.stood = r.reached
		}
		r.unplaced, r.unplacedAgain = p.unread, false
		r.stopped, r.short, r.givenUp = nil, nil, 0
		r.cursor, r.checkpointAt, r.newestAt, r.opener = Position{Stream: r.spec.Name}, time.Time{}, time.Time{}, Opener{}
		r.deferred, r.hasDefer = Deferral{}, false
		r.rows++
		r.doubtLocked()
		return
	}
	if p.row.at.Generation != r.cursor.Generation {
		r.truncated = nil // [Runner.Rejoined]'s rule
	}
	if p.row.at != r.cursor {
		// What stopped the loop, or held it, was over the last file's rows.
		r.stopped, r.short, r.givenUp = nil, nil, 0
	}
	if !p.found {
		r.cursor, r.checkpointAt, r.newestAt, r.opener = p.row.at, time.Time{}, time.Time{}, Opener{}
	}
	r.standLocked(p)
}
