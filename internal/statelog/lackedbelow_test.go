package statelog_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// countedEstate is how often the rows were read.
type countedEstate struct {
	statelog.ReadEstate
	reads *int
}

func (e countedEstate) Read(ctx context.Context, fn func(*sql.Tx) error) error {
	*e.reads++
	return e.ReadEstate.Read(ctx, fn)
}

// A COUNT OF WHAT ROWS LACK BELOW THEIR PLACE STOPS SOMEWHERE, and says so: each record costs reads of the rows, and a walk
// that took as long as such a stretch would refuse the reanchor at every try. It goes by the newest one that they lack,
// not by where the walk began, or what nobody is asked about would hide those below it. A LEDGER THAT MAY HAVE LOST NAMES is
// said with the count where one that was seen is as old, and not for those below the place where it stopped.
//
// Mutations: walk on to the first record they hold; stop at the number of records walked; call a count that stopped the
// whole, in the sentence too; say the ledger's doubt of none that was seen, or not say it beside such a count.
func TestACountOfWhatRowsLackBelowTheirPlaceStopsSomewhere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lacked, gates int // gates stand on top of them
		lost          int // how many of them, from the first, are older than the instant before which the ledger may have lost names
		records       int
		atLeast       bool
		unsure        bool
		reads         int
	}{
		"few enough to count":         {lacked: 1500, records: 1500, reads: 3000},
		"more than are counted":       {lacked: 5000, records: 2001, atLeast: true, reads: 4002},
		"some seen are as old":        {lacked: 5000, lost: 4000, records: 2001, atLeast: true, unsure: true, reads: 4002},
		"only some below are as old":  {lacked: 5000, lost: 2000, records: 2001, atLeast: true, reads: 4002},
		"below what nobody asks over": {lacked: 3, gates: 2500, records: 3, reads: 6},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReanchorFixture(t)
			holdRecord(t, f.estate, 1, "op-of-another-history")
			from := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			if tc.lost > 0 {
				markLedgerLost(t, f.estate, from.Add(time.Duration(tc.lost)*time.Second))
			}
			for i := range tc.lacked + tc.gates {
				e := env(f.log.seq+1, "edit", "c", statelog.NewOpID(from.Add(time.Duration(i)*time.Second), "edit"), nil)
				if e.Gen, e.Writer = 1, "node-c"; i >= tc.lacked {
					e.Kind = "eviction"
				}
				body, err := json.Marshal(e)
				if err != nil {
					t.Fatal(err)
				}
				f.log.put("probe.object.c", e.OpID, body)
			}
			in := skippingInputs(f)
			in.Position, in.Diverged, in.Repeats = in.LastSeq, true, &statelog.Repeat{From: 1}
			var err error
			if in.Reanchors, err = statelog.JudgeReanchors(t.Context(), gatingDomain{}, specOf(gatingDomain{}), f.db.Replicated().Reader(), f.log,
				in); err != nil {
				t.Fatal(err)
			}
			reads := 0
			got, err := statelog.Behind(t.Context(), gatingDomain{}, specOf(gatingDomain{}), probeGeneration{keeps: true},
				countedEstate{f.estate, &reads}, f.log, in)
			if err != nil {
				t.Fatal(err)
			}
			if got.Lacked.Newest == nil || got.Lacked.Newest.Seq != uint64(tc.lacked) || got.Lacked.Records != tc.records ||
				got.Lacked.AtLeast != tc.atLeast || !slices.Equal(got.Lacked.Writers, []string{"node-c"}) {
				t.Errorf("the rows lack %+v, want %d records (at least: %v), the newest at %d", got.Lacked, tc.records, tc.atLeast,
					tc.lacked)
			}
			in.Behind = got
			_, err = statelog.PermitReanchor(in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt)})
			counted := fmt.Sprintf("holds %d records by", tc.records)
			if tc.atLeast {
				counted = fmt.Sprintf("holds at least %d records by", tc.records)
			}
			if err == nil || !strings.Contains(err.Error(), counted) ||
				strings.Contains(err.Error(), "ledger may have lost names from before") != tc.unsure || got.Unsure.IsZero() == tc.unsure {
				t.Errorf("the refusal says %v, want %q, and that the ledger may have lost names: %v", err, counted, tc.unsure)
			}
			if reads != tc.reads {
				t.Errorf("the rows were read %d times, want %d", reads, tc.reads)
			}
		})
	}
}

// WHAT ROWS LACK AND WHOM THE REANCHOR GOES PAST ARE TWO QUESTIONS, and neither flag answers the other's: an operator is told of
// both beforehand, and the refusal asks them one after the other, in the same words.
//
// Mutations: let the force flag go past what the rows lack; let the discard flag go past the peer; leave either out of what is
// told beforehand.
func TestWhatRowsLackTakesItsOwnFlagBesideTheForceFlag(t *testing.T) {
	t.Parallel()
	in := reanchorInputs()
	in.KeyedTo, in.LastSeq = in.StreamCreatedAt, in.Position+500
	in.Diverged, in.Repeats = true, &statelog.Repeat{From: 1}
	in.Highest = in.Position + 900
	in.Ahead = []statelog.AheadPeer{{GivenUp: statelog.GivenUp{Node: "node-b", Generation: in.Generation, Seq: in.Highest}}}
	newest := &statelog.TailRecord{Seq: in.Position - 1, Kind: "task", Subject: "task.t-1", Writer: "node-c", StoredAt: in.StreamCreatedAt}
	in.Behind.Lacked = statelog.SkippedRecords{Records: 4, Writers: []string{"node-c"}, Newest: newest}
	if which, _, err := in.Case(); err != nil || which != statelog.ReanchorRepeated {
		t.Fatalf("the case is %s (%v)", which, err)
	}
	discarding := in.Discarding()
	forcing, barred := in.Asked()
	if discarding == nil || forcing == nil || barred != nil {
		t.Fatalf("beforehand the operator is told %v, %v and %v, want what each flag gives up", discarding, forcing, barred)
	}
	if !strings.Contains(discarding.Error(), `4 records by "node-c" that this node's rows lack`) || !strings.Contains(forcing.Error(), "node-b reached") {
		t.Errorf("the discard flag is said to give up %v, the force flag %v", discarding, forcing)
	}
	for _, tc := range []struct {
		discard, force bool
		want           error
	}{{want: discarding}, {force: true, want: discarding}, {discard: true, want: forcing}, {discard: true, force: true}} {
		guard := confirmed()
		guard.Discard, guard.Force = tc.discard, tc.force
		plan, err := statelog.PermitReanchor(in, guard)
		if tc.want == nil && (err != nil || plan.Discarded != newest) {
			t.Errorf("with both flags the answer is %+v (%v)", plan, err)
		} else if tc.want != nil && (err == nil || err.Error() != tc.want.Error()) {
			t.Errorf("discard %v, force %v: refused over %v, want %v", tc.discard, tc.force, err, tc.want)
		}
	}
}
