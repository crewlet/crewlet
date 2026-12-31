package statelog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT IS GONE FROM A LOG THAT KEEPS ONE RECORD A SUBJECT is what the trim removed and
// what aged out, never what a newer record replaced; and a trim that has not said is no
// trim that removed nothing.
//
// Mutations: answer the log's start; answer zero where the trim has not said.
func TestWhatIsGoneFromACompactedLog(t *testing.T) {
	t.Parallel()
	const kept = 24 * time.Hour
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for name, tc := range map[string]struct {
		gone              statelog.Removed
		first             uint64
		consumed, created time.Time
		kept              time.Duration
		want              uint64
	}{
		"only replaced":                         {first: 8, consumed: ago(time.Hour), created: ago(90 * kept), kept: kept},
		"removed up to the start":               {gone: statelog.Removed{Below: 8}, first: 8, consumed: ago(time.Hour), kept: kept, want: 8},
		"removed, and replaced past that":       {gone: statelog.Removed{Below: 6}, first: 8, consumed: ago(time.Hour), kept: kept, want: 6},
		"licensed, and not purged":              {gone: statelog.Removed{Below: 8}, first: 3, consumed: ago(time.Hour), kept: kept, want: 3},
		"the trim has not said":                 {gone: statelog.Removed{Unstated: true}, first: 8, consumed: ago(time.Hour), kept: kept, want: 8},
		"the next one may have aged out":        {first: 8, consumed: ago(kept + time.Second), created: ago(90 * kept), kept: kept, want: 8},
		"on a log that ages nothing":            {first: 8, consumed: ago(90 * kept)},
		"no record to date them, a young log":   {first: 8, created: ago(time.Hour), kept: kept},
		"no record to date them, one past that": {first: 8, created: ago(2 * kept), kept: kept, want: 8},
	} {
		if got := tc.gone.GoneBelow(tc.first, tc.consumed, tc.created, tc.kept, now); got != tc.want {
			t.Errorf("%s: gone below %d, want %d", name, got, tc.want)
		}
	}
}

// shortLog is rows at 4 of a compacted log that now starts at 8 and ends at 9, and what
// the trim says of the gap.
type shortLog struct {
	*applyHarness
	logs *lockedBuffer

	mu     sync.Mutex
	gone   statelog.Removed
	unread error
	asked  int
	clock  time.Time
}

// newShortLog stages it over a log whose records the case may add to.
func newShortLog(t *testing.T, gone statelog.Removed) *shortLog {
	t.Helper()
	s := &shortLog{logs: &lockedBuffer{}, gone: gone, clock: probeStoredAt(60)}
	s.applyHarness = newApplyHarnessWith(t, compactedDomain{}, func(d *statelog.RunnerDeps) {
		d.Removed, d.Now, d.Logger = s.removes, s.reads, slog.New(slog.NewJSONHandler(s.logs, nil))
	})
	s.removed, s.now, s.logger = s.removes, s.reads, slog.New(slog.NewJSONHandler(s.logs, nil))
	s.offerDays(1, 2, 3, 4)
	if err := s.run(4); err != nil {
		t.Fatalf("apply the first records: %v", err)
	}
	s.fetch.trimThrough(7)
	return s
}

func (s *shortLog) offerDays(seqs ...uint64) {
	for _, seq := range seqs {
		s.fetch.offer(seq, env(seq, "edit", "o"+string(rune('a'+seq)), "op-"+string(rune('a'+seq)), nil))
	}
}

func (s *shortLog) removes(context.Context, time.Time, uint64) (statelog.Removed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked++
	return s.gone, s.unread
}

func (s *shortLog) reads() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clock
}

func (s *shortLog) set(change func(*shortLog)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// stillHeld waits until the loop has weighed the gap again, twice, since a weighing may be
// under way, and holds that it applied nothing meanwhile. One that applied asks no more.
func (s *shortLog) stillHeld(t *testing.T, when string) {
	t.Helper()
	s.mu.Lock()
	want := s.asked + 2
	s.mu.Unlock()
	until(t, "the loop to weigh the gap again "+when, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.asked >= want || s.runner.Committed().Seq != 4
	})
	if at := s.runner.Committed().Seq; at != 4 {
		t.Fatalf("%s the rows are at %d, want them held at 4: what stood at 5 to 7 is lost to them", when, at)
	}
}

// failNext has the applier fail the record at seq once.
func (s *shortLog) failNext(seq uint64) {
	s.applier.mu.Lock()
	defer s.applier.mu.Unlock()
	s.applier.failOnce = seq
}

// said is every line of this name, decoded.
func (s *shortLog) said(t *testing.T, name string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range bytes.Split(s.logs.Bytes(), []byte("\n")) {
		var got map[string]any
		if len(line) > 0 {
			if err := json.Unmarshal(line, &got); err != nil {
				t.Fatalf("decode a line: %v", err)
			}
		}
		if got["msg"] == name {
			out = append(out, got)
		}
	}
	return out
}

var removedToEight = statelog.Removed{Below: 8, NewestAt: probeStoredAt(7)}

// THE LOOP STOPS AT WHAT THE TRIM REMOVED. A gap is ordinary on such a log, so applying
// past it moves the checkpoint over records nobody misses again: the heartbeat, which looks
// seconds later, finds nothing. It goes on only once no peer has a snapshot, ask after ask,
// and says once what is missing.
//
// Mutations: weigh no gap; go on at the first ask nobody answers; count an ask a donor
// answered as one nobody did; forget that it stopped waiting.
func TestTheLoopWaitsForWhatTheTrimRemoved(t *testing.T) {
	t.Parallel()
	s := newShortLog(t, removedToEight)
	s.offerDays(8, 9)
	s.looping(t)
	s.stillHeld(t, "at first")

	later := func(d time.Duration) { s.set(func(s *shortLog) { s.clock = s.clock.Add(d) }) }
	s.runner.SnapshotAsked(statelog.StopNoDonor)
	later(2 * statelog.StallGrace)
	s.stillHeld(t, "after one ask nobody answered")
	s.runner.SnapshotComing()
	s.runner.SnapshotAsked(statelog.StopNoDonor)
	s.stillHeld(t, "after a donor answered in between")
	if got := s.said(t, "statelog_records_given_up"); len(got) != 0 {
		t.Fatalf("said %v while it still waits", got)
	}

	// ONCE: a write that fails right after starts no second wait.
	s.failNext(8)
	later(2 * statelog.StallGrace)
	s.runner.SnapshotAsked(statelog.StopNoDonor)
	until(t, "the loop to go on without them", func() bool { return s.runner.Committed().Seq == 9 })
	if got := s.said(t, "statelog_records_awaited"); len(got) != 1 {
		t.Errorf("said it waits %d times, want once", len(got))
	}
	got := s.said(t, "statelog_records_given_up")
	if len(got) != 1 {
		t.Fatalf("said it goes on without them %d times, want once", len(got))
	}
	for key, want := range map[string]any{"from": 5.0, "through": 7.0,
		"written_after": probeStoredAt(4).Format(time.RFC3339), "written_before": probeStoredAt(8).Format(time.RFC3339)} {
		if got[0][key] != want {
			t.Errorf("%s is %v, want %v", key, got[0][key], want)
		}
	}
}

// WHAT IS SAID TO BE LOST IS WHAT A TRIM SAYS IT REMOVED. Where none says, the records may only have
// been replaced, and nobody lacks those. A trim that found no row writes one from the log's first
// record while the loop waits, so a number no purge dated is no trim's word either.
//
// Mutations: call them missing whatever the row says; take a number without an instant for a purge's.
func TestTheLoopSaysWhetherWhatItGaveUpIsLost(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		gone statelog.Removed
		want string
	}{
		"a purge's row":                  {removedToEight, "is missing here for good"},
		"a row that doesn't say":         {statelog.Removed{Unstated: true}, "may be missing here"},
		"one from the log's first since": {statelog.Removed{Below: 8}, "may be missing here"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newShortLog(t, tc.gone)
			s.offerDays(8, 9)
			s.looping(t)
			s.stillHeld(t, "at first")
			s.runner.SnapshotAsked(statelog.StopNoDonor)
			s.set(func(s *shortLog) { s.clock = s.clock.Add(2 * statelog.StallGrace) })
			s.runner.SnapshotAsked(statelog.StopNoDonor)
			until(t, "the loop to go on without them", func() bool { return s.runner.Committed().Seq == 9 })
			if got := s.said(t, "statelog_records_given_up"); len(got) != 1 || !strings.Contains(fmt.Sprint(got[0]["detail"]), tc.want) {
				t.Errorf("said %v, want once that what they said %s", got, tc.want)
			}
		})
	}
}

// A DONOR THAT IS NEVER READY IS WAITED FOR AS LONG AS ANYWHERE ELSE
// ([statelog.SnapshotAwaited]), and no longer: the node's days would stand still for good.
//
// Mutation: wait only for asks nobody answered.
func TestTheLoopStopsWaitingForADonorThatIsNeverReady(t *testing.T) {
	t.Parallel()
	s := newShortLog(t, removedToEight)
	s.offerDays(8, 9)
	s.looping(t)
	s.stillHeld(t, "at first")
	s.set(func(s *shortLog) { s.clock = s.clock.Add(statelog.SnapshotAwaited - time.Minute) })
	s.runner.SnapshotComing()
	s.stillHeld(t, "short of the hour")
	s.set(func(s *shortLog) { s.clock = s.clock.Add(2 * time.Minute) })
	s.runner.SnapshotComing()
	until(t, "the loop to go on without them", func() bool { return s.runner.Committed().Seq == 9 })
}

// A GAP OF REPLACED RECORDS IS NO GAP: their newer ones are further on, and held for, an
// ordinary write would stop every node a moment behind.
//
// Mutation: hold wherever the log starts past the next record.
func TestTheLoopReadsPastWhatWasOnlyReplaced(t *testing.T) {
	t.Parallel()
	s := newShortLog(t, statelog.Removed{})
	s.offerDays(8, 9)
	if err := s.run(9); err != nil {
		t.Fatalf("the loop stood at replaced records: %v", err)
	}
	if got := s.said(t, "statelog_records_awaited"); len(got) != 0 {
		t.Errorf("it said it waits for records nobody lacks: %v", got)
	}
}

// WHAT CANNOT BE TOLD IS NOT NOTHING: a trim that has not said holds the loop too, and one
// that could not be read is asked again rather than guessed.
//
// Mutations: read either as nothing removed.
func TestTheLoopNeverGuessesWhatATrimRemoved(t *testing.T) {
	t.Parallel()
	s := newShortLog(t, statelog.Removed{Unstated: true})
	s.offerDays(8, 9)
	s.looping(t)
	s.stillHeld(t, "with nothing said")
	s.set(func(s *shortLog) { s.gone, s.unread = statelog.Removed{}, errors.New("the row is unread") })
	s.stillHeld(t, "with the row unread")
	s.set(func(s *shortLog) { s.unread = nil })
	until(t, "the loop to go on once the trim says nothing was removed", func() bool { return s.runner.Committed().Seq == 9 })
}

// A GAP INSIDE A RUN IS WEIGHED TOO: the node had the next record in hand when the trim
// took those after it. Nothing of the run is applied, or the rows would stand past a place
// the heartbeat can still see the gap from.
//
// Mutation: weigh only the first record in hand.
func TestTheLoopWeighsAGapInsideARun(t *testing.T) {
	t.Parallel()
	s := newShortLog(t, removedToEight)
	s.offerDays(5)
	s.fetch.trimThrough(7)
	s.offerDays(8, 9)
	s.looping(t)
	s.stillHeld(t, "with the next record in hand")
}

// A RESTART WHILE IT WAITS ends in the same place, since nothing was written past the gap.
func TestARestartKeepsWaitingForWhatTheTrimRemoved(t *testing.T) {
	t.Parallel()
	s := newShortLog(t, removedToEight)
	s.offerDays(8, 9)
	loop := s.looping(t)
	s.stillHeld(t, "at first")
	if err := loop.stop(); err != nil {
		t.Fatalf("stop the loop: %v", err)
	}
	s.rebuild(compactedDomain{}, time.Time{})
	s.offerDays(8, 9)
	s.looping(t)
	s.stillHeld(t, "after a restart")
}
