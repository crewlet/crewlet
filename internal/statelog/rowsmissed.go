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
// the record of the generation those rows went another way in was trimmed too, so they can hold some.
type MissedRecords struct {
	From uint64 `json:"from"`
	To   uint64 `json:"to"`
	May  bool   `json:"may,omitempty"`
}

// missedRecords are such ranges, the lowest first, no two over the same record and none touching the next of its kind.
type missedRecords []MissedRecords

// holds is whether seq lies in one of them.
func (m missedRecords) holds(seq uint64) bool {
	return slices.ContainsFunc(m, func(g MissedRecords) bool { return seq >= g.From && seq <= g.To })
}

// with is m and more, none past last: a log cut at last gives the sequences after it out again.
func (m missedRecords) with(last uint64, more ...MissedRecords) missedRecords {
	all := slices.Concat(m, more)
	slices.SortFunc(all, func(a, b MissedRecords) int { return cmp.Compare(a.From, b.From) })
	sure := all.only(false, last)
	out := slices.Concat(sure, all.only(true, last).less(sure))
	slices.SortFunc(out, func(a, b MissedRecords) int { return cmp.Compare(a.From, b.From) })
	return out
}

// only is those of m of one kind up to last, joined where they meet.
func (m missedRecords) only(may bool, last uint64) (out missedRecords) {
	for _, g := range m {
		if g.To = min(g.To, last); g.May != may || g.From > g.To {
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

// less is m but for what other names too.
func (m missedRecords) less(other missedRecords) missedRecords {
	var out missedRecords
	for _, g := range m {
		for _, o := range other {
			if o.To < g.From || o.From > g.To {
				continue
			}
			if o.From > g.From {
				out = append(out, MissedRecords{From: g.From, To: o.From - 1, May: g.May})
			}
			g.From = o.To + 1
		}
		if g.From <= g.To {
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

// missed is what rows that stand after these went on without. THE NEWEST SAYS ALL OF IT, those before it included.
func (rows reanchorRows) missed() missedRecords {
	if len(rows) == 0 {
		return nil
	}
	return rows[0].missed
}

// without is what rows that stand after these went on without, and those that r re-anchored did not: what a trim had
// taken, and what a restored log's reanchor of theirs made void, unless r's rows went through that one too. What r's
// only MAY have gone on without they may have held, so it stays in.
func (rows reanchorRows) without(r ReanchoredRows) missedRecords {
	out := rows.missed()
	for _, own := range rows {
		if r.Held.Generation >= own.opened {
			break
		}
		if own.lacked > 0 {
			out = out.with(math.MaxUint64, MissedRecords{From: own.lacked, To: own.openerSeq - 1})
		}
	}
	return out.less(missedRecords(r.Missed).only(false, math.MaxUint64))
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
	if in.Followed != nil {
		gone = in.Followed.Gone // the rest of the plan's is what these rows lacked already
	}
	if gone == nil {
		return out
	}
	from := gone.From
	if in.Followed.mayHold(in) || in.Followed == nil && in.LackedBelow > 0 {
		// WHERE THESE ROWS WENT ANOTHER WAY is gone from the log, so up to what they had read they can hold some.
		from = max(from, in.Position+1)
		out = out.with(in.LastSeq, MissedRecords{From: gone.From, To: min(gone.To, in.Position), May: true})
	}
	return out.with(in.LastSeq, MissedRecords{From: from, To: gone.To})
}

// heldMissed is whether rows that stand after own and had read up to mine hold what those of f went on without.
func (f *Followed) heldMissed(own reanchorRows, mine HeldRecord, in ReanchorInputs) bool {
	return SameRecord(mine.StreamCreatedAt, in.StreamCreatedAt) &&
		slices.ContainsFunc(f.Rows[0].Missed, func(g MissedRecords) bool {
			return mine.Seq >= g.From && !own.missed().holds(g.From)
		})
}

// Regained is what the log holds again of the records that db's rows went on without, and that a reanchor from
// them makes void with nobody asked. NONE WHERE A GENERATION RECORD THAT SAYS SO still stands on the log: it was
// decided then, for every node.
func Regained(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log VerifiedReader, in ReanchorInputs) (
	SkippedRecords, error) {

	if in.Followed != nil {
		return in.Followed.Regained, nil // by the records of the generation these rows go on over
	}
	if !in.ClaimsIdentity || IdentityOf(in.KeyedTo, in.StreamCreatedAt, !in.KeyedTo.IsZero()) != StreamSame {
		return SkippedRecords{}, nil
	}
	_, own, _, err := reanchoredCheckpoint(ctx, db, spec.Name)
	if err != nil {
		return SkippedRecords{}, err
	}
	var said missedRecords
	for _, r := range own {
		onIt, holdsErr := HoldsRecord(ctx, log, r.openerSeq, r.openerAt)
		if holdsErr != nil {
			return SkippedRecords{}, holdsErr
		}
		if onIt {
			said = r.missed
			break
		}
	}
	return regained(ctx, d, spec, log, in, own, said)
}

// regained counts the records of the log that rows which stand after own went on without, but for those that said
// makes void already. What own's reanchors dropped for another reason isn't regained either.
func regained(ctx context.Context, d Domain, spec StreamSpec, log VerifiedReader, in ReanchorInputs, own reanchorRows,
	said missedRecords) (SkippedRecords, error) {

	out, dropped := SkippedRecords{}, slices.Clone(own)
	for i := range dropped {
		dropped[i].missed = nil
	}
	for _, g := range own.missed() {
		last, after := min(g.To, in.LastSeq), max(g.From, in.FirstSeq, 1)-1
		if last <= after {
			continue
		}
		found, err := countSkipped(ctx, log, last, after,
			func(_ context.Context, seq uint64, read loggedRecord) (*TailRecord, bool, error) {
				env, err := read.envelope(d, spec, seq, "whether it writes rows")
				if err != nil || said.holds(seq) || frameworkRecord(env.Subject.Kind) || d.NodeGate(env) {
					return nil, false, err
				}
				if _, void := dropped.voids(env.Gen, seq, false); void {
					return nil, false, nil
				}
				return tailRecordOf(env, seq, read), false, nil
			})
		out = out.with(found)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// regaining is refusal, which may be nil, and what the log holds again that these rows went on without: ONE FLAG
// ACCEPTS BOTH, so one refusal says both.
func (in ReanchorInputs) regaining(refusal error) error {
	lost := in.Regained
	if lost.Newest == nil {
		return refusal
	}
	return joined(refusal, fmt.Sprintf("%s holds %s by %s again that a trim had removed before this node's rows could read "+
		"them, and that a restore brought back. These rows go on without them, so this reanchor makes them void on every "+
		"node. The newest is %s, stored at %s. To keep them, stop this node, "+MoveAside+" and start it again: it reads the "+
		"log from its beginning, which gives up what only this node's rows hold. Otherwise re-run with the discard flag, "+
		"which gives them up for good", in.Stream, lost.count(), words.And(lost.Writers), *lost.Newest,
		lost.Newest.StoredAt.UTC().Format(time.RFC3339Nano)))
}
