package statelog

import (
	"cmp"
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

	// UnreadOf is the witness that Unread is about, where the node asks since an earlier start ([WitnessNode] alone says it).
	UnreadOf ReadWitness

	// UnreadOn is when the log was created that a leader held that question against, zero where the start that asked it
	// heard none ([WitnessNode] alone says it). ONLY THE LATTER is judged as if nobody had asked yet, by the first leader.
	UnreadOn time.Time

	// Asked is that this node asks about Stood already, and nobody has decided ([WitnessNode] alone says it).
	Asked bool

	// GivenUp is the furthest record that somebody gave up on this node while others served the log without it
	// ([ReanchorServed]), zero for none ([WitnessNode] alone says it). NO GENERATION SAYS SO, so this is all that keeps
	// a witness that still names it, as an older snapshot does, from asking again ([ReadGivenUp]).
	GivenUp coord.StoodIn
}

// ReadGivenUp is whether what a witness says, word, went with gone: it names a record of that log up to there, or one of
// an earlier log. NOT WHAT THE NODE'S OWN DATABASE SAYS IT READ SINCE, which a second restore can take too.
func ReadGivenUp(gone, word coord.StoodIn) bool {
	switch {
	case gone.StoredAt.IsZero() || word.Seq == 0:
		return false
	case !SameRecord(gone.StreamCreatedAt, word.StreamCreatedAt):
		return word.StreamCreatedAt.Before(gone.StreamCreatedAt)
	case gone.Generation != word.Generation:
		return word.Generation < gone.Generation
	}
	return SameRecord(gone.StoredAt, word.StoredAt) || word.StoredAt.Before(gone.StoredAt)
}

// Furthest is the word that reaches furthest on the log created at live ([StoodSince]), and false where none names a
// record. The first of two that say the same speaks, and none says what somebody gave up ([KnownRead.GivenUp]).
func Furthest(live time.Time, known ...KnownRead) (KnownRead, bool) {
	var out KnownRead
	var gone coord.StoodIn
	for _, k := range known {
		if k.By == WitnessNode {
			gone = k.GivenUp
		}
	}
	for _, k := range known {
		if k.Unread != nil || k.Stood.Seq == 0 || k.Stood.StoredAt.IsZero() ||
			k.By != WitnessNode && ReadGivenUp(gone, k.Stood) {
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

	// ServedBy is the other nodes that serve the log as it is ([ServedBy]), so that nobody needs a new generation of it.
	ServedBy []string `json:"served_by,omitempty"`

	// Evicted is this node's id where it stands evicted from the log and that doesn't answer ([LostRead.GivenUpBy]). It opens
	// no generation then, so its reanchor answers only while others serve the log.
	Evicted string `json:"evicted,omitempty"`
}

// EvictionRoom is how much later than a record an eviction is, by the broker's instants, to have been written after the
// log lost that record. TEN SECONDS: a clock that NTP keeps steps back by far less, and nobody restores a broker and then
// evicts a node in that time. Not twice the hour that two machines' clocks may stand apart: many a restore is done within
// that, and the node would ask what its eviction has answered. WHAT STAYS SILENT is a clock that goes back further between
// an eviction and what the node read once it was taken back, where the log then loses that too.
const EvictionRoom = 10 * time.Second

// GivenUpBy is whether an eviction of this node, written at evicted, gave up what it had read: one that is on the log or
// in the rows while the record isn't, and later than it by more than [EvictionRoom]. FALSE ASKS: for one that is closer,
// since the broker's clock may have gone back in between, and for a record nobody can name.
func (l LostRead) GivenUpBy(evicted time.Time) bool {
	return l.Unread == "" && !l.Read.StoredAt.IsZero() && evicted.After(l.Read.StoredAt.Add(EvictionRoom))
}

// unread is that the witness couldn't be read, for why, over rows of stream that held nothing.
func (w ReadWitness) unread(stream, why string) string {
	cant := "can't"
	if w == WitnessRegister {
		cant = "couldn't"
	}
	return fmt.Sprintf("this node came up with no rows of %s, and %s, which may say how far it had read, %s be read (%s)",
		stream, w.said(), cant, why)
}

// waysToRead is what may still say how far the node had read, where the witness couldn't be read. NOBODY READS ITS ROW
// AGAIN: the node has written over it, as it does with every heartbeat.
func (w ReadWitness) waysToRead() string {
	const elsewhere = "its newest backup or another data node may hold more"
	if w == WitnessRegister {
		return "The node has written that row anew since, so nothing reads the old one again, but " + elsewhere
	}
	return "If you can repair that file, this node reads it by itself. If not, " + elsewhere
}

// eachLog says that the answer over an unread witness is one for each log, "" where why is: it is unread for all at once.
func eachLog(why string) string {
	if why == "" {
		return ""
	}
	return ". Each log that this node asks about takes an answer of its own: `crewlet retention status` names them"
}

// said is what is known, without a way on.
func (l LostRead) said(stream string) string {
	if l.Unread != "" {
		return l.By.unread(stream, l.Unread)
	}
	return fmt.Sprintf("by %s this node had read %s up to %s, and neither its rows nor the log, which ends at %d, hold "+
		"that", l.By.said(), stream, l.Read, l.LogEnds)
}

// waysOn is what keeps more than a reanchor that gives the record up, for an operator who reads no further. THE BACKUP IS
// NAMED because a node on its own takes no snapshot, and THE COPY because a start by hand, which nothing refuses, can cut
// down the last whole copy of a stream that the node's broker writes no more. Nothing here says what the present rows hold.
var waysOn = "If you still have the replaced database, " + keptAside("that one", onlyMoved) + ". " +
	"Where any node raises stream_copy_short or stream_writes_stopped, act on that alarm first, and copy this node's " +
	"stream.store_dir before that start. If you don't have it, " +
	"this node's own snapshot, its newest backup or another data node may hold more: look there before you give " +
	"anything up (docs/guides/retention.md, \"A log that ends before what this node had read\")"

// takenBack is what ends the question where peers serve the log as it is. THE WAY ON COMES FIRST: somebody may have
// moved the replaced database aside on this node's own word ([MoveAside]), and must not be told to put it back. AN EVICTED
// NODE is readmitted before that: a reanchor from an older database opens a generation, which no evicted node does.
func takenBack(stream string, servedBy []string, evicted bool) string {
	serves, them := "serves", "it"
	if len(servedBy) > 1 {
		serves, them = "serve", "them"
	}
	way := fmt.Sprintf("%s %s the log as it is, so the other nodes go on without that already. `crewlet retention "+
		"reanchor -stream %s` says whether a node may still hold it, and with `-discard` this node goes on beside %s: that "+
		"gives up for good what neither its rows nor the log hold, and opens no new generation. Only if you need it, look "+
		"in this node's newest backup or in the database it had before. To go on from one of those instead, ",
		words.And(servedBy), serves, stream, them)
	if evicted {
		return way + "readmit this node first"
	}
	return way + "put it back, keep the present one, and re-anchor there, which gives up what was written to the log since"
}

// evictedAgain is what ends the question on a node that is evicted while nobody serves the log. NO EVICTION GIVES UP what can't be named, so that takes
// a readmission.
func (l LostRead) evictedAgain(stream string) string {
	back := fmt.Sprintf("readmit it there (%s) and re-anchor the stream "+
		"here (`crewlet retention reanchor -stream %s`), which asks about it again", ReanchorInputs{}.readmits(l.Evicted).verb, stream)
	if l.Unread != "" {
		return "This node is evicted, which doesn't answer that. " + l.By.waysToRead() + ". Otherwise go to another node: " + back
	}
	return fmt.Sprintf("This node is evicted, but it read that after its eviction or less than ten seconds before it, so the "+
		"eviction doesn't give it up. To go on without it, evict the node once more from another node: `crewlet retention "+
		"evict %s -confirm %s -force`. Or %s", l.Evicted, l.Evicted, back)
}

// way is what ends the question where that is another thing than on a node of its own, "" where it isn't.
func (l LostRead) way(stream string) string {
	switch {
	case len(l.ServedBy) > 0:
		return takenBack(stream, l.ServedBy, l.Evicted != "")
	case l.Evicted != "":
		return l.evictedAgain(stream)
	}
	return ""
}

// err is the refusal of every read and write while the question is open.
func (l LostRead) err(stream string) error {
	if way := l.way(stream); way != "" {
		return fmt.Errorf("%w: %s. %s%s", ErrReadBefore, l.said(stream), way, eachLog(l.Unread))
	}
	way := "re-anchor the stream (`crewlet retention reanchor -stream " + stream + "`), which says what goes for good"
	if l.Unread != "" {
		return fmt.Errorf("%w: %s. %s. Otherwise %s%s", ErrReadBefore, l.said(stream), l.By.waysToRead(), way, eachLog(l.Unread))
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
	by, unread, _ := UnreadWitness(known...)
	confirmed := slices.ContainsFunc(known, func(k KnownRead) bool { return !k.UnreadOn.IsZero() })
	if unread == nil || !confirmed && (!empty || last == 0) {
		return nil, nil // Over rows, or of a log that nobody has written to, only one that a leader held against a log stands.
	}
	return &LostRead{By: by, LogEnds: last, Unread: unread.Error()}, nil
}

// UnreadWitness is which witness of known can't be read, and why, and whether this node asks about that already.
//
// IT OPENS THE QUESTION over empty rows alone, and not where the node's own database has a word, which is as far as any
// other of this node goes. HELD AGAINST A LOG BY ITS LEADER, IT STAYS ([KnownRead.UnreadOn]), though the rows fill up
// meanwhile, until the witness is read or somebody decides. ITS ROW IN THE REGISTER IS NEVER READ AGAIN, since the node
// writes over it, so that one waits for somebody, whatever a snapshot says.
func UnreadWitness(known ...KnownRead) (by ReadWitness, unread error, asks bool) {
	var asked error
	read := false
	by, askedOf := WitnessSnapshot, WitnessSnapshot
	for _, k := range known {
		switch {
		case k.By == WitnessNode && k.Unread == nil && k.Stood.Seq > 0:
			return "", nil, false
		case k.By == WitnessNode:
			asked, askedOf = k.Unread, cmp.Or(k.UnreadOf, WitnessSnapshot)
		case k.Unread != nil:
			if by != WitnessRegister {
				by, unread = k.By, k.Unread
			}
		case k.By == WitnessSnapshot && k.Stood.Seq > 0:
			read = true
		}
	}
	if asked != nil && (askedOf == WitnessRegister || unread == nil && !read) {
		by, unread = askedOf, asked // or its file went away, which says nothing of what it held
	}
	return by, unread, asked != nil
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
// question is open. ROWS THAT END BELOW IT NEVER DO, whenever they were stored.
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
	case at.Seq < stood.Seq:
		return false, nil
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
// question outlives the rows being empty ([JudgeRead]), and of which log ([KnownRead.UnreadOn]).
func WriteReadTo(ctx context.Context, db NodeEstate, known map[string]KnownRead) error {
	streams := slices.Sorted(maps.Keys(known))
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		for _, stream := range streams {
			at, gone, asked, unread, of := known[stream].Stood, known[stream].GivenUp, 0, "", ""
			if why := known[stream].Unread; why != nil {
				at, unread, of = coord.StoodIn{StreamCreatedAt: known[stream].UnreadOn}, why.Error(), string(known[stream].UnreadOf)
			}
			if known[stream].Asked {
				asked = 1
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO statelog_read_to (stream, stream_created_at, generation, seq, stored_at, unread, unread_of, asked,
					gone_stream_created_at, gone_generation, gone_seq, gone_stored_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (stream) DO UPDATE SET
					stream_created_at = excluded.stream_created_at,
					generation        = excluded.generation,
					seq               = excluded.seq,
					stored_at         = excluded.stored_at,
					unread            = excluded.unread,
					unread_of         = excluded.unread_of,
					asked             = excluded.asked,
					gone_stream_created_at = excluded.gone_stream_created_at,
					gone_generation   = excluded.gone_generation,
					gone_seq          = excluded.gone_seq,
					gone_stored_at    = excluded.gone_stored_at`,
				stream, encodeInstant(at.StreamCreatedAt), int64(at.Generation), int64(at.Seq), encodeInstant(at.StoredAt),
				unread, of, asked, encodeInstant(gone.StreamCreatedAt), int64(gone.Generation), int64(gone.Seq),
				encodeInstant(gone.StoredAt)); err != nil {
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
		_, err := tx.ExecContext(ctx, `DELETE FROM statelog_read_to WHERE stream = ? AND unread <> ''`, stream)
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
			`SELECT stream, stream_created_at, generation, seq, stored_at, unread, unread_of, asked,
				gone_stream_created_at, gone_generation, gone_seq, gone_stored_at FROM statelog_read_to`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var stream, unread, of string
			var created, generation, seq, stored, asked, goneCreated, goneGeneration, goneSeq, goneStored int64
			if err := rows.Scan(&stream, &created, &generation, &seq, &stored, &unread, &of, &asked,
				&goneCreated, &goneGeneration, &goneSeq, &goneStored); err != nil {
				return err
			}
			known := KnownRead{By: WitnessNode, Asked: asked != 0}
			if unread != "" {
				known.Unread, known.UnreadOf, known.UnreadOn = errors.New(unread), ReadWitness(of), decodeInstant(created)
			}
			if seq > 0 {
				known.Stood = coord.StoodIn{StreamCreatedAt: decodeInstant(created), Generation: uint32(generation),
					Seq: uint64(seq), StoredAt: decodeInstant(stored)}
			}
			if goneSeq > 0 {
				known.GivenUp = coord.StoodIn{StreamCreatedAt: decodeInstant(goneCreated), Generation: uint32(goneGeneration),
					Seq: uint64(goneSeq), StoredAt: decodeInstant(goneStored)}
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

// ErrRowsMoved is a judgement about rows that this runner no longer holds, or has read its checkpoint of again since, as
// each start of its loop does. It changed nothing, and whoever made it holds the rows to the log once more before it judges again.
var ErrRowsMoved = errors.New("statelog: the applier has read its checkpoint again since this was judged, so nothing was " +
	"taken from it")

// ObserveRead takes one judgement of what this node had read ([JudgeRead]), nil for nothing lost, and reports the
// transition. s is where the runner stood as it was judged, and [ErrRowsMoved] says that it stands there no longer.
func (r *Runner) ObserveRead(s Stance, lost *LostRead) (established, cleared bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.rows != r.rows {
		return false, false, ErrRowsMoved
	}
	had := r.lostRead != nil
	r.lostRead = lost
	return !had && lost != nil, had && lost == nil, nil
}

// GivesUpRead ends the question of what this node had read, once this node's own database says that it is given up:
// WHICHEVER ROWS IT HOLDS NOW, since that was decided about the record and not about them.
func (r *Runner) GivesUpRead() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lostRead = nil
}

// Evicted is whether node, another one, stands evicted as this runner's rows and the log tell it, false for a log with
// no evictions.
func (r *Runner) Evicted(ctx context.Context, node string) (bool, error) {
	if r.evicted == nil {
		return false, nil
	}
	return r.evicted(ctx, node)
}

// LostRead is what this runner holds that the node had read and lost, nil for nothing. READ ONLY.
func (r *Runner) LostRead() *LostRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lostRead
}
