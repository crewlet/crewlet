package statelog

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// A reanchor's row speaks in sequences of the log as it was then: "void past this one". A restore from a LONGER copy
// gives those sequences back to the records they had before, which that reanchor never judged. So a row ends where the log
// shows that its generation record is gone, and the record of the next generation says so to every node. A restore can
// bring that log back too, and with it the row, and what was said there of the older ones.

// RowEnd is where a reanchor's row ends, by the record that opened generation By: from From on, its two rules by sequence
// judge nothing any more. From is 0 where that one found it to stand again. WHAT IT ABANDONED STAYS SO: that is said of
// generations, and the operator gave them up.
type RowEnd struct {
	From uint64 `json:"from,omitempty"`
	By   uint32 `json:"by"`
}

// rowEnds is each reanchor that moved where a row ends, the oldest first. ALL OF THEM, since the log that a later one
// found gone can be back, and then what the newest that is on it said counts again ([rowEnds.as]).
type rowEnds []RowEnd

// as is where the record that opened generation gen says that the row ends, 0 for one that stands.
func (e rowEnds) as(gen uint32) (from uint64) {
	for _, end := range e {
		if end.By <= gen {
			from = end.From
		}
	}
	return from
}

// over is whether r is over at seq ([RowEnd]).
func (r reanchorRow) over(seq uint64) bool { return r.end > 0 && seq >= r.end }

// overtakes is whether r made a record of generation gen at seq void by where it lies: past its generation record, or
// below that one where its rows went on without it.
func (r reanchorRow) overtakes(gen uint32, seq uint64) bool {
	return r.overtook(gen, seq) || r.missed.lacks(gen, seq) && seq < r.openerSeq && !r.ends(seq) && !r.over(seq)
}

// overtook is [reanchorRow.overtakes] without what a trim had taken of the log ([reanchorRow.missed]).
func (r reanchorRow) overtook(gen uint32, seq uint64) bool {
	return (r.staleAfter > 0 && seq > r.staleAfter && gen < r.opened || r.lacks(seq)) && !r.ends(seq) && !r.over(seq)
}

// gaveUp is whether r gave up the record of generation gen at seq, by either. What a trim had taken is [Regained]'s to ask
// about, so nobody hears of it twice.
func (r reanchorRow) gaveUp(gen uint32, seq uint64) bool {
	return r.abandoned(gen, seq) || r.overtook(gen, seq)
}

// gaveUp is the generation that the newest of rows opened which gave that record up, 0 for none.
func (rows reanchorRows) gaveUp(gen uint32, seq uint64) uint32 {
	for _, r := range rows {
		if r.gaveUp(gen, seq) {
			return r.opened
		}
	}
	return 0
}

// gaveUpWithin is what every record that r gave up ([reanchorRow.gaveUp]) lies past, and the last that can be one: none
// where that isn't further up.
func (r reanchorRow) gaveUpWithin() (past, to uint64) {
	to = math.MaxUint64
	if r.opened <= r.from+1 { // else a generation's records can lie anywhere
		switch lacked := r.lacked > 0; {
		case lacked && (r.staleAfter == 0 || r.lacked <= r.staleAfter):
			past = r.lacked - 1
		case r.staleAfter > 0:
			past = r.staleAfter
		default:
			return 0, 0
		}
		if r.staleAfter == 0 {
			to = r.openerSeq - 1
		}
		if r.end > 0 {
			to = min(to, r.end-1)
		}
	}
	return past, to
}

// standOn is rows with where each ends on the log in describes. THE NEWEST WHOSE RECORD THE LOG HOLDS, or held as the trim's
// row shows ([openerWasOn]), DECIDES ALONE: the newer ones are over, and the older ones end where it says. With none, each
// counts until it is over itself: another record is at its place, or the log ends below that. One whose record a trim took is
// undecided: what these rows hold ends it, it hides no older one, and what it leaves out is asked about ([Behind]). A NUMBER
// KNOWN ONLY BY A TRIM'S FLOOR IS AN UPPER BOUND, so its row is over only on a log that starts at record 1.
//
// WHAT A ROW THAT IS OVER SAID OF THE LOG GOES WITH IT: where an older one ends, or stops judging ([reanchorRows.bounded]).
// ITS LIST STAYS ([reanchorRow.missed]): that says what these rows lack, whichever log is there, less what they do hold.
//
// EACH ENDS WITH THE OLDER ONES AT THE LATEST, or where it found an older one's log parting from its own
// ([reanchorRows.partedBelow]). Another record at an older one's place counts for nothing under an undecided one.
func (rows reanchorRows) standOn(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader,
	in ReanchorInputs) (reanchorRows, error) {

	out, low := slices.Clone(rows), rows.lackedLow()
	stands, undecided, over := len(out), false, false
	var unsure []int // over only if an undecided newer one isn't of this log
	for i := range out {
		out[i].end, out[i].until, out[i].unsettled = 0, 0, true
		at, err := out[i].standsAt(ctx, d, spec, db, log, in, out[0].opened, low)
		if err != nil {
			return nil, err
		}
		if at.stands {
			stands = i
			break
		}
		if out[i].end = at.over; at.over > 0 && undecided && !at.held {
			unsure = append(unsure, i)
		}
		undecided = undecided || at.over == 0
	}
	if stands == len(out) {
		for _, i := range unsure {
			out[i].end = 0
		}
	}
	ends, from := LogEnds{First: in.FirstSeq, Last: in.LastSeq}, uint64(math.MaxUint64)
	for i := stands - 1; i >= 0; i-- {
		if out[i].end == 0 {
			continue
		}
		from, over = min(from, out[i].end, out.partedBelow(i, stands)), true
		if out[i].openerSeq >= ends.First {
			out[i].end = from
		}
	}
	if stands < len(out) {
		over = out.besides(stands, ends.First) || over
	}
	if out = out.bounded(); !over {
		return out, nil
	}
	var missed missedRecords
	for _, r := range out[:min(stands+1, len(out))] {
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

// JudgedReanchors is the reanchors that a node's rows stand after, judged by a log ([JudgeReanchors]).
type JudgedReanchors struct {
	judged bool

	// stood is as the rows say it, own with where each ends on that log.
	stood, own reanchorRows

	// evicted is each eviction that the rows hold, readmitted since or not.
	evicted []EvictionRow
}

// JudgeReanchors judges those of db's rows by the log in describes, which has to say what a trim took of it. ONCE FOR ALL
// THAT A STATUS SHOWS ([ReanchorInputs.Reanchors]): it can walk the log, so its caller bounds the time.
func JudgeReanchors(ctx context.Context, d Domain, spec StreamSpec, db store.ReplicatedReader, log VerifiedReader,
	in ReanchorInputs) (JudgedReanchors, error) {

	_, stood, _, err := reanchoredCheckpoint(ctx, db, spec.Name)
	if err != nil {
		return JudgedReanchors{}, err
	}
	var evicted []EvictionRow
	if lister, lists := d.(evictionLister); lists {
		if evicted, err = lister.Evictions(ctx, db); err != nil {
			return JudgedReanchors{}, err
		}
	}
	own, err := stood.standOn(ctx, d, spec, db, log, in)
	return JudgedReanchors{judged: err == nil, stood: stood, own: own, evicted: evicted}, err
}

// rows is both, and an error where nobody judged them: taken as standing, they would hide what a restore brought back.
func (j JudgedReanchors) rows() (stood, own reanchorRows, err error) {
	if !j.judged {
		return nil, nil, errors.New("statelog: the reanchors of these rows weren't judged by the log first")
	}
	return j.stood, slices.Clone(j.own), nil
}

// partedBelow is where the row at i says that its log parted from that of an older one, up to the one at stands, the lowest
// of these. This log is of such a one's, or parts from it where that ends now, so from there on it isn't of i's. AN
// UNDECIDED ONE SAYS NOTHING HERE: this log may be i's own as well.
func (rows reanchorRows) partedBelow(i, stands int) uint64 {
	from := uint64(math.MaxUint64)
	for j := i + 1; j < len(rows) && j <= stands; j++ {
		if said := rows[j].ended.as(rows[i].opened); said > 0 && (j == stands || rows[j].end > 0) {
			from = min(from, said)
		}
	}
	return from
}

// besides ends the others by the one at stands, which a log that begins at first is of, and is whether it ended a newer one:
// a newer one's record would lie past that one's, so where a trim took it from a log that holds that one, or whose
// trimmer still stood there, it was another log's. The older ones end where that one said.
func (rows reanchorRows) besides(stands int, first uint64) (over bool) {
	stood := rows[stands]
	for i, r := range rows[:stands] {
		if r.end == 0 && r.openerSeq > 0 && (r.openerSeq <= stood.openerSeq || stood.openerSeq < first) {
			rows[i].end, rows[i].unsettled, over = min(r.openerSeq, first), false, true
		}
	}
	for i := stands + 1; i < len(rows); i++ {
		rows[i].end = rows[i].ended.as(stood.opened)
	}
	return over
}

// lackedLow is the first record that any of rows says its own went on without, 0 for none. A ROW THAT LACKED NONE NAMES
// ITS OWN RECORD, which is none of them: it would have every record from there on read.
func (rows reanchorRows) lackedLow() (low uint64) {
	for _, r := range rows {
		lacked := r.lacked
		if lacked >= r.openerSeq {
			lacked = 0
		}
		for _, from := range []uint64{lacked, r.missed.first()} {
			if from > 0 && (low == 0 || from < low) {
				low = from
			}
		}
	}
	return low
}

// rowStanding is what a log shows of a row: that it stands, that it is over from a record on, held where these rows hold
// what it calls void, or neither.
type rowStanding struct {
	stands, held bool
	over         uint64
}

// standsAt is that of r, whatever a reanchor said of its end, by the log in describes and rows that stand in generation
// gen. low is where to look down to ([reanchorRows.lackedLow]).
func (r reanchorRow) standsAt(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader,
	in ReanchorInputs, gen uint32, low uint64) (rowStanding, error) {

	ends := LogEnds{First: in.FirstSeq, Last: in.LastSeq}
	switch {
	case r.openerSeq == 0:
		return rowStanding{}, nil
	case r.openerSeq < ends.First, r.openerAt.IsZero():
		if shown, err := openerWasOn(ctx, log, in, r.openerOf()); err != nil || shown {
			return rowStanding{stands: shown}, err
		}
		return r.judgedPast(ctx, d, spec, db, log, ends, gen)
	case r.openerSeq <= ends.Last:
		_, _, at, ok, err := log.At(ctx, r.openerSeq)
		switch {
		case err != nil:
			return rowStanding{}, fmt.Errorf("statelog: read whether %s still holds the record that opened generation %d, at %d: %w",
				spec.Name, r.opened, r.openerSeq, err)
		case !ok:
			return rowStanding{over: r.ended.as(math.MaxUint32)}, nil // a hole shows neither, so what was said last holds
		case SameRecord(at, r.openerAt):
			return rowStanding{stands: true}, nil
		}
	}
	// ONE THAT r CALLS VOID AND THESE ROWS HOLD: from there on the log is the one they were of before.
	from, own := r.openerSeq, reanchorRows{r}.lackedLow()
	since, stored, err := r.sinceBelow(ctx, d, spec, log, ends, r.openerSeq-1, low, func(env Envelope, seq uint64, at time.Time) error {
		if own == 0 || seq < own || !r.overtakes(env.Gen, seq) {
			return nil
		}
		held, heldErr := rowsHoldOf(ctx, d, spec, db, env, seq, at, gen)
		if held {
			from = seq
		}
		return heldErr
	})
	return rowStanding{over: min(from, since, stored), held: from < r.openerSeq}, err
}

// sinceBelow is the first record from low up to last that can't have been there when r was opened, BY ITS GENERATION: r's
// or a later one. The log was cut below it and written to again. The one after last, or after the log's end, for none.
//
// stored is the first of those right up to last that were stored after r's record, which a clock says that can go back
// with another leader. IT MAY ONLY END r THE SOONER, which asks once more, and never say what isn't asked about. also gets
// each record on the way, and is nil for nothing: the walk is long, so it's done once.
func (r reanchorRow) sinceBelow(ctx context.Context, d Domain, spec StreamSpec, log VerifiedReader, ends LogEnds,
	last, low uint64, also func(env Envelope, seq uint64, storedAt time.Time) error) (since, stored uint64, err error) {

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
			if readErr == nil && also != nil {
				readErr = also(env, seq, read.storedAt)
			}
			return false, readErr
		})
	}
	return since, stored, err
}

// judgedPast is what a log shows of r where a trim took its record: r is over from the first record past its own on that r
// calls void and rows in generation gen hold. THEY READ IT BEFORE r WAS WRITTEN, so a log that has it past r's sequence is
// the one from before. The walk ends at a record of r's generation or a later one: what comes after it was written since.
// NOT WHERE r HAD ENDED once, since these rows took what was written behind it from then on.
//
// OR THE LOG IS WHOLE AGAIN, and r is one that no record names, whose number is an upper bound: up to there the log holds a
// record of its generation or a later one, or r isn't of it.
func (r reanchorRow) judgedPast(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader,
	ends LogEnds, gen uint32) (rowStanding, error) {

	if r.staleAfter == 0 {
		return rowStanding{}, nil
	}
	since := uint64(math.MaxUint64) // the first record of its generation or a later one
	for seq := ends.First; seq <= ends.Last; seq++ {
		read := loggedRecord{}
		if read.subject, read.payload, read.storedAt, read.held, read.err = log.At(ctx, seq); read.err == nil && !read.held {
			continue
		}
		env, readErr := read.envelope(d, spec, seq, "whether these rows hold it")
		if readErr != nil {
			return rowStanding{}, readErr
		}
		if env.Gen >= r.opened {
			if since = min(since, seq); len(r.ended) == 0 {
				break
			}
		}
		if !r.overtakes(env.Gen, seq) {
			continue
		}
		held, readErr := rowsHoldOf(ctx, d, spec, db, env, seq, read.storedAt, gen)
		if readErr != nil || held {
			return rowStanding{over: seq, held: held}, readErr
		}
	}
	if r.openerAt.IsZero() && ends.First <= 1 && since > r.openerSeq {
		return rowStanding{over: r.openerSeq}, nil
	}
	return rowStanding{}, nil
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
	since, _, err := r.sinceBelow(ctx, d, spec, log, ends, last, r.missed.first(), nil)
	if err != nil || since > min(last, ends.Last) {
		return r.missed, err
	}
	return r.missed.joined(since - 1), nil
}

// rowsHoldOf is whether rows that stand in generation gen hold the record env is of, and never for a gate.
func rowsHoldOf(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, env Envelope, seq uint64, storedAt time.Time,
	gen uint32) (bool, error) {

	if frameworkRecord(env.Subject.Kind) || d.NodeGate(env) {
		return false, nil
	}
	t, err := newTables(d, spec)
	if err != nil {
		return false, err
	}
	held, _, err := t.holdsLogged(ctx, db, env, logRecord{opID: env.OpID, seq: seq, storedAt: storedAt}, gen)
	return held, err
}

// walkHeld hands on, the last first, each record of log from last down to right above after that asks picks, that isn't a
// gate, and that rows which stand in generation gen hold.
func walkHeld(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader, last, after uint64, gen uint32,
	asks func(env Envelope, seq uint64) bool, holds func(seq uint64)) error {

	return walkBack(ctx, log, last, after, func(seq uint64, read loggedRecord) (bool, error) {
		env, readErr := read.envelope(d, spec, seq, "whether these rows hold it")
		if readErr != nil || !asks(env, seq) {
			return false, readErr
		}
		held, readErr := rowsHoldOf(ctx, d, spec, db, env, seq, read.storedAt, gen)
		if readErr == nil && held {
			holds(seq)
		}
		return false, readErr
	})
}

// endedBy is rows with what generation gen says of where each ends, where that isn't what was said last.
func (rows reanchorRows) endedBy(gen uint32) reanchorRows {
	for i, r := range rows {
		if r.end != r.ended.as(math.MaxUint32) {
			rows[i].ended = append(slices.Clone(r.ended), RowEnd{From: r.end, By: gen})
		}
	}
	return rows
}

// VoidBehind is what the log holds that a reanchor these rows stand after makes void, where a trim took that one's record.
// TWO KINDS, and by themselves they look alike: writes that were refused, and records of a log that was restored again,
// which never held that reanchor and where they were accepted.
type VoidBehind struct {
	// Opener is that reanchor's record, the newest where there are more.
	Opener Opener

	// Refused are those of a log that is shown to have held it ([openerWasOn]): their writers were told.
	Refused SkippedRecords

	// Before and Since are the others, stored before that reanchor and after it, and the operator is asked about both. THE
	// INSTANTS ONLY SAY WHICH IT WAS, and decide nothing: a broker's clock can go back.
	Before, Since SkippedRecords

	// GivenUp are what a reanchor gave up that is over on this log ([RowEnd]), the generations it abandoned and what its
	// rows went on without, and GivenUpBy the generation it opened: the newest where there are more, and GivenUpFrom the
	// oldest. That was decided with another log at hand.
	GivenUp                SkippedRecords
	GivenUpBy, GivenUpFrom uint32

	// Evicted are of writers whom these rows hold evicted, and nothing shows that they were when they wrote them
	// ([evictedWriters.drops]).
	Evicted SkippedRecords

	// Lacked are those at or below where these rows stand that they don't hold, in the REPEATED case, which goes on after
	// that place ([lackedUpTo]): their own history went another way below it. Unsure is the instant before which their
	// ledger may have lost names, where one of those is as old, zero for none: they may hold it after all.
	Lacked SkippedRecords
	Unsure time.Time
}

// Newest is the newest record the operator is asked about, nil for none.
func (v VoidBehind) Newest() *TailRecord {
	return newerOf(newerOf(newerOf(v.Before.Newest, v.Since.Newest), newerOf(v.GivenUp.Newest, v.Evicted.Newest)),
		v.Lacked.Newest)
}

// RefusedWrites is what [VoidBehind.Refused] says in the answer.
type RefusedWrites struct {
	// Opened is the generation the refusals go back to.
	Opened  uint32     `json:"opened"`
	Records int        `json:"records"`
	AtLeast bool       `json:"at_least"`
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

// Behind reads it of the log in describes, where these rows stand on that or did before a restore. NOR WHERE THE LOG HOLDS
// THE RECORD of a newer reanchor of these rows: what lies behind an older one was decided there, and what the newer one
// makes void was refused by whoever read it, or asked about then, whatever a later one that is over gave up as well. ONE WHOSE
// PLACE IS STILL ON THE LOG COUNTS TOO where nothing ends it: it leaves out what it calls void. Nodes that went past the newer
// one can have kept such a record, and nothing here says so.
//
// WHAT ITS WRITER IS SHOWN TO HAVE WRITTEN ONCE IT WAS EVICTED ([evictedWriters]) nobody accepted, so none of it is named.
func Behind(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, db ReadEstate, log StandingLog,
	in ReanchorInputs) (VoidBehind, error) {

	which, _, err := in.Case()
	if err != nil || !in.ClaimsIdentity || which != ReanchorPassed && which != ReanchorRestored && which != ReanchorRepeated {
		return VoidBehind{}, nil //nolint:nilerr // Case's refusal is reported by [PermitReanchor]
	}
	ends := LogEnds{First: in.FirstSeq, Last: in.LastSeq}
	_, own, err := in.Reanchors.rows()
	if err != nil {
		return VoidBehind{}, err
	}
	var trimmed, over, stands reanchorRows
	for i, r := range own {
		onIt, holdsErr := HoldsRecord(ctx, log, r.openerSeq, r.openerAt)
		if holdsErr != nil {
			return VoidBehind{}, holdsErr
		}
		if onIt {
			stands = own[i:]
			break
		}
		if r.openerSeq > 0 && (r.end == 0 || r.unsettled && r.openerSeq < ends.First) {
			trimmed = append(trimmed, r)
		} else if r.end > 0 {
			if past, to := r.gaveUpWithin(); to > past {
				over = append(over, r)
			}
		}
	}
	wrote, err := evictedWritersOf(ctx, d, spec, log, in, own)
	if err != nil {
		return VoidBehind{}, err
	}
	// ONE THAT IS REPEATED ASKS TOO: the log can hold more by now than when it was asked first.
	reads := which != ReanchorRestored && len(wrote.since) > 0
	missed := own.missed()
	// unasked is whether nobody is asked about a record at all, and otherAsks whether another sentence than the one on
	// what these rows lack does, or [Regained] on what these went on without: what a reanchor of theirs made void besides is
	// of those that are over or trimmed.
	unasked := func(env Envelope, seq uint64, subject string) bool {
		opener, _ := enc.GenerationSubject(env.Gen)
		if frameworkRecord(env.Subject.Kind) || d.NodeGate(env) || subject == wireSubject(spec.SubjectPrefix, opener) ||
			wrote.refused(env, seq) {
			return true
		}
		_, decided := stands.voids(env.Gen, seq, false)
		return decided
	}
	otherAsks := func(env Envelope, seq uint64) bool {
		_, trims := trimmed.voids(env.Gen, seq, false)
		return trims || over.gaveUp(env.Gen, seq) > 0 || reads && env.Gen <= in.Generation && wrote.drops(env, seq) ||
			missed.lacks(env.Gen, seq)
	}
	var out VoidBehind
	lacked := uint64(0)
	if which == ReanchorRepeated {
		if lacked, out.Unsure, err = lackedUpTo(ctx, d, spec, db, log, in, func(env Envelope, seq uint64, subject string) bool {
			return !unasked(env, seq, subject) && !otherAsks(env, seq)
		}); err != nil {
			return VoidBehind{}, err
		}
	}
	if len(trimmed)+len(over) == 0 && len(wrote.since) == 0 && lacked == 0 {
		return VoidBehind{}, nil
	}
	var kinds []*SkippedRecords
	shown := false
	if len(over) > 0 {
		kinds = append(kinds, &out.GivenUp)
	}
	if len(trimmed) > 0 {
		out.Opener = trimmed[0].openerOf()
		if shown, err = openerWasOn(ctx, log, in, out.Opener); err != nil {
			return VoidBehind{}, err
		}
		if shown {
			kinds = append(kinds, &out.Refused)
		} else {
			kinds = append(kinds, &out.Before, &out.Since)
		}
	}
	if reads {
		kinds = append(kinds, &out.Evicted)
	}
	last, after := behindWithin(over, trimmed, reads, ends)
	if lacked > 0 {
		kinds = append(kinds, &out.Lacked)
		last, after = max(last, min(in.Position, ends.Last)), min(after, lacked-1)
	}
	// ONE WALK FOR ALL OF THEM: each reads every record back, and a status has no time for more.
	err = walkBack(ctx, log, last, after, func(seq uint64, read loggedRecord) (bool, error) {
		env, readErr := read.envelope(d, spec, seq, "whether it writes rows")
		if readErr != nil {
			return true, readErr
		}
		if unasked(env, seq, read.subject) {
			return false, nil
		}
		var of *SkippedRecords
		if _, void := trimmed.voids(env.Gen, seq, false); void {
			switch {
			case shown:
				of = &out.Refused
			case read.storedAt.After(out.Opener.StoredAt):
				of = &out.Since
			default:
				of = &out.Before
			}
		} else if by := over.gaveUp(env.Gen, seq); by > 0 {
			of, out.GivenUpBy, out.GivenUpFrom = &out.GivenUp, max(out.GivenUpBy, by), min(cmp.Or(out.GivenUpFrom, by), by)
		} else if reads && env.Gen <= in.Generation && wrote.drops(env, seq) {
			of = &out.Evicted
		} else if lacked > 0 && seq >= lacked && seq <= in.Position && !otherAsks(env, seq) {
			of = &out.Lacked
		}
		if of != nil {
			of.adds(tailRecordOf(env, seq, read))
		}
		return !slices.ContainsFunc(kinds, func(k *SkippedRecords) bool { return !k.enough(seq) }), nil
	})
	for _, k := range kinds {
		k.AtLeast = k.AtLeast || err != nil
	}
	return out, err
}

// lackedUpTo is the lowest record of the log, up to where the rows of in stand, that asks names and that they don't hold, 0
// for none, and the instant before which their ledger may have lost names, where one from there on is as old. BACK TO THE
// FIRST THEY ARE SHOWN TO HOLD: whoever goes on after a place that a reanchor set, and read nothing there, can have gone
// another way below it. Doubt asks here, unlike in [lackedFrom], since the answer applies nothing.
//
// OR TO THE PLACE WHERE A COUNT OF THEM IS THROUGH ([skippedCounted]), which it answers then: each costs reads of the rows,
// and a walk that outlasts its caller would refuse the reanchor at every try.
func lackedUpTo(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader, in ReanchorInputs,
	asks func(env Envelope, seq uint64, subject string) bool) (lacked uint64, unsure time.Time, err error) {

	t, err := newTables(d, spec)
	if err != nil {
		return 0, time.Time{}, err
	}
	newest := uint64(0)
	err = walkBack(ctx, log, min(in.Position, in.LastSeq), max(in.FirstSeq, 1)-1, func(seq uint64, read loggedRecord) (bool, error) {
		env, readErr := read.envelope(d, spec, seq, "whether it writes rows")
		if readErr != nil {
			return true, readErr
		}
		if newest > 0 && newest-seq > skippedCounted {
			lacked = seq
			return true, nil
		}
		if !asks(env, seq, read.subject) {
			return false, nil
		}
		held, lostBefore, readErr := t.holdsLogged(ctx, db, env, logRecord{opID: env.OpID, seq: seq, storedAt: read.storedAt},
			in.Generation)
		if readErr == nil && !held {
			held, readErr = t.hasConsumed(ctx, db, in.Generation, seq, read.storedAt)
		}
		if readErr != nil || held {
			return true, readErr
		}
		if lacked, newest = seq, max(newest, seq); !lostBefore.IsZero() {
			unsure = lostBefore
		}
		return false, nil
	})
	return lacked, unsure, err
}

// behindWithin is from where down to right above where [Behind] reads a log that ends as ends say: all of it where a trim took
// the record of one of trimmed, or where it looks for what evicted nodes wrote too (reads), and else no more than what those
// of over gave up lies in, since a log can be long.
func behindWithin(over, trimmed reanchorRows, reads bool, ends LogEnds) (last, after uint64) {
	first := max(ends.First, 1) - 1
	if len(trimmed) > 0 || reads {
		return ends.Last, first
	}
	after = ends.Last
	for _, r := range over {
		past, to := r.gaveUpWithin()
		last, after = max(last, to), min(after, past)
	}
	return min(last, ends.Last), max(after, first)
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
	refusal = in.lackedSaid(in.evictedSaid(in.givenUpSaid(refusal)))
	before, since := in.Behind.Before, in.Behind.Since
	newest := newerOf(before.Newest, since.Newest)
	if newest == nil {
		return refusal
	}
	var said []words.Said
	if before.Newest != nil {
		said = append(said, words.Said(fmt.Sprintf("%s by %s stored before it, which had been accepted if a restore "+
			"from a longer copy brought them back", before.count(), words.And(before.Writers))))
	}
	if since.Newest != nil {
		said = append(said, words.Said(fmt.Sprintf("%s by %s stored after it: refused if they were written while the log still held that "+
			"record, and accepted if it had been restored again by then", since.count(), words.And(since.Writers))))
	}
	opened, gone := fmt.Sprintf("at %d", in.Behind.Opener.Seq), "a trim removed that record"
	switch {
	case in.Behind.Opener.StoredAt.IsZero(): // no record names it, so its number and instant are a trim's bound
		opened += " or before"
		said = []words.Said{words.Said(fmt.Sprintf("%s by %s, accepted unless they were written while the log still held that record",
			since.count(), words.And(since.Writers)))}
	case in.Behind.Opener.Seq >= in.FirstSeq:
		gone = "the log holds another record there now"
	}
	doubt := ""
	if out := in.saidEvicted(slices.Concat(before.Writers, since.Writers)); len(out) > 0 {
		who := "that node"
		if len(out) > 1 {
			who = "those nodes"
		}
		doubt = fmt.Sprintf(" This node's rows hold %s evicted, so what %s wrote may have been refused instead.", words.And(out), who)
	}
	return joined(refusal, fmt.Sprintf("generation %d of %s was opened %s, and %s. Behind it the log "+
		"holds records that no node in that generation applies, so this reanchor leaves them out: %s.%s Nothing on the log says "+
		"that it ever held that record. The newest of them is %s, stored at %s. %s", in.Behind.Opener.Generation, in.Stream,
		opened, gone, words.And(said), doubt, *newest, newest.StoredAt.UTC().Format(time.RFC3339Nano),
		in.orKeep("a backup from before that reanchor")))
}

// evictedSaid is refusal, which may be nil, and what the log holds of writers that these rows hold evicted, where nothing on it
// shows that they were when they wrote it.
func (in ReanchorInputs) evictedSaid(refusal error) error {
	back := in.Behind.Evicted
	if back.Newest == nil {
		return refusal
	}
	writers, they := in.saidEvicted(back.Writers), "the writer was"
	if len(writers) > 1 {
		they = "each writer was"
	}
	return joined(refusal, fmt.Sprintf("%s holds %s that this node's rows lack, by %s. No node that goes on from these rows "+
		"applies what a node wrote that they hold evicted, so this reanchor leaves them out. Nothing on the log proves that %s "+
		"evicted by then, so they may have been accepted: before that eviction, after a readmission that "+
		"a trim took, or on a log that never held the eviction. The newest is %s, stored at %s. %s", in.Stream, back.count(),
		words.And(writers), they, *back.Newest, back.Newest.StoredAt.UTC().Format(time.RFC3339Nano),
		in.orKeep("a backup")))
}

// lackedSaid is refusal, which may be nil, and what the log holds at or below where these rows stand that they don't.
func (in ReanchorInputs) lackedSaid(refusal error) error {
	lacked := in.Behind.Lacked
	if lacked.Newest == nil {
		return refusal
	}
	unsure := ""
	if at := in.Behind.Unsure; !at.IsZero() {
		unsure = fmt.Sprintf(" This node's operation ledger may have lost names from before %s, and some of these are as old, "+
			"so its rows may hold those after all.", at.UTC().Format(time.RFC3339Nano))
	}
	return joined(refusal, fmt.Sprintf("%s holds %s by %s that this node's rows lack, up to record %d, after which this "+
		"reanchor goes on. So these rows never read them. The newest is %s, stored at %s.%s %s", in.Stream, lacked.count(),
		words.And(lacked.Writers), in.Position, *lacked.Newest, lacked.Newest.StoredAt.UTC().Format(time.RFC3339Nano), unsure,
		in.orKeep("a backup")))
}

// saidEvicted is those of nodes that these rows hold evicted, each once and with since when.
func (in ReanchorInputs) saidEvicted(nodes []string) (said []words.Said) {
	since := in.evictedSince()
	for _, node := range eachOnce(nil, nodes) {
		if at, evicted := since[node]; evicted {
			said = append(said, words.Said(fmt.Sprintf("%q (evicted at %s)", node, at.UTC().Format(time.RFC3339Nano))))
		}
	}
	return said
}

// givenUpSaid is refusal, which may be nil, and what a restore brought back of what was given up.
func (in ReanchorInputs) givenUpSaid(refusal error) error {
	back, by := in.Behind.GivenUp, in.Behind.GivenUpBy
	if back.Newest == nil {
		return refusal
	}
	when, no := fmt.Sprintf("generation %d was opened", by), "that one"
	if first := in.Behind.GivenUpFrom; first < by {
		when, no = fmt.Sprintf("generation %d, or one before it down to %d, was opened", by, first), "it"
	}
	return joined(refusal, fmt.Sprintf("%s holds %s by %s given up when %s, and "+
		"shows no record of %s: a restore took that record, or brought these back. No node that went on over "+
		"generation %d applies them, so this reanchor leaves them out. The newest is %s, stored at %s. %s", in.Stream,
		back.count(), words.And(back.Writers), when, no, by, *back.Newest, back.Newest.StoredAt.UTC().Format(time.RFC3339Nano),
		in.orKeep(fmt.Sprintf("a backup from before generation %d was opened", in.Behind.GivenUpFrom))))
}

// orKeep is how records are kept that a reanchor leaves out, and which flag gives them up. THE LOG ITSELF FIRST, while it
// holds its beginning: a node without rows reads it from there, and needs nobody. Past a trim it takes rows that hold them,
// NEVER OVER ROWS OF A LATER GENERATION, nor those of a node that is evicted.
func (in ReanchorInputs) orKeep(backup string) string {
	const costs = ", which gives up what only this node's rows hold. " + AsksOnce + ". "
	way := "To keep them, stop this node, " + MoveAside + " and start it again: it reads the log from its beginning" + costs
	if in.FirstSeq > 1 {
		way = "To keep them, this node needs rows that hold them. If another data node that isn't evicted has them and runs, " +
			"stop this node, " + MoveAside + " and start it again: it takes that node's snapshot" + costs
	}
	return way + "Or put " + backup + " back that has them. Otherwise re-run with the discard flag, which gives them up for good"
}
