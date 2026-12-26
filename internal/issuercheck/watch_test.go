package issuercheck

import (
	"context"
	"errors"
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
	w, err := NewWatch(WatchOptions{Passes: r, Fleet: fleettime.New(nil, nil),
		Sessions: r.duty.o.Sessions, Grace: func() time.Duration { return r.grace }})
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
			if err := w.Step(r.t.Context()); err != nil && r.readErr == nil {
				r.t.Fatalf("the watch: %v", err)
			}
		}
	}
}

// WHERE NOBODY ASKS ANY MORE, a sign-in is unknown an hour and the grace after the last
// finished pass and not before, told of from the first hour, and known again with the
// next one. A session a password opened is never unknown, nor a sign-in younger than
// that. Mutations: judge at the hour, or leave out the sign-in's own age.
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
		if w.Unknown(jane) {
			t.Error("inside the grace the sign-in is unknown")
		}
		r.watchFor(nil, passEvery+3*Tick, w)
		young := session.IssuerCheck{ID: uuid.NewString(), Since: fleettime.New(nil, nil).Proved()}
		if !w.Unknown(jane) || w.Unknown(session.IssuerCheck{}) || w.Unknown(young) {
			t.Errorf("past the grace: unknown %v, a password's %v, a new sign-in's %v; want the first alone",
				w.Unknown(jane), w.Unknown(session.IssuerCheck{}), w.Unknown(young))
		}

		r.watchFor(r.duty, Tick, w)
		if w.Unknown(jane) || w.Waiting() != 0 || len(r.ended) != 0 {
			t.Errorf("after the next pass: unknown %v, %d waiting, ended %v", w.Unknown(jane), w.Waiting(), r.ended)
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

// A PASS IS WRITTEN DOWN ONLY WHERE IT LEFT NOTHING OPEN: not on a list that may lack a
// session, not where an end failed, not where nobody signed in through the issuer, and
// it carries when it began. Mutation: write one down whatever it left.
func TestOnlyAFinishedPassIsWrittenDown(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set  func(*rig)
		want bool
	}{
		"nothing left":      {func(r *rig) { r.signIn("jane", "rt") }, true},
		"a silent issuer":   {func(r *rig) { r.signIn("jane", "rt"); r.issuer.answer = silent }, true},
		"nobody signed in":  {func(*rig) {}, false},
		"a list in part":    {func(r *rig) { r.signIn("jane", "rt"); r.whole = false }, false},
		"an end that fails": {func(r *rig) { r.signIn("jane", ""); r.duty.o.End = failingEnd }, false},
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

func failingEnd(context.Context, iamdomain.IssuerCheckedSession, Why) error {
	return errors.New("the identity log can't be reached")
}

func (r *rig) IssuerPass(ctx context.Context) (coord.IssuerPass, bool, error) {
	if r.readErr != nil {
		return coord.IssuerPass{}, false, r.readErr
	}
	return r.fleet.IssuerPass(ctx)
}

func (r *rig) PutIssuerPass(ctx context.Context, p coord.IssuerPass) error {
	return r.fleet.PutIssuerPass(ctx, p)
}
