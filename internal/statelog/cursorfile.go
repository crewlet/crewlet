package statelog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/store"
)

// FileCursor is one stream's committed checkpoint AS A COPY KEEPS IT: where
// the applier had got to, and which stream it was applying. The identity
// travels with the position for the reason [CursorFor] gives: a position out
// of the file paired with an identity out of the live broker handle names two
// streams once one is recreated, and still passes every check a recipient
// makes.
type FileCursor struct {
	// Position is the checkpoint the copy committed.
	Position Position

	// StreamCreatedAt is the creation instant ([StreamCreatedAt]) of the
	// stream the applier was reading at that position. Zero only where the
	// applier had none ([RunnerDeps].StreamCreatedAt's zero, which the engine
	// never passes): a claim about nothing, not a stream created at the epoch.
	StreamCreatedAt time.Time

	// StoredAt is the broker's instant for the record at the position, zero
	// where the row names none ([Checkpoint.StoredAt]).
	StoredAt time.Time

	// NewestAt is the newest broker instant the rows consumed up to the position,
	// zero for unknown ([Checkpoint.NewestAt]).
	NewestAt time.Time

	// Holds is the newest record the rows hold ([NewestConsumed]), zero where they name none.
	Holds ConsumedRecord

	// AppliedFields names every versioned field the records the copy's rows
	// on the stream were applied from needed, sorted.
	AppliedFields []string
}

// CursorsInFile reads every domain's committed checkpoint out of a COPY of the
// replicated estate.
//
// The position comes from the file, never the live database: the checkpoint
// commits with the rows it describes, so only the file's own position
// describes the file, while the live cursor moves on during the copy.
// Snapshots (so a recipient can refuse a stale donor) and backups (so a
// restore knows what to replay) share this one read, so neither reads a column
// the other dropped. The file is opened as ONE ESTATE: [store.OpenNode] would
// apply the node estate's migrations into this replicated copy.
func CursorsInFile(ctx context.Context, path string) (map[string]FileCursor, error) {
	db, err := store.OpenEstate(ctx, store.EstateReplicated, path, store.Options{})
	if err != nil {
		return nil, fmt.Errorf("statelog: open %s: %w", path, err)
	}
	defer func() { _ = db.Close() }()
	out, err := Cursors(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("statelog: read the checkpoints in %s: %w", path, err)
	}
	return out, nil
}

// Cursors reads every domain's committed checkpoint out of one replicated
// estate, keyed by stream: [CursorsInFile]'s read over a handle the caller
// already holds (a backup pins the live estate's positions before copying it).
// Only logs with a row appear: a log's first apply writes it, so a caller
// naming every log places an absent one at the zero position itself.
//
// A COPY NO LOOP CAN GO ON FROM IS NONE: whatever an opening couldn't read of a log is [ErrNoPlace] here too, by the
// same read ([tables.placeIn]). But for the records held back, whose table a log's name alone doesn't give: no value
// there can be wrong, only a page, and no copy gets its name before every page of it is checked ([store.VerifyCopy]).
func Cursors(ctx context.Context, db ReadEstate) (map[string]FileCursor, error) {
	out := map[string]FileCursor{}
	if err := db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT stream, generation, seq, stream_created_at, stored_at, newest_stored_at,
				applied_fields
			FROM statelog_cursor`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var stream, applied string
			var generation, seq, created, storedAt, newest int64
			if err = rows.Scan(&stream, &generation, &seq, &created, &storedAt, &newest,
				&applied); err != nil {
				return err
			}
			fields, decodeErr := decodeFieldNames(applied)
			if decodeErr != nil {
				return decodeErr
			}
			out[stream] = FileCursor{
				Position: Position{
					Stream: stream, Generation: uint32(generation), Seq: uint64(seq),
				},
				StreamCreatedAt: store.DecodeTime(created),
				StoredAt:        decodeInstant(storedAt),
				NewestAt:        decodeInstant(newest),
				AppliedFields:   fields,
			}
		}
		if err = errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for stream, at := range out {
			t := tables{stream: stream}
			if _, err = t.placeIn(ctx, tx); err != nil {
				return err
			}
			if at.Holds, _, err = t.newestConsumed(ctx, tx); err != nil {
				return err
			}
			out[stream] = at
		}
		return nil
	}); err != nil {
		if !store.Unanswered(err) {
			err = fmt.Errorf("%w: %w", ErrNoPlace, err)
		}
		return nil, err
	}
	return out, nil
}

// CursorFor reads ONE stream's committed checkpoint out of the LIVE replicated
// estate, reporting false when this node has never committed on it.
//
// The three values come from one read: the loop resumes its consumer from the
// sequence, stamps records with the generation and detects a recreated stream
// from the instant, and reading them separately lets one describe a different
// checkpoint from the other two. [CheckpointOf] is the same read with the
// record the checkpoint names beside it.
func CursorFor(ctx context.Context, db ReadEstate, stream string) (Position, time.Time, bool, error) {
	cp, found, err := CheckpointOf(ctx, db, stream)
	return cp.At, cp.KeyedTo, found, err
}

// KeyedToIn is the creation instant of the stream this node's checkpoint on
// stream is keyed to, read inside a caller's transaction so it names the
// stream the rows that transaction reads came from; zero where this node has
// never committed on it. A domain read hands it on beside its positions,
// which order nothing against positions on another stream.
func KeyedToIn(ctx context.Context, tx *sql.Tx, stream string) (time.Time, error) {
	var created int64
	err := tx.QueryRowContext(ctx,
		`SELECT stream_created_at FROM statelog_cursor WHERE stream = ?`, stream).Scan(&created)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return time.Time{}, nil
	case err != nil:
		return time.Time{}, fmt.Errorf("statelog: read %s's stream identity: %w", stream, err)
	}
	return store.DecodeTime(created), nil
}

// NewestIn is the newest broker instant of any record this node's rows on stream
// consumed ([Checkpoint.NewestAt]), read inside a caller's transaction so it is
// of the rows that transaction reads; zero for unknown.
func NewestIn(ctx context.Context, tx *sql.Tx, stream string) (time.Time, error) {
	var newest int64
	err := tx.QueryRowContext(ctx,
		`SELECT newest_stored_at FROM statelog_cursor WHERE stream = ?`, stream).Scan(&newest)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return time.Time{}, nil
	case err != nil:
		return time.Time{}, fmt.Errorf("statelog: read the newest instant of %s's rows: %w", stream, err)
	}
	return decodeInstant(newest), nil
}

// ReadEstate is the replicated estate as a caller that only reads it holds it:
// the runtime's [store.ReplicatedReader], resolved on every call, or a copy's
// [store.DB] a caller opened for the length of one read. A caller holding the
// write handle hands its Reader, so that what can write the estate stays the
// short list internal/store's applier gate reads.
type ReadEstate interface {
	Read(ctx context.Context, fn func(*sql.Tx) error) error
}

// Checkpoint is one stream's committed checkpoint row as a live estate holds
// it: the position, the creation instant of the stream its rows are keyed to,
// and the broker's instant for the record at the position — the one this node
// consumed there, zero where that is unknown.
type Checkpoint struct {
	At       Position
	KeyedTo  time.Time
	StoredAt time.Time

	// NewestAt is the newest broker instant of any record this node consumed up to
	// the position, zero for unknown. A record at or below the position that is
	// newer was written after the log was restored from an older copy.
	NewestAt time.Time

	// Opener is the generation record the reanchor that placed this checkpoint
	// appended, while the rows have not consumed it; zero for none.
	Opener Opener

	// LastRead is that At is only the last record the rows are known to have read, as where their own row can't be read
	// ([LastReadAt]): a read's barrier has its checkpoint stand past that, and leaves no name behind.
	LastRead bool
}

// LastReadAt is the checkpoint, for judging alone, of rows that can't say where they are and had read stream up to at.
func LastReadAt(stream string, at coord.StoodIn) Checkpoint {
	return Checkpoint{
		At:      Position{Stream: stream, Generation: at.Generation, Seq: at.Seq},
		KeyedTo: at.StreamCreatedAt, StoredAt: at.StoredAt, NewestAt: at.StoredAt, LastRead: true,
	}
}

// Opener names the generation record of a reanchor whose checkpoint stands below it.
// The record AT that checkpoint is on every copy of the log, while only the history this
// node opened holds this one, so until the rows consume it this is what the log is
// judged by ([Checkpoint.Judged]): a broker restored again from the same copy can hold
// another node's opener of the same generation in its place.
type Opener struct {
	Generation uint32 // the one it opened
	Seq        uint64
	StoredAt   time.Time

	// From is the generation the rows stood at before that reanchor, and Restored
	// whether it was a restored log's, whose checkpoint every later one can repeat.
	From     uint32
	Restored bool
}

// Judged is the checkpoint by the record the log must hold for the rows to go on along
// it: the one at the checkpoint, or the [Opener] above it. The rows account for
// everything up to there: what lies between came before this node's own reanchor.
func (c Checkpoint) Judged() Checkpoint {
	if c.Opener.Seq <= c.At.Seq {
		return c
	}
	c.At.Seq, c.StoredAt = c.Opener.Seq, c.Opener.StoredAt
	c.NewestAt = later(c.NewestAt, c.StoredAt)
	return c
}

// CheckpointOf reads ONE stream's committed checkpoint row, whole, out of the
// LIVE replicated estate, reporting false when this node has never committed
// on it.
//
// ONE READ for what a verification of the checkpoint's record needs
// ([CheckpointDiverged]): a sequence from one read paired with the instant of
// another's names no record this node ever consumed.
func CheckpointOf(ctx context.Context, db ReadEstate, stream string) (Checkpoint, bool, error) {
	cp, _, found, err := reanchoredCheckpoint(ctx, db, stream)
	return cp, found, err
}

// reanchoredCheckpoint is [CheckpointOf] with the reanchors the rows stand after, from one
// read.
func reanchoredCheckpoint(ctx context.Context, db ReadEstate, stream string) (Checkpoint, reanchorRows, bool, error) {
	var generation, seq, created, storedAt, newest int64
	var reanchors reanchorRows
	err := db.Read(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `
			SELECT generation, seq, stream_created_at, stored_at, newest_stored_at
			FROM statelog_cursor WHERE stream = ?`,
			stream).Scan(&generation, &seq, &created, &storedAt, &newest)
		if err != nil {
			return err
		}
		reanchors, err = readReanchors(ctx, tx, stream)
		return err
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Checkpoint{At: Position{Stream: stream}}, nil, false, nil
	case err != nil:
		return Checkpoint{}, nil, false, fmt.Errorf("statelog: read %s's checkpoint: %w", stream, err)
	}
	return Checkpoint{
		At:       Position{Stream: stream, Generation: uint32(generation), Seq: uint64(seq)},
		KeyedTo:  store.DecodeTime(created),
		StoredAt: decodeInstant(storedAt),
		NewestAt: decodeInstant(newest),
		Opener:   reanchors.opener(uint64(seq)),
	}, reanchors, true, nil
}
