package statelog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/words"
)

// A restored reanchor follows the log from its END ([ReanchorRestored]),
// assuming the log holds nothing these rows lack; but a node whose rows were
// the copy's age may have written past it, records then lost silently. Past
// the copy every record postdates the restore, so the rows hold a prefix of the
// log and the question is its NEWEST row-writing record. Framework records
// (barriers; trimmed records, ADR-0080) write no domain row, and a node gate stays
// taken ([DecidedGates.Since]), so they are stepped over. "Held": the ledger, which travels in
// snapshots ([Domain.OpsTable]) so a donor's applies count, or a retained record
// matches it at any generation up to the rows' ([logRecord.heldBy]). A "no" may be
// false (lost ledger rows, [TailRecord.LedgerLostBefore]; a gate dropped the
// record), costing a refusal the operator overrides ([ReanchorGuard.Discard]). A
// record that cannot be read ends the walk in an error, never in a "yes".

// TailRecord is one record on a log, as a reanchor names it: the newest that writes
// rows this node's do not hold, or that it makes void ([VoidedTail]).
type TailRecord struct {
	Seq      uint64    `json:"seq"`
	Kind     string    `json:"kind"`
	Subject  string    `json:"subject"`
	Writer   string    `json:"writer,omitempty"`
	OpID     string    `json:"op_id,omitempty"`
	StoredAt time.Time `json:"stored_at"`

	// LedgerLostBefore is set when the record's operation was minted before
	// the instant this node's ledger may have lost rows from ([Rows.LostBefore]),
	// so its absence there says nothing and these rows may hold the record
	// after all. Zero when the ledger's silence is conclusive.
	LedgerLostBefore time.Time `json:"ledger_lost_before,omitzero"`
}

// String names the record for a refusal.
func (r TailRecord) String() string {
	writer := r.Writer
	if writer == "" {
		writer = "a writer that did not say who it was"
	}
	return fmt.Sprintf("%s on %s at sequence %d, written by %s as operation %q",
		r.Kind, r.Subject, r.Seq, writer, r.OpID)
}

// MissingRecord is a sequence between the ends of a log that keeps every record between them
// ([ReplayStrict], as every domain that claims an identity keeps its own) which holds none:
// the broker lost it, or a trim took it since the ends were read.
type MissingRecord struct {
	Stream string
	Seq    uint64
}

func (m *MissingRecord) Error() string {
	return fmt.Sprintf("%s holds no record at %d, between its ends when they were read: a trim removed "+
		"it since, or the broker lost it", m.Stream, m.Seq)
}

// WalkRemedy is what to do about a reanchor whose walk over the log ended on fault
// ([UnheldTail], [VoidedTail]), with nothing committed.
//
// A RECORD THE BROKER LOST IS NOT READ BY ASKING AGAIN, nor by the discard flag, which
// accepts what the walk names and not what nobody can: so that one names what does help.
func WalkRemedy(fault error) string {
	var unopened *UnopenedRecord
	switch {
	case errors.As(fault, &unopened) && errors.Is(fault, ErrRecordUnverified):
		return fmt.Sprintf("The record at %d is signed under the key %q, which this node doesn't hold, so nobody "+
			"here can say what it is, and the discard flag doesn't accept it either. The node's warning "+
			"`fleet_key_shut` names the key that its `secrets.keys` needs: add it, restart the node and re-run",
			unopened.Seq, unopened.KeyID)
	case unopened != nil:
		return fmt.Sprintf("The record at %d isn't signed by this fleet, so nobody can say what it is, and asking "+
			"again reads the same. Look at who can write to the broker", unopened.Seq)
	}
	var row *coord.UnreadableRow
	if errors.As(fault, &row) {
		return fmt.Sprintf("%s's row in the positions register can't be read, and asking again reads the same. %s", row.Node,
			rowsReadAgain([]string{row.Node}))
	}
	var missing *MissingRecord
	if !errors.As(fault, &missing) {
		return "Check the broker and re-run"
	}
	return fmt.Sprintf("%s holds no record at %d. Re-run once in case a trim just removed it. If the broker "+
		"lost it, a re-run refuses every time, with the discard flag too: let a stream member that still holds "+
		"it lead and re-run, or replace this node's rows with another node's (stop it, "+MoveAside+
		" and start it again), which gives up what only this node's rows hold. "+AsksOnce, missing.Stream, missing.Seq)
}

// UnheldTail walks a log back from last to first and answers its newest record
// that writes rows and that this node's rows, at generation gen, do not hold,
// or nil when they hold it (or there is none); this file's doc says why that
// one record is the whole question.
//
// A record whose envelope does not decode is an error: whether it writes rows
// cannot be told, and a reanchor refuses rather than guesses. So is a sequence that
// holds none, between the log's ends first and last ([MissingRecord]). log is a
// [VerifiedLog], since the broker holds signed frames that decode as nothing.
func UnheldTail(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader,
	gen uint32, first, last uint64) (*TailRecord, error) {

	t, err := newTables(d, spec)
	if err != nil {
		return nil, err
	}
	for seq := last; seq >= max(first, 1); seq-- {
		env, storedAt, err := walked(ctx, d, spec, log, seq, "whether it writes rows")
		if err != nil {
			return nil, err
		}
		if frameworkRecord(env.Subject.Kind) || d.NodeGate(env) {
			continue
		}
		held, lostBefore, err := t.holdsLogged(ctx, db, env, logRecord{opID: env.OpID, seq: seq, storedAt: storedAt}, gen)
		if err != nil {
			return nil, err
		}
		if held {
			return nil, nil
		}
		return &TailRecord{
			Seq: seq, Kind: env.Kind, Subject: env.Subject.String(), Writer: env.Writer,
			OpID: env.OpID, StoredAt: storedAt.UTC(), LedgerLostBefore: lostBefore,
		}, nil
	}
	return nil, nil
}

// walked is the envelope of the record at seq, which a walk that asks what of it reads. One that
// is gone or doesn't decode is an error, since that can't be told then.
func walked(ctx context.Context, d Domain, spec StreamSpec, log VerifiedReader, seq uint64, what string) (Envelope,
	time.Time, error) {

	var read loggedRecord
	read.subject, read.payload, read.storedAt, read.held, read.err = log.At(ctx, seq)
	env, err := read.envelope(d, spec, seq, what)
	return env, read.storedAt, err
}

// envelope is [walked] for one read already.
func (r loggedRecord) envelope(d Domain, spec StreamSpec, seq uint64, what string) (Envelope, error) {
	if r.err != nil {
		return Envelope{}, fmt.Errorf("statelog: read %s's record at %d: %w", spec.Name, seq, r.err)
	}
	if !r.held {
		return Envelope{}, fmt.Errorf("statelog: %s cannot be told of a record there: %w", what,
			&MissingRecord{Stream: spec.Name, Seq: seq})
	}
	env, err := d.Envelope(r.payload)
	if err != nil {
		return Envelope{}, fmt.Errorf("statelog: %s's record at %d does not decode, so %s cannot be told: %w",
			spec.Name, seq, what, err)
	}
	return env, nil
}

// holdsLogged is whether rows at generation gen applied or retained that very record, by the
// ledger, and where they didn't, before when the ledger may have lost it.
func (t tables) holdsLogged(ctx context.Context, db ReadEstate, env Envelope, record logRecord, gen uint32) (held bool,
	lostBefore time.Time, err error) {

	err = db.Read(ctx, func(tx *sql.Tx) error {
		lostBefore = time.Time{}
		var readErr error
		if held, readErr = t.appliedRecord(ctx, tx, record, gen); readErr != nil || held {
			return readErr
		}
		if held, readErr = t.retainedRecord(ctx, tx, record, gen); readErr != nil || held {
			return readErr
		}
		// NOT HELD; the watermark, read in the ledger's transaction so
		// no sweep lands between, says whether that is conclusive. An
		// id with no instant reads as minted at zero, before every
		// loss, as the publisher reads it.
		bound, lost, readErr := t.lostBefore(ctx, tx, env.Subject.Kind)
		if readErr == nil && lost && mintedAt(env.OpID).Before(bound) {
			lostBefore = bound.UTC()
		}
		return readErr
	})
	return held, lostBefore, err
}

// RepeatVoids is which records of a log a reanchor done again makes void: those of a generation
// strictly between From and Opens ([reanchorRow]) standing past After, up to Last.
type RepeatVoids struct {
	From, Opens uint32
	After, Last uint64

	// Node is the node re-anchoring, Gone whether it goes on without a peer, and Over and Below
	// what that is asked by.
	Node  string
	Gone  PeerGone
	Over  uint32
	Below uint64

	// Trimmed is whether a trim can have taken the record that opened a generation, nil where none ran.
	Trimmed func(gen uint32) bool
}

// VoidedTail walks a log back over v and answers the newest record a reanchor done again
// ([Repeat]) would make void with nobody asked, nil where it holds none.
//
// EVERY GENERATION THE REANCHOR'S ROW VOIDS, not the lost numbers alone, whether or not
// its opener is on the log: another node may have opened one in between, and works in it
// over a restore that took the later one. By what a record SAYS, never its place: one in
// a lower generation is history these rows go on along. Two kinds go unnamed: an evicted
// node's, whose generation is abandoned ([ReanchorInputs.Abandoned]), and an opener of
// this node's own, which no other node's rows rest on. A sequence that holds none is an
// error ([MissingRecord]), since what it said cannot be told: never one the trim took,
// since only a log that still holds what follows the rows is repeated ([RepeatOf]).
func VoidedTail(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log VerifiedReader,
	v RepeatVoids) (*TailRecord, error) {

	walk := voidWalk{d: d, spec: spec, enc: enc, v: v, evicted: map[string]bool{}}
	var newest *TailRecord
	err := walkBack(ctx, log, v.Last, v.After, func(seq uint64, read loggedRecord) (bool, error) {
		rec, gone, err := walk.at(ctx, seq, read)
		if rec != nil && !gone {
			newest = rec
		}
		return newest != nil, err
	})
	return newest, err
}

// loggedRecord is one [VerifiedReader.At]'s answer.
type loggedRecord struct {
	subject  string
	payload  []byte
	storedAt time.Time
	held     bool
	err      error
}

// walkedAtOnce is how many records [walkBack] asks the broker for at a time. Each is a round trip
// of its own. On an embedded broker with two CPUs 60,000 records take 13.0 s one at a time, 8.7 s
// with 8, 6.7 s with 32 and no less with 64: there an answer is work more than waiting.
const walkedAtOnce = 32

// walkBack hands see the records of log from last down to the one past after, the newest first,
// until it is done. What it has read of older ones by then is dropped, their faults too. FROM ONE
// AT A TIME UP, since most walks end at the first record.
func walkBack(ctx context.Context, log VerifiedReader, last, after uint64,
	see func(seq uint64, read loggedRecord) (done bool, err error)) error {

	for size := uint64(1); last > after; size = min(2*size, walkedAtOnce) {
		read := make([]loggedRecord, min(size, last-after))
		var asked sync.WaitGroup
		for i := range read {
			asked.Go(func() {
				r := &read[i]
				r.subject, r.payload, r.storedAt, r.held, r.err = log.At(ctx, last-uint64(i))
			})
		}
		asked.Wait()
		for i, r := range read {
			if done, err := see(last-uint64(i), r); done || err != nil {
				return err
			}
		}
		last -= uint64(len(read))
	}
	return nil
}

// voidWalk reads the records of one [RepeatVoids], evicted who wrote them and is, and newest the newest
// generation of those that nobody evicted wrote.
type voidWalk struct {
	d       Domain
	spec    StreamSpec
	enc     GenerationEncoder
	v       RepeatVoids
	evicted map[string]bool
	newest  uint32

	// unsaid is, by generation, whether a trim took the record that opened it off log, and unstood the newest
	// such one that somebody wrote in.
	log     GenerationLog
	unsaid  map[uint32]bool
	unstood uint32
}

// trimmedOff is whether a trim took the record that opened gen, so that nothing says who did, nor whether
// this node stood in it.
func (w *voidWalk) trimmedOff(ctx context.Context, gen uint32) (bool, error) {
	unsaid, asked := w.unsaid[gen]
	if asked || w.v.Trimmed == nil || !w.v.Trimmed(gen) {
		return unsaid, nil
	}
	opener, err := generationAt(ctx, w.d, w.spec, w.enc, w.log, gen)
	if err != nil {
		return false, err
	}
	w.unsaid[gen] = opener.payload == nil
	return w.unsaid[gen], nil
}

// at is the record read at seq where the reanchor makes it void, nil where it doesn't, and
// whether an evicted node wrote it.
func (w *voidWalk) at(ctx context.Context, seq uint64, read loggedRecord) (rec *TailRecord, gone bool, err error) {
	env, err := read.envelope(w.d, w.spec, seq, "which generation it was written in")
	if err != nil {
		return nil, false, err
	}
	if frameworkRecord(env.Subject.Kind) || env.Gen <= w.v.From || env.Gen >= w.v.Opens {
		return nil, false, nil
	}
	opener, _ := w.enc.GenerationSubject(env.Gen)
	if env.Writer == w.v.Node && read.subject == wireSubject(w.spec.SubjectPrefix, opener) {
		return nil, false, nil
	}
	gone, asked := w.evicted[env.Writer]
	if !asked && env.Writer != "" && w.v.Gone != nil {
		if gone, err = w.v.Gone(ctx, env.Writer, w.v.Over, w.v.Below); err != nil {
			return nil, false, fmt.Errorf("statelog: read whether %s, which wrote %s's record at %d, is evicted: %w",
				env.Writer, w.spec.Name, seq, err)
		}
		w.evicted[env.Writer] = gone
	}
	unsaid, err := w.trimmedOff(ctx, env.Gen)
	if err != nil {
		return nil, false, err
	}
	if unsaid {
		// EVICTING ITS WRITER GAVE UP what only that one had, and this node may have read it too.
		gone, w.unstood = false, max(w.unstood, env.Gen)
	}
	if !gone {
		w.newest = max(w.newest, env.Gen)
	}
	return tailRecordOf(env, seq, read), gone, nil
}

func tailRecordOf(env Envelope, seq uint64, read loggedRecord) *TailRecord {
	return &TailRecord{Seq: seq, Kind: env.Kind, Subject: env.Subject.String(), Writer: env.Writer,
		OpID: env.OpID, StoredAt: read.storedAt.UTC()}
}

// SkippedRecords is what a reanchor of a log built again or continued by an evicted node makes void
// in the generations it skips ([SkippedBy]).
type SkippedRecords struct {
	// Newest is the newest record there by a node that isn't evicted, nil for none, Records
	// how many there are and Writers whose, sorted.
	Newest  *TailRecord
	Records int
	Writers []string

	// AtLeast is that the count stopped before it was through: [skippedCounted] records past
	// Newest, or at the error beside it.
	AtLeast bool

	// Evicted is how many evicted nodes wrote there, and NewestEvicted the newest. Each eviction gave them
	// up already, those from before it too, so nobody is asked: the answer names them, and EvictedWriters, sorted.
	Evicted        int
	NewestEvicted  *TailRecord
	EvictedWriters []string

	// Through is where the count began, the newest record it looked at.
	Through uint64

	// OpenerGone is the newest generation counted in Records where the log no longer holds the record that
	// opened it, 0 for none. NOTHING SAYS WHICH ROWS IT WAS OPENED WITH then: what those had and a reanchor's
	// don't is lost with the records, and can't be named.
	OpenerGone uint32

	// Unstood is the newest generation counted there whose own record a trim took and in which this node
	// wrote nothing, 0 for none: it may have stood there, and lost that with its database.
	Unstood uint32
}

// newerOf is the later record of the two, either of which can be none.
func newerOf(a, b *TailRecord) *TailRecord {
	if a == nil || b != nil && b.Seq > a.Seq {
		return b
	}
	return a
}

// count is how many records Records says, as a sentence does.
func (s SkippedRecords) count() string {
	least := ""
	if s.AtLeast {
		least = "at least "
	}
	return least + words.Count(s.Records, "record", "records")
}

// with is s and other counted together, of records that no two of them count.
func (s SkippedRecords) with(other SkippedRecords) SkippedRecords {
	s.Newest, s.NewestEvicted = newerOf(s.Newest, other.Newest), newerOf(s.NewestEvicted, other.NewestEvicted)
	s.Records, s.Evicted = s.Records+other.Records, s.Evicted+other.Evicted
	s.Writers = eachOnce(s.Writers, other.Writers)
	s.EvictedWriters = eachOnce(s.EvictedWriters, other.EvictedWriters)
	s.AtLeast, s.Through = s.AtLeast || other.AtLeast, max(s.Through, other.Through)
	s.OpenerGone, s.Unstood = max(s.OpenerGone, other.OpenerGone), max(s.Unstood, other.Unstood)
	return s
}

// eachOnce is the names of both, sorted.
func eachOnce(a, b []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(a, b))))
}

// adds counts rec, which lies below every one that s has, but for one past [skippedCounted].
func (s *SkippedRecords) adds(rec *TailRecord) {
	if s.enough(rec.Seq) {
		return
	}
	if s.Newest == nil {
		s.Newest = rec
	}
	s.Records++
	s.Writers = eachOnce(s.Writers, []string{rec.Writer})
}

// enough is whether a count that has come down to seq is past [skippedCounted], and says then that it is no more than a least.
func (s *SkippedRecords) enough(seq uint64) bool {
	s.AtLeast = s.AtLeast || s.Newest != nil && s.Newest.Seq-seq > skippedCounted
	return s.AtLeast
}

// skippedCounted is how many records past the newest one lost a refusal counts: that something is
// lost is known by then, and the number says no more than "a lot".
const skippedCounted = 2000

// SkippedBy reads what a reanchor from these facts makes void of what was taken in the
// generations it skips, nothing for a case that asks for itself ([UnheldTail], [VoidedTail]).
// With an error it answers what it had counted by then, for a caller whose time was up.
//
// THIS NODE'S OWN COUNT TOO: rows that never went through a generation this node wrote in are
// not the ones it wrote from, so its database was replaced since, and following the log from
// them loses what every node was told is applied.
func SkippedBy(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog,
	in ReanchorInputs, gone PeerGone) (SkippedRecords, error) {

	if f := in.Followed; f != nil && (f.undecided() || f.Off) {
		last := in.LastSeq
		if !f.undecided() {
			last = f.Cursor
		}
		dropped, err := f.drops(ctx, d, spec, enc, log, last, f.dropsFrom(in))
		if err != nil || f.Another {
			return dropped, err
		}
		skipped, err := skippedPast(ctx, d, spec, enc, log, in, gone)
		return dropped.with(skipped), err
	}
	return skippedPast(ctx, d, spec, enc, log, in, gone)
}

// skippedPast is [SkippedBy] in the generations past the one these rows go on over.
func skippedPast(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog,
	in ReanchorInputs, gone PeerGone) (SkippedRecords, error) {

	v, skips := in.skips(in.Next())
	if !skips {
		return SkippedRecords{}, nil
	}
	opened, own, err := OwnGeneration(ctx, d, spec, enc, log, v.Opens, in.Node)
	if err != nil {
		return SkippedRecords{}, err
	}
	if own {
		v.Last, v.Below = opened-1, opened
	}
	v.Gone = gone
	return countVoid(ctx, d, spec, enc, log, v)
}

// countVoid is [countSkipped] of what v makes void, and whether the log still says what the newest generation
// of it was opened with.
func countVoid(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog, v RepeatVoids) (
	SkippedRecords, error) {

	walk := voidWalk{d: d, spec: spec, enc: enc, v: v, evicted: map[string]bool{}, log: log, unsaid: map[uint32]bool{}}
	out, err := countSkipped(ctx, log, v.Last, v.After, walk.at)
	if err != nil || out.Newest == nil {
		return out, err
	}
	opener, err := generationAt(ctx, d, spec, enc, log, walk.newest)
	if err == nil && opener.payload == nil {
		out.OpenerGone = walk.newest
	}
	if !slices.Contains(out.Writers, v.Node) {
		out.Unstood = walk.unstood
	}
	return out, err
}

// SkippedMeanwhile is [SkippedBy] for what landed after that count and below opened, where this node's
// record is to open gen: a node that counts writes on in its generation until it reads that one.
func SkippedMeanwhile(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog,
	in ReanchorInputs, gen uint32, opened uint64, gone PeerGone) (SkippedRecords, error) {

	dropped := SkippedRecords{}
	if f := in.Followed; f != nil && (f.Unseen || f.Trimmed) {
		var err error
		if dropped, err = f.drops(ctx, d, spec, enc, log, opened-1, max(f.dropsFrom(in), in.Skipped.Through)); err != nil {
			return dropped, err
		}
	}
	v, skips := in.skips(gen)
	if !skips {
		return dropped, nil
	}
	v.Last, v.Below, v.Gone = opened-1, opened, gone
	v.After = max(v.After, in.Skipped.Through)
	skipped, err := countVoid(ctx, d, spec, enc, log, v)
	return dropped.with(skipped), err
}

// skips is which records a reanchor from these facts into opens makes void with nobody asked, up
// to the log's end, false for a case that asks for itself or one that skips no generation.
func (in ReanchorInputs) skips(opens uint32) (RepeatVoids, bool) {
	return in.skipsOver(opens, in.opensOver())
}

// skipsOver is [ReanchorInputs.skips], with whether the next generation is opened over the one these rows go on in.
func (in ReanchorInputs) skipsOver(opens uint32, over bool) (RepeatVoids, bool) {
	which, after, err := in.Case()
	over = over && which == ReanchorReplaced
	if err != nil || !in.ClaimsIdentity || which != ReanchorRecreated &&
		which != ReanchorAbandoned && which != ReanchorPassed && which != ReanchorLost && !over {
		return RepeatVoids{}, false // [PermitReanchor] reports Case's refusal
	}
	v := RepeatVoids{From: in.Generation, Opens: opens, After: after, Last: in.LastSeq, Node: in.Node}
	switch {
	case which == ReanchorRecreated:
		v.From = 0 // the rows' own number is of the deleted log
	case over:
		v.From, v.Over = in.Followed.Generation, in.over()
	}
	if in.FirstSeq > 0 {
		v.After = max(v.After, in.FirstSeq-1) // what a trim took, a snapshot holds
	}
	if in.FirstSeq > 1 {
		v.Trimmed = in.Trim.took
	}
	return v, v.Opens > v.From+1
}

// countSkipped counts the records of log from last down to the one past after that lost answers, and
// apart from them those it says an evicted node wrote.
func countSkipped(ctx context.Context, log VerifiedReader, last, after uint64,
	lost func(ctx context.Context, seq uint64, read loggedRecord) (rec *TailRecord, evicted bool, err error)) (SkippedRecords, error) {

	out := SkippedRecords{Through: last}
	err := walkBack(ctx, log, last, after, func(seq uint64, read loggedRecord) (bool, error) {
		if out.Newest != nil && out.Newest.Seq-seq > skippedCounted {
			out.AtLeast = true
			return true, nil
		}
		rec, evicted, err := lost(ctx, seq, read)
		if err != nil {
			return true, err
		}
		switch {
		case rec == nil:
			return false, nil
		case evicted:
			if out.Evicted++; out.NewestEvicted == nil {
				out.NewestEvicted = rec
			}
			if !slices.Contains(out.EvictedWriters, rec.Writer) {
				out.EvictedWriters = append(out.EvictedWriters, rec.Writer)
			}
			return false, nil
		case out.Newest == nil:
			out.Newest = rec
		}
		out.Records++
		if !slices.Contains(out.Writers, rec.Writer) {
			out.Writers = append(out.Writers, rec.Writer)
		}
		return false, nil
	})
	slices.Sort(out.Writers)
	slices.Sort(out.EvictedWriters)
	out.AtLeast = out.AtLeast || err != nil
	return out, err
}
