package jetstream

import (
	"slices"
	"testing"
)

// MAIL HELD BEHIND A DEFERRAL IS RELEASED ONLY ONCE NO HEAD IS OWED, in the
// stream's order: the head settled or retired here, or the broker gave it
// elsewhere (a fetch or a drain met other mail, or a read met none). The
// drain's and the batch outcome's halves of what
// TestADeferralAcrossAStallKeepsItsPlaceAheadOfLateMail drives one at a time,
// which a link cannot stage for a drain: its tail read takes late mail in.
//
// Mutation: count a deferral as a settlement (deferAtHead), or let a drain
// holding the head take what waits (behindUnlessHead's head check), and the
// held mail goes ahead of the head.
func TestMailHeldBehindADeferralIsReleasedOnlyOnceNoHeadIsOwed(t *testing.T) {
	t.Parallel()
	d := func(seq uint64) delivery { return delivery{seq: seq} }
	for _, tc := range []struct {
		name string
		// steps act on an attachment that deferred seq 1 and holds seq 2
		// behind it; took is what a fetch or a drain was handed.
		steps                  func(a *attachment) (took []delivery)
		readmitted, behind     []uint64
		owesHead, tookReleased bool
	}{
		{name: "the head deferred again keeps it waiting",
			steps: func(a *attachment) []delivery {
				a.deferAtHead([]delivery{d(1)}, []bool{false})
				return nil
			},
			behind: []uint64{2}, owesHead: true},
		{name: "the head settled releases it",
			steps: func(a *attachment) []delivery {
				a.settleHeads(d(1))
				return nil
			},
			readmitted: []uint64{2}},
		{name: "the head retired at its budget releases it",
			steps: func(a *attachment) []delivery {
				a.deferAtHead([]delivery{d(1)}, []bool{true})
				return nil
			},
			readmitted: []uint64{2}},
		{name: "a late head goes first and keeps the rest waiting",
			steps: func(a *attachment) []delivery {
				a.keepBehind([]delivery{d(1), d(3)})
				return nil
			},
			readmitted: []uint64{1}, behind: []uint64{2, 3}, owesHead: true},
		{name: "a fetch handed the head dispatches it",
			steps: func(a *attachment) []delivery {
				if a.behindFor(d(1)) {
					t.Errorf("the head was held back behind the mail waiting for it")
				}
				return nil
			},
			behind: []uint64{2}, owesHead: true},
		{name: "a fetch handed other mail readmits it with what waited",
			steps: func(a *attachment) []delivery {
				if !a.behindFor(d(3)) {
					t.Errorf("other mail was dispatched ahead of what waited")
				}
				return nil
			},
			readmitted: []uint64{2, 3}},
		{name: "a drain holding the head takes nothing behind it",
			steps: func(a *attachment) []delivery {
				return behindTaken(a, 10, d(1), d(3))
			},
			behind: []uint64{2}, owesHead: true},
		{name: "a drain holding other mail takes what waited",
			steps: func(a *attachment) []delivery {
				return behindTaken(a, 10, d(3))
			},
			tookReleased: true},
		{name: "a drain takes what waited up to its cap, the rest readmitted",
			steps: func(a *attachment) []delivery {
				a.keepBehind([]delivery{d(4)})
				return behindTaken(a, 1)
			},
			readmitted: []uint64{4}, tookReleased: true},
		{name: "a read met with nothing releases it",
			steps: func(a *attachment) []delivery {
				a.readmitBehind()
				return nil
			},
			readmitted: []uint64{2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := &attachment{}
			a.deferAtHead([]delivery{d(1)}, []bool{false})
			a.keepBehind([]delivery{d(2)})
			took := tc.steps(a)
			if got := seqs(a.readmitted); !slices.Equal(got, tc.readmitted) {
				t.Errorf("readmitted %v, want %v", got, tc.readmitted)
			}
			if got := seqs(a.behind); !slices.Equal(got, tc.behind) {
				t.Errorf("held behind %v, want %v", got, tc.behind)
			}
			if got := a.owesHead(); got != tc.owesHead {
				t.Errorf("owes a head %v, want %v", got, tc.owesHead)
			}
			if released := len(took) == 1 && took[0].seq == 2 && took[0].readmitted; released != tc.tookReleased {
				t.Errorf("the drain took %v, want the held seq 2 readmitted: %v", seqs(took), tc.tookReleased)
			}
			if !a.quiesced.Load() {
				t.Errorf("a deferral left the attachment taking mail")
			}
		})
	}
}

func seqs(ds []delivery) []uint64 {
	var out []uint64
	for _, d := range ds {
		out = append(out, d.seq)
	}
	return out
}

// behindTaken is what a drain holding batch, with room for n more, takes of what a
// holds behind the heads.
func behindTaken(a *attachment, n int, batch ...delivery) []delivery {
	var took []delivery
	a.behindUnlessHead(batch, func(d delivery) bool {
		if len(took) == n {
			return false
		}
		took = append(took, d)
		return true
	})
	return took
}
