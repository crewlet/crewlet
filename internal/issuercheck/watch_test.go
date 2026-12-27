package issuercheck

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// watch is a node's watch over r's store, started now.
func (r *rig) watch() *Watch {
	r.t.Helper()
	return r.watchBy(time.Now)
}

// watchBy is [rig.watch] on a machine whose clock is now.
func (r *rig) watchBy(now func() time.Time) *Watch {
	r.t.Helper()
	w, err := NewWatch(WatchOptions{Passes: r, Fleet: fleettime.New(now, nil), Now: now,
		Sessions: r.duty.o.Sessions, Grace: func() time.Duration { return r.grace },
		Recheck: func() { r.rechecks++ }})
	if err != nil {
		r.t.Fatal(err)
	}
	return w
}

// watchFor ticks the duty, where one runs, and then each watch, for that long.
//
//fixedwait:bubble
func (r *rig) watchFor(d *Duty, long time.Duration, watches ...*Watch) {
	r.t.Helper()
	for range long / Tick {
		time.Sleep(Tick)
		if d != nil {
			if err := d.Step(r.t.Context()); err != nil {
				r.t.Fatalf("Step: %v", err)
			}
		}
		for _, w := range watches {
			if err := w.Step(r.t.Context()); err != nil && r.readErr == nil && r.listErr == nil {
				r.t.Fatalf("the watch: %v", err)
			}
		}
	}
}

// WHERE NOBODY ASKS ANY MORE, a sign-in is unknown an hour and the grace after the last
// finished pass and not before, told of from the first hour, and known again with the
// next one. A session a password opened is never unknown, nor a sign-in younger than
// that. The open connections are decided again with every look while it lasts. Mutations:
// judge at the hour, leave out the sign-in's own age, or never decide those again.
func TestASignInNobodyAsksAboutIsUnknownAfterTheGrace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		jane := r.sessions["jane"].Check
		w := r.watch()
		r.watchFor(r.duty, 8*time.Hour, w)
		if w.Unknown(jane) || w.Waiting() != 0 {
			t.Fatalf("while a node asks: unknown %v, %d waiting", w.Unknown(jane), w.Waiting())
		}

		// THE LAST PASS WRITTEN DOWN may be passEvery old.
		r.watchFor(nil, time.Hour-passEvery-Tick, w)
		if w.Waiting() != 0 {
			t.Errorf("inside the hour %d wait", w.Waiting())
		}
		r.watchFor(nil, passEvery+2*Tick, w)
		if w.Waiting() != 1 || w.Unknown(jane) {
			t.Errorf("past the hour: %d waiting, unknown %v; want one told of and still served", w.Waiting(), w.Unknown(jane))
		}
		r.watchFor(nil, r.grace-passEvery-3*Tick, w)
		if w.Unknown(jane) || r.rechecks != 0 {
			t.Errorf("inside the grace: unknown %v, the open connections decided again %d times", w.Unknown(jane), r.rechecks)
		}
		r.watchFor(nil, passEvery+3*Tick, w)
		young := session.IssuerCheck{ID: uuid.NewString(), Since: fleettime.New(nil, nil).Proved()}
		if !w.Unknown(jane) || w.Unknown(session.IssuerCheck{}) || w.Unknown(young) {
			t.Errorf("past the grace: unknown %v, a password's %v, a new sign-in's %v; want the first alone",
				w.Unknown(jane), w.Unknown(session.IssuerCheck{}), w.Unknown(young))
		}

		before := r.rechecks
		r.watchFor(nil, 5*Tick, w)
		if r.rechecks != before+5 {
			t.Errorf("past the grace five looks had the open connections decided again %d times", r.rechecks-before)
		}

		before = r.rechecks
		r.watchFor(r.duty, Tick, w)
		if w.Unknown(jane) || w.Waiting() != 0 || len(r.ended) != 0 || r.rechecks != before {
			t.Errorf("after the next pass: unknown %v, %d waiting, ended %v, %d times decided again", w.Unknown(jane),
				w.Waiting(), r.ended, r.rechecks-before)
		}
	})
}

// THE OPEN CONNECTIONS ARE LEFT ALONE WHERE NO SESSION IS HELD BACK, though no pass was
// ever written down: nobody signed in through the issuer, or not for as long. Where the
// sessions can't be listed, or the rows may lack one, they are decided again. Mutations:
// go by the pass alone, or take a failed list, or one that may lack some, for nobody.
func TestTheOpenConnectionsAreDecidedAgainOnlyForASessionHeldBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		w := r.watch()
		r.watchFor(nil, 12*time.Hour, w)
		r.signIn("jane", "rt")
		r.watchFor(nil, r.grace+time.Hour-Tick, w)
		if r.rechecks != 0 {
			t.Errorf("with nobody held back they were decided again %d times", r.rechecks)
		}

		list := w.o.Sessions
		w.o.Sessions = func(context.Context) ([]iamdomain.IssuerCheckedSession, bool, error) {
			return nil, false, errors.New("the rows can't be read")
		}
		if err := w.Step(t.Context()); err == nil || r.rechecks != 1 || w.Waiting() != 1 {
			t.Errorf("with no list: %v, decided again %d times, %d waiting; want an error, once, and the one known of",
				err, r.rechecks, w.Waiting())
		}
		w.o.Sessions = func(context.Context) ([]iamdomain.IssuerCheckedSession, bool, error) {
			return nil, false, nil
		}
		if err := w.Step(t.Context()); err != nil || r.rechecks != 2 {
			t.Errorf("with rows that may lack one: %v, decided again %d times in all, want twice", err, r.rechecks)
		}
		w.o.Sessions = list
		r.watchFor(nil, 2*Tick, w)
		if !w.Unknown(r.sessions["jane"].Check) || r.rechecks < 3 {
			t.Errorf("past the grace: unknown %v, decided again %d times", w.Unknown(r.sessions["jane"].Check), r.rechecks)
		}
	})
}

// A READ THAT FAILS IS NO ANSWER: the last pass read goes on counting, and a node that
// has read none judges nobody. Mutation: take a failed read for "no pass".
func TestAPassThatCantBeReadIsNoPassMissed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		jane := r.sessions["jane"].Check
		w := r.watch()
		r.watchFor(r.duty, 6*time.Hour, w)
		r.readErr = errors.New("the store can't be reached")
		blind := r.watch()
		r.watchFor(nil, 4*time.Hour, w, blind)
		if w.Unknown(jane) {
			t.Error("a store out for less than the grace made the sign-in unknown")
		}
		r.watchFor(nil, 2*time.Hour, w, blind)
		if !w.Unknown(jane) {
			t.Error("the last pass read has stopped counting")
		}
		if blind.Unknown(jane) || blind.Waiting() != 0 {
			t.Error("a node that has read nothing judges")
		}
	})
}

// AFTER EVERY NODE WAS DOWN THE FIRST PASS COMES BEFORE THE JUDGEMENT, and where none
// comes the node judges. Mutation: judge from the first read.
func TestANodeThatStartsWaitsForTheFirstPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		jane := r.sessions["jane"].Check
		r.watchFor(r.duty, time.Hour, r.watch())
		time.Sleep(12 * time.Hour)
		w := r.watch()
		r.watchFor(nil, firstPassWithin-Tick, w)
		if w.Unknown(jane) || w.Waiting() != 0 {
			t.Fatalf("before a first pass could come: unknown %v, %d waiting", w.Unknown(jane), w.Waiting())
		}
		r.watchFor(nil, Tick, w)
		if !w.Unknown(jane) || w.Waiting() != 1 {
			t.Errorf("no pass came: unknown %v, %d waiting", w.Unknown(jane), w.Waiting())
		}
	})
}

// A NODE THAT SLEPT STARTS OVER AS IT WAKES, before its first look too: the pass it knows
// is old because it slept. A sleep too short to age one changes nothing. Mutations: start
// over only at the look, never, or after any pause.
func TestANodeThatSleptWaitsForTheFirstPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		jane := r.sessions["jane"].Check
		w := r.watch()
		r.watchFor(r.duty, 2*time.Hour, w)
		time.Sleep(12 * time.Hour)
		if w.Unknown(jane) {
			t.Error("a node that has just woken judges by the pass it knew")
		}
		r.watchFor(nil, firstPassWithin, w)
		if w.Unknown(jane) || w.Waiting() != 0 || r.rechecks != 0 {
			t.Fatalf("before a first pass could come: unknown %v, %d waiting, %d times decided again",
				w.Unknown(jane), w.Waiting(), r.rechecks)
		}
		r.watchFor(nil, Tick, w)
		if !w.Unknown(jane) || w.Waiting() != 1 {
			t.Errorf("no pass came: unknown %v, %d waiting", w.Unknown(jane), w.Waiting())
		}

		time.Sleep(8 * time.Minute)
		r.watchFor(nil, Tick, w)
		if !w.Unknown(jane) {
			t.Error("a sleep shorter than that made the node start over")
		}
	})
}

// A NODE THAT SLEEPS WHILE THE STORE IS AWAY JUDGES AGAIN, by what it last read, once a
// first pass could have come. One that has read nothing never does. Mutations: judge
// only after a read that succeeds, or without any.
func TestANodeThatSleptWhileTheStoreIsAwayJudgesAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		jane := r.sessions["jane"].Check
		w := r.watch()
		r.watchFor(r.duty, 2*time.Hour, w)
		r.readErr = errors.New("the store can't be reached")
		blind := r.watch()
		r.watchFor(nil, r.grace+2*time.Hour, w, blind)
		if !w.Unknown(jane) {
			t.Fatal("the last pass read has stopped counting before the sleep")
		}

		time.Sleep(8 * time.Hour)
		r.watchFor(nil, firstPassWithin, w, blind)
		if w.Unknown(jane) || w.Waiting() != 0 {
			t.Errorf("before a first pass could come: unknown %v, %d waiting", w.Unknown(jane), w.Waiting())
		}
		r.watchFor(nil, Tick, w, blind)
		if !w.Unknown(jane) || w.Waiting() != 1 {
			t.Errorf("after it: unknown %v, %d waiting, want it judged again", w.Unknown(jane), w.Waiting())
		}
		if blind.Unknown(jane) || blind.Waiting() != 0 {
			t.Error("a node that has read nothing judges")
		}
	})
}

// A SLEEP IS SEEN BY THE WALL CLOCK: the monotonic reading stands still while a machine
// sleeps, so no instant the watch compares holds one. Outside a bubble, whose clock has
// none. Mutation: keep the clock's reading as it is.
func TestTheWatchGoesByTheWallClock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	w := r.watch()
	if err := w.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{w.began, w.stepped, w.o.Now()} {
		if strings.Contains(at.String(), " m=") {
			t.Errorf("the watch holds a monotonic reading: %s", at)
		}
	}
}

// A STORE THAT HANGS KEEPS NOBODY FROM JUDGING: a look ends at its bound, and is no sleep.
// Mutation: look for as long as the caller lasts.
func TestALookThatHangsIsNoSleep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		jane := r.sessions["jane"].Check
		w := r.watch()
		r.watchFor(r.duty, 2*time.Hour, w)
		r.hangs = true
		for began := time.Now(); time.Since(began) < r.grace+2*time.Hour; {
			if err := w.Step(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("a look at a store that hangs came back %v", err)
			}
		}
		if !w.Unknown(jane) {
			t.Error("the node judges nobody while its store hangs")
		}
	})
}

// A CLOCK SET BACK IS A START TOO, or the node would judge nobody until it had caught up
// with the instant it began at. Mutation: count a long pause alone.
func TestANodeWhoseClockIsSetBackStillJudges(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		back := time.Duration(0)
		now := func() time.Time { return time.Now().Add(-back) }
		old := session.IssuerCheck{ID: uuid.NewString(),
			Since: fleettime.New(func() time.Time { return now().Add(-12 * time.Hour) }, nil).Proved()}
		w := r.watchBy(now)
		r.watchFor(nil, Tick, w)
		back = 3 * time.Hour
		r.watchFor(nil, firstPassWithin, w)
		if w.Unknown(old) {
			t.Fatal("the node judges before a first pass could come")
		}
		r.watchFor(nil, Tick, w)
		if !w.Unknown(old) {
			t.Error("the node judges nobody once its clock was set back")
		}
	})
}

// WHOM THE ISSUER CONFIRMS IS SERVED THOUGH NO PASS FINISHES, as where hundreds of others
// are silent: neither unknown nor told of as waiting. Mutation: judge by the pass alone.
func TestSomebodyTheIssuerConfirmsIsServedWhileNoPassFinishes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		id := r.signIn("jane", "rt")
		r.signIn("ann", "rt")
		jane, ann := r.sessions["jane"].Check, r.sessions["ann"].Check
		w := r.watch()
		r.watchFor(r.duty, time.Hour, w)
		for range 12 {
			r.watchFor(nil, 50*time.Minute, w)
			r.confirm(id)
			if w.Unknown(jane) {
				t.Fatal("jane is unknown, whom the issuer confirmed within the hour")
			}
		}
		r.watchFor(nil, Tick, w)
		if !w.Unknown(ann) || w.Waiting() != 1 {
			t.Errorf("ann, whom nobody confirms: unknown %v, %d waiting, want her alone", w.Unknown(ann), w.Waiting())
		}
	})
}

// confirm is the issuer's yes about one sign-in, kept as the duty keeps it.
func (r *rig) confirm(id uuid.UUID) {
	r.t.Helper()
	c, _, err := r.fleet.IssuerCheck(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	c.Answered = fleettime.New(nil, nil).Proved()
	if _, kept, err := r.fleet.UpdateIssuerCheck(r.t.Context(), c); err != nil || !kept {
		r.t.Fatalf("keep the issuer's yes: %v, %v", kept, err)
	}
}

// WHOM THE ISSUER CONFIRMED IS KNOWN BEFORE THE HOUR IS OVER, so a store that goes away
// just then takes nobody's session. Mutation: read the answers once the pass is an hour old.
func TestTheAnswersAreReadBeforeTheyDecide(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.grace = 0
		id := r.signIn("jane", "rt")
		jane := r.sessions["jane"].Check
		w := r.watch()
		r.watchFor(r.duty, 3*time.Hour, w)
		r.watchFor(nil, 40*time.Minute, w)
		r.confirm(id)
		r.watchFor(nil, 5*time.Minute, w)
		r.readErr = errors.New("the store can't be reached")
		r.watchFor(nil, 40*time.Minute, w)
		if w.Unknown(jane) {
			t.Error("jane is unknown, whom the issuer confirmed 45 minutes ago")
		}
		r.watchFor(nil, 20*time.Minute, w)
		if !w.Unknown(jane) {
			t.Error("jane is served, whom nobody has confirmed for over an hour")
		}
	})
}

// ANSWERS THAT CAN'T BE READ ARE A FAILED READ: a node that knows the pass alone, and so
// not whom the issuer has confirmed since, doesn't judge by it. Mutation: take the pass over
// where the answers failed.
func TestAPassReadWithoutTheAnswersJudgesNobody(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signIn("jane", "rt")
		jane := r.sessions["jane"].Check
		r.watchFor(r.duty, time.Hour)
		r.watchFor(nil, 6*time.Hour)
		r.listErr = errors.New("the store can't be reached")
		w := r.watch()
		r.watchFor(nil, time.Hour, w)
		if w.Unknown(jane) || w.Waiting() != 0 {
			t.Error("a node that can't read the answers judges")
		}
		r.listErr = nil
		r.watchFor(nil, Tick, w)
		if !w.Unknown(jane) {
			t.Error("jane is served, whom nobody has confirmed for six hours")
		}
	})
}

// A PASS IS WRITTEN DOWN ONLY WHERE IT LEFT NOTHING OPEN: not on a list that may lack a
// session, not where an end failed or somebody past their time hasn't had their chance,
// not where nobody signed in through the issuer, and it carries when it began. A session
// this build can't read holds up nothing. Mutation: write one down whatever it left.
func TestOnlyAFinishedPassIsWrittenDown(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set  func(*rig)
		want bool
	}{
		"nothing left":    {func(r *rig) { r.signIn("jane", "rt") }, true},
		"a silent issuer": {func(r *rig) { r.signIn("jane", "rt"); r.issuer.answer = silent }, false},
		"inside the grace": {func(r *rig) {
			r.signIn("jane", "rt")
			r.issuer.answer, r.grace = silent, 10*time.Hour
		}, true},
		"one not read": {func(r *rig) {
			r.signIn("jane", "rt")
			r.sessions["old"] = iamdomain.IssuerCheckedSession{Lineage: "old", PersonID: "p-old"}
		}, true},
		"nobody signed in":  {func(*rig) {}, false},
		"a list in part":    {func(r *rig) { r.signIn("jane", "rt"); r.whole = false }, false},
		"an end that fails": {func(r *rig) { r.signIn("jane", ""); r.duty.o.End = failingEnd }, false},
		"some not asked yet": {func(r *rig) {
			r.signIn("bob", "rt") // whom it answers about, and then nobody
			r.issuer.answer = func(_ int, subject string) error {
				if subject == "bob" {
					return nil
				}
				return down()
			}
			r.signInAll(3 * asksAtOnce)
		}, false},
		"a record the list missed": {func(r *rig) {
			r.signIn("jane", "rt")
			r.duty.o.Records = missing{r}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				c.set(r)
				time.Sleep(6 * time.Hour)
				began := fleettime.New(nil, nil).Proved()
				stepErr := r.duty.Step(t.Context())
				p, ok, err := r.fleet.IssuerPass(t.Context())
				if err != nil || ok != c.want || ok && !p.Finished.Equal(began) {
					t.Errorf("the pass kept is %+v, %v, %v (the step: %v), want one: %v", p, ok, err, stepErr, c.want)
				}
			})
		})
	}
}

// ONE PERSON'S TROUBLE HOLDS NO PASS UP: an issuer that now refuses one and is now silent
// about them, past their time, leaves everybody else's sessions served, and the alarm
// tells of nobody. Where it confirms nobody else either, the passes stop counting.
// Mutations: let whoever hasn't had their chance hold it up; let nobody.
func TestOnePersonsTroubleHoldsNoPassUp(t *testing.T) {
	t.Parallel()
	for name, others := range map[string]bool{"the others confirmed": true, "nobody confirmed": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.signIn("ann", "rt")
				r.signIn("bob", "rt")
				for i := range 12 { // so the issuer confirms somebody every five minutes
					r.watchFor(r.duty, 5*time.Minute)
					r.signIn(fmt.Sprint("p", i), "rt")
				}
				bob, odd := r.sessions["bob"].Check, false
				r.issuer.answer = func(_ int, subject string) error {
					if subject != "ann" && others {
						return nil
					}
					if odd = !odd; odd {
						return about("consent_required")
					}
					return down()
				}
				w := r.watch()
				unknown, told := false, 0
				for range 24 * time.Hour / Tick {
					r.watchFor(r.duty, Tick, w)
					unknown = unknown || w.Unknown(bob) && r.sessions["bob"].Lineage != ""
					told = max(told, w.Waiting())
				}
				if others && (len(r.ended) != 0 || unknown || told != 0) {
					t.Errorf("with only ann in trouble: bob unknown %v, ended %v, %d told of as waiting; want none of it",
						unknown, r.ended, told)
				}
				if !others && !unknown && len(r.ended) == 0 {
					t.Errorf("with nobody confirmed nobody is unknown or ended, sessions %v", r.sessions)
				}
			})
		})
	}
}

// WHAT WAS FOUND STANDS WHILE NOBODY ANSWERS THE CLAIM, answers at hand included, or a
// store that takes no write would clear the figures that say so. Another holder clears
// them, but for an answer not kept yet, and that is gone once it is written. Mutations:
// clear all as the lease is lost; keep all; forget the answers at hand.
func TestTheStandingOutlivesAClaimNobodyAnswers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.signInAll(8)
		time.Sleep(2 * time.Hour)
		claim, out := r.duty.o.Claim, false
		r.duty.o.Claim = func(ctx context.Context, wanted bool) (bool, error) {
			if out {
				return false, errors.New("the store can't be reached")
			}
			return claim(ctx, wanted)
		}
		r.noWritesUntil = time.Now().Add(24 * time.Hour)
		r.stepFor(r.duty, Tick)
		found := r.duty.Standing()
		if !found.Held || found.SignIns != 8 || found.Unanswered == 0 || found.Unkept != 1 {
			t.Fatalf("the premise's standing is %+v", found)
		}
		out = true
		for minute := range 60 {
			time.Sleep(Tick)
			if err := r.duty.Step(t.Context()); err == nil {
				t.Fatal("a claim nobody answered passed")
			}
			if s := r.duty.Standing(); s != found {
				t.Fatalf("minute %d without an answer to the claim: %+v, want %+v", minute, s, found)
			}
		}
		out, r.holder = false, r.node(r.issuer, binding{})
		r.stepFor(r.duty, Tick)
		if s := r.duty.Standing(); s != (Standing{Unkept: 1}) {
			t.Errorf("beside another holder: %+v, want the answer at hand alone", s)
		}
		r.noWritesUntil = time.Time{}
		r.stepFor(r.duty, Tick)
		if s := r.duty.Standing(); s != (Standing{}) {
			t.Errorf("once it is written: %+v, want nothing", s)
		}
	})
}

func failingEnd(context.Context, iamdomain.IssuerCheckedSession, Why) error {
	return errors.New("the identity log can't be reached")
}

func (r *rig) IssuerPass(ctx context.Context) (coord.IssuerPass, bool, error) {
	if r.hangs {
		<-ctx.Done()
		return coord.IssuerPass{}, false, ctx.Err()
	}
	if r.readErr != nil {
		return coord.IssuerPass{}, false, r.readErr
	}
	return r.fleet.IssuerPass(ctx)
}

func (r *rig) PutIssuerPass(ctx context.Context, p coord.IssuerPass) error {
	return r.fleet.PutIssuerPass(ctx, p)
}
