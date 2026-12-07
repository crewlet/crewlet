package control

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// playsHold is a check-in of a box whose helper plays the hold.
var playsHold = browser.Checkin{Connected: true, Plays: []browser.Play{browser.PlayHold}}

// THE VIEW SAYS HELD ONLY FOR THIS JOB'S LIVE EPOCH WITH ITS RELAY HEARD:
// with nobody holding the browser the view is free; a live tenure is taking,
// naming its holder, its owner and when they took it, until the newest state
// says the box holds that very epoch of this job, and held only while the
// hub hears the relay; another job's held, an older epoch's, or a newer state
// holding nothing reads taking; and once the store's word on the tenure is
// spent, its reads failing, the view is free again, never held on a read the
// store no longer covers.
//
// Mutations, each red: complete a take on any held; hold the phase past a
// spent read.
func TestTheViewSaysHeldOnlyForThisJobsLiveEpochWithItsRelayHeard(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		j.Checkin(playsHold)
		synctest.Wait()
		if v := j.View(true); v == nil || *v != (View{Phase: PhaseFree}) {
			t.Fatalf("nobody holding the browser, the view is %+v, want free", v)
		}
		owner, older := take(t, s, launch, "jane")
		synctest.Wait()
		end(t, s, launch, owner, older, coord.ControlReleased)
		owner, epoch := take(t, s, launch, "kim")
		synctest.Wait()
		taking := View{Phase: PhaseTaking, Epoch: epoch, Owner: owner.Person, Holder: "kim",
			Since: tenureOf(t, s, launch, epoch).TakenAt.UTC()}
		held := taking
		held.Phase = PhaseHeld
		for what, hold := range map[string]*browser.StateHold{
			"no state's hold yet":   nil,
			"another job's held":    {Job: uuid.NewString(), Epoch: epoch, Phase: browser.HoldHeld},
			"an older epoch's held": {Job: launch.String(), Epoch: older, Phase: browser.HoldHeld},
			"this epoch arming":     {Job: launch.String(), Epoch: epoch, Phase: browser.HoldArming},
		} {
			j.Box(hold)
			if v := j.View(true); v == nil || *v != taking {
				t.Errorf("with %s the view is %+v, want %+v", what, v, taking)
			}
		}
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
		if v := j.View(true); v == nil || *v != held {
			t.Errorf("with the box holding the live epoch the view is %+v, want %+v", v, held)
		}
		if v := j.View(false); v == nil || *v != taking {
			t.Errorf("with the relay unheard the view is %+v, want %+v", v, taking)
		}
		j.Box(nil)
		if v := j.View(true); v == nil || *v != taking {
			t.Errorf("with the newest state holding nothing the view is %+v, want %+v", v, taking)
		}
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
		s.fail(true)
		time.Sleep(coord.BrowserControlTTL)
		synctest.Wait()
		if v := j.View(true); v == nil || *v != (View{Phase: PhaseFree}) {
			t.Errorf("a TTL past the last read, its reads failing, the view is %+v, want free", v)
		}
	})
}

// WHAT A BOX PLAYS IS KEPT FOR ITS JOB'S LIFE: a job offers no view of a
// person's control before a check-in names the hold among what its box plays,
// none for one naming nothing, and once one does it offers it for the job's
// life, a later check-in naming nothing, the relay's own with its supervisor
// absent, withdrawing nothing.
//
// Mutation: read what the box plays from the newest check-in alone.
func TestWhatABoxPlaysIsKeptForItsJobsLife(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		j := open(t, c, uuid.New())
		synctest.Wait()
		if v := j.View(true); v != nil {
			t.Fatalf("before any check-in the view is %+v, want none", v)
		}
		j.Checkin(browser.Checkin{Connected: true, Plays: []browser.Play{}})
		if v := j.View(true); v != nil {
			t.Errorf("after a check-in naming no play the view is %+v, want none", v)
		}
		j.Checkin(playsHold)
		j.Checkin(browser.Checkin{Supervisor: browser.SupervisorAbsent})
		if v := j.View(true); v == nil || v.Phase != PhaseFree {
			t.Errorf("after a check-in naming the hold, then the relay's own naming none, the view is %+v, want "+
				"free", v)
		}
	})
}
