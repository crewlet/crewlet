package usage_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
)

// unanswered is a broker that gives no answer to the first append after it is armed.
type unanswered struct {
	statelog.Appender
	armed *atomic.Bool
	// landed is whether that append landed all the same.
	landed bool
	// then runs once it is over, before anybody asks what the log holds.
	then func()
}

func (u unanswered) Append(ctx context.Context, subject, id string, expect *uint64,
	body []byte) (uint64, bool, error) {

	if !u.armed.CompareAndSwap(true, false) {
		return u.Appender.Append(ctx, subject, id, expect, body)
	}
	if u.landed {
		if _, _, err := u.Appender.Append(ctx, subject, id, expect, body); err != nil {
			return 0, false, err
		}
	}
	if u.then != nil {
		u.then()
	}
	return 0, false, context.DeadlineExceeded
}

// A SAVED DAY IS KEPT UNTIL THE LOG HOLDS IT, an append nobody answered included: the
// record it finds newest there may be the older one it was to replace, or another node's
// on top of it.
//
// Mutation: answer a lost append as applied from whatever record the subject holds
// (statelog's resolve), and the day is settled with the older record's figures.
func TestAnUnansweredPutBackIsNotTakenForSent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		landed, above bool
		failed        int64
	}{
		"it did not land":              {},
		"it landed":                    {landed: true},
		"it landed below a peer's day": {landed: true, above: true, failed: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openUsageLog(t)
			peer := joinFleet(t, q, "node-c", putBackNow)
			putRecord(t, peer, goneDay(4, 0))
			var other *fleetNode
			if tc.above {
				other = joinFleetWith(t, q, "node-b", putBackNow, fleetSeams{generations: reanchored,
					db: restoredRows(t, log, 1000, goneDay(1, tc.failed))})
			}
			armed := new(atomic.Bool)
			armed.Store(true)
			holder := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{generations: reanchored,
				db: restoredRows(t, log, 1000, goneDay(9, 0)),
				appender: func(to statelog.Appender) statelog.Appender {
					return unanswered{Appender: to, armed: armed, landed: tc.landed, then: func() {
						if other != nil {
							settlePutBack(t, other)
						}
					}}
				}})
			settlePutBack(t, holder)
			if armed.Load() {
				t.Fatal("the premise: no append went unanswered")
			}
			was := reachEnd(t, log, holder, peer)
			for _, n := range []*fleetNode{holder, peer} {
				if turns, failed := turnsOf(t, n.db, goneDay(0, 0).Subject); turns != 9 || failed != tc.failed {
					t.Errorf("%s holds %d turns and %d failed of the day, want 9 and %d", n.id, turns, failed, tc.failed)
				}
			}
			// AND IT IS OVER: another tick sends nothing more.
			settlePutBack(t, holder)
			if now := reachEnd(t, log, holder, peer); now != was {
				t.Errorf("the log took %d more record(s) of a day it holds whole", now-was)
			}
		})
	}
}

// AN OWNER'S DAY WHOSE APPEND NOBODY ANSWERED IS SENT AGAIN, over the record of it the log
// holds from before.
//
// Mutation: as [TestAnUnansweredPutBackIsNotTakenForSent]'s, and every peer keeps the day
// as it was until something else moves it.
func TestAnUnansweredDayIsNotTakenForPublished(t *testing.T) {
	t.Parallel()
	for name, landed := range map[string]bool{"it did not land": false, "it landed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openUsageLog(t)
			peer := joinFleet(t, q, "node-c", putBackNow)
			armed := new(atomic.Bool)
			owner := joinFleetWith(t, q, "node-a", putBackNow, fleetSeams{
				appender: func(to statelog.Appender) statelog.Appender {
					return unanswered{Appender: to, armed: armed, landed: landed}
				}})
			rows := &events{t: t, db: owner.db}
			flush := func() {
				t.Helper()
				if err := owner.publisher.Flush(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			rows.turn(putBackNow.Add(-time.Hour), "seat-1", "alice", "t1", false, time.Minute)
			flush()
			rows.turn(putBackNow.Add(-time.Minute), "seat-1", "alice", "t2", false, time.Minute)
			armed.Store(true)
			flush()
			if armed.Load() {
				t.Fatal("the premise: no append went unanswered")
			}
			flush()
			reachEnd(t, log, owner, peer)
			day := usage.Subject{Kind: usage.KindSeat, Node: "node-a", Day: "2026-09-23", Seat: "seat-1"}
			if turns, _ := turnsOf(t, peer.db, day); turns != 2 {
				t.Errorf("the peer holds %d turns of the owner's day, want 2", turns)
			}
		})
	}
}
