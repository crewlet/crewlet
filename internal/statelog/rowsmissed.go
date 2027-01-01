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

// A trim takes the beginning of a log, and rows that a reanchor starts there go on without it. Those records are
// gone, so nothing is asked about them again, UNTIL A RESTORE BRINGS THEM BACK: then the log holds what these rows
// lack, below every record they ever read, and a node that reads it from its start holds more than they do under
// the same number. So the generation record says which they are ([ReanchoredRows.Missed]). They are void for every
// node of that generation, and a reanchor that makes them so asks first, by name ([Regained]).

// MissedRecords are records of a log, From to To, that rows went on without. May is where nothing says which of them:
// the record of the generation those rows went another way in was trimmed too, or others read further along a tail that a
// restore took ([reanchorRows.without]). In the first they hold the ones that generation Held, which they stood in, or an
// earlier one wrote, so THE RECORDS THEMSELVES SAY IT once a restore brings them back.
type MissedRecords struct {
	From uint64 `json:"from"`
	To   uint64 `json:"to"`
	May  bool   `json:"may,omitempty"`
	Held uint32 `json:"held,omitempty"`
}

// lacks is whether rows that went on without these lack the record at seq, which generation gen wrote.
func (g MissedRecords) lacks(gen uint32, seq uint64) bool {
	return seq >= g.From && seq <= g.To && (!g.May || gen > g.Held)
}

// covers is whether rows that went on without g lack all that o says of a record in both.
func (g MissedRecords) covers(o MissedRecords) bool {
	return !g.May || o.May && g.Held <= o.Held
}

// missedRecords are such ranges, the lowest first, no two over the same record and none touching the next of its kind.
type missedRecords []MissedRecords

// lacks is whether one of them does.
func (m missedRecords) lacks(gen uint32, seq uint64) bool {
	return slices.ContainsFunc(m, func(g MissedRecords) bool { return g.lacks(gen, seq) })
}

// with is m and more, none past last: a log cut at last gives the sequences after it out again. Of two over one
// record, the one that lacks more stays.
func (m missedRecords) with(last uint64, more ...MissedRecords) missedRecords {
	all := slices.Concat(m, more)
	slices.SortFunc(all, func(a, b MissedRecords) int {
		switch {
		case a.May != b.May && b.May:
			return -1
		case a.May != b.May:
			return 1
		}
		return cmp.Or(cmp.Compare(a.Held, b.Held), cmp.Compare(a.From, b.From))
	})
	var out missedRecords
	for len(all) > 0 {
		n := 1
		for n < len(all) && all[n].May == all[0].May && all[n].Held == all[0].Held {
			n++
		}
		out = append(out, all[:n].joined(last).less(out)...)
		slices.SortFunc(out, func(a, b MissedRecords) int { return cmp.Compare(a.From, b.From) })
		all = all[n:]
	}
	return out
}

// joined is m, which is of one kind and the lowest first, up to last and one range where they meet.
func (m missedRecords) joined(last uint64) (out missedRecords) {
	for _, g := range m {
		if g.To = min(g.To, last); g.From > g.To {
			continue
		}
		if i := len(out) - 1; i >= 0 && g.From <= out[i].To+1 {
			out[i].To = max(out[i].To, g.To)
			continue
		}
		out = append(out, g)
	}
	return out
}

// only is those of m that are certain, or those that may be, whichever generation says which.
func (m missedRecords) only(may bool) missedRecords {
	var out missedRecords
	for _, g := range m {
		if g.May == may {
			out = append(out, MissedRecords{From: g.From, To: g.To})
		}
	}
	return out.joined(math.MaxUint64)
}

// less is m but for what other names too.
func (m missedRecords) less(other missedRecords) missedRecords {
	var out missedRecords
	for _, g := range m {
		for _, o := range other {
			if o.To < g.From || o.From > g.To {
				continue
			}
			if o.From > g.From {
				out = append(out, MissedRecords{From: g.From, To: o.From - 1, May: g.May, Held: g.Held})
			}
			g.From = o.To + 1
		}
		if g.From <= g.To {
			out = append(out, g)
		}
	}
	return out
}

// first is where m begins, 0 for none.
func (m missedRecords) first() uint64 {
	if len(m) == 0 {
		return 0
	}
	return m[0].From
}

// past is m but for what lies at last or below.
func (m missedRecords) past(last uint64) missedRecords {
	var out missedRecords
	for _, g := range m {
		if g.From = max(g.From, last+1); g.From <= g.To {
			out = append(out, g)
		}
	}
	return out
}

// all is the one range from the first of them to the last, nil for none.
func (m missedRecords) all() *GoneRecords {
	if len(m) == 0 {
		return nil
	}
	return &GoneRecords{From: m[0].From, To: m[len(m)-1].To}
}

// String names each of them for a refusal.
func (m missedRecords) String() string {
	said := make([]string, 0, len(m))
	for _, g := range m {
		said = append(said, fmt.Sprintf("%d to %d", g.From, g.To))
	}
	return strings.Join(said, ", ")
}

// missed is what rows that stand after these went on without. THE NEWEST SAYS ALL OF IT, those before it included, as
// long as the log is of its history: a shorter copy cut the list ([reanchorRows.standOn]).
func (rows reanchorRows) missed() missedRecords {
	switch {
	case len(rows) == 0:
		return nil
	case rows[0].lacking != nil:
		return rows[0].lacking
	}
	return rows[0].missed
}

// withoutMissed is rows that say nothing of what they went on without: what they drop for another reason.
func (rows reanchorRows) withoutMissed() reanchorRows {
	rows = slices.Clone(rows)
	for i := range rows {
		rows[i].missed, rows[i].lacking = nil, nil
	}
	return rows
}

// without is what rows that stand after these went on without, and those that r re-anchored did not: what a trim had
// taken, and what a restored log's reanchor of theirs made void, unless r's rows went through that one too. What r's
// may have held stays in. OR BOTH READ THE TAIL THAT THE RESTORE TOOK, and lacked the same: what landed instead of it
// was stored after all of it, and below that reanchor's record.
func (rows reanchorRows) without(r ReanchoredRows) missedRecords {
	out := rows.missed()
	for _, own := range rows {
		if r.Held.Generation >= own.opened {
			break
		}
		if own.lacked == 0 || !r.Held.StoredAt.After(own.held.StoredAt) || r.Held.Seq >= own.openerSeq {
			continue
		}
		// PAST WHERE THESE HAD READ, r's stood further along that tail or on what landed since: nothing says which.
		to := own.openerSeq - 1
		if own.end > 0 {
			to = min(to, own.end-1)
		}
		out = out.with(math.MaxUint64, MissedRecords{From: own.lacked, To: to, May: r.Held.Seq > own.held.Seq})
	}
	var alone missedRecords
	for _, g := range out {
		alone = append(alone, missedRecords{g}.less(slices.DeleteFunc(slices.Clone(r.Missed),
			func(o MissedRecords) bool { return !o.covers(g) }))...)
	}
	return alone
}

// missing is what rows that stand after own go on without for good, once plan re-anchored them: what they lacked
// already, unless that was of a deleted log, what plan says is gone, and past its cursor what the rows of the
// generation they go on over lacked, which nobody there applies.
func missing(own reanchorRows, in ReanchorInputs, plan ReanchorPlan) missedRecords {
	var out missedRecords
	if IdentityOf(in.KeyedTo, in.StreamCreatedAt, !in.KeyedTo.IsZero()) == StreamSame {
		out = own.missed().with(in.LastSeq)
	}
	if plan.Opens {
		for _, g := range in.Followed.Rows[0].Missed {
			g.From = max(g.From, plan.Cursor+1)
			out = out.with(in.LastSeq, g)
		}
	}
	gone := plan.Gone
	switch { // the rest of the plan's is what these rows lacked already
	case in.Followed != nil:
		gone = in.Followed.Gone
	case in.Relost != nil:
		gone = in.neverRead()
	}
	if gone == nil {
		return out
	}
	from := gone.From
	if in.Followed.mayHold(in) || in.Followed == nil && in.LackedBelow > 0 {
		// WHERE THESE ROWS WENT ANOTHER WAY is gone from the log, so up to what they had read they can hold some.
		from = max(from, in.Position+1)
		out = out.with(in.LastSeq, MissedRecords{From: gone.From, To: min(gone.To, in.Position), May: true,
			Held: in.Generation})
	}
	return out.with(in.LastSeq, MissedRecords{From: from, To: gone.To})
}

// heldMissed is whether rows that stand after own and had read up to mine hold what those of f went on without.
func (f *Followed) heldMissed(own reanchorRows, mine HeldRecord, in ReanchorInputs) bool {
	return SameRecord(mine.StreamCreatedAt, in.StreamCreatedAt) &&
		slices.ContainsFunc(f.Rows[0].Missed, func(g MissedRecords) bool {
			return mine.Seq >= g.From && (!g.May || mine.Generation > g.Held) &&
				!slices.ContainsFunc(own.missed(), func(o MissedRecords) bool {
					return o.covers(g) && g.From >= o.From && g.From <= o.To
				})
		})
}

// RegainedRecords is what a log holds again ([Regained]): Back what was there before these rows went on without it, and Since
// what was written later by the log's clock, by a node that hadn't read of their generation.
type RegainedRecords struct{ Back, Since SkippedRecords }

// BroughtBack is what is asked about as brought back. A CLOCK ONLY CHOOSES THE WORDS: what was stored since is left to the
// question that names it as such, and is asked about here where none does.
func (in ReanchorInputs) BroughtBack() SkippedRecords {
	named, since := newerOf(in.Skipped.Newest, in.Unheld), in.Regained.Since
	if since.Newest == nil || named != nil && named.Seq >= since.Newest.Seq {
		return in.Regained.Back
	}
	return in.Regained.Back.with(since)
}

// Regained is what the log holds again of the records that a node's rows went on without, and that a reanchor from
// them makes void with nobody asked, and [ReanchorInputs.Relost]. NONE WHERE A GENERATION RECORD THAT SAYS SO still
// stands on the log: it was decided then, for every node.
func Regained(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log VerifiedReader,
	in ReanchorInputs) (RegainedRecords, *GoneRecords, error) {

	if in.Followed != nil {
		return in.Followed.Regained, nil, nil // by the records of the generation these rows go on over
	}
	if !in.ClaimsIdentity || IdentityOf(in.KeyedTo, in.StreamCreatedAt, !in.KeyedTo.IsZero()) != StreamSame {
		return RegainedRecords{}, nil, nil
	}
	stood, own, err := in.Reanchors.rows()
	if err != nil {
		return RegainedRecords{}, nil, err
	}
	var said missedRecords
	for _, r := range stood {
		onIt, holdsErr := HoldsRecord(ctx, log, r.openerSeq, r.openerAt)
		if holdsErr != nil {
			return RegainedRecords{}, nil, holdsErr
		}
		if onIt {
			said = r.missed
			break
		}
	}
	found, err := regained(ctx, d, spec, enc, log, in, own, said)
	return found, in.relost(own.missed().less(said)), err
}

// relost is what of missed, which these rows went on without, a restored log has lost again. ASKED ABOUT WITH WHAT ELSE
// IS, never alone: a node that read it in between stands after a generation record that these rows don't hold.
func (in ReanchorInputs) relost(missed missedRecords) *GoneRecords {
	if which, _, err := in.Case(); err != nil || which != ReanchorRestored && which != ReanchorRepeated {
		return nil
	}
	return missed.joined(max(in.FirstSeq, 1) - 1).all()
}

// regained counts the records of the log that rows which stand after own went on without, but for those that said
// makes void already. What own's reanchors dropped for another reason isn't regained either: given up, and restored again
// since, the record that gave it up is on the log, and where it isn't, [Behind] asks. Nor is a generation record, which wrote
// no row that anybody could lose. WHAT WAS WRITTEN SINCE own's NEWEST REANCHOR IS ANOTHER RECORD, apart from
// the others: a restored log gives the sequences past its end out again.
func regained(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log VerifiedReader, in ReanchorInputs,
	own reanchorRows, said missedRecords) (RegainedRecords, error) {

	out, dropped := RegainedRecords{}, own.withoutMissed()
	for _, g := range own.missed() {
		last, after := min(g.To, in.LastSeq), max(g.From, in.FirstSeq, 1)-1
		if last <= after {
			continue
		}
		since := SkippedRecords{}
		found, err := countSkipped(ctx, log, last, after,
			func(_ context.Context, seq uint64, read loggedRecord) (*TailRecord, bool, error) {
				env, err := read.envelope(d, spec, seq, "whether it writes rows")
				if err != nil || !g.lacks(env.Gen, seq) || said.lacks(env.Gen, seq) || frameworkRecord(env.Subject.Kind) || d.NodeGate(env) {
					return nil, false, err
				}
				if _, void := dropped.voids(env.Gen, seq, false); void {
					return nil, false, nil
				}
				if opener, _ := enc.GenerationSubject(env.Gen); read.subject == wireSubject(spec.SubjectPrefix, opener) {
					return nil, false, nil
				}
				rec := tailRecordOf(env, seq, read)
				if read.storedAt.After(own[0].openerAt) {
					since = since.with(SkippedRecords{Newest: rec, Records: 1, Writers: []string{rec.Writer}})
					return nil, false, nil
				}
				return rec, false, nil
			})
		out.Back, out.Since = out.Back.with(found), out.Since.with(since)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// regaining is refusal, which may be nil, and what the log holds again that these rows went on without, or has lost
// again: ONE FLAG ACCEPTS ALL OF IT, so one refusal says it.
func (in ReanchorInputs) regaining(refusal error) error {
	if lost := in.BroughtBack(); lost.Newest != nil {
		refusal = in.regainedSaid(refusal, lost)
	}
	if refusal == nil || in.Relost == nil {
		return refusal
	}
	return joined(refusal, fmt.Sprintf("this node's rows had gone on without records %d to %d of %s, which a trim took. "+
		"The restore can have brought them back, and a trim took them again since. Then what they wrote is lost too, and "+
		"nothing on the log names it any more", in.Relost.From, in.Relost.To, in.Stream))
}

// regainedSaid is refusal and lost, which the log holds again.
func (in ReanchorInputs) regainedSaid(refusal error, lost SkippedRecords) error {
	keep := ": it reads the log from its beginning, which gives up what only this node's rows hold"
	if in.FirstSeq > 1 {
		keep = fmt.Sprintf(", which gives up what only this node's rows hold. It takes the snapshot of a node that holds "+
			"them. If there's none, run this verb again: with the flags it names then, it goes on from the log's first "+
			"record, %d", in.FirstSeq)
	}
	keep += ". " + AsksOnce
	return joined(refusal, fmt.Sprintf("%s holds %s by %s again that a trim had removed before this node's rows could read "+
		"them, and that a restore brought back. These rows go on without them, so this reanchor makes them void on every "+
		"node. The newest is %s, stored at %s. To keep them, stop this node, "+MoveAside+" and start it again%s. Otherwise "+
		"re-run with the discard flag, which gives them up for good", in.Stream, lost.count(), words.And(lost.Writers),
		*lost.Newest, lost.Newest.StoredAt.UTC().Format(time.RFC3339Nano), keep))
}
