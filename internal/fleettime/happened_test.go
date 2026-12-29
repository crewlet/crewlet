package fleettime_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
)

// source is a measure a test moves by hand: the offset a Clock reads, and the
// signal its waits take, closed at each beat as an engine's is.
type source struct {
	mu        sync.Mutex
	d, within time.Duration
	ok        bool
	reads     int
	next      chan struct{}
}

func newSource(d, within time.Duration, ok bool) *source {
	return &source{d: d, within: within, ok: ok, next: make(chan struct{})}
}

func (s *source) offset() (time.Duration, time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return s.d, s.within, s.ok
}

func (s *source) signal() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.next
}

// beat is one measure taken: the reading moves and every wait wakes.
func (s *source) beat(d, within time.Duration, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d, s.within, s.ok = d, within, ok
	close(s.next)
	s.next = make(chan struct{})
}

func (s *source) clock(now time.Time) fleettime.Clock {
	return fleettime.New(func() time.Time { return now }, s.offset).WithMeasured(s.signal)
}

type minted struct {
	stamp fleettime.Happened
	err   error
}

// mint starts c.Happened(ctx) and answers where its result lands.
func mint(ctx context.Context, c fleettime.Clock) chan minted {
	out := make(chan minted, 1)
	go func() {
		stamp, err := c.Happened(ctx)
		out <- minted{stamp, err}
	}()
	return out
}

// landed reports the mint's result once every goroutine of the bubble is
// blocked, and false while it still waits.
func landed(out chan minted) (minted, bool) {
	synctest.Wait()
	select {
	case m := <-out:
		return m, true
	default:
		return minted{}, false
	}
}

var when = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

// A HAPPENED IS STAMPED ON A MEASURE WITHIN THE CAP, OR WAITS FOR ONE: the
// latest edge of one reading erring by at most WindowClockErr (an uncapped
// clock's cap) or a tighter one set, and a reading past it, or no measure,
// waits for the source's next beat rather than stamp the node's own clock.
func TestAHappenedIsStampedOnlyOnAMeasureWithinItsCap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		most   time.Duration
		within time.Duration
		ok     bool
		waits  bool
	}{
		{"an uncapped clock measured within the window cap", 0, 9 * time.Second, true, false},
		{"an uncapped clock measured past it, though within the assumed skew", 0, 30 * time.Second, true, true},
		{"a clock capped tighter, measured within it", 5 * time.Second, 4 * time.Second, true, false},
		{"a clock capped tighter, measured past it", 5 * time.Second, 7 * time.Second, true, true},
		{"a clock not measured at all", 0, time.Second, false, true},
	} {
		synctest.Test(t, func(t *testing.T) {
			src := newSource(40*time.Minute, tc.within, tc.ok)
			c := src.clock(when)
			if tc.most > 0 {
				c = c.WithinAtMost(tc.most)
			}
			out := mint(t.Context(), c)
			m, done := landed(out)
			if done == tc.waits {
				t.Fatalf("%s: landed %v (%v), want it to wait %v", tc.name, done, m, tc.waits)
			}
			if !tc.waits {
				if want := when.Add(-40*time.Minute + tc.within); m.err != nil || !m.stamp.Shown().Equal(want) {
					t.Fatalf("%s: minted %v, %v; want %v at the latest edge",
						tc.name, m.stamp.Shown(), m.err, want)
				}
				return
			}
			src.beat(40*time.Minute, time.Second, true)
			m, done = landed(out)
			if want := when.Add(-40*time.Minute + time.Second); !done || m.err != nil || !m.stamp.Shown().Equal(want) {
				t.Fatalf("%s: after a measure within the cap, landed %v with %v, %v; want %v",
					tc.name, done, m.stamp.Shown(), m.err, want)
			}
		})
	}
}

// A MEASURE THAT DROPS WAKES THE WAIT, WHICH WAITS AGAIN: a beat that ends
// unmeasured is no measure to stamp on, and the wait takes the source's fresh
// signal until one is.
func TestAHappenedWaitsAgainAfterABeatThatMeasuredNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		src := newSource(0, 0, false)
		out := mint(t.Context(), src.clock(when))
		if _, done := landed(out); done {
			t.Fatal("an unmeasured clock stamped a Happened")
		}
		src.beat(0, 20*time.Second, true)
		if _, done := landed(out); done {
			t.Fatal("a beat measuring past the cap stamped a Happened")
		}
		src.beat(0, 0, false)
		if _, done := landed(out); done {
			t.Fatal("a beat that dropped the measure stamped a Happened")
		}
		src.beat(0, 2*time.Second, true)
		if m, done := landed(out); !done || m.err != nil || !m.stamp.Shown().Equal(when.Add(2*time.Second)) {
			t.Fatalf("after a measure, landed %v with %v, %v", done, m.stamp.Shown(), m.err)
		}
	})
}

// A WAIT ENDS WITH ITS CONTEXT, answering the context's error and no stamp.
func TestAHappenedsWaitEndsWithItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		out := mint(ctx, newSource(0, 0, false).clock(when))
		if _, done := landed(out); done {
			t.Fatal("an unmeasured clock stamped a Happened")
		}
		cancel()
		if m, done := landed(out); !done || !errors.Is(m.err, context.Canceled) || !m.stamp.IsZero() {
			t.Fatalf("a cancelled wait landed %v with %v, %v", done, m.stamp.Shown(), m.err)
		}
	})
}

// ONE READING STAMPS IT: the measure judged within the cap is the one the
// stamp is made on, so a measure moving between a check and a mint cannot
// stamp an instant no check admitted.
func TestAHappenedIsStampedOnTheReadingItJudged(t *testing.T) {
	t.Parallel()
	src := newSource(time.Minute, time.Second, true)
	c := fleettime.New(func() time.Time { return when }, func() (time.Duration, time.Duration, bool) {
		d, within, ok := src.offset()
		src.mu.Lock()
		defer src.mu.Unlock()
		src.d, src.within = time.Hour, time.Hour // what a second read would find
		return d, within, ok
	}).WithMeasured(src.signal)
	h, err := c.Happened(t.Context())
	if err != nil || !h.Shown().Equal(when.Add(-time.Minute+time.Second)) || src.reads != 1 {
		t.Fatalf("stamped %v, %v on %d reads; want %v on one", h.Shown(), err, src.reads,
			when.Add(-time.Minute+time.Second))
	}
}

// NO FLEET, NO WAIT; A MEASURED CLOCK WITH NO SIGNAL, NO STAMP: a process with
// no offset at all (no node) stamps its own clock at once, and one whose
// offset nobody signals is a wiring fault that refuses by name, never a wait
// that cannot end or a stamp on the raw clock.
func TestAHappenedWithoutAFleetIsTheOwnClockAndWithoutASignalRefused(t *testing.T) {
	t.Parallel()
	own, err := fleettime.New(func() time.Time { return when }, nil).Happened(t.Context())
	if err != nil || !own.Shown().Equal(when) {
		t.Fatalf("a clock with no fleet stamped %v, %v; want its own %v", own.Shown(), err, when)
	}
	unsignalled := fleettime.New(func() time.Time { return when }, newSource(0, time.Second, true).offset)
	if _, err := unsignalled.Happened(t.Context()); err == nil || !strings.Contains(err.Error(), "WithMeasured") {
		t.Fatalf("a measured clock with no signal answered %v, want a refusal naming WithMeasured", err)
	}
}

// A PINNED CLOCK NEVER WAITS: its one reading stamps, or it answers
// ErrUnmeasured at once, however the measure moves after the pin.
func TestAPinnedClockStampsItsReadingOrRefusesAtOnce(t *testing.T) {
	t.Parallel()
	src := newSource(time.Minute, 3*time.Second, true)
	pinned := src.clock(when).Pinned()
	src.beat(time.Hour, time.Hour, false)
	h, err := pinned.Happened(t.Context())
	if err != nil || !h.Shown().Equal(when.Add(-time.Minute+3*time.Second)) {
		t.Fatalf("a measured pin stamped %v, %v", h.Shown(), err)
	}
	unmeasured := newSource(0, 0, false)
	pin := unmeasured.clock(when).Pinned()
	unmeasured.beat(0, time.Second, true)
	if _, err := pin.Happened(t.Context()); !errors.Is(err, fleettime.ErrUnmeasured) {
		t.Fatalf("an unmeasured pin answered %v, want ErrUnmeasured", err)
	}
}

// ONE HAPPENED IS AFTER ANOTHER ONLY PAST BOTH STAMPS' ERROR: each happened up
// to 2·WindowClockErr before its stamp, so within that span either may be the
// earlier, and a zero orders against nothing.
func TestAHappenedIsSurelyAfterOnlyPastBothErrors(t *testing.T) {
	t.Parallel()
	o := fleettime.StoredHappened(when)
	span := 2 * fleettime.WindowClockErr
	for _, tc := range []struct {
		name  string
		h, o  fleettime.Happened
		after bool
	}{
		{"just past both errors", fleettime.StoredHappened(when.Add(span + time.Nanosecond)), o, true},
		{"exactly both errors apart", fleettime.StoredHappened(when.Add(span)), o, false},
		{"one error apart", fleettime.StoredHappened(when.Add(3 * span / 4)), o, false},
		{"an hour before", fleettime.StoredHappened(when.Add(-time.Hour)), o, false},
		{"a zero after nothing", fleettime.Happened{}, o, false},
		{"nothing after a zero", fleettime.StoredHappened(when.Add(time.Hour)), fleettime.Happened{}, false},
	} {
		if got := tc.h.SurelyAfter(tc.o); got != tc.after {
			t.Errorf("%s: SurelyAfter %v, want %v", tc.name, got, tc.after)
		}
	}
}

// A HAPPENED IS ITS TIME'S BYTES on the wire, so a record retyped to it keeps
// them, and reads back in UTC.
func TestAHappenedEncodesByteForByteAsItsTime(t *testing.T) {
	t.Parallel()
	local := when.In(time.FixedZone("ahead", 3600))
	want, err := json.Marshal(local)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(fleettime.StoredHappened(local))
	if err != nil || string(got) != string(json.RawMessage(mustUTC(t, local))) {
		t.Fatalf("encoded %s, %v", got, err)
	}
	var back fleettime.Happened
	if err := json.Unmarshal(want, &back); err != nil || !back.Equal(fleettime.StoredHappened(when)) ||
		back.Shown().Location() != time.UTC {
		t.Fatalf("decoded %s as %v, %v", want, back.Shown(), err)
	}
}

// mustUTC is t's JSON in UTC, what a stored Happened encodes.
func mustUTC(t *testing.T, instant time.Time) []byte {
	t.Helper()
	b, err := json.Marshal(instant.UTC())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// AN EVENT OUTSIDE THE ENGINE THAT HAPPENED BY AN INSTANT IS STAMPED THEN, whatever
// this node's own clock is off by, and now where that instant is still to come or
// says nothing. Now is the fleet's latest, the same reading's.
// Mutations: stamp now whatever the instant; stamp the instant though it is to come;
// read the instant on this node's own clock.
func TestAnEventIsStampedByTheInstantItHappenedBy(t *testing.T) {
	t.Parallel()
	for name, clock := range map[string]struct {
		fleettime.Clock
		latest time.Time
	}{
		"a node ahead": {newSource(40*time.Minute, 2*time.Second, true).clock(when.Add(40 * time.Minute)),
			when.Add(2 * time.Second)},
		"a node behind": {newSource(-40*time.Minute, 2*time.Second, true).clock(when.Add(-40 * time.Minute)),
			when.Add(2 * time.Second)},
		"no fleet to measure against": {fleettime.New(func() time.Time { return when }, nil), when},
	} {
		for by, want := range map[time.Time]time.Time{
			when.Add(-time.Hour):   when.Add(-time.Hour),
			when.Add(-time.Second): when.Add(-time.Second),
			when.Add(time.Minute):  clock.latest,
			{}:                     clock.latest,
		} {
			if got, err := clock.HappenedBy(t.Context(), by); err != nil || !got.Shown().Equal(want) {
				t.Errorf("%s: an event by %v is stamped %v (%v), want %v", name, by, got.Shown(), err, want)
			}
		}
	}
	if _, err := newSource(0, 0, false).clock(when).Pinned().HappenedBy(t.Context(), when); !errors.Is(err, fleettime.ErrUnmeasured) {
		t.Errorf("a pinned clock with no measure answered %v, want ErrUnmeasured", err)
	}
}

// THE LATER OF TWO EVENTS IS THE LATER STAMP'S, whichever is asked, and the zero
// Happened gives way to any. Mutation: answer the receiver.
func TestTheLaterOfTwoEvents(t *testing.T) {
	t.Parallel()
	stamp := func(at time.Time) fleettime.Happened {
		h, err := fleettime.New(func() time.Time { return at }, nil).Happened(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	early, late, none := stamp(when), stamp(when.Add(time.Second)), fleettime.Happened{}
	for _, tc := range []struct{ a, b, want fleettime.Happened }{
		{early, late, late}, {late, early, late}, {none, early, early}, {early, none, early}, {none, none, none},
	} {
		if got := tc.a.Later(tc.b); !got.Equal(tc.want) {
			t.Errorf("%v later of %v is %v, want %v", tc.a.Shown(), tc.b.Shown(), got.Shown(), tc.want.Shown())
		}
	}
}

// A START IS SURELY AFTER AN EVENT AS ANOTHER EVENT WOULD BE: past both stamps'
// errors, and never where either is missing. Mutation: compare the bare stamps.
func TestAStartIsSurelyAfterAnEventOnlyPastBothErrors(t *testing.T) {
	t.Parallel()
	at := func(d time.Duration) fleettime.Clock {
		return fleettime.New(func() time.Time { return when.Add(d) }, nil)
	}
	event, err := at(0).Happened(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const errs = 2 * fleettime.WindowClockErr
	for _, tc := range []struct {
		name  string
		start fleettime.Started
		event fleettime.Happened
		after bool
	}{
		{"past both errors", at(errs + 1).Started(), event, true},
		{"within them", at(errs).Started(), event, false},
		{"before", at(-time.Hour).Started(), event, false},
		{"no start", fleettime.Started{}, event, false},
		{"no event", at(time.Hour).Started(), fleettime.Happened{}, false},
	} {
		if got := tc.start.SurelyAfter(tc.event); got != tc.after {
			t.Errorf("%s: SurelyAfter %v, want %v", tc.name, got, tc.after)
		}
	}
}

// A WAIT FOR THE MEASURE THAT NUMBERS GO BY ends at the beat that brings it, one no closer than an
// event would take included, and at its context where none does. Where nothing will bring one it ends at once.
//
// Mutations: hold the measure to an event's cap, and the second beat's is none; take the signal after
// the reading, and a beat between the two is missed.
func TestAWaitForTheNumbersMeasure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		wait := func(name string, c fleettime.Clock, want bool, after time.Duration) {
			t.Helper()
			ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
			defer stop()
			start := time.Now()
			if got := c.AwaitNumbers(ctx); got != want || time.Since(start) != after {
				t.Errorf("%s: %v after %v, want %v after %v", name, got, time.Since(start), want, after)
			}
		}
		src := newSource(0, 0, false)
		go func() {
			time.Sleep(10 * time.Second)
			src.beat(0, 0, false)
			time.Sleep(10 * time.Second)
			src.beat(time.Second, 10*fleettime.WindowClockErr, true)
		}()
		wait("measured at the second beat", src.clock(when).WithinAtMost(fleettime.WindowClockErr), true, 20*time.Second)
		wait("measured before", src.clock(when), true, 0)
		wait("never measured", newSource(0, 0, false).clock(when), false, 30*time.Second)
		wait("no fleet", fleettime.New(time.Now, nil), true, 0)
		wait("pinned", newSource(0, 0, false).clock(when).Pinned(), false, 0)
		missed := newSource(0, 0, false)
		wait("measured right after the reading", fleettime.New(time.Now, func() (time.Duration, time.Duration, bool) {
			defer missed.beat(0, 0, true)
			return missed.offset()
		}).WithMeasured(missed.signal), true, 0)
	})
}
