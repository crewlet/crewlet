package statelog_test

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// WHETHER THESE ROWS WENT THROUGH A LOST RECORD has three answers, and what the ledger can't show is none of
// the other two: a read's barrier leaves no trace in it, and nor does a record with no instant.
//
// Mutations: ask about a peer that has read nothing; take a record of the same number for that one; take what the ledger doesn't show for held, or for
// another; look at the ledger's rows of any generation; leave out what names those that a gate dropped.
func TestRowsHoldHasThreeAnswers(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, probeDomain{})
	h.applier.gated[2] = true
	for seq := uint64(1); seq <= 3; seq++ {
		h.fetch.offer(seq, env(seq, "edit", fmt.Sprint(seq), fmt.Sprintf("op-%d", seq), nil))
	}
	barrier(h, 4, probeStoredAt(4))
	h.fetch.offer(5, env(5, "edit", "5", "op-5", nil))
	if err := h.run(5); err != nil {
		t.Fatalf("run through 5: %v", err)
	}
	own := h.runner.Committed().Generation
	// ANOTHER LOG'S RECORD of that number and instant is none of this one's.
	if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_consumed (stream, position, stored_at) VALUES ('ANOTHER', ?, ?)`,
			int64(own)*int64(statelog.GenerationStride)+4, otherHistory.UnixMicro())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		at   statelog.GivenUp
		want statelog.Held
	}{
		"a record they applied":                {statelog.GivenUp{Seq: 3, StoredAt: probeStoredAt(3)}, statelog.HeldThere},
		"one that a gate dropped":              {statelog.GivenUp{Seq: 2, StoredAt: probeStoredAt(2)}, statelog.HeldThere},
		"the one they stand on":                {statelog.GivenUp{Seq: 5, StoredAt: probeStoredAt(5)}, statelog.HeldThere},
		"another of that number":               {statelog.GivenUp{Seq: 3, StoredAt: otherHistory}, statelog.HeldAnother},
		"a later one where they have none":     {statelog.GivenUp{Seq: 4, StoredAt: otherHistory}, statelog.HeldAnother},
		"an earlier one than what they have":   {statelog.GivenUp{Seq: 4, StoredAt: probeStoredAt(2)}, statelog.HeldAnother},
		"another where they stand":             {statelog.GivenUp{Seq: 5, StoredAt: otherHistory}, statelog.HeldAnother},
		"one stored between two of theirs":     {statelog.GivenUp{Seq: 3, StoredAt: probeStoredAt(3).Add(time.Second / 2)}, statelog.HeldAnother},
		"a barrier of their own line":          {statelog.GivenUp{Seq: 4, StoredAt: probeStoredAt(4)}, statelog.HeldUntold},
		"one with no instant":                  {statelog.GivenUp{Seq: 3}, statelog.HeldUntold},
		"one of a generation they never saw":   {statelog.GivenUp{Generation: 7, Seq: 3, StoredAt: otherHistory}, statelog.HeldUntold},
		"one past all they have, on that line": {statelog.GivenUp{Seq: 6, StoredAt: probeStoredAt(6)}, statelog.HeldUntold},
	} {
		if tc.at.Generation == 0 {
			tc.at.Generation = own
		}
		got, err := statelog.RowsHold(t.Context(), probeDomain{}, specOf(probeDomain{}), h.estate, tc.at)
		if err != nil || got != tc.want || !got.Valid() {
			t.Errorf("%s: %q (%v), want %q", name, got, err, tc.want)
		}
	}
	got, err := statelog.RowsHold(t.Context(), probeDomain{}, specOf(probeDomain{}), h.estate, statelog.GivenUp{Node: "node-b"})
	if err != nil || got != statelog.HeldThere {
		t.Errorf("a peer that has read nothing: %q (%v), want nothing of it that these rows lack", got, err)
	}
}

// A PEER BEHIND THESE ROWS IS ASKED ABOUT unless they went through its record: what is known of it is said, and
// what isn't is said to be unknown. One that runs is never gone past, and the way on is named.
//
// Mutations: go on past one these rows can't tell of; say a loss where nobody can tell; leave it out of what a
// forced reanchor gives up.
func TestAPeerBehindOnALostRecordIsAskedAbout(t *testing.T) {
	t.Parallel()
	const another, untold = "went through another one there", "can't tell any more whether its rows went through that one"
	for held, tc := range map[statelog.Held]struct{ says, not string }{
		statelog.HeldThere:   {},
		statelog.HeldAnother: {says: another, not: untold},
		statelog.HeldUntold:  {says: untold, not: another},
	} {
		t.Run("held "+string(held), func(t *testing.T) {
			t.Parallel()
			in := reanchorInputs()
			in.KeyedTo, in.FirstSeq, in.LastSeq, in.Position = in.StreamCreatedAt, 1, 90, 100
			peer := statelog.GivenUp{Node: "node-b", Generation: in.Generation, Seq: 95, StoredAt: time.Unix(1, 0)}
			in.Highest, in.Ahead = 95, []statelog.AheadPeer{{GivenUp: peer, Held: held}}
			says := func(what string, err error) {
				t.Helper()
				if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), tc.says) ||
					!strings.Contains(err.Error(), `"node-b" stands on record 95`) || strings.Contains(err.Error(), tc.not) {
					t.Errorf("%s: %v, want it refused, saying %q", what, err, tc.says)
				}
			}
			forced := confirmed()
			forced.Force = true
			_, err := statelog.PermitReanchor(in, confirmed())
			plan, forcedErr := statelog.PermitReanchor(in, forced)
			if held == statelog.HeldThere {
				if err != nil || forcedErr != nil || len(plan.GivenUp) != 0 || len(in.Passes()) != 0 {
					t.Errorf("past one whose record these went through: %v, forced %+v (%v)", err, plan.GivenUp, forcedErr)
				}
				return
			}
			says("with no flag", err)
			if forcedErr != nil || len(plan.GivenUp) != 1 || plan.GivenUp[0] != peer {
				t.Errorf("forced it gives up %+v (%v), want %+v", plan.GivenUp, forcedErr, peer)
			}
			in.Running = []statelog.SeenPeer{{Node: "node-b", NodeSeen: statelog.NodeSeen{Live: true}}}
			in.Peers = []statelog.PeerStanding{{GivenUp: peer, Live: true}}
			_, err = statelog.PermitReanchor(in, forced)
			says("while it runs", err)
			if err != nil && !strings.Contains(err.Error(), `To keep that instead, stop this node and re-anchor on "node-b"`) {
				t.Errorf("while it runs the way that keeps its record isn't named: %v", err)
			}
		})
	}
}

// ONE OF AN EARLIER GENERATION IS ASKED ABOUT TOO, with one bound: where it's away and only a trim may have taken its record,
// nothing shows a loss, and the healthy one that read a barrier last looks the same. While it runs, no flag goes past that.
//
// Mutations: leave the earlier generations out; ask about one that is away whatever took its record; leave one out that runs.
func TestAPeerOfAnEarlierGenerationIsAskedAbout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		held          statelog.Held
		trimmed, runs bool
		asked         bool
	}{
		"these rows went through its record":           {held: statelog.HeldThere, runs: true},
		"they went through another one, and it's away": {held: statelog.HeldAnother, trimmed: true, asked: true},
		"the log lost it, and nobody can tell":         {held: statelog.HeldUntold, asked: true},
		"a trim may have taken it, and it's away":      {held: statelog.HeldUntold, trimmed: true},
		"a trim may have taken it, and its node runs":  {held: statelog.HeldUntold, trimmed: true, runs: true, asked: true},
		"another one, and a trim, and its node runs":   {held: statelog.HeldAnother, trimmed: true, runs: true, asked: true},
		"the log lost it, and its node runs":           {held: statelog.HeldUntold, runs: true, asked: true},
	} {
		in := reanchorInputs()
		in.Generation, in.KeyedTo, in.FirstSeq, in.LastSeq, in.Position = 3, in.StreamCreatedAt, 1, 90, 100
		if tc.trimmed {
			in.FirstSeq = 50
		}
		peer := statelog.GivenUp{Node: "node-b", Generation: 1, Seq: 40, StoredAt: time.Unix(1, 0)}
		in.Ahead = []statelog.AheadPeer{{GivenUp: peer, Held: tc.held}}
		in.Others = []statelog.RegisterRow{{Node: "node-b", Runs: tc.runs}}
		_, err := statelog.PermitReanchor(in, confirmed())
		if named := err != nil && strings.Contains(err.Error(), `"node-b" stands on record 40 of generation 1`); named != tc.asked {
			t.Errorf("%s: the answer names it: %v, want %v (%v)", name, named, tc.asked, err)
		}
		if past := in.Passes(); slices.Contains(past, "node-b") != tc.asked {
			t.Errorf("%s: a flag may not go past %q, want node-b among them: %v", name, past, tc.asked)
		}
	}
}
