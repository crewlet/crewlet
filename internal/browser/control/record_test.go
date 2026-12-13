package control

import (
	"cmp"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// A HOLD IS ON THE RECORD FROM ITS TAKE UNTIL ITS END: a job puts a tenure on
// its run's record as it first reads it live, never again for a renewal, and
// completes it as it reads its end, before the trace waits for the box's
// report, so a collection reading the record between the two finds it open; a
// write the book refuses is asked again at the pace until it lands; a run's
// end completes the tenure it ends, job_ended; a seat's move leaves both to
// the job serving it next.
//
// Mutations, each red: write the record only at the end; write it at every
// read; ask a refused write once; leave the run's end off the record.
func TestAHoldIsOnTheRecordFromItsTakeUntilItsEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c, b := controlsBooked(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		renew(t, s, launch, owner, epoch)
		synctest.Wait()
		got := b.recorded()
		if len(got) != 1 || got[0].ended || got[0].held.Tenure.Epoch != epoch || got[0].held.Tenure.Ended() ||
			got[0].held.Tenure.Holder.Seat != "jane" || got[0].held.Turn != "run-1" || got[0].held.Launch != launch {
			t.Fatalf("a take read live and renewed is on the record as %+v, want it opened once, live", got)
		}
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		got = b.recorded()
		if len(got) != 2 || !got[1].ended || got[1].held.Tenure != tenureOf(t, s, launch, epoch) {
			t.Fatalf("the end read is on the record as %+v, want the tenure completed as the store ended it", got)
		}
		if traced := b.traced(); len(traced) != 0 {
			t.Fatalf("the end was traced before its report or HoldReportWait: %+v", traced)
		}

		b.refuse(2)
		_, epoch = take(t, s, launch, "kim")
		synctest.Wait()
		if got := b.recorded(); len(got) != 2 {
			t.Fatalf("a refused write landed at once: %+v", got[2:])
		}
		time.Sleep(paceCeiling * 2)
		synctest.Wait()
		if got := b.recorded(); len(got) != 3 || got[2].ended || got[2].held.Tenure.Epoch != epoch {
			t.Fatalf("a write refused twice is on the record as %+v, want it asked again until it landed", got[2:])
		}

		j.Close(true)
		synctest.Wait()
		got = b.recorded()
		if len(got) != 4 || !got[3].ended || got[3].held.Tenure.EndedBy != coord.ControlJobEnded ||
			got[3].held.Tenure.Epoch != epoch {
			t.Fatalf("the run's end is on the record as %+v, want the tenure completed job_ended", got[3:])
		}

		moved := uuid.New()
		left := open(t, c, moved)
		synctest.Wait()
		take(t, s, moved, "lee")
		synctest.Wait()
		left.Close(false)
		synctest.Wait()
		if got := b.recorded(); len(got) != 5 || got[4].ended || got[4].held.Launch != moved {
			t.Errorf("a seat's move is on the record as %+v, want the hold left open for the next job", got[4:])
		}
	})
}

// AN END NO JOB READ LIVE IS ON THE RECORD ONCE THE NEXT JOB READS IT. A seat
// that moves mid-hold leaves the hold open on the record for the job serving
// it next; the hold can end before that job's first read, and another begin
// and end unread, as under a node of an older build: the next job completes
// the one and records the other, oldest first, as the store ended them, and
// then only ends past them, so a review never reads an ended hold as lasting
// until the job ended.
//
// Mutation: record only the ends of tenures the job read live, and the next
// job leaves both off the record.
func TestAnEndNoJobReadLiveIsOnTheRecordOnceTheNextJobReadsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c, b := controlsBooked(t, s)
		launch := uuid.New()
		left := open(t, c, launch)
		synctest.Wait()
		owner, first := take(t, s, launch, "jane")
		synctest.Wait()
		left.Close(false)
		synctest.Wait()
		end(t, s, launch, owner, first, coord.ControlReleased)
		owner, second := take(t, s, launch, "kim")
		end(t, s, launch, owner, second, coord.ControlIdle)
		synctest.Wait()
		if got := b.recorded(); len(got) != 1 || got[0].ended {
			t.Fatalf("the record took %+v before the next job read the lease, want jane's hold alone, open", got)
		}
		open(t, c, launch)
		synctest.Wait()
		got := b.recorded()
		// Each write is its own, so they land in no set order: the record
		// places each by its start.
		slices.SortFunc(got[1:], func(a, b entry) int {
			return cmp.Compare(a.held.Tenure.Epoch, b.held.Tenure.Epoch)
		})
		if len(got) != 3 || !got[1].ended || got[1].held.Tenure != tenureOf(t, s, launch, first) ||
			!got[2].ended || got[2].held.Tenure != tenureOf(t, s, launch, second) {
			t.Fatalf("the next job's first read recorded %+v, want jane's end and kim's whole hold", got[1:])
		}
		owner, third := take(t, s, launch, "lee")
		synctest.Wait()
		end(t, s, launch, owner, third, coord.ControlReleased)
		synctest.Wait()
		if got := b.recorded(); len(got) != 5 || got[3].ended || got[3].held.Tenure.Epoch != third ||
			!got[4].ended || got[4].held.Tenure.Epoch != third {
			t.Errorf("the next hold is on the record as %+v, want it opened and ended once, no earlier end again",
				got[3:])
		}
	})
}
