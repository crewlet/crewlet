package statelog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/words"
)

// A NODE SAYS WHERE IT HAD READ FURTHER THAN ITS ROWS AND THE LOG REACH, before it answers anything from them: its
// replicated database was replaced or lost, and the log came back from an older copy. Nothing on either shows that, so
// witnesses beside them are asked ([ReadWitness]). Unasked, the node would read the shorter log to its end and serve, and
// its next write would take the number of a record that its own snapshot still holds.
//
// WHERE NOTHING THAT IS LEFT KNOWS MORE THAN THE LOG, nobody is told: a lone node that lost both its databases, or all
// of it put back to one point. One case more: this node's own database put back older beside a manifest that can't be
// read, since the older row stands in for that.

// ErrReadBefore reports a node that had read further than its rows and the log now reach ([LostRead]).
var ErrReadBefore = errors.New("statelog: this node had read further than its rows and the log now reach")

// ReadWitness is what says how far a node had read a log, beside its rows.
type ReadWitness string

const (
	// WitnessNode is the row in the node's own database, which no adoption replaces.
	WitnessNode ReadWitness = "node_database"

	// WitnessRegister is the node's row in the positions register, which lies in the broker.
	WitnessRegister ReadWitness = "register"

	// WitnessSnapshot is the manifest of the node's newest snapshot.
	WitnessSnapshot ReadWitness = "snapshot"
)

// ReadWitnesses is every witness this build asks.
func ReadWitnesses() []ReadWitness {
	return []ReadWitness{WitnessNode, WitnessRegister, WitnessSnapshot}
}

// Valid reports whether w is one of them.
func (w ReadWitness) Valid() bool {
	return w == WitnessNode || w == WitnessRegister || w == WitnessSnapshot
}

// said is the witness in a sentence: "by …".
func (w ReadWitness) said() string {
	switch w {
	case WitnessNode:
		return "its own database"
	case WitnessRegister:
		return "its row in the positions register"
	case WitnessSnapshot:
		return "its newest snapshot"
	}
	return "a record this build doesn't know"
}

// KnownRead is one witness's word on how far this node had read a log, and Unread why it couldn't say.
type KnownRead struct {
	By     ReadWitness
	Stood  coord.StoodIn
	Unread error

	// Asked is that this node asks about Stood already, and nobody has decided ([WitnessNode] alone says it).
	Asked bool
}

// Furthest is the word that reaches furthest on the log created at live ([StoodSince]), and false where none names a
// record. The first of two that say the same speaks.
func Furthest(live time.Time, known ...KnownRead) (KnownRead, bool) {
	var out KnownRead
	for _, k := range known {
		if k.Unread != nil || k.Stood.Seq == 0 || k.Stood.StoredAt.IsZero() {
			continue
		}
		if out.Stood.Seq == 0 || !SameStood(k.Stood, out.Stood) && SameStood(StoodSince(out.Stood, k.Stood, live), k.Stood) {
			out = k
		}
	}
	return out, out.Stood.Seq > 0
}

// SameStood is whether a and b name one record of one log, at the resolution both are kept in.
func SameStood(a, b coord.StoodIn) bool {
	return a.Generation == b.Generation && a.Seq == b.Seq && SameRecord(a.StoredAt, b.StoredAt) &&
		SameRecord(a.StreamCreatedAt, b.StreamCreatedAt)
}

// LostRead is how far a node had read a log that neither its rows nor the log reach any more.
type LostRead struct {
	// Read is that record, zero where nobody can say ([LostRead.Unread]).
	Read HeldRecord  `json:"read"`
	By   ReadWitness `json:"by"`

	// LogEnds is the log's last sequence as this was judged.
	LogEnds uint64 `json:"log_ends"`

	// Unread is why the witness couldn't be read, over rows that hold nothing: it may name more than the log holds.
	Unread string `json:"unread,omitempty"`
}

// said is what is known, without a way on.
func (l LostRead) said(stream string) string {
	if l.Unread != "" {
		return fmt.Sprintf("this node came up with no rows of %s, and %s, which may say how far it had read, can't be "+
			"read (%s)", stream, l.By.said(), l.Unread)
	}
	return fmt.Sprintf("by %s this node had read %s up to %s, and neither its rows nor the log, which ends at %d, hold "+
		"that", l.By.said(), stream, l.Read, l.LogEnds)
}

// waysOn is what keeps more than a reanchor that gives the record up, for an operator who reads no further. THE BACKUP IS
// NAMED because a node on its own takes no snapshot, and THE COPY because a start by hand, which nothing refuses, can cut
// down the last whole copy of a stream that the node's broker writes no more.
const waysOn = "If you still have the replaced database, stop this node, put that one back and start it again, which loses " +
	"nothing; where this node raises stream_writes_stopped as well, copy its stream.store_dir before that start. If not, " +
	"this node's own snapshot, its newest backup or another data node may hold more: look there before you give " +
	"anything up (docs/guides/retention.md, \"A log that ends before what this node had read\")"

// err is the refusal of every read and write while the question is open.
func (l LostRead) err(stream string) error {
	way := "re-anchor the stream (`crewlet retention reanchor -stream " + stream + "`), which says what goes for good"
	if l.Unread != "" {
		return fmt.Errorf("%w: %s. If you can repair that file, this node reads it by itself. If not, its newest backup or "+
			"another data node may hold more. Otherwise %s", ErrReadBefore, l.said(stream), way)
	}
	return fmt.Errorf("%w: %s. Its database was replaced, and the log came back from an older copy or was built anew. %s. "+
		"Otherwise, or if you emptied the broker on purpose, %s", ErrReadBefore, l.said(stream), waysOn, way)
}

// JudgeRead is what this node had read by known that db's rows and the log lack, nil for nothing. db's rows hold stream
// as far as they read it, and log is that stream, created at created and beginning at first and ending at last.
//
// WHAT THE LOG HOLDS IS READ AGAIN, and what a trim took from it is a snapshot's to bring back: neither is lost here.
// NOT ONCE IT ASKED: a trim that passes the record later brings nothing back, and nobody would have decided.
func JudgeRead(ctx context.Context, db ReadEstate, log LogReader, stream string, created time.Time, first, last uint64,
	known ...KnownRead) (*LostRead, error) {

	cp, held, err := CheckpointOf(ctx, db, stream)
	if err != nil {
		return nil, err
	}
	empty := !held || cp.At.Seq == 0
	at, found := Furthest(created, known...)
	open := slices.ContainsFunc(known, func(k KnownRead) bool { return k.Asked })
	if found {
		reads, err := rowsRead(ctx, db, log, cp, held, at.Stood, created, first, open)
		if err != nil {
			return nil, err
		}
		if s := at.Stood; !reads && SameRecord(s.StreamCreatedAt, created) {
			if reads = !open && s.Seq < first; !reads {
				if reads, err = HoldsRecord(ctx, log, s.Seq, s.StoredAt); err != nil {
					return nil, err
				}
			}
		}
		if !reads {
			return &LostRead{Read: heldRecord(at.Stood), By: at.By, LogEnds: last}, nil
		}
	}
	// A WITNESS THAT CAN'T BE READ opens the question over empty rows alone, and not where the node's own database has a
	// word, which is as far as any other of this node goes. OPENED, IT STAYS ([WriteReadTo]), though the rows fill up by
	// the log meanwhile, until the witness is read or somebody decides.
	var asked, unread error
	read := false
	by := WitnessSnapshot
	for _, k := range known {
		switch {
		case k.By == WitnessNode && k.Unread == nil && k.Stood.Seq > 0:
			return nil, nil
		case k.By == WitnessNode:
			asked = k.Unread
		case k.Unread != nil:
			by, unread = k.By, k.Unread
		case k.By == WitnessSnapshot && k.Stood.Seq > 0:
			read = true
		}
	}
	if unread == nil && !read {
		unread = asked // its file went away, which says nothing of what it held
	}
	if unread == nil || asked == nil && (!empty || last == 0) {
		return nil, nil // or of a log that nobody has written to
	}
	return &LostRead{By: by, LogEnds: last, Unread: unread.Error()}, nil
}

// heldRecord is s as a sentence names it.
func heldRecord(s coord.StoodIn) HeldRecord {
	return HeldRecord{StreamCreatedAt: s.StreamCreatedAt, Generation: s.Generation, Seq: s.Seq, StoredAt: s.StoredAt}
}

// rowsRead is [readAlready] of db's own rows, whose checkpoint is cp. WHERE THIS NODE ASKS ALREADY (open), what they
// went on past in the meantime says nothing, so they have to name that very record.
func rowsRead(ctx context.Context, db ReadEstate, log LogReader, cp Checkpoint, held bool, stood coord.StoodIn, live time.Time,
	first uint64, open bool) (bool, error) {

	reads, err := readAlready(ctx, log, cp, held, stood, live, first, open)
	if err != nil || reads || !open || !held {
		return reads, err
	}
	err = db.Read(ctx, func(tx *sql.Tx) error {
		stored, readErr := tables{stream: cp.At.Stream}.consumedAt(ctx, tx, Position{Stream: cp.At.Stream,
			Generation: stood.Generation, Seq: stood.Seq})
		reads = SameRecord(cp.KeyedTo, stood.StreamCreatedAt) && SameRecord(stored, stood.StoredAt)
		return readErr
	})
	return reads, err
}

// readAlready is whether rows at checkpoint cp hold what stood names, or went on without it by a reanchor, which asked.
// BY THE CHECKPOINT, whether or not it is past the record that opened its generation. log was created at live and
// begins at first.
//
// ROWS STORED LATER DON'T HOLD IT WHERE THE LOG THEY ARE ON DOESN'T: started over on a log from an older copy, they
// read on past that place by what others wrote there since. Where that can't be compared any more they do, unless the
// question is open.
func readAlready(ctx context.Context, log LogReader, cp Checkpoint, held bool, stood coord.StoodIn, live time.Time,
	first uint64, open bool) (bool, error) {

	at := cp.At
	switch {
	case !held || at.Seq == 0 && at.Generation == 0:
		return false, nil
	case !SameRecord(cp.KeyedTo, stood.StreamCreatedAt):
		return at.Generation > 0 && (SameRecord(cp.KeyedTo, live) || cp.KeyedTo.After(stood.StreamCreatedAt)), nil
	case at.Generation != stood.Generation:
		return at.Generation > stood.Generation, nil
	case SameRecord(cp.StoredAt, stood.StoredAt):
		return true, nil
	case !cp.StoredAt.After(stood.StoredAt):
		return false, nil
	case !SameRecord(stood.StreamCreatedAt, live) || stood.Seq < first:
		return !open, nil // nothing left to compare with
	}
	onLog, err := HoldsRecord(ctx, log, at.Seq, cp.StoredAt)
	if err != nil || !onLog {
		return !open, err // the rows are of another history than the log, which is its own finding
	}
	return HoldsRecord(ctx, log, stood.Seq, stood.StoredAt)
}

// WriteReadTo records in this node's own database how far it read each stream of known, over what it recorded before: the
// caller moves that forward ([StoodSince]). A word with an Unread says that how far isn't known, and why, so that the
// question outlives the rows being empty ([JudgeRead]).
func WriteReadTo(ctx context.Context, db NodeEstate, known map[string]KnownRead) error {
	streams := slices.Sorted(maps.Keys(known))
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		for _, stream := range streams {
			at, asked, unread := known[stream].Stood, 0, ""
			if why := known[stream].Unread; why != nil {
				at, unread = coord.StoodIn{}, why.Error()
			}
			if known[stream].Asked {
				asked = 1
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO statelog_read_to (stream, stream_created_at, generation, seq, stored_at, unread, asked)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (stream) DO UPDATE SET
					stream_created_at = excluded.stream_created_at,
					generation        = excluded.generation,
					seq               = excluded.seq,
					stored_at         = excluded.stored_at,
					unread            = excluded.unread,
					asked             = excluded.asked`,
				stream, encodeInstant(at.StreamCreatedAt), int64(at.Generation), int64(at.Seq), encodeInstant(at.StoredAt),
				unread, asked); err != nil {
				return fmt.Errorf("%s: %w", stream, err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("statelog: record how far this node read %s: %w", words.And(streams), err)
	}
	return nil
}

// ForgetUnread takes back that how far wasn't known, once somebody decided. A word that names a record stays.
func ForgetUnread(ctx context.Context, db NodeEstate, stream string) error {
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM statelog_read_to WHERE stream = ? AND seq = 0`, stream)
		return err
	})
	if err != nil {
		return fmt.Errorf("statelog: forget that how far this node read %s wasn't known: %w", stream, err)
	}
	return nil
}

// ReadTo is what this node's own database says of how far it read each log, by stream.
func ReadTo(ctx context.Context, db NodeEstate) (map[string]KnownRead, error) {
	out := map[string]KnownRead{}
	err := db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			`SELECT stream, stream_created_at, generation, seq, stored_at, unread, asked FROM statelog_read_to`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var stream, unread string
			var created, generation, seq, stored, asked int64
			if err := rows.Scan(&stream, &created, &generation, &seq, &stored, &unread, &asked); err != nil {
				return err
			}
			known := KnownRead{By: WitnessNode, Asked: asked != 0}
			if seq == 0 {
				known.Unread = errors.New(unread)
			} else {
				known.Stood = coord.StoodIn{StreamCreatedAt: decodeInstant(created), Generation: uint32(generation),
					Seq: uint64(seq), StoredAt: decodeInstant(stored)}
			}
			out[stream] = known
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("statelog: read how far this node had read its logs: %w", err)
	}
	return out, nil
}

// ObserveRead takes one judgement of what this node had read ([JudgeRead]), nil for nothing lost, and reports the
// transition. s is where the runner stood as it was judged: one about rows it no longer holds changes nothing.
func (r *Runner) ObserveRead(s Stance, lost *LostRead) (established, cleared bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.rows != r.rows {
		return false, false
	}
	had := r.lostRead != nil
	r.lostRead = lost
	return !had && lost != nil, had && lost == nil
}

// LostRead is what this runner holds that the node had read and lost, nil for nothing. READ ONLY.
func (r *Runner) LostRead() *LostRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lostRead
}
