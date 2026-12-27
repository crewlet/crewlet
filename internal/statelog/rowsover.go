package statelog

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// A reanchor's row speaks in sequences of the log as it was then: "void past this one". A restore from a LONGER copy
// gives those sequences back to the records they had before, which that reanchor never judged. So a row ends where the log
// shows that its generation record is gone, and the record of the next generation says so to every node.

// RowEnd is where a reanchor's row ends: from From on, its two rules by sequence judge nothing any more, which the
// record that opened generation By says. The zero value is a row that stands. WHAT IT ABANDONED STAYS SO: that is said of
// generations, and the operator gave them up.
type RowEnd struct {
	From uint64 `json:"from,omitempty"`
	By   uint32 `json:"by,omitempty"`
}

// over is whether r is over at seq ([RowEnd]).
func (r reanchorRow) over(seq uint64) bool { return r.ended.From > 0 && seq >= r.ended.From }

// overtakes is whether r made a record of generation gen at seq void by where it lies: past its generation record, or
// below that one where its rows went on without it.
func (r reanchorRow) overtakes(gen uint32, seq uint64) bool {
	if r.ends(seq) || r.over(seq) {
		return false
	}
	return r.staleAfter > 0 && seq > r.staleAfter && gen < r.opened || r.lacks(seq) ||
		r.missed.lacks(gen, seq) && seq < r.openerSeq
}

// standOn is rows with each that log shows to be over ended, the newest first, up to the first whose record it holds:
// the log is still of that one's history, and so is all that the older ones said. The newest then says what all of
// these rows lack ([reanchorRows.missed]).
//
// EACH ENDS WITH THE OLDER ONES AT THE LATEST: from where one of those ends, the log it was said of held other records under
// these numbers, and their own can be back. NOT ONE WHOSE RECORD A TRIM TOOK: this log holds nothing below that, and what
// it says past its number stays ([reanchorRow.heldPast]).
//
// ONLY WHERE THE LOG SHOWS IT: another record there, or an end below. Where a trim took the record, a refused write
// behind it looks like what a longer copy brought back, so the row goes on judging ([VoidBehind]), up to the first
// that these rows hold ([reanchorRow.heldPast]).
func (rows reanchorRows) standOn(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader,
	ends LogEnds) (reanchorRows, error) {

	out, over, low := slices.Clone(rows), 0, rows.lackedLow()
	for i, r := range out {
		from, err := r.overFrom(ctx, d, spec, db, log, ends, out[0].opened, low)
		if err != nil {
			return nil, err
		}
		if from == 0 {
			break
		}
		out[i].ended.From, over = from, i+1
	}
	if over == 0 {
		return out, nil
	}
	from := uint64(math.MaxUint64)
	for i := over - 1; i >= 0; i-- {
		from = min(from, out[i].ended.From)
		if out[i].openerSeq >= ends.First {
			out[i].ended.From = from
		}
	}
	var missed missedRecords
	for _, r := range out[:min(over+1, len(out))] {
		own, missedErr := r.missedOn(ctx, d, spec, log, ends)
		if missedErr != nil {
			return nil, missedErr
		}
		missed = missed.with(math.MaxUint64, own...)
	}
	held, err := missed.heldOf(ctx, d, spec, db, log, ends, out[0].opened)
	if err != nil {
		return nil, err
	}
	// NEVER nil, which is a list nobody cut.
	out[0].lacking = append(missedRecords{}, missed.less(held)...)
	return out, nil
}

// lackedLow is the first record that any of rows says its own went on without, 0 for none.
func (rows reanchorRows) lackedLow() (low uint64) {
	for _, r := range rows {
		for _, from := range []uint64{r.lacked, r.missed.first()} {
			if from > 0 && (low == 0 || from < low) {
				low = from
			}
		}
	}
	return low
}

// overFrom is where r ends as far as log shows it, whose rows stand in generation gen, or a record said before, and 0
// where nothing does. low is where to look down to ([reanchorRows.lackedLow]).
func (r reanchorRow) overFrom(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader,
	ends LogEnds, gen uint32, low uint64) (uint64, error) {

	switch {
	case r.openerSeq == 0 || r.openerAt.IsZero():
		return 0, nil
	case r.openerSeq < ends.First && r.ended.From > 0:
		return r.ended.From, nil
	case r.openerSeq < ends.First:
		return r.heldPast(ctx, d, spec, db, log, ends, gen)
	case r.openerSeq <= ends.Last:
		_, _, at, ok, err := log.At(ctx, r.openerSeq)
		if err != nil {
			return 0, fmt.Errorf("statelog: read whether %s still holds the record that opened generation %d, at %d: %w",
				spec.Name, r.opened, r.openerSeq, err)
		}
		if !ok || SameRecord(at, r.openerAt) {
			return 0, nil
		}
	}
	from, err := r.heldFrom(ctx, d, spec, db, log, ends, gen)
	if err != nil {
		return 0, err
	}
	since, stored, err := r.sinceBelow(ctx, d, spec, log, ends, r.openerSeq-1, low)
	if from = min(from, since, stored); r.ended.From > 0 {
		from = min(from, r.ended.From)
	}
	return from, err
}

// sinceBelow is the first record from low up to last that can't have been there when r was opened, BY ITS GENERATION: r's
// or a later one. The log was cut below it and written to again. The one after last, or after the log's end, for none.
//
// stored is the first of those right up to last that were stored after r's record, which a clock says that can go back
// with another leader. IT MAY ONLY END r THE SOONER, which asks once more, and never say what isn't asked about.
func (r reanchorRow) sinceBelow(ctx context.Context, d Domain, spec StreamSpec, log VerifiedReader, ends LogEnds,
	last, low uint64) (since, stored uint64, err error) {

	last = min(last, ends.Last)
	since, stored = last+1, last+1
	if after := max(low, ends.First, 1) - 1; low > 0 && last > after {
		err = walkBack(ctx, log, last, after, func(seq uint64, read loggedRecord) (bool, error) {
			if read.err == nil && !read.held {
				return false, nil
			}
			env, readErr := read.envelope(d, spec, seq, "whether it was written since")
			if readErr == nil && env.Gen >= r.opened {
				since = seq
			}
			if stored == seq+1 && read.storedAt.After(r.openerAt) {
				stored = seq
			}
			return false, readErr
		})
	}
	return since, stored, err
}

// heldPast is the first record past r's own, which a trim took, that r calls void and rows in generation gen hold, 0 for
// none. THEY READ IT BEFORE r WAS WRITTEN, so a log that has it past r's sequence is the one from before. The walk ends at
// a record of r's generation or a later one: what comes after it was written since.
func (r reanchorRow) heldPast(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader,
	ends LogEnds, gen uint32) (uint64, error) {

	if r.staleAfter == 0 {
		return 0, nil
	}
	t, err := newTables(d, spec)
	if err != nil {
		return 0, err
	}
	for seq := ends.First; seq <= ends.Last; seq++ {
		read := loggedRecord{}
		if read.subject, read.payload, read.storedAt, read.held, read.err = log.At(ctx, seq); read.err == nil && !read.held {
			continue
		}
		env, readErr := read.envelope(d, spec, seq, "whether these rows hold it")
		if readErr != nil || env.Gen >= r.opened {
			return 0, readErr
		}
		if frameworkRecord(env.Subject.Kind) || d.NodeGate(env) || !r.overtakes(env.Gen, seq) {
			continue
		}
		held, _, readErr := t.holdsLogged(ctx, db, env, logRecord{opID: env.OpID, seq: seq, storedAt: read.storedAt}, gen)
		if readErr != nil || held {
			return seq, readErr
		}
	}
	return 0, nil
}

// heldOf is what of m the log holds and rows that stand in generation gen do too: they went on without another record
// of that number, on the shorter log.
func (m missedRecords) heldOf(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader,
	ends LogEnds, gen uint32) (held missedRecords, err error) {

	for _, g := range m {
		last, after := min(g.To, ends.Last), max(g.From, ends.First, 1)-1
		if last <= after {
			continue
		}
		err = walkHeld(ctx, d, spec, db, log, last, after, gen, func(env Envelope, seq uint64) bool { return g.lacks(env.Gen, seq) },
			func(seq uint64) {
				held = append(held, MissedRecords{From: seq, To: seq})
			})
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(held, func(a, b MissedRecords) int { return cmp.Compare(a.From, b.From) })
	return held.joined(math.MaxUint64), nil
}

// missedOn is what of r.missed the log can hold: what was written since is another record ([reanchorRow.sinceBelow]).
func (r reanchorRow) missedOn(ctx context.Context, d Domain, spec StreamSpec, log VerifiedReader,
	ends LogEnds) (missedRecords, error) {

	if len(r.missed) == 0 {
		return nil, nil
	}
	last := r.missed[len(r.missed)-1].To
	since, _, err := r.sinceBelow(ctx, d, spec, log, ends, last, r.missed.first())
	if err != nil || since > min(last, ends.Last) {
		return r.missed, err
	}
	return r.missed.joined(since - 1), nil
}

// heldFrom is the first record of the log below r's own that r calls void and these rows hold: from there on the log is
// the one they were of before. r's own sequence where there is none.
func (r reanchorRow) heldFrom(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader,
	ends LogEnds, gen uint32) (uint64, error) {

	low := reanchorRows{r}.lackedLow()
	if low == 0 {
		return r.openerSeq, nil
	}
	from := r.openerSeq
	err := walkHeld(ctx, d, spec, db, log, min(r.openerSeq-1, ends.Last), max(low, ends.First, 1)-1, gen,
		func(env Envelope, seq uint64) bool { return r.overtakes(env.Gen, seq) }, func(seq uint64) { from = seq })
	return from, err
}

// walkHeld hands on, the last first, each record of log from last down to right above after that asks picks, that isn't a
// gate, and that rows which stand in generation gen hold.
func walkHeld(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader, last, after uint64, gen uint32,
	asks func(env Envelope, seq uint64) bool, holds func(seq uint64)) error {

	t, err := newTables(d, spec)
	if err != nil {
		return err
	}
	return walkBack(ctx, log, last, after, func(seq uint64, read loggedRecord) (bool, error) {
		env, readErr := read.envelope(d, spec, seq, "whether these rows hold it")
		if readErr != nil || frameworkRecord(env.Subject.Kind) || d.NodeGate(env) || !asks(env, seq) {
			return false, readErr
		}
		held, _, readErr := t.holdsLogged(ctx, db, env, logRecord{opID: env.OpID, seq: seq, storedAt: read.storedAt}, gen)
		if readErr == nil && held {
			holds(seq)
		}
		return false, readErr
	})
}

// endedBy is rows with each that ended without a word of it yet ended by generation gen.
func (rows reanchorRows) endedBy(gen uint32) reanchorRows {
	for i := range rows {
		if rows[i].ended.From > 0 && rows[i].ended.By == 0 {
			rows[i].ended.By = gen
		}
	}
	return rows
}

// VoidBehind is what the log holds past where a PASSED reanchor goes on, and a reanchor these rows stand after makes
// void, where a trim took that one's record. TWO KINDS, and by themselves they look alike: writes that were refused, and
// records of a log that was restored again, which never held that reanchor and where they were accepted.
type VoidBehind struct {
	// Opener is that reanchor's record, the newest where there are more.
	Opener Opener

	// Refused are those of a log that is shown to have held it ([openerWasOn]): their writers were told.
	Refused SkippedRecords

	// Before and Since are the others, stored before that reanchor and after it, and the operator is asked about both. THE
	// INSTANTS ONLY SAY WHICH IT WAS, and decide nothing: a broker's clock can go back.
	Before, Since SkippedRecords
}

// Newest is the newest record the operator is asked about, nil for none.
func (v VoidBehind) Newest() *TailRecord { return newerOf(v.Before.Newest, v.Since.Newest) }

// RefusedWrites is what [VoidBehind.Refused] says in the answer.
type RefusedWrites struct {
	// Opened is the generation the refusals go back to.
	Opened  uint32     `json:"opened"`
	Records int        `json:"records"`
	AtLeast bool       `json:"at_least,omitempty"`
	Writers []string   `json:"writers"`
	Newest  TailRecord `json:"newest"`
}

// refused is v.Refused as the answer names it, nil for none.
func (v VoidBehind) refused() *RefusedWrites {
	if v.Refused.Newest == nil {
		return nil
	}
	return &RefusedWrites{Opened: v.Opener.Generation, Records: v.Refused.Records, AtLeast: v.Refused.AtLeast,
		Writers: v.Refused.Writers, Newest: *v.Refused.Newest}
}

// Behind reads it of the log in describes, nothing for any other case. NOR WHERE THE LOG HOLDS THE RECORD of a newer
// reanchor of these rows: what lies behind an older one was decided there.
func Behind(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, db ReadEstate, log GenerationLog,
	in ReanchorInputs) (VoidBehind, error) {

	if which, _, err := in.Case(); err != nil || which != ReanchorPassed || !in.ClaimsIdentity {
		return VoidBehind{}, nil //nolint:nilerr // Case's refusal is reported by [PermitReanchor]
	}
	ends := LogEnds{First: in.FirstSeq, Last: in.LastSeq}
	_, own, _, err := reanchoredCheckpoint(ctx, db, spec.Name)
	if err == nil {
		own, err = own.standOn(ctx, d, spec, db, log, ends)
	}
	if err != nil {
		return VoidBehind{}, err
	}
	var trimmed reanchorRows
	for _, r := range own {
		onIt, holdsErr := HoldsRecord(ctx, log, r.openerSeq, r.openerAt)
		if holdsErr != nil {
			return VoidBehind{}, holdsErr
		}
		if onIt {
			break
		}
		if r.openerSeq > 0 && r.openerSeq < ends.First && r.ended.By == 0 {
			trimmed = append(trimmed, r)
		}
	}
	if len(trimmed) == 0 {
		return VoidBehind{}, nil
	}
	out := VoidBehind{Opener: trimmed[0].openerOf()}
	count := func(of func(time.Time) bool) (SkippedRecords, error) {
		return countSkipped(ctx, log, ends.Last, max(ends.First, 1)-1,
			func(_ context.Context, seq uint64, read loggedRecord) (*TailRecord, bool, error) {
				env, readErr := read.envelope(d, spec, seq, "whether it writes rows")
				if readErr != nil || frameworkRecord(env.Subject.Kind) || d.NodeGate(env) {
					return nil, false, readErr
				}
				if opener, _ := enc.GenerationSubject(env.Gen); read.subject == wireSubject(spec.SubjectPrefix, opener) {
					return nil, false, nil
				}
				if _, void := trimmed.voids(env.Gen, seq, false); !void || !of(read.storedAt) {
					return nil, false, nil
				}
				return tailRecordOf(env, seq, read), false, nil
			})
	}
	if out.Before, err = count(func(time.Time) bool { return true }); err != nil || out.Before.Newest == nil {
		return VoidBehind{}, err
	}
	shown, err := openerWasOn(ctx, log, in, out.Opener)
	if err != nil {
		return VoidBehind{}, err
	}
	if shown {
		out.Before, out.Refused = SkippedRecords{}, out.Before
		return out, nil
	}
	before := func(stored time.Time) bool { return !stored.After(out.Opener.StoredAt) }
	if out.Before, err = count(before); err == nil {
		out.Since, err = count(func(stored time.Time) bool { return !before(stored) })
	}
	return out, err
}

// openerWasOn is whether the log in describes held opener, which a trim took: whoever trimmed it stood there ([OpenedOn]),
// and it still begins with the record that this trim left. NO RECORD OF THAT GENERATION SHOWS IT: a node that stood there
// can write one onto the restored log before it looks at that again.
func openerWasOn(ctx context.Context, log LogReader, in ReanchorInputs, opener Opener) (bool, error) {
	trim := in.Trim
	if trim.Left != in.FirstSeq || trim.Opened.Seq != opener.Seq || !SameRecord(trim.Opened.StoredAt, opener.StoredAt) {
		return false, nil
	}
	return HoldsRecord(ctx, log, trim.Left, trim.LeftAt)
}

// OpenedOn is the record that opened the generation db's rows stand in, once they read it, zero for none, or where log
// no longer holds the record they are judged by: those may be of another history than it.
func OpenedOn(ctx context.Context, db ReadEstate, log LogReader, stream string) (Opener, error) {
	cp, rows, held, err := reanchoredCheckpoint(ctx, db, stream)
	if err != nil || !held {
		return Opener{}, err
	}
	for _, r := range rows {
		if r.opened != cp.At.Generation || r.openerSeq == 0 {
			continue
		}
		judged := cp.Judged()
		if ours, err := HoldsRecord(ctx, log, judged.At.Seq, judged.StoredAt); err != nil || !ours {
			return Opener{}, err
		}
		return r.openerOf(), nil
	}
	return Opener{}, nil
}

// behindSaid is refusal, which may be nil, and what of in.Behind the operator is asked about.
func (in ReanchorInputs) behindSaid(refusal error) error {
	newest, before, since := in.Behind.Newest(), in.Behind.Before, in.Behind.Since
	if newest == nil {
		return refusal
	}
	var said []string
	if before.Newest != nil {
		said = append(said, fmt.Sprintf("%s by %s stored before it, which had been accepted: a restore from a longer copy "+
			"brought them back", before.count(), words.And(before.Writers)))
	}
	if since.Newest != nil {
		said = append(said, fmt.Sprintf("%s by %s stored after it: refused if they were written while the log still held that "+
			"record, and accepted if it had been restored again by then", since.count(), words.And(since.Writers)))
	}
	return joined(refusal, fmt.Sprintf("generation %d of %s was opened at %d, and a trim removed that record. Behind it the log "+
		"holds records that no node in that generation applies, so this reanchor leaves them out: %s. Nothing on the log says "+
		"that it ever held the record at %d. The newest of them is %s, stored at %s. To keep them, this node needs rows that "+
		"hold them: another data node's snapshot, or a backup from before that reanchor. Otherwise re-run with the discard "+
		"flag, which gives them up for good", in.Behind.Opener.Generation, in.Stream, in.Behind.Opener.Seq,
		strings.Join(said, ", and "), in.Behind.Opener.Seq, *newest, newest.StoredAt.UTC().Format(time.RFC3339Nano)))
}
