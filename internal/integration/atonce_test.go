package integration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// The loop visits several surfaces at once. Every test here runs it in a bubble, where time
// passes only while nothing is at work, so what a surface waits for is another's visit and
// never a slow machine.

// passes is what the passes of a loop's surfaces did, and which of them wait.
type passes struct {
	mu    sync.Mutex
	order []Kind // as they began
	at    int    // how many are at work
	most  int    // the most that were at once
	hold  map[Kind]chan error
	rests map[Kind]Kind // what a surface rests on
}

// holding has the passes at kinds wait until they are let go or their time is over.
func holding(kinds ...Kind) *passes {
	p := &passes{hold: map[Kind]chan error{}}
	for _, kind := range kinds {
		p.hold[kind] = make(chan error)
	}
	return p
}

// begun is how many passes began at kind.
func (p *passes) begun(kind Kind) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(slices.DeleteFunc(slices.Clone(p.order), func(k Kind) bool { return k != kind }))
}

// state is how many passes began, how many are at work, and the most that were at once.
func (p *passes) state() (begun, at, most int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.order), p.at, p.most
}

// pass is a surface whose passes p follows.
type pass struct {
	kind Kind
	of   *passes
}

func (s pass) Kind() Kind { return s.kind }

func (s pass) Reconcile(ctx context.Context) ([]Finding, error) {
	p := s.of
	p.mu.Lock()
	p.order, p.at = append(p.order, s.kind), p.at+1
	p.most = max(p.most, p.at)
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.at--
		p.mu.Unlock()
	}()
	held := p.hold[s.kind]
	if held == nil {
		return nil, nil
	}
	select {
	case err := <-held:
		return nil, err
	case <-ctx.Done():
		time.Sleep(windsUp) //fixedwait:simulated the time a pass that was stopped takes to be over
		return nil, ctx.Err()
	}
}

// windsUp is how long a pass that was stopped takes to be over.
const windsUp = time.Second

// apps are n connections, by name.
func apps(n int) []Kind {
	out := make([]Kind, n)
	for i := range out {
		out[i] = Kind(fmt.Sprintf("app-%02d", i+1))
	}
	return out
}

// passDeadline is how long the engine lets one pass take (setup.PassDeadline).
const passDeadline = 4 * time.Minute

// looped is a loop on the bubble's clock over p's passes at own, this build's, and at
// connected, with the engine's deadline on each.
func looped(t *testing.T, p *passes, store Store, claim DutyFunc, connected []Kind, own ...Kind) *Worker {
	t.Helper()
	regs := func(kinds []Kind, module string) (out []Registration) {
		for _, kind := range kinds {
			out = append(out, Registration{Reconciler: pass{kind, p}, Module: module, RestsOn: p.rests[kind]})
		}
		return out
	}
	w, err := New(Options{
		Registrations: regs(own, ""), Store: store, ClaimDuty: claim,
		Connections: func([]State) []Registration { return regs(connected, "app") },
		Guard: func(ctx context.Context, _ Kind) (context.Context, func(), bool, error) {
			bounded, cancel := context.WithTimeout(ctx, passDeadline)
			return bounded, cancel, true, nil
		},
		Spread: func(d time.Duration) time.Duration { return d },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return w
}

// AN APP THAT DOES NOT ANSWER HOLDS UP NO OTHER: every other surface is visited in the same
// sweep, the last by name too, and so they are in the sweep of a setting saved meanwhile. The
// one still at work is not begun a second time, and is looked at again once its pass is over,
// since that pass may have read what the save replaced.
//
// Mutation: visit one surface at a time, have a sweep wait for its visits, begin a second
// visit at a surface, or forget the look it is owed, and this goes red.
func TestAnAppThatDoesNotAnswerHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		all := apps(12)
		p := holding(all[0])
		store := newStore()
		w := looped(t, p, store, nil, all)
		w.Start(t.Context())
		defer w.Stop()

		visited := func(when string, want int) {
			t.Helper()
			for _, kind := range all[1:] {
				if got := p.begun(kind); got != want {
					t.Errorf("%s, %s was visited %d times, want %d", when, kind, got, want)
				}
			}
			if got := p.begun(all[0]); got != 1 {
				t.Errorf("%s, %d passes began at the app that does not answer, want its one", when, got)
			}
		}
		synctest.Wait()
		visited("while the first does not answer", 1)

		saved := func() {
			w.MarkStale()
			time.Sleep(WakeSettle)
			synctest.Wait()
		}
		saved()
		visited("a moment after a save", 2)
		time.Sleep(Interval)
		saved()
		visited("a moment after the save that follows a tick", 3)

		time.Sleep(passDeadline + Interval)
		synctest.Wait()
		if row := store.get(t, all[0]); row.LastError == "" || p.begun(all[0]) != 2 {
			t.Errorf("once its pass was over the app was visited %d times and stands as %+v, want the "+
				"pass that failed and the look the save asked for", p.begun(all[0]), row)
		}
	})
}

// NO MORE THAN [AtOnce] SURFACES ARE VISITED TOGETHER, and the next is begun when one of them
// is done: on its own time, not the sweep's, and with the duty claimed again. A loop that
// stops waits for those at work.
//
// Mutation: bound nothing, stamp a visit with the sweep's reading of the clock, or let Stop
// return with a visit at work, and this goes red.
func TestNoMoreThanAFewSurfacesAreVisitedTogether(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		all := apps(AtOnce + 2)
		p := holding(all...)
		store := newStore()
		claims := 0
		w := looped(t, p, store, func(context.Context) (bool, error) { claims++; return true, nil }, all)
		w.Start(t.Context())
		synctest.Wait()
		if begun, at, _ := p.state(); begun != AtOnce || at != AtOnce || claims != 1+AtOnce {
			t.Fatalf("%d passes began and %d are at work on %d claims of the duty, want %d on one each and the "+
				"sweep's", begun, at, claims, AtOnce)
		}

		time.Sleep(time.Minute)
		began := time.Now().UTC()
		p.hold[all[1]] <- nil
		synctest.Wait()
		if begun, at, most := p.state(); begun != AtOnce+1 || at != AtOnce || most != AtOnce || claims != 2+AtOnce {
			t.Errorf("with one done, %d passes began and %d are at work, %d at most, on %d claims; want the next",
				begun, at, most, claims)
		}
		p.hold[all[AtOnce]] <- nil
		synctest.Wait()
		if row := store.get(t, all[AtOnce]); !row.LastAttemptAt.Equal(began) {
			t.Errorf("a visit that waited for its place is stamped %s, want %s", row.LastAttemptAt, began)
		}

		w.Stop()
		if _, at, most := p.state(); at != 0 || most != AtOnce {
			t.Errorf("the loop stopped with %d passes at work, and %d at most were at once", at, most)
		}
	})
}

// WHAT RESTS ON ONE SURFACE IS VISITED ONE AFTER ANOTHER, that one first, whatever their names
// say: Atlassian makes the accounts that Jira and Confluence sign in as, and a module's
// products share a guard with the connection they rest on. Nothing else waits for them, and
// a sweep passes over all of them while one is at work.
//
// Mutation: give each a place of its own, keep the order of their names, or begin a visit
// beside a row at work, and this goes red.
func TestWhatRestsOnOneSurfaceIsVisitedOneAfterAnother(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := holding("suite", "mail", KindAtlassian)
		p.rests = map[Kind]Kind{
			"ads": "suite", "docs": "suite", "mail": "suite", KindJira: KindAtlassian, KindConfluence: KindAtlassian,
		}
		store := newStore(State{Kind: "docs", Module: "app", NextAttemptAt: time.Now().Add(time.Minute)})
		w := looped(t, p, store, nil, []Kind{"ads", "desk", "docs", "mail", "suite"}, KindConfluence, KindJira, KindAtlassian)
		w.Start(t.Context())
		defer w.Stop()
		visited := func(when string, want ...Kind) {
			t.Helper()
			synctest.Wait()
			p.mu.Lock()
			defer p.mu.Unlock()
			if order := slices.DeleteFunc(slices.Clone(p.order), func(k Kind) bool {
				return !slices.Contains([]Kind{"suite", "ads", "docs", "mail"}, k)
			}); !slices.Equal(order, want) {
				t.Errorf("%s, what rests on the suite was visited as %v, want %v", when, order, want)
			}
		}
		visited("at first", "suite")
		if p.begun("desk") != 1 || p.begun(KindAtlassian) != 1 || p.begun(KindJira)+p.begun(KindConfluence) != 0 {
			t.Errorf("while the first of each row is at work the passes began at %v", p.order)
		}
		p.hold["suite"] <- nil
		visited("with the suite done", "suite", "ads", "mail")
		time.Sleep(time.Minute + Interval)
		visited("with one at work and another come due", "suite", "ads", "mail")
		before := p.begun("desk")
		delete(p.rests, "mail") // the save takes it off the suite
		w.MarkStale()
		time.Sleep(WakeSettle)
		visited("with one at work and a setting saved", "suite", "ads", "mail")
		if p.begun("desk") != before+1 {
			t.Errorf("the save's look at what rests on nothing waited: %v", p.order)
		}
		p.rests["mail"] = "suite"
		p.hold["mail"] <- nil
		time.Sleep(Interval)
		visited("a sweep after they were done", "suite", "ads", "mail", "suite")
		p.hold["suite"] <- nil
		visited("with the suite done again", "suite", "ads", "mail", "suite", "ads", "docs", "mail")
	})
}

// A SAVE'S LOOK IS STILL OWED WHERE ITS SWEEP STOPPED SHORT, on a duty the coordination store
// could not say is held: the next sweep makes it, whatever the surface's cadence, and once.
//
// Mutation: drop what the stopped sweep had left, at either place it stops, and this goes red.
func TestASavesLookOutlivesASweepThatStops(t *testing.T) {
	t.Parallel()
	own, connected := []Kind{KindAtlassian, KindJira}, []Kind{"app-1", "app-2"}
	all := slices.Concat(own, connected)
	for lost := 2; lost <= 5; lost++ {
		synctest.Test(t, func(t *testing.T) {
			var claims int
			claim := func(context.Context) (bool, error) {
				if claims++; claims == lost {
					return false, errors.New("the store did not answer")
				}
				return true, nil
			}
			var rows []State
			for _, kind := range all {
				rows = append(rows, State{Kind: kind, NextAttemptAt: time.Now().Add(24 * time.Hour)})
			}
			p := holding()
			p.rests = map[Kind]Kind{KindJira: KindAtlassian}
			w := looped(t, p, newStore(rows...), claim, connected, own...)
			w.MarkStale()
			for range 3 {
				w.Tick(t.Context())
			}
			for _, kind := range all {
				if got := p.begun(kind); got != 1 {
					t.Errorf("claim %d was lost: %s was looked at %d times for one save, want once", lost, kind, got)
				}
			}
		})
	}
}

// WHAT A PASS SAID OF THE SETTINGS A SAVE REPLACED DOES NOT STAND: a surface that was not in
// the company when its pass began is asked again, though that pass ends after the save.
//
// Mutation: hold an owed look to what the last pass said, and this goes red.
func TestAPassThatASaveOvertookIsMadeAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := holding("desk")
		store := newStore()
		w := looped(t, p, store, nil, []Kind{"desk"})
		w.Start(t.Context())
		defer w.Stop()
		synctest.Wait()
		w.MarkStale()
		time.Sleep(WakeSettle)
		synctest.Wait()
		p.hold["desk"] <- ErrNotConfigured
		time.Sleep(Interval)
		synctest.Wait()
		if got := p.begun("desk"); got != 2 {
			t.Fatalf("the surface was asked %d times, want again after the save", got)
		}
		p.hold["desk"] <- nil
		synctest.Wait()
		if row := store.get(t, "desk"); row.Report.Phase != PhaseReady {
			t.Errorf("the surface the save connected stands as %+v", row)
		}
	})
}
