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

	// stands is whether the checkpoint's own row was read, whatever could not be after it.
	stands bool

	// opened is whether the reanchors those rows stand after were read too.
	opened bool
}

// placeIn reads what the file tx is on says of this log. ALL THAT A LOOP GOES ON FROM, AND THE ONLY LIST OF IT: what one of
// these can't say, the join has to ask a snapshot for ([PlaceOf]), or a node asks at every beat and is told that it needs none.
func (t tables) placeIn(ctx context.Context, tx *sql.Tx) (p filePlace, err error) {
	if p.row, p.found, err = t.readRow(ctx, tx); err != nil {
		return p, err
	}
	p.stands = true
	if p.found {
		if err = t.readOpened(ctx, tx, &p.row); err != nil {
			return p, err
		}
	}
	p.opened = true
	if p.leftOut, err = t.readLeftOut(ctx, tx); err != nil {
		return p, err
	}
	if t.deferred == "" {
		return p, nil // asked by the log's name alone ([Cursors])
	}
	p.deferred, p.hasDefer, err = t.oldestDeferred(ctx, tx)
	return p, err
}

// ErrFileBroken is a replicated file that the database itself can't read where a loop goes on from ([ReadsPlaces]).
var ErrFileBroken = errors.New("statelog: the replicated database is damaged itself, not one of its rows, so nothing is written to it")

// ErrFileUnread is one that gave no answer there, which may pass: a fault of the disk, no more files to be had.
var ErrFileUnread = errors.New("statelog: the replicated database couldn't be read, so it stays closed until it can")

// ReadsPlaces refuses a replicated file whose tables of domains' places can't be read, BEFORE ANYTHING IS WRITTEN TO IT: every log
// writes its checkpoint to the same table, and the database may end the process over a page it can't read. A row whose value makes
// no sense is no such file ([store.Broken]): its own log alone goes without a place ([TakePlaces]).
//
// EVERY VALUE IS READ INSIDE THE DATABASE, and no row handed over: nothing caps how many records rows left out, and a start that
// takes each of 100,000 of them twice is two seconds slower.
func ReadsPlaces(ctx context.Context, db ReadEstate, domains []Domain) error {
	err := db.Read(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"statelog_cursor", "statelog_reanchored", "statelog_left_out"} {
			if err := readsWhole(ctx, tx, table); err != nil {
				return err
			}
		}
		for _, d := range domains {
			t, err := newTables(d, d.Stream())
			if err != nil {
				return err
			}
			if _, _, err = t.oldestDeferred(ctx, tx); store.Broken(err) || store.Unanswered(err) {
				return err
			}
		}
		return nil
	})
	switch {
	case store.Broken(err):
		return fmt.Errorf("%w: %w", ErrFileBroken, err)
	case ctx.Err() != nil:
		return ctx.Err()
	case store.Unanswered(err):
		return fmt.Errorf("%w: %w", ErrFileUnread, err)
	}
	return err
}

// readsWhole reads each value of table, which all logs share, and then its key. WHOLE, not a log's own rows: a log without one is
// answered by the key alone, over a broken page that the next write meets.
func readsWhole(ctx context.Context, tx *sql.Tx, table string) error {
	var values string
	var n int64
	if err := tx.QueryRowContext(ctx, `SELECT group_concat('length(' || name || ')', ' + ') FROM pragma_table_info('`+table+`')`).
		Scan(&values); err != nil {
		return fmt.Errorf("statelog: read the columns of %s: %w", table, err)
	}
	for _, read := range []string{`SELECT COUNT(` + values + `) FROM ` + table, `SELECT COUNT(*) FROM ` + table + ` WHERE stream >= ''`} {
		if err := tx.QueryRowContext(ctx, read).Scan(&n); err != nil {
			return fmt.Errorf("statelog: read %s whole: %w", table, err)
		}
	}
	return nil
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
			p, err := r.tables.placeIn(ctx, tx)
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

// ErrNoPlace is a question refused because the file can't say what its rows have of a log ([RowsPlace.Unread]): asking again reads
// the same, so whoever answers a caller says what to do instead.
var ErrNoPlace = errors.New("statelog: the rows have no place on the log")

// RowsPlace is what the replicated file says of where its rows have one log.
type RowsPlace struct {
	Checkpoint Checkpoint
	Found      bool

	// Unread is why no loop can go on from these rows: the checkpoint's row can't be read, or what goes with it
	// can't ([tables.placeIn]).
	Unread error

	// Stands is whether both at the top hold all the same: the checkpoint's row reads, and with it how far the rows
	// go. Without it they are zero under Unread and say NOTHING of the rows, neither empty nor at the log's beginning.
	Stands bool

	// Newest is then the newest record the rows name ([NewestConsumed]), and Named whether they
	// name one that can be read. NO PLACE ON ITS OWN: it is kept in the same damaged file, whose
	// later names may be gone, so whoever judges by it weighs what other places say beside it.
	Newest ConsumedRecord
	Named  bool

	// Unnamed is why those names can't be read, nil where they were: rows that name none consumed no record.
	Unnamed error
}

// PlaceOf reads where db's rows have d's log. ONE ROW THAT CAN'T BE READ IS AN ANSWER
// ([RowsPlace.Unread]), and an error that nothing was answered: no file is open, the store is busy, or ctx ended.
func PlaceOf(ctx context.Context, db ReadEstate, d Domain) (RowsPlace, error) {
	t, err := newTables(d, d.Stream())
	if err != nil {
		return RowsPlace{}, err
	}
	var p filePlace
	err = db.Read(ctx, func(tx *sql.Tx) (readErr error) {
		p, readErr = t.placeIn(ctx, tx)
		return readErr
	})
	out := RowsPlace{Checkpoint: p.row.checkpoint(), Found: p.found, Stands: p.stands}
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil || store.Unanswered(err) {
		return RowsPlace{}, err
	}
	if out.Unread = err; !p.stands {
		out.Checkpoint = Checkpoint{}
	}
	if p.stands && (!p.found || p.opened) || !d.ClaimsIdentity() {
		return out, nil // how far they go is read, or they name no record
	}
	if out.Newest, out.Named, err = NewestConsumed(ctx, db, d); err != nil {
		if ctx.Err() != nil || store.Unanswered(err) {
			return RowsPlace{}, err
		}
		out.Checkpoint, out.Found, out.Stands = Checkpoint{}, false, false
		out.Newest, out.Named, out.Unnamed = ConsumedRecord{}, false, err
		out.Unread = errors.Join(out.Unread, err)
		return out, nil
	}
	if at := &out.Checkpoint; p.stands && out.Named && out.Newest.Generation == at.At.Generation && out.Newest.Seq > at.At.Seq {
		// THE RECORD OF THIS NODE'S OWN REANCHOR, which stands above its checkpoint and is named in the row that can't be read.
		at.Opener = Opener{Generation: out.Newest.Generation, Seq: out.Newest.Seq, StoredAt: out.Newest.StoredAt}
	}
	return out, nil
}

// Unplaced has a runner without a loop, or whose loop is loading, stand nowhere, since the file can't say where its
// rows do, for why. Its loop goes on asking the file ([Runner.loadCursor]).
func (r *Runner) Unplaced(ctx context.Context, why error) {
	r.takePlace(filePlace{unread: why})
	r.sayUnplaced(ctx, why)
}

// failsToPlace is a load that found no place in the file, for why. THE FIRST ONE SAYS SO AS AN OPENING DOES: a row can be
// damaged under a file that stays open, and a loop that only failed would try for ever and ask no peer for a snapshot.
func (r *Runner) failsToPlace(ctx context.Context, why error) {
	r.mu.Lock()
	again := r.unplaced != nil
	r.unplacedAgain = again
	r.mu.Unlock()
	if !again {
		r.Unplaced(ctx, why)
	}
}

// sayUnplaced is the line of a log that the file can't place.
func (r *Runner) sayUnplaced(ctx context.Context, why error) {
	r.logger.ErrorContext(ctx, "statelog_place_unread",
		"domain", r.domain.Name(), "stream", r.spec.Name, "error", why.Error(),
		"detail", "this node's replicated database can't say what its rows have of this log, so it takes its "+
			"copy of this domain out of service, and its operations go to the other data nodes, if there are any; the "+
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
