package control

import (
	"context"
	"errors"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A WATCH THAT LASTED STARTS THE PACE OVER, AND ONE THAT ENDS AS IT BEGINS
// DOES NOT: after each of many watches that heard nothing for an hour, the
// next is begun at the pace's first pause; watches that end as they begin are
// begun again further apart each time, up to the ceiling, each beginning
// costing a read of every job's lease.
//
// Mutations, each red: start the pace over only on a write; start it over at
// every watch begun.
func TestAWatchThatLastedStartsThePaceOverAndOneThatEndsAsItBeginsDoesNot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		controlsOn(t, s)
		synctest.Wait()
		first := paceBase + time.Duration(float64(paceBase)*paceJitter)
		for i := range 8 {
			time.Sleep(time.Hour)
			ended, from := time.Now(), s.watchesBegun()
			s.sever()
			time.Sleep(paceCeiling + paceCeiling/5)
			var after []time.Duration
			for _, at := range s.watchedFrom(from) {
				after = append(after, at.Sub(ended))
			}
			if len(after) != 1 || after[0] > first {
				t.Fatalf("watch end %d, after an hour's watch, was followed by watches asked %v after it; want "+
					"one within %v", i+1, after, first)
			}
		}
		from := s.watchesBegun()
		s.briefly(true)
		s.sever()
		time.Sleep(time.Minute)
		s.briefly(false)
		asked := s.watchedFrom(from)
		floor := paceCeiling - time.Duration(float64(paceCeiling)*paceJitter)
		if len(asked) < 10 {
			t.Fatalf("a minute of watches ending as they began asked %d, want at least 10", len(asked))
		}
		for k := 7; k < len(asked); k++ {
			if gap := asked[k].Sub(asked[k-1]); gap < floor {
				t.Errorf("watch %d, each before it ending as it began, was asked %v after the last; want at "+
					"least %v, the ceiling less its jitter", k+1, gap, floor)
			}
		}
	})
}

// A CLOSED JOB LEAVES ITS NODE'S CONTROLS: jobs closed as their runs ended
// and as their seats left are each taken off what the node's watch wakes, a
// launch's other job staying on, so a node that runs jobs for weeks keeps none
// of those it closed.
//
// Mutation: forget no job at its close, and the node keeps every one.
func TestAClosedJobLeavesItsNodesControls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		shared := uuid.New()
		ended, left, other := open(t, c, shared), open(t, c, uuid.New()), open(t, c, shared)
		synctest.Wait()
		ended.Close(true)
		left.Close(false)
		if got := following(c); !maps.Equal(got, map[uuid.UUID]int{shared: 1}) {
			t.Errorf("two of three jobs closed, the node follows %v; want %s's other job alone", got, shared)
		}
		other.Close(false)
		if got := following(c); len(got) != 0 {
			t.Errorf("every job closed, the node still follows %v", got)
		}
	})
}

// ONE NODE WATCHES THE CLASS ONCE FOR EVERY JOB IT HOLDS: three jobs share the
// node's one watch, and a write to one launch's lease wakes that launch's job
// alone to read it again, which then states the hold.
//
// Mutations, each red: begin a watch for each job; wake every job at each
// write.
func TestOneNodeWatchesTheClassOnceForEveryJobItHolds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		synctest.Wait()
		launches := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
		jobs := make([]*opened, len(launches))
		for i, launch := range launches {
			jobs[i] = open(t, c, launch)
		}
		synctest.Wait()
		before := make([]int, len(launches))
		for i, launch := range launches {
			before[i] = s.readsOf(launch)
		}
		_, epoch := take(t, s, launches[1], "jane")
		synctest.Wait()
		if got := s.watchesBegun(); got != 1 {
			t.Errorf("a node holding three jobs began %d watches of the class, want one", got)
		}
		for i, launch := range launches {
			want := before[i]
			if i == 1 {
				want++
			}
			if got := s.readsOf(launch); got != want {
				t.Errorf("job %d read its lease %d times after another launch's write, want %d", i, got-before[i],
					want-before[i])
			}
		}
		if hold := holdOf(t, jobs[1]); hold == nil || hold.Epoch != epoch {
			t.Errorf("the job whose lease was written carries %+v, want epoch %d", hold, epoch)
		}
	})
}

// EVERY WATCH OF THE CLASS IS FOLLOWED BY A READ OF EVERY LAUNCH IT FOLLOWS:
// a write made while the watch is down, unheard, is read as soon as a watch
// begins again, long before any lease's lifetime; a job opened while the
// watch is down reads its lease at once, registered; and a write heard while
// a job's read is in flight is read once that read lands.
//
// Mutations, each red: read nothing after a rewatch; read nothing at a job's
// opening; drop a write heard during a read.
func TestEveryWatchOfTheClassIsFollowedByAReadOfEveryLaunchItFollows(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		synctest.Wait()
		missed := uuid.New()
		before := open(t, c, missed)
		synctest.Wait()
		s.endWatch()
		synctest.Wait()
		_, epoch := take(t, s, missed, "jane")
		during := uuid.New()
		opening := open(t, c, during)
		synctest.Wait()
		if hold := holdOf(t, before); hold != nil {
			t.Fatalf("a write no watch heard is already stated: %+v", hold)
		}
		if _, err := opening.Poll(0, browser.MaxPollAnswerBytes); err != nil || s.readsOf(during) == 0 {
			t.Errorf("a job opened while the watch is down has not read its lease (%v)", err)
		}
		s.up()
		time.Sleep(paceCeiling + paceCeiling/5)
		synctest.Wait()
		if hold := holdOf(t, before); hold == nil || hold.Epoch != epoch {
			t.Errorf("a watch began again, and a write made while it was down is stated as %+v; want epoch %d",
				hold, epoch)
		}
		heard := uuid.New()
		s.hold()
		reading := open(t, c, heard)
		synctest.Wait()
		_, epoch = take(t, s, heard, "kim")
		synctest.Wait()
		s.release()
		synctest.Wait()
		if hold := holdOf(t, reading); hold == nil || hold.Epoch != epoch {
			t.Errorf("a write heard while the job's first read was in flight is stated as %+v; want epoch %d",
				hold, epoch)
		}
	})
}

// A NODE'S CONTROLS ARE BUILT ONLY OVER A CLASS AND A BOOK, AND A JOB ONLY FOR
// A LAUNCH AND A FENCE: controls over no class, or tracing in no book, are
// refused, as is a job naming no launch or no valid fence, and once the
// controls close every job opened is refused and every job still open is
// closed, its poll stating no hold.
//
// Mutations, each red: open jobs on closed controls, and one follows a lease
// nobody watches; build controls with no book.
func TestControlsAreBuiltOverAClassAndJobsForALaunchAndAFence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		if c, err := NewControls(t.Context(), nil, &book{}); err == nil || c != nil {
			t.Errorf("controls over no class were built: %v", err)
		}
		if c, err := NewControls(t.Context(), memory.New(), nil); err == nil || c != nil {
			t.Errorf("controls tracing in no book were built: %v", err)
		}
		c, err := NewControls(t.Context(), memory.New(), &book{})
		if err != nil {
			t.Fatal(err)
		}
		for name, o := range map[string]JobOptions{
			"no launch": {Boundary: provenance.NewBoundary()},
			"no fence":  {Launch: uuid.New()},
		} {
			if j, err := c.Open(o); err == nil || j != nil {
				t.Errorf("a job naming %s was opened: %v", name, err)
			}
		}
		j, err := c.Open(JobOptions{Launch: uuid.New(), Boundary: provenance.NewBoundary()})
		if err != nil {
			t.Fatal(err)
		}
		c.Close(context.WithoutCancel(t.Context()))
		if p, err := j.Poll(0, browser.MaxPollAnswerBytes); err != nil || p.Hold != nil {
			t.Errorf("a job the closed controls closed answers %+v, %v; want no hold", p, err)
		}
		if late, err := c.Open(JobOptions{Launch: uuid.New(), Boundary: provenance.NewBoundary()}); !errors.Is(err,
			ErrClosed) || late != nil {
			t.Errorf("a job opened on closed controls was answered %v, want %v", err, ErrClosed)
		}
		if _, err := j.Poll(0, browser.MaxPollAnswerBytes); errors.Is(err, browser.ErrHoldUnread) {
			t.Error("a closed job still holds its hub's polls for a read")
		}
	})
}
