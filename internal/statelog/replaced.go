package statelog

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/words"
)

// HeldRecord is how far a node's rows had read a log as it re-anchored it: the checkpoint they
// stood at. The zero value is NOT KNOWN; rows that had read nothing name the log and no record.
type HeldRecord struct {
	StreamCreatedAt time.Time `json:"stream_created_at,omitzero"`
	Generation      uint32    `json:"generation"`
	Seq             uint64    `json:"seq"`
	StoredAt        time.Time `json:"stored_at,omitzero"`
}

// LostReading is how far the rows had read that generation Opened was opened over, where the log lost that and the rows that go on
// aren't shown to hold it.
type LostReading struct {
	HeldRecord
	Opened uint32 `json:"opened"`

	// Asked is whether the operator was asked about it, and so passed the flag, and Untold that nobody can tell any more whether the
	// rows that go on hold it.
	Asked  bool `json:"asked"`
	Untold bool `json:"untold"`
}

// LostReadings is that of more than one generation.
type LostReadings []LostReading

// String names the record of each, empty for none.
func (hs LostReadings) String() string {
	if len(hs) == 0 {
		return ""
	}
	names := make([]words.Said, len(hs))
	for i, h := range hs {
		names[i] = words.Said(h.String())
	}
	return words.And(names)
}

// heldBy is how far rows at cp have read the log created at live.
func heldBy(cp Checkpoint, live time.Time) HeldRecord {
	if cp.KeyedTo.IsZero() {
		return HeldRecord{StreamCreatedAt: AppliedInstant(live)}
	}
	return HeldRecord{StreamCreatedAt: AppliedInstant(cp.KeyedTo), Generation: cp.At.Generation, Seq: cp.At.Seq,
		StoredAt: cp.StoredAt}
}

// is whether two names are of one record of one history.
func (h HeldRecord) is(other HeldRecord) bool {
	return !h.StreamCreatedAt.IsZero() && SameRecord(h.StreamCreatedAt, other.StreamCreatedAt) &&
		h.Generation == other.Generation && h.Seq == other.Seq && SameRecord(h.StoredAt, other.StoredAt)
}

// nothing is whether rows that had read up to h hold nothing. AT THE START OF A LATER GENERATION
// they had read nothing of that log either, and hold what they were re-anchored with.
func (h HeldRecord) nothing() bool { return h.Seq == 0 && h.Generation == 0 }

// String names it for a refusal.
func (h HeldRecord) String() string {
	switch {
	case h.StreamCreatedAt.IsZero():
		return "a record nobody kept the name of"
	case h.StoredAt.IsZero():
		return fmt.Sprintf("record %d of generation %d", h.Seq, h.Generation)
	}
	return fmt.Sprintf("record %d of generation %d, stored at %s", h.Seq, h.Generation,
		h.StoredAt.UTC().Format(time.RFC3339Nano))
}

// ReanchoredRows is one reanchor a node's rows stand after, as a generation record says it. THE
// NEWEST RECORD SAYS ALL OF THEM, since a restore can take an older one off the log: with it, a
// node whose rows don't know them reads the log as every node that does ([Followed]).
type ReanchoredRows struct {
	// Opened is the generation it opened and From the one its rows stood at, so that every one
	// between is void. Restored is a restored log's: its record overtook every older one.
	Opened   uint32 `json:"opened"`
	From     uint32 `json:"from,omitempty"`
	Restored bool   `json:"restored,omitempty"`

	// Held is how far those rows had read.
	Held HeldRecord `json:"held,omitzero"`

	// Lacked is, for a restored log's, the first record they went on without: that one and each
	// up to its generation record is void for everybody, a node gate excepted.
	Lacked uint64 `json:"lacked,omitempty"`

	// Missed is the records they went on without because a trim had taken them, those of every reanchor
	// before included, so the newest record alone says it. Void for everybody too, should a restore bring
	// them back.
	Missed []MissedRecords `json:"missed,omitempty"`

	// Seq and StoredAt name its generation record, zero in that record itself. StoredAt alone is zero for one
	// that a trim took, which then lay at Seq or below ([ReanchoredRows.trimmed]).
	Seq      uint64    `json:"seq,omitempty"`
	StoredAt time.Time `json:"stored_at,omitzero"`

	// Ended is where it stopped judging by sequence, once a longer copy had brought the log from before it back, and
	// what each later one says of that ([rowEnds]). While it is over, Missed is what this one said and the newest
	// doesn't: the numbers it can't name on a shorter log.
	Ended []RowEnd `json:"ended,omitempty"`
}

// trimmed is whether s is one whose record a trim took before anybody could name it ([trimmedOpener]), and
// that a record at seq can be: Seq is then where the log began, less one.
func (s ReanchoredRows) trimmed(seq uint64) bool {
	return s.StoredAt.IsZero() && s.Seq > 0 && seq <= s.Seq
}

// rowsField is the name of each domain's row for them.
const rowsField = "Generation.Rows"

// RowsField is the row of a domain's field table for the reanchors its generation record, of op,
// says under "mutation". A GATE, as [GatesField] is: a build that skips it reads the log another
// way than the rest.
func RowsField(op string) VersionedField {
	return VersionedField{Name: rowsField, Op: op, Path: []string{"mutation", "rows"}, Gate: true}
}

// said is r as a generation record says it.
func (r reanchorRow) said() ReanchoredRows {
	return ReanchoredRows{Opened: r.opened, From: r.from, Restored: r.staleAfter > 0, Held: r.held, Lacked: r.lacked,
		Missed: r.missed, Seq: r.openerSeq, StoredAt: r.openerAt, Ended: r.ended}
}

// row is s as the rows that stand after it keep it.
func (s ReanchoredRows) row() reanchorRow {
	row := reanchorRow{opened: s.Opened, from: s.From, held: s.Held, lacked: s.Lacked, missed: s.Missed, openerSeq: s.Seq,
		openerAt: s.StoredAt, ended: s.Ended, end: rowEnds(s.Ended).as(math.MaxUint32)}
	if s.Restored {
		row.staleAfter = s.Seq
	}
	return row
}

// saysRows is what the generation record of plan says of the rows it re-anchors: this reanchor
// first, then each they stand after that it leaves in force ([ReanchorPlan.keeps]).
func saysRows(cp Checkpoint, before reanchorRows, in ReanchorInputs, plan ReanchorPlan, lacked uint64,
	missed missedRecords) []ReanchoredRows {
	says := []ReanchoredRows{{Opened: plan.Generation, From: plan.From, Restored: plan.Case == ReanchorRestored,
		Held: heldBy(cp, in.StreamCreatedAt), Lacked: lacked, Missed: missed}}
	for _, r := range before {
		if r.opened <= plan.keeps() {
			if r.end == 0 {
				r.missed = nil // the first says it, but for what a better copy than theirs holds
			} else if r.missed = r.missed.less(missed); plan.Opens {
				r.missed = r.missed.past(plan.Cursor)
			}
			says = append(says, r.said())
		}
	}
	return says
}

// lackedFrom is the first record of a restored log, up to last, that rows at generation gen go on
// without, and the one after last where they lack none: what lands there meanwhile they lack.
//
// BACK FROM THE END TO THE FIRST RECORD THEY HOLD, since a copy is a prefix of their history. One
// whose name both the ledger and the rows may have lost counts as held: applying what a node was
// told is taken is the smaller mistake.
func lackedFrom(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader, gen uint32,
	first, last uint64) (uint64, error) {

	lacked, _, err := lackedTo(ctx, d, spec, db, log, gen, first, last)
	return lacked, err
}

// LackedBelow is the first record below the log's first that the rows of in may lack, 0 for none: where they hold no
// record that writes rows, up to last, of what a trim left. Then they went another way somewhere below, and nothing
// says where BUT THE OLDEST GENERATION RECORD THAT IS LEFT, for rows of the generation it was opened over: nodes in one
// generation hold the same, so these hold what the rows it re-anchored kept of the log.
func LackedBelow(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, db ReadEstate, log StandingLog,
	in ReanchorInputs, last uint64) (uint64, error) {

	if in.FirstSeq <= 1 {
		return 0, nil
	}
	lacked, held, err := lackedTo(ctx, d, spec, db, log, in.Generation, in.FirstSeq, last)
	if err != nil || held || lacked > last {
		return 0, err
	}
	records, err := openersOn(ctx, d, spec, enc, log, 0)
	if err != nil || len(records) == 0 {
		return 1, err
	}
	says, err := enc.GenerationDecided(records[0].payload)
	if err != nil {
		return 0, fmt.Errorf("statelog: decode over which rows %s's generation %d was opened: %w", spec.Name, records[0].gen, err)
	}
	if len(says.Rows) == 0 || says.Rows[0].Held.Generation != in.Generation ||
		!SameRecord(says.Rows[0].Held.StreamCreatedAt, in.StreamCreatedAt) {
		return 1, nil
	}
	kept := min(in.Position, says.Rows[0].Held.Seq, records[0].seq-1)
	if says.Rows[0].Lacked > 0 {
		kept = min(kept, says.Rows[0].Lacked-1)
	}
	if kept+1 >= in.FirstSeq {
		return 0, nil
	}
	return kept + 1, nil
}

// lackedTo is [lackedFrom], and whether a record they hold ended the walk.
func lackedTo(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader, gen uint32,
	first, last uint64) (lacked uint64, holds bool, err error) {

	t, err := newTables(d, spec)
	if err != nil {
		return 0, false, err
	}
	lacked = last + 1
	walked := walkBack(ctx, log, last, max(first, 1)-1, func(seq uint64, read loggedRecord) (bool, error) {
		env, err := read.envelope(d, spec, seq, "whether it writes rows")
		if err != nil || frameworkRecord(env.Subject.Kind) || d.NodeGate(env) {
			return false, err
		}
		held, lostBefore, err := t.holdsLogged(ctx, db, env, logRecord{opID: env.OpID, seq: seq, storedAt: read.storedAt}, gen)
		if err == nil && !held {
			held, err = t.hasConsumed(ctx, db, gen, seq, read.storedAt)
		}
		if err != nil || held || !lostBefore.IsZero() {
			holds = true
			return true, err
		}
		lacked = seq
		return false, nil
	})
	return lacked, holds, walked
}

// hasConsumed is [tables.consumedRecord] in a transaction of its own.
func (t tables) hasConsumed(ctx context.Context, db ReadEstate, gen uint32, seq uint64, storedAt time.Time) (read bool,
	err error) {

	err = db.Read(ctx, func(tx *sql.Tx) (readErr error) {
		read, readErr = t.consumedRecord(ctx, tx, gen, seq, storedAt)
		return readErr
	})
	return read, err
}

// Followed is a generation that stands open on the log and that rows older than it go on into. This
// node opened it, wrote in it or was readmitted in it, and its database was replaced since; or an
// evicted node opened it, and nothing is lost by going on there (Another). NO RECORD AND NO NUMBER IS ADDED. The record says every reanchor its rows stood after, so these read the log
// again from where they and it agree, and drop exactly what every other node dropped.
type Followed struct {
	Opener

	// Writer is who opened it: this node, or an evicted one it had taken the rows of.
	Writer string

	// Rows is every reanchor its rows stood after, its own first.
	Rows []ReanchoredRows

	// Cursor is where these rows go on: at their own checkpoint, below the record that
	// re-anchored a restored log they stand off (Off), or below the log's first (Anew).
	// Parted is that these rows had read past the oldest reanchor of a restored log that they don't know, and a trim
	// took its record: what the log still holds comes after it, so they go on from the log's first record.
	Cursor            uint64
	Off, Anew, Parted bool

	// Lost is the reanchors these rows don't know whose own had read what the log doesn't hold,
	// the newest first, and Gone the records after these rows that a trim took off the log, nil
	// for none, and all it took where Trimmed: which of those they hold nothing says. Nothing brings either back, so it takes [ReanchorGuard.Force].
	Lost []ReanchoredRows
	Gone *GoneRecords

	// Held is who may still hold what each of Lost was opened over ([WhoHolds]).
	Held []LostRecord

	// without is, below the log's first record, what these rows went on without and the rows of a reanchor they don't
	// know had read. It takes that flag too.
	without missedRecords

	// More is that these rows hold, or may hold, records that the ones it was opened over never
	// had: of a log deleted, of a tail lost, or that a database replaced before them had given up.
	// Nothing is lost by that, so nothing is asked.
	More bool

	// Holders is every other node seen in it, whose rows may still hold what is lost here.
	Holders []string

	// Also is the other logs that ask the same: one database held them all.
	Also []string

	// Another is that another node opened it, by itself since evicted, and this one had no part in
	// it. What that one wrote there stands then, so Evicted is each node that an eviction of its keeps
	// out, and [SkippedBy] counts what landed since that no node there applies.
	Another bool
	Evicted []EvictedThere
	stood   standsThere

	// Unseen is that nobody was ever seen in it: as far as anybody can tell, the reanchor that opened it
	// stopped after its record, and NOBODY ACCEPTED WHAT THE RECORD DROPS. So [SkippedBy] counts that
	// too, and the peers it went past are asked about again.
	Unseen bool

	// Unread is that these rows differ and whether this node ever stood in it isn't known
	// ([FollowFacts.Unread]), so nothing says that its database was replaced.
	Unread bool

	// Readmitted is that this node had a part in it by its readmission alone: its rows are older since it stood evicted as that was
	// opened. NOTHING SHOWS WHETHER ITS DATABASE WAS REPLACED SINCE, where its row in the register says of no more than these hold.
	Readmitted bool

	// Lacks is, where Off, the first record below Cursor that writes rows and these don't hold. THE
	// LOG'S COPY NEED NOT BE A PREFIX OF THEIR HISTORY: that generation's rows may have read it from the
	// start, after these had gone another way. [SkippedBy] counts what lies from there on.
	Lacks uint64

	// Regained is what the log holds again of the records these rows went on without and that generation's
	// didn't ([regained]).
	Regained RegainedRecords

	// Trimmed is that a trim took its record ([trimmedOpener]), and Unsure what isn't known of it for that,
	// empty where nothing is in doubt: going on over it then takes [ReanchorGuard.Discard] too.
	Trimmed bool
	Unsure  string
}

// EvictedThere is one node an eviction keeps out of the generation this one goes on in, which its
// own rows didn't know of.
type EvictedThere struct {
	Node string `json:"node"`
	By   string `json:"by"`
	Seq  uint64 `json:"seq"`
}

// standsThere is who counts to the nodes of a generation another node opened, and left who does by
// the gates of this node's own.
type standsThere struct {
	gates foldedGates
	left  gateView
}

// Asks is whether something is lost for good, so that following it takes the operator's word.
func (f *Followed) Asks() bool { return f != nil && (len(f.Lost) > 0 || f.gone() != nil) }

// gone is every record that is gone from the log and that these rows lack, or may lack.
func (f *Followed) gone() *GoneRecords { return f.Gone.with(f.without.all()) }

// mayHold is whether these rows can hold some of what [Followed.gone] says: nothing names what a trim took them from.
func (f *Followed) mayHold(in ReanchorInputs) bool {
	return f != nil && f.Trimmed && !f.Anew && in.Position > 0
}

// Differs is whether these rows end up other than every node's in that generation. Two nodes never
// hold other rows under one number, so they go on in the next one, opened over it.
func (f *Followed) Differs() bool { return f.Asks() || f != nil && f.More }

// opensOver is whether a reanchor from in opens the next generation over the one its rows go on in: they end up other
// than the rows there ([Followed.Differs]), or short of what this node had read there or later, and whoever runs it
// accepts that. ITS NUMBERS PAST THEM WERE GIVEN OUT, so a copy put back later would stand at other records under them.
// And what this node had read gives way only to a newer generation ([StoodSince]), so it would ask again at once.
func (in ReanchorInputs) opensOver() bool {
	if in.Followed == nil {
		return false
	}
	read := in.ReadBefore
	return in.Followed.Differs() || in.ReadUnread != "" || // which may be any of its numbers
		read != nil && SameRecord(read.StreamCreatedAt, in.StreamCreatedAt) && read.Generation >= in.Followed.Generation
}

// Register is how who is gone is asked for the rows of in to go on over [ReanchorInputs.Followed]: past the generations
// after it only where they open another.
func (in ReanchorInputs) Register() Register {
	return Register{Passing: in.opensOver(), Over: in.over()}
}

// FollowFacts is what [FollowOf] weighs beside a reanchor's own inputs.
type FollowFacts struct {
	// OnLog is whether the log holds the very record these rows stand on, or can't say
	// because it begins after it.
	OnLog bool

	// Wrote is whether this node wrote in a generation of the log.
	Wrote func(gen uint32) bool

	// In is every node seen in it, by a record or by its row: none is before the reanchor that
	// opened it is done, and a record alone says that of none.
	In func(gen uint32) []string

	// Stood is the newest generation this node ever stood in by its row in the register, which outlives
	// its database, and Unread that the row couldn't be read: whether it stood in one isn't known then,
	// which is not that it never did.
	Stood  coord.StoodIn
	Unread bool

	// Evictions is who stands evicted by this node's rows.
	Evictions func(ctx context.Context) ([]EvictionRow, error)

	// Gone is whether this node's eviction of a writer lets it go past that one, BY THE LOG AS IT
	// STANDS ([Register.Passing] unset): going on in a generation makes nothing in it void.
	Gone func(ctx context.Context, node string) (bool, error)

	// Stamped is every generation past these rows that a record of the log was written in.
	Stamped []uint32
}

// TrimmedAt is the generation the trim's floor was published at, and whether by this node, which then
// stood in it. Known is false where the floor can't be read or says nothing of the log's first record.
type TrimmedAt struct {
	Known      bool
	Generation uint32
	Own        bool

	// Before is that a restore came after it: the floor lies past the log's end, so the log may never have
	// held the record of Generation.
	Before bool

	// Floor is the first record that a node which writes there has to have read up to: the trim may take what
	// is below it at any time.
	Floor uint64

	// Left is the first record it left and LeftAt that one's instant ([Removed.LeftAt]), zero where it doesn't say.
	Left   uint64
	LeftAt time.Time

	// Opened is the record that opened the trimming node's generation there ([OpenedOn]), zero for none it says.
	Opened Opener
}

// Evicts is whether rows of the log that begins at first, which read it up to seq in generation gen, can write an
// eviction there, AS THE WRITE'S OWN FENCE JUDGES IT ([ZeroFence.ClearForZero]): by the floor of their own
// generation too, which a restore from before that trim leaves past the log's end.
func (t TrimmedAt) Evicts(gen uint32, seq, first uint64) bool {
	if t.Known && t.Generation == gen {
		first = max(first, t.Floor)
	}
	return Replayable(seq, first)
}

// took is whether the trim can have taken the record that opened gen, which is on the log no more: whoever
// removes that stands in gen or past it. Otherwise a restore did.
func (t TrimmedAt) took(gen uint32) bool { return !t.Known || t.Generation >= gen }

// belongs is whether this node had a part in generation gen, of a log whose gates are given, so
// that its older rows are ones that were replaced. READMITTED THERE COUNTS as having written: it
// stood evicted until then, and stands so again wherever that generation is void.
func (f FollowFacts) belongs(gates foldedGates, subject string, gen uint32) bool {
	word, found := gates.standing[subject]
	return f.Wrote(gen) || found && !word.evicts && word.gen == gen
}

// readPast is whether a node that stood where its row says had read more than rows at cp did of the same log, so that they aren't the
// ones it had. ONE THAT SAYS NO MORE SHOWS NOTHING: a node that was only readmitted leaves the same row as one whose database was
// replaced and whose heartbeats stayed away since the copy, so neither may be said ([Followed.putsBack]).
func readPast(stood coord.StoodIn, cp Checkpoint) bool {
	return SameRecord(stood.StreamCreatedAt, cp.KeyedTo) && stood.Generation == cp.At.Generation && stood.Seq > cp.At.Seq
}

// FollowOf is the generation of the log these rows go on into, or open the next one over
// ([Followed.Differs]), nil where there is none: none is past them that this node had a part in,
// whoever opened it, or that an evicted node opened, its record says nothing of its rows, the reanchor that opened it
// stopped before it committed and is done again, or these rows went another way than the ones it was
// opened over.
func FollowOf(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log StandingLog, db ReadEstate,
	in ReanchorInputs, facts FollowFacts) (*Followed, error) {

	_, own, err := in.Reanchors.rows()
	if err != nil {
		return nil, err
	}
	cp, held, err := CheckpointOf(ctx, db, spec.Name)
	if err != nil {
		return nil, err
	}
	anew := !held || IdentityOf(cp.KeyedTo, in.StreamCreatedAt, !cp.KeyedTo.IsZero()) != StreamSame
	at, place := cp.At.Generation, cp.At.Seq
	if anew {
		at, place, own = 0, 0, nil // its number is of another log
	}
	records, err := openersOn(ctx, d, spec, enc, log, 0)
	if err != nil {
		return nil, err
	}
	var gates foldedGates
	subject := ""
	if g, gated := gateReaderOf(d, spec, log); gated {
		if gates, err = g.fold(ctx, nil); err != nil {
			return nil, err
		}
		subject = g.subject(in.Node)
	}
	mine := heldBy(cp, in.StreamCreatedAt)
	// The newest one this node had a part in, and the newest any evicted node opened past it.
	var part, newest followable
	unread := false // that part is one only because the register can't say otherwise
	readmitted := false
	for _, r := range records {
		// BY THE NUMBER THESE ROWS HAVE ON THIS LOG: one they carry from a deleted log is past nothing
		// here. Where that is no lower they hold more, so the next they open is past both.
		if _, out := gates.dropped[r.gen]; out || r.gen <= max(at, newest.rec.gen) {
			continue // a dropped one applies nowhere
		}
		stood, stoodErr := stoodAt(ctx, log, facts.Stood, r, in.StreamCreatedAt)
		if stoodErr != nil {
			return nil, stoodErr
		}
		unseen := len(facts.In(r.gen)) == 0 && !stood
		if r.writer != in.Node {
			gone, goneErr := facts.Gone(ctx, r.writer)
			if goneErr != nil {
				return nil, goneErr
			}
			if !gone && !facts.belongs(gates, subject, r.gen) {
				continue // WHERE THIS NODE STOOD, the peer is gone past as any other ([ReanchorInputs.Splitting])
			}
		}
		says, saysErr := enc.GenerationDecided(r.payload)
		if saysErr != nil {
			return nil, fmt.Errorf("statelog: decode over which rows %s's generation %d was opened: %w", spec.Name, r.gen, saysErr)
		}
		if r.writer == in.Node && len(says.Rows) > 0 && says.Rows[0].Held.is(mine) && unseen &&
			Replayable(place, in.FirstSeq) {
			// THAT REANCHOR DIED before it committed, and is done again. Not where a trim took what comes next:
			// had it committed, its rows read that, and these would stand under one number without it.
			continue
		}
		newest = followable{r, says}
		switch {
		case r.writer == in.Node || facts.belongs(gates, subject, r.gen) || stood:
			part, unread = newest, false
			readmitted = r.writer != in.Node && !facts.Wrote(r.gen) && !stood && !facts.Unread && !readPast(facts.Stood, cp)
		case facts.Unread:
			part, unread = newest, true
		}
	}
	if part.rec.gen == 0 {
		// NONE THAT THE LOG STILL HOLDS THE RECORD OF.
		if f := trimmedOpener(in, facts, records, at, anew, own); f != nil {
			f.weigh(gates, at)
			return f, nil // which always asks, by what the trim took
		}
	}
	if len(records) == 0 {
		return nil, nil
	}
	t, err := newTables(d, spec)
	if err != nil {
		return nil, err
	}
	follow := func(c followable) (*Followed, error) {
		if len(c.says.Rows) == 0 {
			return nil, nil
		}
		f, goErr := followInto(ctx, log, cp, own, in, facts, c, anew, at, mine, func(h HeldRecord) (bool, error) {
			if h.Seq == 0 || h.StoredAt.IsZero() {
				return false, nil
			}
			return t.hasConsumed(ctx, db, h.Generation, h.Seq, h.StoredAt)
		})
		if goErr == nil && f != nil && f.Off {
			f.Lacks, goErr = lackedFrom(ctx, d, spec, db, log, at, in.FirstSeq, f.Cursor)
		}
		if goErr == nil && f != nil {
			f.Regained, goErr = regained(ctx, d, spec, enc, log, in, own, f.Rows[0].Missed)
			f.More = f.More || f.heldMissed(own, mine, in)
		}
		return f, goErr
	}
	if newest.rec.gen > part.rec.gen || unread {
		// ONE THIS NODE HAD NO PART IN, by the records and by its row: gone on in only where its rows end up
		// as every node's there. Otherwise it is an evicted peer's. EVICTING A PEER IS THE CONSENT to lose what
		// only that peer had, never what this node had read there and the log still holds.
		if f, goErr := follow(newest); goErr != nil || f != nil && !f.Differs() {
			if f != nil && goErr == nil {
				f.weigh(gates, at)
				goErr = f.another(ctx, gates, facts)
			}
			return f, goErr
		}
	}
	f, err := follow(part)
	if f != nil {
		f.weigh(gates, at)
		f.Unread, f.Readmitted = unread && f.Differs(), readmitted
	}
	return f, err
}

// trimmedOpener is the generation past rows of generation at whose record a trim took and in which
// this node stood, by what it wrote there or by the floor it published there; nil where there is none, or
// the log holds no record of it, so that nothing of it is there to keep. A PEER THAT COUNTS and was seen in it
// is gone past with the force flag, as any other ([ReanchorInputs.Splitting]): the trim may have taken its
// eviction too, so that no log says it is gone. One that runs stops it ([ReanchorInputs.pastRunning]).
//
// THE NEXT IS OPENED OVER IT, never it gone on in: nothing says over which rows it was opened, nor who was
// evicted by what the trim took. What the log still holds of it is kept, and what is stamped with an older
// one is void after its record, as for every node that read that ([ReanchoredRows.Restored]). HOWEVER FAR THE
// NUMBER OF THESE ROWS GOES: rows of an older generation never read past a later one's record, so where theirs
// is as high they went on along the line that a restore cut below them, and hold what this log doesn't.
func trimmedOpener(in ReanchorInputs, facts FollowFacts, records []openedGeneration, at uint32, anew bool,
	own reanchorRows) *Followed {

	trim := in.Trim
	if in.FirstSeq <= 1 {
		return nil
	}
	gen := uint32(0)
	for _, g := range facts.Stamped {
		opened := slices.ContainsFunc(records, func(r openedGeneration) bool { return r.gen == g })
		if g > max(at, gen) && !opened && trim.took(g) && (facts.Wrote(g) || trim.Own && trim.Generation == g) {
			gen = g
		}
	}
	if gen == 0 {
		return nil
	}
	seen := slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(facts.In(gen)))), func(node string) bool {
		return node == in.Node || node == ""
	})
	last := in.FirstSeq - 1 // its record lies there or below
	f := &Followed{Opener: Opener{Generation: gen, Seq: last, From: gen - 1, Restored: true}, Writer: in.Node, Anew: anew,
		Cursor: last, Gone: in.beginning(), Holders: seen, Trimmed: true, // these rows' number says nothing of that line
		Rows: []ReanchoredRows{{Opened: gen, From: gen - 1, Restored: true, Seq: last}}}
	for _, r := range own {
		if r.opened < gen {
			f.Rows = append(f.Rows, r.said())
		}
	}
	switch {
	case !trim.Known || trim.Before && trim.Generation > gen:
		f.Unsure = "The floor that the trim published doesn't say which generation stood when it took that record, so a " +
			"later one may have been opened there too"
	case trim.Generation > gen && !slices.ContainsFunc(records, func(r openedGeneration) bool { return r.gen == trim.Generation }):
		f.Unsure = fmt.Sprintf("The trim's floor says that generation %d stood by then, and no record of this node stands in "+
			"it, so it may have been opened by a node that was evicted", trim.Generation)
	}
	return f
}

// followable is a generation record that rows may go on over, and what it says.
type followable struct {
	rec  openedGeneration
	says Decided
}

// followInto is [Followed] for rows at cp that go on over c's record, nil where they went another way.
func followInto(ctx context.Context, log StandingLog, cp Checkpoint, own reanchorRows, in ReanchorInputs, facts FollowFacts,
	c followable, anew bool, at uint32, mine HeldRecord, holds func(HeldRecord) (bool, error)) (*Followed, error) {

	rec := c.rec
	rows := slices.Clone(c.says.Rows)
	rows[0].Seq, rows[0].StoredAt = rec.seq, AppliedInstant(rec.stored)
	f := &Followed{Opener: rows[0].row().openerOf(), Writer: rec.writer, Rows: rows, Anew: anew}
	seen := facts.In(rec.gen)
	stood, err := stoodAt(ctx, log, facts.Stood, rec, in.StreamCreatedAt)
	if err != nil {
		return nil, err
	}
	f.Unseen = len(seen) == 0 && !stood
	if !f.knows(own, at) {
		return nil, nil
	}
	if ok, err := f.place(ctx, log, cp, in, at, facts.OnLog); err != nil || !ok {
		return nil, err
	}
	f.Holders = append(slices.Clone(seen), rec.writer)
	slices.Sort(f.Holders)
	f.Holders = slices.DeleteFunc(slices.Compact(f.Holders), func(node string) bool {
		return node == in.Node || node == "" // a record can name no writer
	})
	return f, f.loses(ctx, log, mine, own, in, at, holds)
}

// weigh is who counts in f, and by the gates of rows at generation at.
func (f *Followed) weigh(gates foldedGates, at uint32) {
	if gates.reader.probe != nil { // or a log that says of nobody whether they're evicted
		f.stood = standsThere{gates: gates, left: gates.left(at, math.MaxUint64)}
	}
}

// another fills in what a generation that another node opened says of who is evicted. A node evicted
// there itself goes nowhere ([ReanchorDeps.followedRows]).
func (f *Followed) another(ctx context.Context, gates foldedGates, facts FollowFacts) error {
	f.Another = true
	if gates.reader.probe == nil {
		return nil
	}
	held, err := facts.Evictions(ctx)
	if err != nil {
		return err
	}
	for subject, word := range gates.standing {
		known := slices.ContainsFunc(held, func(row EvictionRow) bool { return row.NodeID == word.node && !row.Back })
		if word.evicts && !known && !f.stood.left.standing[subject].evicts {
			f.Evicted = append(f.Evicted, EvictedThere{Node: word.node, By: word.writer, Seq: word.seq})
		}
	}
	slices.SortFunc(f.Evicted, func(a, b EvictedThere) int { return strings.Compare(a.Node, b.Node) })
	return nil
}

// Beside is whether a peer's rows at generation gen may be further along the history of these: at the
// same one, or, where these go on in an open generation, at one between, which holds more.
func (in ReanchorInputs) Beside(gen uint32) bool {
	return gen == in.Generation || in.Followed != nil && gen > in.Generation && gen < in.Followed.Generation
}

// Weighs is whether a peer's last record at generation gen is held against these rows: beside them, or in an earlier one, where
// a tail of its own was lost to all others. Not there on a log that each node re-anchors for itself.
func (in ReanchorInputs) Weighs(gen uint32) bool {
	return in.Beside(gen) || in.ClaimsIdentity && gen < in.Generation
}

// PassesFrom is the generation from which on others are past rows that go on in f. IT MAKES VOID what a
// node left below it holds, but only once somebody stood in it, so 0 for one nobody was seen in.
func (f *Followed) PassesFrom() uint32 {
	if f == nil || f.Unseen {
		return 0
	}
	return f.Generation
}

// undecided is whether something f drops was never decided about: what landed after the record of
// one that another node opened, all that one nobody was seen in drops, and what is stamped with an older
// generation after a record that a trim took, which alone said whether it counted.
func (f *Followed) undecided() bool { return f != nil && (f.Another || f.Unseen || f.Trimmed) }

// dropsFrom is the record after which [Followed.drops] counts: f's own, or for one nobody was seen in
// the one these rows go on at. In either what these lack below where they go on. WHAT THEY HOLD THERE and
// f lacks isn't lost: they open the next generation with it.
func (f *Followed) dropsFrom(in ReanchorInputs) uint64 {
	after := f.Seq
	if f.Unseen {
		after = f.Cursor
	}
	if f.Off {
		after = min(after, f.Lacks-1)
	}
	return max(after, max(in.FirstSeq, 1)-1)
}

// drops counts what landed past after, up to last, that no node in f applies and nobody decided about
// ([Followed.undecided]). JUDGED AS THE APPLIER DOES, by f's reanchors and by who stood evicted at
// each record. One of a node that this one's own generation evicted is given up. BELOW f's record only
// what that itself drops counts, if nobody was seen there, and from f.Lacks on what f's rows applied,
// whoever wrote it: the reanchors before it were done.
func (f *Followed) drops(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log VerifiedReader,
	last, after uint64) (SkippedRecords, error) {

	rows, gates := f.stands(), f.stood.gates
	stood := map[int]gateView{} // by how many gate records came before
	return countSkipped(ctx, log, last, after,
		func(_ context.Context, seq uint64, read loggedRecord) (*TailRecord, bool, error) {
			env, err := read.envelope(d, spec, seq, "whether a node of that generation applies it")
			if err != nil || frameworkRecord(env.Subject.Kind) {
				return nil, false, err
			}
			if opener, keeps := enc.GenerationSubject(env.Gen); keeps && read.subject == wireSubject(spec.SubjectPrefix, opener) {
				return nil, false, nil
			}
			if (f.Unseen || f.Trimmed) && !f.Another && env.Gen > f.Generation {
				return nil, false, nil // [ReanchorInputs.skips]
			}
			_, void := rows.voids(env.Gen, seq, d.NodeGate(env))
			applied := !void && f.Off && seq >= f.Lacks && seq <= f.Cursor && !d.NodeGate(env)
			if seq < f.Seq && !applied {
				if _, before := rows[1:].voids(env.Gen, seq, d.NodeGate(env)); before || !void || !f.Unseen {
					return nil, false, nil
				}
			}
			gaveUp := false
			if gates.reader.probe != nil {
				before, _ := slices.BinarySearchFunc(gates.events, seq, func(e gateEvent, seq uint64) int { return cmp.Compare(e.seq, seq) })
				view, known := stood[before]
				if !known {
					view = gates.replay(gates.events[:before], gates.seeded)
					stood[before] = view
				}
				subject := gates.reader.subject(env.Writer)
				_, unplaced := view.unplaced[env.Writer]
				// WHOEVER STOOD EVICTED WHERE THIS NODE STOOD was dropped by the rows it had then.
				void = void || !f.Trimmed && (view.standing[subject].evicts || unplaced)
				gaveUp = f.stood.left.standing[subject].evicts
			}
			switch {
			case applied && void:
				return nil, false, nil // its writer stood evicted, so f's rows don't hold it either
			case applied:
				return tailRecordOf(env, seq, read), false, nil
			case !void && env.Gen <= f.Generation:
				return nil, false, nil
			}
			return tailRecordOf(env, seq, read), gaveUp, nil
		})
}

// dropping refuses to go on in f over lost, which landed there and no node of it applies.
func (f *Followed) dropping(in ReanchorInputs, lost SkippedRecords) error {
	stream := in.Stream
	if f.Trimmed {
		unsure := ""
		if f.Unsure != "" {
			unsure = " " + f.Unsure + "."
		}
		return refuseReanchor("%s holds %s by %s in other generations than %d, the one this node goes on over. Whether "+
			"they count beside it was said by the records that opened those generations, and a trim removed one. A reanchor "+
			"here drops them.%s The newest is %s, stored at %s. %s. Otherwise re-run with the discard flag, which gives them "+
			"up for good", stream, lost.count(), words.And(lost.Writers), f.Generation, unsure, *lost.Newest,
			lost.Newest.StoredAt.UTC().Format(time.RFC3339Nano), in.putBack())
	}
	if f.Off && lost.Newest.Seq <= f.Cursor && lost.Newest.Seq >= f.Lacks && !f.Unseen {
		return refuseReanchor("%s holds %s by %s that the rows in generation %d had read and this node's don't. This "+
			"node's rows reach past what a restore left of the log, so they go on from record %d and never read those. "+
			"The newest is %s, stored at %s. To keep them, replace this node's rows with those of a node that read "+
			"them (stop it, "+MoveAside+" and start it again: %s), which gives "+
			"up what only this node's rows hold. "+AsksOnce+". Or re-run with the discard flag, which gives them up for good", stream,
			lost.count(), words.And(lost.Writers), f.Generation, f.Cursor, *lost.Newest,
			lost.Newest.StoredAt.UTC().Format(time.RFC3339Nano), in.startedEmpty())
	}
	if f.Unseen {
		opener := "This node"
		if f.Another {
			opener = words.And([]string{f.Writer})
		}
		return refuseReanchor("%s holds %s by %s that this node's rows don't and that a reanchor here drops. %s "+
			"opened generation %d, and no node was ever seen in it, so that reanchor may have stopped before it was "+
			"done, and nobody was asked about them. The newest is %s, stored at %s. To keep them, re-anchor the log on "+
			"a node whose rows hold them instead, which gives up what only this node's rows hold. Or re-run with the "+
			"discard flag, which gives them up for good, and have what they wrote done again afterwards", stream,
			lost.count(), words.And(lost.Writers), opener, f.Generation, *lost.Newest,
			lost.Newest.StoredAt.UTC().Format(time.RFC3339Nano))
	}
	return refuseReanchor("%s holds %s by %s that landed after %s opened generation %d, and no node applies them there: "+
		"their writers were evicted in it, or hadn't read of it yet. Going on in it loses what they wrote. The newest is "+
		"%s, stored at %s. Re-run with the discard flag, which gives them up for good, and have what they wrote done "+
		"again afterwards", stream, lost.count(), words.And(lost.Writers), f.Writer, f.Generation, *lost.Newest,
		lost.Newest.StoredAt.UTC().Format(time.RFC3339Nano))
}

// knows is whether rows at generation at, which stand after own, are an older part of the
// history f was opened over.
func (f *Followed) knows(own reanchorRows, at uint32) bool {
	if at > 0 && (len(own) == 0 || own[0].opened != at) {
		return false
	}
	for _, r := range own {
		if !slices.ContainsFunc(f.Rows, func(s ReanchoredRows) bool {
			return s.Opened == r.opened && (s.trimmed(r.openerSeq) || s.Seq == r.openerSeq && SameRecord(s.StoredAt, r.openerAt))
		}) {
			return false
		}
	}
	return true
}

// trimmedOff is whether s re-anchored the log of in as restored, and a trim took its record since. NO OTHER CASE: only a
// restored log holds nothing below that record but what the rows before it had read, so that what they lack begins there.
func (s ReanchoredRows) trimmedOff(in ReanchorInputs) bool {
	return s.Restored && s.Seq > 0 && s.Seq < in.FirstSeq && SameRecord(s.Held.StreamCreatedAt, in.StreamCreatedAt)
}

// trimmedOff is whether rows at seq of generation at stand off the log though it no longer holds their
// record to compare: they are at or past a record that reads on into a later generation, and rows of the
// log's own history stop at that one.
func (f *Followed) trimmedOff(seq uint64, at uint32, in ReanchorInputs) bool {
	return seq < in.FirstSeq && slices.ContainsFunc(f.unknown(at), func(r ReanchoredRows) bool { return seq >= r.Seq })
}

// place decides where these rows go on, false where that is nowhere on this log.
func (f *Followed) place(ctx context.Context, log StandingLog, cp Checkpoint, in ReanchorInputs, at uint32,
	onLog bool) (bool, error) {

	switch {
	case f.Anew:
		f.Cursor = 0
	case onLog && !pastEnd(cp.At.Seq, in.LastSeq) && !f.trimmedOff(cp.At.Seq, at, in):
		f.Cursor = cp.At.Seq
		for _, r := range f.stands() {
			if r.opened <= at || !r.lacks(cp.At.Seq) || r.ends(cp.At.Seq) || r.over(cp.At.Seq) {
				continue
			}
			if cp.At.Seq >= in.FirstSeq {
				return false, nil // they took what everybody else went on without
			}
			f.Parted = true // and a trim took that since, so the log says no more of it
		}
	default:
		// THE OLDEST THEY DON'T KNOW THAT THE LOG STILL HOLDS: a copy of the log is a prefix of
		// their history, and that reanchor went on from the copy's end.
		unknown := f.unknown(at)
		slices.Reverse(unknown)
		if len(unknown) > 0 && unknown[0].trimmedOff(in) {
			f.Parted, f.Cursor = true, in.FirstSeq-1
			f.Gone = &GoneRecords{From: min(cp.At.Seq+1, unknown[0].Seq), To: f.Cursor}
			return f.Cursor < f.Seq, nil
		}
		f.Off = true
		for _, r := range unknown {
			onIt, err := HoldsRecord(ctx, log, r.Seq, r.StoredAt)
			if err != nil {
				return false, err
			}
			if onIt {
				f.Cursor = r.Seq - 1
				if f.Unseen && r.Seq == f.Seq && in.FirstSeq > r.Lacked {
					// OF WHAT THAT ONE DROPS nobody can say any more what it was.
					f.Gone = &GoneRecords{From: r.Lacked, To: in.FirstSeq - 1}
				}
				return r.Restored, nil
			}
		}
		return false, nil
	}
	if !Replayable(f.Cursor, in.FirstSeq) {
		f.Gone = &GoneRecords{From: f.Cursor + 1, To: in.FirstSeq - 1}
		f.Cursor = f.Gone.To
	}
	return f.Cursor < f.Seq, nil
}

// unknown is the reanchors rows at generation at don't stand after yet, the newest first.
func (f *Followed) unknown(at uint32) []ReanchoredRows {
	return slices.DeleteFunc(slices.Clone(f.Rows), func(r ReanchoredRows) bool { return r.Opened <= at })
}

// wentThrough is the reanchors of rows, the newest first, that those at generation gen went through. BY THE ROWS EACH
// WAS OPENED OVER, never by its number: the next generation can be opened over a newer one from an older one's
// backup ([ReanchorPlan.Opens]), and then its rows hold nothing that only the newer one's did.
func wentThrough(rows []ReanchoredRows, gen uint32, live time.Time) []uint32 {
	var out []uint32
	for _, r := range rows {
		if r.Opened > gen {
			continue
		}
		out = append(out, r.Opened)
		switch gen = r.From; {
		case r.Held.StreamCreatedAt.IsZero():
		case !SameRecord(r.Held.StreamCreatedAt, live):
			return out // from a deleted log's rows, which went through none of this one's
		default:
			gen = min(gen, r.Held.Generation)
		}
	}
	return out
}

// apart is the reanchors that f's rows went through and rows that had read up to mine, which stand after own at
// generation at, did not: only there can those hold what these don't. WHERE NOBODY WAS SEEN IN f, those of the
// generation it was opened over too, where they are newer than these rows: what its operator accepted then may never
// have been carried out. What an older one held was accepted with these rows as they are, and that stands.
func (f *Followed) apart(own reanchorRows, at uint32, mine HeldRecord, live time.Time) []ReanchoredRows {
	theirs := wentThrough(f.Rows, f.Generation, live)
	if f.Unseen && !f.Rows[0].Held.is(mine) {
		for _, gen := range wentThrough(f.Rows, f.Rows[0].From, live) {
			if gen > at {
				theirs = append(theirs, gen)
			}
		}
	}
	stood := make([]ReanchoredRows, len(own))
	for i, r := range own {
		stood[i] = r.said()
	}
	ours := wentThrough(stood, at, live)
	return slices.DeleteFunc(slices.Clone(f.Rows), func(r ReanchoredRows) bool {
		return !slices.Contains(theirs, r.Opened) || slices.Contains(ours, r.Opened)
	})
}

// loses fills in Lost, More and what they went on without, for rows that had read up to mine. EVERY REANCHOR IS
// ASKED, not the newest alone: rows that lost a log's tail and were re-anchored went on along it, so the record they
// had read by the next one is on it, and what they kept before is not. BUT ONLY WHERE THE TWO WENT APART
// ([Followed.apart]): what a later one was opened without was given up there, so nobody in this generation has it, and
// rows that stand after it hold more. WHAT THESE NEVER READ OF THEIR OWN LINE is lost as well, whether they hold the
// record the others stood at or the log does. holds is whether these rows have read a record, whichever log it is of.
func (f *Followed) loses(ctx context.Context, log StandingLog, mine HeldRecord, own reanchorRows, in ReanchorInputs,
	at uint32, holds func(HeldRecord) (bool, error)) error {

	// OFF THE LOG only the very record says that both hold the same. That takes back this guess, and
	// nothing that a later reanchor's rows show: those had less than these.
	guess, shown := f.Off || f.Parted || f.Anew && !mine.nothing(), false
	defer func() { f.More = shown || guess }()
	for _, r := range f.Rows {
		if r.Opened == at && r.StoredAt.IsZero() {
			f.Lost = append(f.Lost, r) // nobody can say that it is the very one these stand in
		}
	}
	lower := false // whether one so far was opened over older rows than those of the generation before it
	for _, r := range f.apart(own, at, mine, in.StreamCreatedAt) {
		if r.Held.is(mine) {
			guess = guess && lower
			continue // the very rows it was opened over, and f too if nothing between went on from others
		}
		live := SameRecord(r.Held.StreamCreatedAt, in.StreamCreatedAt)
		if live && r.Held.Generation < r.From {
			lower, shown = true, shown || r.Held.Generation < at
		}
		if live {
			last := min(r.Held.Seq, max(in.FirstSeq, 1)-1)
			for _, g := range own.without(r) {
				g.To = min(g.To, last)
				f.without = f.without.with(math.MaxUint64, g)
			}
		}
		switch {
		case !r.Held.StreamCreatedAt.IsZero() && r.Held.nothing():
			continue // they read the log from where it began then, which [Followed.heldMissed] weighs
		case !r.Restored && live:
			onIt, err := HoldsRecord(ctx, log, r.Held.Seq, r.Held.StoredAt)
			if err != nil {
				return err
			}
			if onIt || in.FirstSeq > r.Held.Seq {
				continue // what a trim took is Gone's
			}
		}
		has, err := holds(r.Held)
		if err != nil {
			return err
		}
		if has {
			shown = true // these are a better copy than the one it was opened over
			continue
		}
		f.Lost = append(f.Lost, r)
	}
	return nil
}

// putBack comes first wherever a node whose database was replaced is asked for a flag. BY A BACKUP TOO: rows
// that stood in the generation the log goes on in read on in it, with nothing to answer.
//
// NEVER THAT IT LOSES NOTHING. The present database holds the rows of every log, and this answer is about one: another's may have a tail
// that its log lost and the replaced one lacks. Of this log too it can be the one without it, as where this node had taken another's
// snapshot, and an older copy of its database came after that. NOBODY ELSE SAYS IT, or one of the answers promises what isn't so.
func (in ReanchorInputs) putBack() string {
	return "If you still have the replaced database, " + in.back("that one") + ". If you don't have it, do the same with this node's " +
		"newest backup, which can hold more than the rows it has now"
}

// back is the step of [ReanchorInputs.putBack] for the database that which names, naming this log's own tail where these rows have one.
func (in ReanchorInputs) back(which string) string {
	if in.OwnTail != nil {
		return keptAside(which, in.OwnTail.String()+", which the log lost and the moved one holds, or records of another log")
	}
	return keptAside(which, onlyMoved)
}

// onlyMoved is what nobody can name of the database that is moved aside.
const onlyMoved = "records that only the moved one holds, of this log or another"

// keptAside is the step that puts which in the place of the present database. THE PRESENT ONE IS KEPT, and put back in turn where it
// alone holds lacks: the node then asks what it asks now.
func keptAside(which, lacks string) string {
	return "stop this node, " + MoveAside + ", put " + which + " back and start it again. KEEP WHAT YOU MOVED, which holds the rows of " +
		"every log: the one put back may lack " + lacks + ". If it does, put the moved one back the same way"
}

// asks is the refusal of a reanchor that follows f over rows that had read up to mine, unless
// the operator accepts what is lost for good; nil where the log holds all of it.
func (f *Followed) asks(in ReanchorInputs) error {
	if f.Unread {
		return refuseReanchor("the positions register couldn't be read, so whether this node stood in generation %d of "+
			"%s, which %s opened, isn't known. If it did, its database was replaced since, and going past that "+
			"generation drops what it had read there.%s Re-run in a minute. If the register stays unreadable, re-run "+
			"with the force flag: that opens the next generation over that one, and keeps what the log holds of it",
			f.Generation, in.Stream, f.Writer, f.readUpTo())
	}
	if !f.Asks() {
		return nil
	}
	stop := ""
	if nodes := in.stopsFirst(); len(nodes) > 0 {
		stop = "stop " + words.And(nodes) + " first, and "
	}
	return refuseReanchor("%s since generation %d of %s was opened.%s%s The rows it "+
		"has now go up to %d in generation %d.%s %s Otherwise nothing brings it back: %sre-run with the force flag, which "+
		"opens the next generation from what the log holds. THAT MAKES THE LOSS FINAL: a node that comes back "+
		"afterwards takes this one's rows.%s", f.behind(), f.Generation, in.Stream, f.stoodThere(), " "+f.putsBack(in), in.Position, in.Generation, f.missing(in),
		f.held(in), stop, f.also())
}

// behind is how this node's rows came to be from before f was opened, though it had a part in that.
func (f *Followed) behind() string {
	if f.Readmitted {
		return "this node was readmitted"
	}
	return "this node's database was replaced"
}

// putsBack is [ReanchorInputs.putBack], as far as anything shows that there is a replaced database.
func (f *Followed) putsBack(in ReanchorInputs) string {
	if f.Readmitted {
		return "Nothing shows whether its database was replaced too. If it was, " + in.back("the replaced one") + "."
	}
	return in.putBack() + "."
}

// also is which other logs the replaced database held.
func (f *Followed) also() string {
	if len(f.Also) == 0 {
		return ""
	}
	return fmt.Sprintf(" The same goes for %s, which that database held too: decide about all of them before you pass that flag for one.",
		words.And(f.Also))
}

// besides is refusal, which speaks of something else, and what these rows lack and who holds it: THE SAME FLAGS ACCEPT BOTH, so
// one answer says both.
func (f *Followed) besides(in ReanchorInputs, refusal error) error {
	if !f.Asks() || f.Unread {
		return refusal
	}
	return joined(refusal, fmt.Sprintf("going on from this node also gives up what its rows lack of generation %d of %s.%s %s%s",
		f.Generation, in.Stream, f.missing(in), f.held(in), f.also()))
}

// stoodThere is who else was seen in the generation f opened, "" where a trim took of it: what those may hold says it then
// ([Followed.seenThere]).
func (f *Followed) stoodThere() string {
	if len(f.Holders) == 0 || f.gone() != nil {
		return ""
	}
	return fmt.Sprintf(" %s stood in that generation.", words.And(f.Holders))
}

// missing says what the log lacks of the rows f was opened over.
func (f *Followed) missing(in ReanchorInputs) string {
	missing := ""
	if f.Trimmed && f.mayHold(in) {
		return fmt.Sprintf(" A trim removed records %d to %d, and with them the one that opened generation %d. So nothing says "+
			"which rows it was opened with, nor which of the removed records the rows this node has now hold. What they lack of "+
			"either is lost, and so is any eviction among the removed records.", f.Gone.From, f.Gone.To, f.Generation)
	}
	if f.Trimmed {
		return fmt.Sprintf(" A trim removed records %d to %d, which these rows don't hold, and with them the one that opened "+
			"generation %d. So nothing says which rows it was opened with. What they held is lost, and so is any eviction "+
			"among the removed records.", f.Gone.From, f.Gone.To, f.Generation)
	}
	if len(f.Lost) > 0 {
		missing = f.readUpTo()
	}
	if f.Gone != nil {
		missing += fmt.Sprintf(" The log begins at %d now, so what stood between them and that is gone from it.",
			in.FirstSeq)
	}
	for _, may := range []bool{false, true} {
		lacked, them := f.without.only(may), "them in an earlier generation"
		if may {
			them = "some of them in an earlier generation, or may have"
		}
		if len(lacked) > 0 {
			missing += fmt.Sprintf(" The trim removed records %s from the log, and the rows this node has now went on without "+
				"%s. The rows it was opened over had read them.", lacked, them)
		}
	}
	return missing
}

// readUpTo is the sentence of what f's rows had read and the log lost, "" for nothing.
func (f *Followed) readUpTo() string {
	if len(f.Lost) == 0 {
		return ""
	}
	return fmt.Sprintf(" The rows it was opened over had read up to %s, which this log doesn't hold.", f.lost())
}

// lost is how far the rows of each reanchor in Lost had read, which nobody goes on without unasked ([Followed.asks]).
func (f *Followed) lost() LostReadings {
	lost := make(LostReadings, len(f.Lost))
	for i, r := range f.Lost {
		untold := slices.ContainsFunc(f.Held, func(h LostRecord) bool { return h.Untold && h.Opened == r.Opened })
		lost[i] = LostReading{HeldRecord: r.Held, Opened: r.Opened, Asked: true, Untold: untold}
	}
	return lost
}

// stands is f's reanchors as rows keep them, the newest first.
func (f *Followed) stands() reanchorRows {
	rows := make(reanchorRows, len(f.Rows))
	for i, r := range f.Rows {
		rows[i] = r.row()
	}
	return rows.bounded()
}

// gatesOf is what a record that opens a generation over f says of who is evicted: what f's own
// does, since they are followed from there on, by gates that hold it.
func (f *Followed) gatesOf(gates foldedGates) DecidedGates {
	says := DecidedGates{Through: f.through()}
	for _, e := range gates.events {
		if e.opens && e.seq == f.Seq && e.decided.Gates.Since > 0 {
			says.Since, says.Evicted = e.decided.Gates.Since, e.decided.Gates.Evicted
			return says
		}
	}
	says.Evicted = gates.carried()
	return says
}

// through is the generations past 0 that the rows f was opened over went through, and f's own.
func (f *Followed) through() []uint32 {
	out := make([]uint32, 0, len(f.Rows))
	for _, r := range slices.Backward(f.Rows) {
		out = append(out, r.Opened)
	}
	return out
}

// follow moves this node's checkpoint into the generation in.Followed names. NOTHING IS
// APPENDED, so a stop before the one transaction leaves all as it was and a re-run does it again.
func (d ReanchorDeps) follow(ctx context.Context, t tables, spec StreamSpec, in ReanchorInputs, plan ReanchorPlan) error {
	if err := stillConfirmed(ctx, d.Stream, in); err != nil {
		return err
	}
	return d.goOnIn(ctx, t, spec, in, plan, in.Followed, false)
}

// opensOver moves it into the generation this node's record at opener opened over the one
// in.Followed names, which said says with every reanchor before. back is what that record says of
// this node ([DecidedGates.Back]).
func (d ReanchorDeps) opensOver(ctx context.Context, t tables, spec StreamSpec, in ReanchorInputs, plan ReanchorPlan,
	opener Opener, said []ReanchoredRows, back bool) error {

	f := *in.Followed
	f.Opener, f.Writer, f.Rows = opener, d.NodeID, slices.Clone(said)
	f.Rows[0].Seq, f.Rows[0].StoredAt = opener.Seq, opener.StoredAt
	return d.goOnIn(ctx, t, spec, in, plan, &f, back)
}

// goOnIn places these rows at plan's cursor in the generation f names, by f's reanchors.
func (d ReanchorDeps) goOnIn(ctx context.Context, t tables, spec StreamSpec, in ReanchorInputs, plan ReanchorPlan,
	f *Followed, back bool) error {

	onIt, err := in.Followed.Trimmed, error(nil)
	if !onIt {
		onIt, err = HoldsRecord(ctx, d.Stream, in.Followed.Seq, in.Followed.StoredAt)
	}
	if err == nil && !onIt {
		err = errors.New("the log holds another record there, or none")
	}
	if err != nil {
		return stoppedReanchor(err, "the record that opened generation %d of %s at sequence %d couldn't be read again. "+
			"Nothing was committed; re-run the reanchor", in.Followed.Generation, spec.Name, in.Followed.Seq)
	}
	// AND THE LOG BEGINS WHERE IT DID: what a trim took since then nobody was asked about, and
	// these rows would stand below a log that can't bring them on.
	if _, first, _, spanErr := d.Stream.Span(ctx); spanErr != nil || !Replayable(plan.Cursor, first) {
		if spanErr != nil {
			return stoppedReanchor(spanErr, "where %s begins now couldn't be read again. This node's rows are as they "+
				"were; re-run the reanchor", spec.Name)
		}
		return refuseReanchor("%s begins at %d now, since a trim took more of it while this node re-anchored it. This "+
			"node's rows are as they were; re-run the reanchor, which says what is gone", spec.Name, first)
	}
	rows, evicted, err := d.followedRows(ctx, spec, f)
	if err != nil {
		return err
	}
	if back {
		// THEIR LOG LOST ITS BEGINNING: an eviction of this node from below its record is over.
		if !f.Off && !f.Anew {
			if evicted, err = d.evictions(ctx); err != nil {
				return err
			}
		}
		own := uint64(Position{Stream: spec.Name, Generation: f.Generation, Seq: f.Seq}.Packed())
		evicted = append(slices.DeleteFunc(slices.Clone(evicted), func(row EvictionRow) bool { return row.NodeID == d.NodeID }),
			EvictionRow{NodeID: d.NodeID, At: f.StoredAt, From: own - 1, Readmitted: own, Back: true})
	}
	if err = d.Consumer.Reset(ctx, plan.Cursor); err != nil {
		return stoppedReanchor(err, "this node's %s consumer couldn't be moved to sequence %d. Nothing is committed, so "+
			"re-running the reanchor repeats it", d.Domain.Name(), plan.Cursor)
	}
	placed := Checkpoint{At: Position{Stream: spec.Name, Generation: f.Generation, Seq: plan.Cursor},
		KeyedTo: in.StreamCreatedAt, Opener: f.Opener}
	if plan.Cursor > 0 {
		_, _, storedAt, ok, readErr := d.Stream.At(ctx, plan.Cursor)
		if readErr != nil {
			return stoppedReanchor(readErr, "%s's record at sequence %d, which the new checkpoint names, couldn't be "+
				"read. Nothing is committed, so re-running the reanchor repeats it", d.Domain.Name(), plan.Cursor)
		}
		if ok {
			placed.StoredAt = AppliedInstant(storedAt)
		}
	}
	past := uint64(0) // of a deleted log, all of it
	if !f.Anew {
		if past, err = d.leftOutPast(ctx, t, in, plan.Cursor, reanchorRows(rows).parted(in.Generation)); err != nil {
			return stoppedReanchor(err, "what this node's rows left out couldn't be held against %s. Nothing is committed, "+
				"so re-running the reanchor repeats it", spec.Name)
		}
	}
	if err = d.DB.Tx(ctx, func(tx *sql.Tx) error {
		if probe, gated := d.Domain.(EvictionProbe); gated && (f.Off || f.Anew || back) {
			if setErr := probe.SetEvictions(ctx, tx, spec.Name, evicted); setErr != nil {
				return setErr
			}
		}
		return t.followCursor(ctx, tx, placed, rows, past, d.Now())
	}); err != nil {
		return fmt.Errorf("statelog: move %s's checkpoint into generation %d: %w", d.Domain.Name(), f.Generation, err)
	}
	if err = d.Runner.Reanchored(placed); err != nil {
		return fmt.Errorf("statelog: re-key %s's applier to %s: %w", d.Domain.Name(), placed.At, err)
	}
	return nil
}

// followedRows is f's reanchors as this node keeps them, with who stood evicted at each one still
// to be read, and who stands evicted where these rows go on if that is not at their own
// checkpoint: the gates a restored log lost are in its generation record alone
// ([DecidedGates.Since]), which an applier that never lost them takes nothing from.
func (d ReanchorDeps) followedRows(ctx context.Context, spec StreamSpec, f *Followed) (rows []reanchorRow,
	evicted []EvictionRow, err error) {

	rows = f.stands()
	g, gated := d.gates(spec)
	if !gated {
		return rows, nil, nil
	}
	gates, err := g.fold(ctx, nil)
	if err != nil {
		return nil, nil, unreadStanding(err, d, spec.Name)
	}
	if self := gates.standing[g.subject(d.NodeID)]; self.evicts {
		return nil, nil, evictedOnLog(ReanchorInputs{}.readmits(d.NodeID), d.Domain.Name(), spec.Name, self, "", // evicted just now
			aloneThere(gates.first, false))
	}
	for i, r := range rows {
		if r.openerSeq <= f.Cursor {
			continue
		}
		at := append([]EvictionRow{}, gates.evictedAt(r.openerSeq)...)
		rows[i].evicted = at
		switch {
		case f.Off && r.openerSeq == f.Cursor+1:
			evicted, rows[i].takenOver = at, gates.takenBelow(f.Cursor)
		case f.Anew && i == len(rows)-1:
			// THOSE ITS RECORD CARRIED from the deleted log, as the node that opened it had them.
			own := uint64(Position{Stream: spec.Name, Generation: r.opened, Seq: r.openerSeq}.Packed())
			evicted = slices.DeleteFunc(slices.Clone(at), func(row EvictionRow) bool { return row.From != own })
			// FROM THERE ON, in the generation these rows read the log in: what the evicted one wrote
			// before that record counts, whichever number its position now carries.
			for j := range evicted {
				evicted[j].From = uint64(Position{Stream: spec.Name, Generation: f.Generation, Seq: r.openerSeq}.Packed())
			}
		}
	}
	return rows, evicted, nil
}

// Stamps is who wrote in the generations of a log past some rows', by what the records say.
type Stamps map[uint32][]string

// Of is whether node wrote in gen.
func (s Stamps) Of(gen uint32, node string) bool { return slices.Contains(s[gen], node) }

// Unopened is the generations whose record is not among openers, the lowest first.
func (s Stamps) Unopened(openers map[uint32]string) []uint32 {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(s)), func(gen uint32) bool {
		_, opened := openers[gen]
		return opened
	})
}

// StampsPast reads them off the records after `after`, up to last, of the generations above
// `above`, for rows at generation gen.
//
// A GENERATION WHOSE RECORD A RESTORE TOOK is known by nothing else: its number was used, and an
// applier stops at the first record that carries it. NOT BY THE ONE THAT OPENED IT, which is
// counted by itself, and dropped where its writer stood evicted. BACK FROM THE END TO THE FIRST
// RECORD THE ROWS READ, since they read none of a later generation.
func StampsPast(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, db ReadEstate, log VerifiedReader,
	gen, above uint32, after, last uint64) (Stamps, error) {

	t, err := newTables(d, spec)
	if err != nil {
		return nil, err
	}
	out := Stamps{}
	if walked := walkBack(ctx, log, last, after, func(seq uint64, read loggedRecord) (bool, error) {
		env, err := read.envelope(d, spec, seq, "which generation it was written in")
		switch {
		case err != nil:
			return true, err
		case env.Gen > above:
			if opener, _ := enc.GenerationSubject(env.Gen); read.subject == wireSubject(spec.SubjectPrefix, opener) {
				return false, nil
			}
			if !slices.Contains(out[env.Gen], env.Writer) {
				out[env.Gen] = append(out[env.Gen], env.Writer)
			}
			return false, nil
		case frameworkRecord(env.Subject.Kind):
			return false, nil
		}
		return t.hasConsumed(ctx, db, gen, seq, read.storedAt)
	}); walked != nil {
		return nil, walked
	}
	return out, nil
}
