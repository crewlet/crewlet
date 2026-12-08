package control

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// A HOLD IS WHAT THE STORE SAID OF THE LEASE AT MOST A TTL AGO: a live lease
// is the poll's hold, the engine's words naming its holder and when they took
// it, and renewals the watch hears move nothing and wake nobody. With the
// renewals since unheard, the read that found it live is spent a TTL after it
// was asked: no hold is stated and the hub is woken, the job's clock deciding
// only that, and the re-read asked then, landing with the store saying live,
// restates the same epoch and wakes it again. A lapse the store says at the
// next such read is no hold, and wakes the hub.
//
// Mutations, each red: take a TTL past the last read as a lapse without
// reading; restate the spent read while the re-read is in flight; wake the
// hub on a renewal.
func TestAHoldIsWhatTheStoreSaidOfTheLeaseAtMostATTLAgo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		if hold := holdOf(t, j); hold != nil {
			t.Fatalf("nobody holds the browser, and the poll carries %+v", hold)
		}
		owner, epoch := take(t, s, launch, "jane")
		taken := time.Now().UTC().Format("15:04")
		synctest.Wait()
		hold := holdOf(t, j)
		if hold == nil || hold.Job != launch.String() || hold.Epoch != epoch ||
			hold.TTLMS != coord.BrowserControlTTL.Milliseconds() {
			t.Fatalf("a live lease of epoch %d is stated as %+v", epoch, hold)
		}
		if want := "jane has had your browser since " + taken + " UTC"; !strings.Contains(hold.Refusal, want) ||
			!strings.Contains(hold.Cut, want) || !strings.Contains(hold.Lost, "jane had your browser from "+taken) {
			t.Errorf("the hold's words %+v do not name jane and %s", hold, taken)
		}
		wakes := j.wakes.Load()
		renewEvery(t, s, launch, owner, epoch, coord.BrowserControlTTL)
		synctest.Wait()
		if got := j.wakes.Load(); got != wakes {
			t.Errorf("renewals the watch heard woke the hub %d times, and changed nothing a poll reads", got-wakes)
		}
		s.deafen()
		renewEvery(t, s, launch, owner, epoch, coord.BrowserControlTTL*2/3)
		synctest.Wait()
		if hold := holdOf(t, j); hold == nil || hold.Epoch != epoch {
			t.Fatalf("two thirds of a TTL past the last read, renewed unheard, the poll carries %+v; want epoch %d",
				hold, epoch)
		}
		wakes = j.wakes.Load()
		s.hold()
		renewEvery(t, s, launch, owner, epoch, coord.BrowserControlTTL/3)
		synctest.Wait()
		if hold := holdOf(t, j); hold != nil || j.wakes.Load() == wakes {
			t.Errorf("a TTL past the last read, its re-read in flight, the poll carries %+v, woken %v; want no "+
				"hold, the hub woken", hold, j.wakes.Load() != wakes)
		}
		wakes = j.wakes.Load()
		s.release()
		synctest.Wait()
		if hold := holdOf(t, j); hold == nil || hold.Epoch != epoch || j.wakes.Load() == wakes {
			t.Errorf("the re-read landed, the store saying the lease lives, and the poll carries %+v, woken %v; "+
				"want epoch %d restated, the hub woken", hold, j.wakes.Load() != wakes, epoch)
		}
		wakes = j.wakes.Load()
		time.Sleep(coord.BrowserControlTTL)
		synctest.Wait()
		if hold := holdOf(t, j); hold != nil {
			t.Errorf("a TTL past the read finding it renewed, the store saying it lapsed, the poll carries %+v",
				hold)
		}
		if j.wakes.Load() == wakes {
			t.Error("the lapse the store said woke no hub")
		}
	})
}

// A JOB WHOSE READS LAND SAYS NOTHING OF ITS STORE, HOWEVER OLD ITS WORD: a
// take heard two TTLs after the read that found nothing live, the re-read
// that finds a lapse a TTL past the last renewal, and every job's read after
// a watch begun again two TTLs on each land as they are asked, and none is
// logged as the store unreadable, nor any read after it.
//
// Mutations, each red: date the read a write asks from the read that landed
// before it; log the lease turning unread at its TTL as the store unreadable.
//
// Not parallel: it reads the process's logger (logsOf).
func TestAJobWhoseReadsLandSaysNothingOfItsStore(t *testing.T) {
	logs := logsOf(t)
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		taken := uuid.New()
		j := open(t, c, taken)
		open(t, c, uuid.New())
		synctest.Wait()
		time.Sleep(2 * coord.BrowserControlTTL)
		owner, epoch := take(t, s, taken, "jane")
		synctest.Wait()
		if hold := holdOf(t, j); hold == nil || hold.Epoch != epoch {
			t.Fatalf("a take heard two TTLs on is stated as %+v, want epoch %d", hold, epoch)
		}
		renewEvery(t, s, taken, owner, epoch, coord.BrowserControlTTL)
		time.Sleep(coord.BrowserControlTTL)
		synctest.Wait()
		if hold := holdOf(t, j); hold != nil {
			t.Fatalf("a TTL past the last renewal the poll carries %+v; want the lapse read", hold)
		}
		time.Sleep(2 * coord.BrowserControlTTL)
		s.endWatch()
		synctest.Wait()
		s.up()
		time.Sleep(paceCeiling + paceCeiling/5)
		synctest.Wait()
		for _, event := range []string{"executor_browser_control_unreadable", "executor_browser_control_read"} {
			if n := logs.count(event); n != 0 {
				t.Errorf("reads that all landed logged %s %d times:\n%s", event, n, logs)
			}
		}
	})
}

// A JOB WHOSE READS DO NOT LAND FOR A TTL SAYS SO ONCE: a first read failing
// is logged as the store unreadable a TTL after it was asked, not a second
// before, and once however long the store stays so, and the read that lands
// then is logged once. After a read found a lease live, a renewal heard whose
// read fails leaves the lease to turn unread a TTL past the read that landed,
// and is logged a TTL past the renewal.
//
// Mutations, each red: want a read only once one has landed; log the store
// unreadable at every TTL it stays so; date a read's want from the read that
// landed before it.
//
// Not parallel: it reads the process's logger (logsOf).
func TestAJobWhoseReadsDoNotLandForATTLSaysSoOnce(t *testing.T) {
	logs := logsOf(t)
	const unreadable, read = "executor_browser_control_unreadable", "executor_browser_control_read"
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		s.fail(true)
		j := open(t, c, launch)
		time.Sleep(coord.BrowserControlTTL - time.Second)
		synctest.Wait()
		if n := logs.count(unreadable); n != 0 {
			t.Fatalf("a second short of a TTL of failing first reads logged %s %d times", unreadable, n)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if n := logs.count(unreadable); n != 1 {
			t.Errorf("a TTL of failing first reads logged %s %d times, want once", unreadable, n)
		}
		time.Sleep(3 * coord.BrowserControlTTL)
		synctest.Wait()
		if n := logs.count(unreadable); n != 1 {
			t.Errorf("four TTLs of failing first reads logged %s %d times, want once", unreadable, n)
		}
		s.fail(false)
		time.Sleep(paceCeiling + paceCeiling/5)
		synctest.Wait()
		if _, err := j.Poll(0, browser.MaxPollAnswerBytes); err != nil || logs.count(read) != 1 {
			t.Fatalf("once a read landed the poll answers %v, and %s is logged %d times; want once", err, read,
				logs.count(read))
		}
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		s.fail(true)
		time.Sleep(coord.BrowserControlTTL / 3)
		renew(t, s, launch, owner, epoch)
		time.Sleep(coord.BrowserControlTTL * 2 / 3)
		synctest.Wait()
		if hold := holdOf(t, j); hold != nil || logs.count(unreadable) != 1 {
			t.Errorf("a TTL past the read that found the lease live, the renewal's read failing since, the poll "+
				"carries %+v and %s is logged %d times in all; want no hold, and once", hold, unreadable,
				logs.count(unreadable))
		}
		time.Sleep(coord.BrowserControlTTL / 3)
		synctest.Wait()
		if n := logs.count(unreadable); n != 2 {
			t.Errorf("a TTL past the renewal whose read failed, %s is logged %d times in all, want twice",
				unreadable, n)
		}
		s.fail(false)
	})
}

// A LEASE THE JOB CANNOT READ IS NO HOLD ONE TTL PAST ITS LAST GOOD READ, DATED
// WHEN THAT READ WAS ASKED: reads failing after a renewal the watch heard keep
// the hold until one TTL past the last that landed, then no hold is stated,
// the hub woken, nothing ended; the store answering restates the same epoch.
// A hung read is not waited for, the hold going at that instant, and landing
// later it is the store's word as of when it was asked, gone a TTL past that.
//
// Mutations, each red: restate the hold on a failed read past the TTL; wait
// for a hung read to answer; date a read when it answered.
func TestALeaseTheJobCannotReadIsNoHoldOneTTLPastItsLastGoodRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		s.fail(true)
		renewEvery(t, s, launch, owner, epoch, coord.BrowserControlTTL/3)
		time.Sleep(coord.BrowserControlTTL*2/3 - time.Second)
		synctest.Wait()
		if hold := holdOf(t, j); hold == nil || hold.Epoch != epoch {
			t.Fatalf("a second short of a TTL past the last good read, its reads failing, the poll carries %+v; "+
				"want epoch %d still stated", hold, epoch)
		}
		wakes := j.wakes.Load()
		time.Sleep(time.Second)
		synctest.Wait()
		if hold := holdOf(t, j); hold != nil || j.wakes.Load() == wakes {
			t.Errorf("a TTL past the last good read, its reads failing, the poll carries %+v, woken %v; want no "+
				"hold, the hub woken", hold, j.wakes.Load() != wakes)
		}
		if tenure := tenureOf(t, s, launch, epoch); tenure.Ended() {
			t.Errorf("an unread lease was ended %s; nobody knows it ended", tenure.EndedBy)
		}
		s.fail(false)
		renew(t, s, launch, owner, epoch)
		synctest.Wait()
		if hold := holdOf(t, j); hold == nil || hold.Epoch != epoch {
			t.Fatalf("a read landed once the store answered, and the poll carries %+v; want epoch %d", hold, epoch)
		}
		s.hold()
		renewEvery(t, s, launch, owner, epoch, coord.BrowserControlTTL/3)
		time.Sleep(coord.BrowserControlTTL * 2 / 3)
		synctest.Wait()
		if hold := holdOf(t, j); hold != nil {
			t.Errorf("a TTL past the last good read, its read since hanging, the poll carries %+v; want no hold "+
				"while the read hangs", hold)
		}
		s.fail(true)
		time.Sleep(time.Second)
		s.release()
		synctest.Wait()
		if hold := holdOf(t, j); hold == nil || hold.Epoch != epoch {
			t.Fatalf("the hung read, asked a third of a TTL after the last, landed, and the poll carries %+v; "+
				"want epoch %d restated", hold, epoch)
		}
		time.Sleep(coord.BrowserControlTTL/3 - time.Second)
		synctest.Wait()
		if hold := holdOf(t, j); hold != nil {
			t.Errorf("a TTL past when the hung read was asked, the poll carries %+v; want no hold, its word "+
				"dated when asked", hold)
		}
	})
}

// A JOB STATES NO HOLD BEFORE ITS FIRST READ, AND ASKS AGAIN AT THE PACE: a
// first read failing leaves the poll browser.ErrHoldUnread, never no hold,
// since a null hold would release one the box may carry; it is asked again
// 100 ms later, doubling, so four reads are made by a second; and the first
// that lands wakes the hub with the hold it found.
//
// Mutations, each red: answer no hold before any read landed; never ask a
// failed read again.
func TestAJobStatesNoHoldBeforeItsFirstReadAndAsksAgainAtThePace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		_, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		s.fail(true)
		j := open(t, c, launch)
		synctest.Wait()
		if _, err := j.Poll(0, browser.MaxPollAnswerBytes); !errors.Is(err, browser.ErrHoldUnread) {
			t.Fatalf("before any read landed the poll answers %v, want %v", err, browser.ErrHoldUnread)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if reads := s.readsOf(launch); reads != 4 {
			t.Errorf("a second of failing reads made %d, want 4: 100 ms apart, doubling", reads)
		}
		if _, err := j.Poll(0, browser.MaxPollAnswerBytes); !errors.Is(err, browser.ErrHoldUnread) {
			t.Errorf("a second of failing reads in, the poll answers %v, want %v", err, browser.ErrHoldUnread)
		}
		wakes := j.wakes.Load()
		s.fail(false)
		time.Sleep(paceCeiling + paceCeiling/5)
		synctest.Wait()
		if hold := holdOf(t, j); hold == nil || hold.Epoch != epoch || j.wakes.Load() == wakes {
			t.Errorf("once a read landed the poll carries %+v, woken %v; want epoch %d, the hub woken", hold,
				j.wakes.Load() != wakes, epoch)
		}
	})
}

// FIVE MINUTES AFTER HELD END CONTROL IDLE: the box saying it holds the live
// epoch starts the count, by the node's clock, never the take; arming, a held
// of another job or another epoch, and a repeat of held move nothing; at
// IdleLimit past the first held the job ends the lease idle, whatever the
// person's renewals, and states no hold.
//
// Mutations, each red: count from the take; count from the newest held.
func TestFiveMinutesAfterHeldEndControlIdle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		renewEvery(t, s, launch, owner, epoch, time.Minute)
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldArming})
		j.Box(&browser.StateHold{Job: uuid.NewString(), Epoch: epoch, Phase: browser.HoldHeld})
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch + 1, Phase: browser.HoldHeld})
		renewEvery(t, s, launch, owner, epoch, time.Minute)
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
		renewEvery(t, s, launch, owner, epoch, time.Minute)
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
		renewEvery(t, s, launch, owner, epoch, browser.IdleLimit-time.Minute-coord.BrowserControlTTL/3)
		time.Sleep(coord.BrowserControlTTL/3 - time.Second)
		synctest.Wait()
		if tenure := tenureOf(t, s, launch, epoch); tenure.Ended() {
			t.Fatalf("a second short of %v past held the control ended %s", browser.IdleLimit, tenure.EndedBy)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if tenure := tenureOf(t, s, launch, epoch); tenure.EndedBy != coord.ControlIdle {
			t.Errorf("%v past the box's first held the control is %q, want ended %s", browser.IdleLimit,
				tenure.EndedBy, coord.ControlIdle)
		}
		if hold := holdOf(t, j); hold != nil {
			t.Errorf("the idle end left the poll carrying %+v", hold)
		}
	})
}

// A RUN'S END ENDS ITS CONTROL, AND A SEAT MOVE DOES NOT: a job closed as its
// run's end hands the tenure it read live to the node, which ends it
// job_ended though the job is gone and traces it at once, as the store ended
// it; one closed as its seat left, or opened again, leaves the lease live,
// and its trace, for the job serving it next.
//
// Mutations, each red: end the lease on every close, and the seat's move ends
// it; trace nothing at a run's end; trace a seat's move.
func TestARunsEndEndsItsControlAndASeatMoveDoesNot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c, b := controlsBooked(t, s)
		over, moved := uuid.New(), uuid.New()
		ended, left := open(t, c, over), open(t, c, moved)
		synctest.Wait()
		_, overEpoch := take(t, s, over, "jane")
		_, movedEpoch := take(t, s, moved, "kim")
		synctest.Wait()
		ended.Close(true)
		left.Close(false)
		synctest.Wait()
		if tenure := tenureOf(t, s, over, overEpoch); tenure.EndedBy != coord.ControlJobEnded {
			t.Errorf("the run's end left its control %q, want ended %s", tenure.EndedBy, coord.ControlJobEnded)
		}
		if tenure := tenureOf(t, s, moved, movedEpoch); tenure.Ended() {
			t.Errorf("the seat's move ended its control %s, which its next holder serves", tenure.EndedBy)
		}
		want := tenureOf(t, s, over, overEpoch)
		if got := b.traced(); len(got) != 1 || got[0].Launch != over || got[0].Tenure != want || got[0].Report != nil {
			t.Errorf("the run's end and the seat's move traced %+v, want the run's tenure once, %+v, as the store "+
				"ended it and with no report", got, want)
		}
	})
}
