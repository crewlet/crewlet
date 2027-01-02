package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// oneLease is the removals' duty as the nodes of one fleet claim it, and who held it, one after the other. Each is asked often enough
// that none lapses.
type oneLease struct {
	by   string
	had  []string
	gone bool // the store doesn't answer
}

func (l *oneLease) holder(context.Context) (string, error) {
	if l.gone {
		return "", errors.New("store unreachable")
	}
	return l.by, nil
}

// seesTo is node's part in the removals of f beside the others that claim l: one that stands at a record, or one whose rows are whole.
func (l *oneLease) seesTo(f *removalFleet, records coord.NodeRemovals, node string, stands *bool) *nodeRemovalsDuty {
	d, _ := f.duty()
	d.node, d.records, d.holder = node, records, l.holder
	d.declines = func(context.Context) declineReason {
		if *stands {
			return standsDeclineReason(nodeRemovalsDecline, statelog.Position{Stream: "CREWLET_CHAT_LOG", Seq: 9})
		}
		return declineReason{}
	}
	d.claim = func(ctx context.Context) (bool, error) {
		by, err := l.holder(ctx)
		if err != nil || by != "" && by != node {
			return false, err
		}
		if l.by = node; len(l.had) == 0 || l.had[len(l.had)-1] != node {
			l.had = append(l.had, node)
		}
		return true, nil
	}
	d.giveBack = func(ctx context.Context) (bool, error) {
		by, err := l.holder(ctx)
		if err != nil || by != node {
			return false, err
		}
		l.by = ""
		return true, nil
	}
	return d
}

// looksFor has each of duties look for as long as span, each when it said that it would, and stops once over says so.
//
//fixedwait:bubble
func looksFor(t *testing.T, span time.Duration, over func() bool, duties ...*nodeRemovalsDuty) (took time.Duration) {
	t.Helper()
	began := time.Now()
	due := make([]time.Time, len(duties))
	for i := range due {
		due[i] = began.Add(time.Duration(i) * time.Second) // no two at one instant
	}
	for !over() {
		i := 0
		for j := range due {
			if due[j].Before(due[i]) {
				i = j
			}
		}
		if due[i].Sub(began) > span {
			return span
		}
		time.Sleep(time.Until(due[i]))
		next, _ := duties[i].look(t.Context())
		due[i] = time.Now().Add(next)
	}
	return time.Since(began)
}

// A NODE THAT STANDS AT A RECORD SEES TO THE REMOVALS ONLY WHERE NOBODY ELSE DOES: once it saw the duty free for a whole claim. It then keeps it,
// with all that it knows of how each comes along, and leaves it free now and then, for longer than any node waits between two looks, so that
// one which could has it in the next gap. A second one that stands there too never takes it from the first.
//
// Mutations, each red: take it at once; never leave it free, or after every look, or for less than a look, or for longer than such a node
// waits; forget in a gap what it knows; once another one has it, go on as if it were free; forget it where the store doesn't answer.
func TestANodeAtABadRecordSeesToTheRemovalsOfNobodyElse(t *testing.T) {
	t.Parallel()
	const goes, here, other = "node-c", "node-a", "node-b"
	never := func() bool { return false }
	stage := func(t *testing.T) (*removalFleet, coord.NodeRemovals, *oneLease) {
		t.Helper()
		f := &removalFleet{}
		_, records := f.duty()
		asksFor(t, records, nil, goes)
		f.as = func() { f.away = finishes(goes, "ceo still works there.") }
		return f, records, &oneLease{}
	}
	yes, no := true, false

	t.Run("nobody else is there", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f, records, lease := stage(t)
			d := lease.seesTo(f, records, here, &yes)
			if took := looksFor(t, time.Hour, func() bool { return len(f.did) > 0 }, d); took != nodeRemovalsDutyTTL {
				t.Fatalf("it took the removal on after %s, want after %s", took, nodeRemovalsDutyTTL)
			}
			free, told := 0, 0
			looksFor(t, time.Hour, func() bool {
				if by, _ := lease.holder(t.Context()); by == "" {
					free++
				}
				if len(d.told) == 1 {
					told++
				}
				return false
			}, d)
			if told == 0 || len(f.did) != 1 || d.told == nil {
				t.Errorf("in an hour it told %s %q, want it told once", goes, f.did)
			}
			if gaps := int(time.Hour / (lastResortHolds + lastResortLeaves)); free < gaps || free > 2*(gaps+1) {
				t.Errorf("in an hour the duty was free after %d looks, want it free in its %d gaps and not after every look", free, gaps)
			}
			lease.gone = true
			looksFor(t, 2*lastResortHolds, never, d)
			lease.gone = false
			if looksFor(t, 2*lastResortHolds, never, d); len(f.did) != 1 || d.told == nil {
				t.Errorf("once the store answered again %s was told %q, and it knows of %v, want it to go on as it was", goes, f.did, d.told)
			}
		})
	})
	t.Run("another one has it", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f, records, lease := stage(t)
			if looksFor(t, time.Hour, never, lease.seesTo(f, records, other, &no), lease.seesTo(f, records, here, &yes)); !slices.Equal(lease.had, []string{other}) {
				t.Errorf("the duty was had by %v, want %s alone", lease.had, other)
			}
		})
	})
	t.Run("another one comes back", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			for late := time.Duration(0); late < nodeRemovalsLook; late += time.Second { // whenever it looks
				f, records, lease := stage(t)
				stuck, back := lease.seesTo(f, records, here, &yes), lease.seesTo(f, records, other, &no)
				looksFor(t, time.Hour, func() bool { return len(f.did) > 0 }, stuck)
				looksFor(t, late, never, stuck)
				took := looksFor(t, time.Hour, func() bool { return lease.by == other }, stuck, back)
				if took > lastResortHolds+lastResortLeaves {
					t.Errorf("%s late it got the duty after %s, want in the first gap", late, took)
				}
				looksFor(t, time.Hour, never, stuck, back)
				if !slices.Equal(lease.had, []string{here, other}) || stuck.told != nil || stuck.seen != nil {
					t.Errorf("the duty was had by %v, and the first one knows of %v still", lease.had, stuck.told)
				}
				lease.by = ""
				if took = looksFor(t, time.Hour, func() bool { return lease.by == here }, stuck); took < nodeRemovalsDutyTTL {
					t.Errorf("once the other one was gone it took the duty after %s, want after %s", took, nodeRemovalsDutyTTL)
				}
			}
		})
	})
	t.Run("two stand there", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f, records, lease := stage(t)
			looksFor(t, 3*time.Hour, never, lease.seesTo(f, records, here, &yes), lease.seesTo(f, records, other, &yes))
			if !slices.Equal(lease.had, []string{here}) || len(f.did) != 1 {
				t.Errorf("the duty was had by %v, and %s told %q, want one to keep it", lease.had, goes, f.did)
			}
		})
	})
	t.Run("it gets past the record", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f, records, lease := stage(t)
			stands := true
			d := lease.seesTo(f, records, here, &stands)
			looksFor(t, time.Hour, func() bool { return len(f.did) > 0 }, d)
			stands = false
			looksFor(t, time.Hour, func() bool {
				if by, _ := lease.holder(t.Context()); by != here {
					t.Errorf("past the record it leaves the duty to %q", by)
					return true
				}
				return false
			}, d)
		})
	})
}

// A DUTY GIVEN BACK WITHOUT AN ANSWER MAY BE ANOTHER NODE'S BY THEN, so the node asks for it again before it does anything, also where it has
// just got past the record. Mutation: go by the claim of before for as long as the lease couldn't be given back.
func TestADutyGivenBackWithoutAnAnswerIsAskedForAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, lease, stands := &removalFleet{}, &oneLease{}, true
		_, records := f.duty()
		asksFor(t, records, nil, "node-c")
		d := lease.seesTo(f, records, "node-a", &stands)
		looksFor(t, time.Hour, func() bool { return lease.by == "node-a" }, d)
		d.giveBack = func(context.Context) (bool, error) {
			lease.by = "node-b" // it landed, and another one was quick
			return false, errors.New("no answer")
		}
		d.alone.since = d.alone.since.Add(-lastResortHolds)
		if held, _, err := d.holds(t.Context()); held || err == nil {
			t.Fatalf("with no answer to the give-back it holds the duty: %t, %v, want the error", held, err)
		}
		stands = false
		if held, _, err := d.holds(t.Context()); held || err != nil {
			t.Errorf("past the record it holds the duty: %t, %v, want it to find that node-b does", held, err)
		}
	})
}

// A COPY THAT NEVER COMES HOLDS NO REMOVAL UP where a node that stands at a record sees to it: it has the duty for longer than it takes to give
// one up, and counts on over a gap.
//
// Mutation, of both at once: give the duty back after each look, and forget what it knows.
func TestACopyThatNeverComesHoldsNothingUpAtABadRecord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const goes = "node-c"
		f := &removalFleet{seenFleet: seenFleet{streams: []jetstream.FleetStream{goesFrom(goes, "node-a", keptOn("LOST", 30, goes)),
			keptOn("NEXT", 40, goes)}}, lands: 1 << 30}
		_, records := f.duty()
		asksFor(t, records, nil, goes)
		stands := true
		d := (&oneLease{}).seesTo(f, records, "node-a", &stands)
		took := looksFor(t, time.Hour, func() bool { return len(f.did) > 0 }, d)
		if most := nodeRemovalsDutyTTL + fleetSettingsQuiet + 2*nodeRemovalsLook; !slices.Equal(f.did, []string{"move NEXT"}) || took > most {
			t.Errorf("after %s it did %q, want the next stream to go within %s", took, f.did, most)
		}
		if is := removalOf(t, records, goes); strings.HasPrefix(is.Waits, nobodyTook) {
			t.Errorf("the record says %q", is.Waits)
		}
	})
}
