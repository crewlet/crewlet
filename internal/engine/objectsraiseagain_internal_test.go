package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/statelog"
)

// AN ELECTION THAT OUTLASTS THE BOOT'S WAIT IS NO REFUSAL: each node asks again
// by itself, one raise at a time under the lease, the bucket ends at the largest
// figure, and no node's alarm ever stands.
func TestARaiseAnElectionHeldUpIsMadeOnceThereIsALeader(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const election = 45 * time.Second
		leases := &refusalsSeen{Backend: coordmemory.New(), refused: make(chan struct{})}
		bucket := &electingBucket{elected: make(chan struct{}), fleetBucket: &fleetBucket{
			held: gib, entered: make(chan struct{}), gate: leases.refused}}
		time.AfterFunc(election, func() { close(bucket.elected) })
		room := budgetOf{Limit: 100 * gib, Committed: gib}
		small := bootsBeside(t, bucket, leases, room, 2*gib, "node-a")
		large := bootsBeside(t, bucket, leases, room, 3*gib, "node-b")
		if len(bucket.history) != 0 {
			t.Fatalf("the bucket was raised (%v) while its stream had no leader", bucket.history)
		}
		for range 2 * election / time.Second {
			for _, e := range []*Engine{small, large} {
				if alarm, fired := raiseAlarm(e); fired {
					t.Fatalf("an election raised the alarm: %s", alarm.Detail)
				}
			}
			time.Sleep(time.Second)
			synctest.Wait()
		}
		if bucket.held != 3*gib || bucket.overlapped || !bucket.neverLowered() {
			t.Errorf("the bucket holds %d after the election (history %v, overlapped %v), want the largest "+
				"figure, one raise at a time", bucket.held, bucket.history, bucket.overlapped)
		}
		if small.objects.raise.Load() != nil || large.objects.raise.Load() != nil {
			t.Error("a raise is still owed after the bucket holds the largest figure")
		}
	})
}

// A NODE THAT CANNOT ASK FOR LONG TELLS A PERSON, AND ITS NEXT ANSWER ENDS THAT
// WITHOUT A BOOT: the alarm waits out [statelog.ObjectsRaiseGrace] and says what
// could not be read, and then the bucket is raised, or the broker's refusal
// stands in its place as it would from a boot.
func TestARaiseLongUnaskedIsAnAlarmUntilItsAnswer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		room budgetOf
		says string
	}{
		{"raised", budgetOf{Limit: 100 * gib, Committed: gib}, ""},
		{"refused", budgetOf{Limit: 3 * gib, Committed: gib}, "coordination records keep"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				away := 2 * statelog.ObjectsRaiseGrace
				booted := time.Now()
				bucket := &electingBucket{elected: make(chan struct{}), fleetBucket: &fleetBucket{held: gib}}
				time.AfterFunc(away, func() { close(bucket.elected) })
				e := bootsBeside(t, bucket, coordmemory.New(), c.room, 4*gib, "node-a")
				time.Sleep(time.Until(booted.Add(statelog.ObjectsRaiseGrace - 1)))
				if alarm, fired := raiseAlarm(e); fired {
					t.Fatalf("the alarm stood before the grace: %s", alarm.Detail)
				}
				time.Sleep(time.Nanosecond)
				alarm, fired := raiseAlarm(e)
				for _, want := range []string{"4.0 GiB", "had no leader", "goes on asking by itself"} {
					if !fired || !strings.Contains(alarm.Detail, want) {
						t.Errorf("at the grace the alarm (up %v) says %q, which does not say %q", fired, alarm.Detail, want)
					}
				}
				time.Sleep(away)
				synctest.Wait()
				alarm, fired = raiseAlarm(e)
				if raised := bucket.held == 4*gib; raised != (c.says == "") || fired != (c.says != "") {
					t.Fatalf("once it could ask, the bucket holds %d and the alarm is up %v (%s)", bucket.held, fired, alarm.Detail)
				}
				if !strings.Contains(alarm.Detail, c.says) || strings.Contains(alarm.Detail, "goes on asking") {
					t.Errorf("a broker that refused reads %q, want its own reason alone", alarm.Detail)
				}
			})
		})
	}
}

// THE GRACE OUTLASTS WHAT PASSES BY ITSELF, the longest of which is the lease of
// a node that died while it raised the bucket.
func TestTheRaisesGraceOutlastsADeadHoldersLease(t *testing.T) {
	t.Parallel()
	if lease := 2 * jsprovision.Clustered(true).Budget(); statelog.ObjectsRaiseGrace <= lease {
		t.Errorf("a raise unasked is an alarm after %v, while a dead node's lease stands for %v",
			statelog.ObjectsRaiseGrace, lease)
	}
}

// ONLY WHAT COULD NOT BE ASKED IS ASKED AGAIN: a reservation or a room unread, a
// lease not had and a raise with no outcome are; a refusal is the next boot's.
func TestOnlyARaiseNotAskedForIsAskedAgain(t *testing.T) {
	t.Parallel()
	roomy := roomyQueue{budgetOf: budgetOf{Limit: 100 * gib, Committed: gib}}
	full := roomyQueue{budgetOf: budgetOf{Limit: 3 * gib, Committed: gib}}
	silent := errors.New("nobody answered")
	for _, c := range []struct {
		name  string
		out   Backends
		again bool
	}{
		{"a reservation it could not read", Backends{Objects: &failingBucket{usage: silent}, Queue: roomy}, true},
		{"a room it could not read", Backends{Objects: &failingBucket{}, Queue: unreadRoom{}}, true},
		{"a lease it could not have", Backends{Objects: &failingBucket{}, Queue: roomy, Coord: noLeases{}}, true},
		{"a raise with no outcome", Backends{Objects: &failingBucket{raise: silent}, Queue: roomy}, true},
		{"a broker with no room", Backends{Objects: &failingBucket{}, Queue: full}, false},
		{"a broker that states no limit", Backends{Objects: &failingBucket{},
			Queue: roomyQueue{budgetOf: budgetOf{Limit: -1}}}, false},
		{"a broker that granted less", Backends{Objects: &failingBucket{}, Queue: roomy}, false},
	} {
		if c.out.Coord == nil {
			c.out.Coord = coordmemory.New()
		}
		b := testBootstrap(t)
		b.Store.Objects.NatsMaxBytes = 4 * gib
		e := &Engine{objects: &objectStore{}, backends: &c.out}
		e.raiseObjectsAtBoot(t.Context(), &b, "node-a")
		owed, again := e.objects.raise.Load(), e.objects.raising != nil
		e.stopObjectCollector()
		if owed == nil || again != c.again || owed.Unasked.IsZero() == c.again {
			t.Errorf("%s: owed %+v and asked again %v, want asked again %v", c.name, owed, again, c.again)
		}
	}
}

// A STOP ENDS THE ASKING AT ONCE, between two asks and inside one, and nothing
// asks after it.
func TestAStopEndsTheAskingForARaise(t *testing.T) {
	t.Parallel()
	for name, into := range map[string]time.Duration{
		"between two asks": objectsRaiseAgain / 2,
		"inside an ask":    objectsRaiseAgain + jsprovision.Election/2,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				bucket := &electingBucket{fleetBucket: &fleetBucket{held: gib}}
				e := bootsBeside(t, bucket, coordmemory.New(), budgetOf{Limit: 100 * gib, Committed: gib}, 2*gib, "node-a")
				time.Sleep(into)
				synctest.Wait()
				stopped, owed := time.Now(), e.objects.raise.Load()
				e.stopObjectCollector()
				if took := time.Since(stopped); took != 0 {
					t.Errorf("the stop took %v, want it at once", took)
				}
				if got := e.objects.raise.Load(); owed == nil || got != owed {
					t.Errorf("the stop reads as an answer: owed %+v, then %+v", owed, got)
				}
				time.Sleep(time.Hour)
				if len(bucket.history) != 0 {
					t.Errorf("a stopped node raised the bucket: %v", bucket.history)
				}
			})
		})
	}
}

// bootsBeside is a data node booted at figure over a bucket, leases and a room
// it shares with its fleet, stopped as the test ends.
func bootsBeside(t *testing.T, bucket objstore.Backend, leases coord.Backend, room budgetOf, figure int64,
	owner string) *Engine {

	t.Helper()
	b := testBootstrap(t)
	b.Store.Objects.NatsMaxBytes = figure
	e := &Engine{objects: &objectStore{}, backends: &Backends{
		Objects: bucket, Queue: roomyQueue{budgetOf: room}, Coord: leases}}
	t.Cleanup(e.stopObjectCollector)
	e.raiseObjectsAtBoot(t.Context(), &b, owner)
	return e
}

// raiseAlarm is the alarm of e's raise as its reading stands now.
func raiseAlarm(e *Engine) (statelog.Alarm, bool) {
	var r statelog.Reading
	e.objectsReading(time.Now(), &r)
	return findAlarm(statelog.Evaluate(r), statelog.KindObjectsBucketRaiseRefused)
}

// electingBucket is a bucket whose stream has no leader until elected is
// closed, read as the nats backend reads one: an election is waited out.
type electingBucket struct {
	*fleetBucket
	elected chan struct{}
}

func (b *electingBucket) Usage(ctx context.Context) (objstore.Usage, error) {
	return jsprovision.ThroughElection(ctx, "OBJ_crewlet_files", func(ctx context.Context) (objstore.Usage, error) {
		select {
		case <-b.elected:
			return b.fleetBucket.Usage(ctx)
		default:
			return objstore.Usage{}, jsprovision.Unheard(jetstream.ErrNoStreamResponse)
		}
	})
}

// failingBucket holds a gibibyte, fails what it is given an error for, and
// grants a raise nothing.
type failingBucket struct {
	objstore.Backend
	usage, raise error
}

func (b *failingBucket) Usage(context.Context) (objstore.Usage, error) {
	return objstore.Usage{MaxBytes: gib}, b.usage
}

func (b *failingBucket) Raise(context.Context, int64) (int64, error) { return gib, b.raise }

// unreadRoom is a queue whose broker's room cannot be read.
type unreadRoom struct {
	queue.EventQueue
	unreadBudget
}

// noLeases is a coordination store that cannot be reached.
type noLeases struct{ coord.Backend }

func (noLeases) TryAcquire(context.Context, string, coord.AcquireOptions) (*coord.Lease, coord.Refusal, error) {
	return nil, "", errors.New("the coordination store is not reachable")
}
