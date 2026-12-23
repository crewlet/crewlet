package duty_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// wall is a bubble's clock.
type wall struct{}

func (wall) Now() time.Time { return time.Now().UTC() }

// slowPass is a daily pass of eight minutes, more than twice a lease's life.
type slowPass struct {
	mu           sync.Mutex
	began, ended int
	stopped      bool
	// over is told passTakes after a pass begins, on the bubble's clock.
	over func() <-chan time.Time
}

const passTakes = 8 * time.Minute

func (*slowPass) Assigned() bool { return true }

func (m *slowPass) Run(ctx context.Context, _ time.Time, _, _ []advisor.Stored) (duty.ModelRun, error) {
	m.mu.Lock()
	m.began++
	m.mu.Unlock()
	select {
	case <-m.over():
		m.mu.Lock()
		defer m.mu.Unlock()
		m.ended++
		return duty.ModelRun{Concluded: true, Summary: map[string]int{"listed": 0}}, nil
	case <-ctx.Done():
		m.mu.Lock()
		defer m.mu.Unlock()
		m.stopped = true
		return duty.ModelRun{}, ctx.Err()
	}
}

func (*slowPass) Summarize(context.Context, time.Time, advisor.Report) (*string, error) {
	return nil, nil
}

func (m *slowPass) state() (began, ended int, stopped bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.began, m.ended, m.stopped
}

// beforeThePass is a duty on a bubble's clock, five minutes before its day's pass is due, with
// one finding to look into, and starts serving: its look flies as the pass begins.
//
//fixedwait:bubble
func beforeThePass(ctx context.Context, t *testing.T, claim func(context.Context) (bool, error)) (*fakeLog,
	*fakeLook, *slowPass) {

	t.Helper()
	midnight := wall{}.Now()
	l := &fakeLog{clock: wall{}, live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, midnight, 0)},
		runs: []duty.Run{{ID: "yesterday", StartedAt: fleettime.StoredStarted(midnight.Add(-12 * time.Hour)),
			Scopes: []duty.ScopeRun{{Scope: string(advisor.GroupModel), Status: duty.ScopeDone}}}}}
	p := &fakeLook{release: make(chan struct{}), gave: make(chan struct{})}
	m := &slowPass{over: func() <-chan time.Time { return time.After(passTakes) }}
	d := newDuty(l, &fakeReader{signature: "r1", observed: []advisor.Observation{l.live[0].Observation}}, nil, &clock{})
	d.Now, d.Fleet, d.Model, d.Look, d.Claim = wall{}.Now, fleettime.New(wall{}.Now, nil), m, p, claim
	time.Sleep(duty.ModelPassHour*time.Hour - 5*time.Minute)
	go d.Serve(ctx)
	time.Sleep(7 * time.Minute)
	synctest.Wait()
	if began, ended, _ := m.state(); began != 1 || ended != 0 || len(p.looks()) != 1 {
		t.Fatalf("premise: %d passes begun and %d ended beside %d looks, want one pass and one look going", began,
			ended, len(p.looks()))
	}
	return l, p, m
}

// A STEP LONGER THAN THE LEASE KEEPS IT: the claim is renewed beside the day's pass, so a peer
// that asks every minute never has the duty, and a look in flight keeps what it finds once the
// step's own claim would have run out. Mutation: claim it only as a step begins.
func TestAStepLongerThanTheLeaseKeepsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		var mu sync.Mutex
		owner, until := "", time.Time{}
		claim := func(who string) func(context.Context) (bool, error) {
			return func(context.Context) (bool, error) {
				mu.Lock()
				defer mu.Unlock()
				if owner != who && time.Now().Before(until) {
					return false, nil
				}
				owner, until = who, time.Now().Add(duty.LeaseTTL)
				return true, nil
			}
		}
		l, p, m := beforeThePass(ctx, t, claim("this"))
		peer := claim("a peer")
		for minute := range int(passTakes / time.Minute) {
			if held, _ := peer(ctx); held {
				t.Fatalf("a peer has the duty %d minutes into the wait", minute)
			}
			time.Sleep(time.Minute)
			if minute == 4 {
				p.release <- struct{}{}
				<-p.gave
			}
		}
		synctest.Wait()
		l.mu.Lock()
		defer l.mu.Unlock()
		if _, ended, stopped := m.state(); ended != 1 || stopped || l.runs[len(l.runs)-1].Model == nil {
			t.Errorf("the pass ended %d times, stopped %t, and the last run is %+v; want it whole and recorded",
				ended, stopped, l.runs[len(l.runs)-1])
		}
		if len(l.looked) != 1 || l.looks[0].Ended.IsZero() || l.looks[0].Failed {
			t.Errorf("the look beside it kept %+v and stands as %+v, want its answer and its end", l.looked, l.looks[0])
		}
		stop()
		synctest.Wait()
	})
}

// A STEP ENDS WITH ITS LEASE: once a peer has the duty, or nobody has answered a renewal for the
// lease's TTL, the pass and the look beside it stop and nothing of either is recorded, then or
// when the lease comes back, so the next holder runs both whole. A renewal or two that fail end
// nothing. Mutations: let the step run on; end it on the first failure; record what it cut.
func TestAStepEndsWithItsLease(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer error
		goesOn time.Duration
		within time.Duration
	}{
		"a peer has it":         {nil, 0, duty.Tick},
		"nobody answers for it": {errors.New("coord: the store is unreachable"), duty.Tick, duty.LeaseTTL},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(t.Context())
				var mu sync.Mutex
				held := true
				l, p, m := beforeThePass(ctx, t, func(context.Context) (bool, error) {
					mu.Lock()
					defer mu.Unlock()
					if held {
						return true, nil
					}
					return false, tc.answer
				})
				set := func(to bool) {
					mu.Lock()
					defer mu.Unlock()
					held = to
				}
				set(false)
				time.Sleep(tc.goesOn)
				synctest.Wait()
				if _, _, stopped := m.state(); stopped {
					t.Fatalf("the pass stopped %s after the renewals began to fail", tc.goesOn)
				}
				time.Sleep(tc.within - tc.goesOn)
				synctest.Wait()
				l.mu.Lock()
				_, _, stopped := m.state()
				if !stopped || !p.wasStopped() || len(l.runs) != 2 || len(l.looked) != 0 || !l.looks[0].Ended.IsZero() {
					t.Errorf("%s on: the pass stopped %t, the look %t; runs %+v, answers %+v, the look %+v; want both "+
						"stopped and nothing recorded", tc.within, stopped, p.wasStopped(), l.runs, l.looked, l.looks[0])
				}
				l.mu.Unlock()

				set(true)
				time.Sleep(passTakes + 2*duty.Tick)
				synctest.Wait()
				l.mu.Lock()
				defer l.mu.Unlock()
				if slices.ContainsFunc(l.runs, func(r duty.Run) bool { return r.Status == duty.RunFailed }) ||
					!slices.ContainsFunc(l.runs, func(r duty.Run) bool {
						return r.Kind == advisordomain.RunKindLook && r.Status == duty.RunInterrupted
					}) {
					t.Errorf("with the lease back: runs %+v, want the look closed as interrupted and the pass not "+
						"recorded as failed", l.runs)
				}
				if began, ended, _ := m.state(); began != 2 || ended != 1 {
					t.Errorf("with the lease back %d passes began and %d ended, want it run again whole", began, ended)
				}
				stop()
				synctest.Wait()
			})
		})
	}
}
