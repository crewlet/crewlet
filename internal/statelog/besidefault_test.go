package statelog_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// lineLog is a JSON log a running loop writes and a case reads, under one lock.
type lineLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lineLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// count is how many lines carry msg.
func (l *lineLog) count(msg string) int { return len(l.levels(msg)) }

// levels is the level of each line that carries msg.
func (l *lineLog) levels(msg string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var levels []string
	for _, line := range bytes.Split(l.buf.Bytes(), []byte("\n")) {
		var record struct {
			Msg   string `json:"msg"`
			Level string `json:"level"`
		}
		if json.Unmarshal(line, &record) == nil && record.Msg == msg {
			levels = append(levels, record.Level)
		}
	}
	return levels
}

// A READER THE BROKER WILL NOT PLACE IS A FAULT OF THE LOOP'S, like a failed fetch: said
// once as it starts, reported past the retry budget by what every standing applier is
// ([statelog.Runner.Fault]), and nothing is fetched through it meanwhile.
//
// Mutation: the loop goes on to fetch though its reader was not placed.
func TestAReaderTheBrokerWillNotPlaceIsAFaultOfTheLoop(t *testing.T) {
	t.Parallel()
	lines := &lineLog{}
	h := newApplyHarnessOn(t, probeDomain{}, store.Options{},
		func(d *statelog.RunnerDeps) { d.Logger = slog.New(slog.NewJSONHandler(lines, nil)) })
	h.fetch.offer(1, env(1, "edit", "o1", "op-1", nil))
	loop := h.looping(t)
	until(t, "the write before", func() bool { return h.runner.Committed().Seq >= 1 })

	const refusals = 1 << 20
	h.fetch.mu.Lock()
	h.fetch.unplaced, h.fetch.failures = refusals, 1
	h.fetch.mu.Unlock()
	asked := func(n int) (fetches int) {
		until(t, "the loop to ask for its reader's place again", func() bool {
			h.fetch.mu.Lock()
			defer h.fetch.mu.Unlock()
			fetches = h.fetch.fetches
			return h.fetch.unplaced <= refusals-n
		})
		return fetches
	}
	first := asked(1)
	if again := asked(3); again != first {
		t.Errorf("the loop fetched %d time(s) through a reader the broker had not placed", again-first)
	}
	if got := lines.count("statelog_apply_retrying"); got != 1 {
		t.Errorf("%d statelog_apply_retrying lines for one reader not placed, want one", got)
	}
	if msg, faulted := h.runner.Fault(time.Now().Add(statelog.ApplyRetryBudget)); !faulted ||
		!strings.Contains(msg, "did not place the consumer") {
		t.Errorf("past the retry budget the runner's fault is %q (%t), want the broker's refusal", msg, faulted)
	}
	if err := loop.stop(); err != nil {
		t.Fatalf("the applier stopped with %v", err)
	}
}

// A READER WITHOUT A LEADER AS ITS LOOP STARTS IS NO WARNING until the retry budget is over: a
// fleet that restarts whole elects for some seconds, on every log of every node. A running loop
// whose reader has none as it goes back warns at once, as for any failure: here over an end of the
// log below what it holds, so that no failed fetch has warned before.
//
// Mutations: begin every run of failures at a warning, and the start warns; begin a run at info
// whenever nobody leads, and the running loop doesn't.
func TestAReaderWithoutALeaderAtTheStartIsNoWarningYet(t *testing.T) {
	t.Parallel()
	lines := &lineLog{}
	h := newApplyHarnessOn(t, probeDomain{}, store.Options{},
		func(d *statelog.RunnerDeps) { d.Logger = slog.New(slog.NewJSONHandler(lines, nil)) })
	h.fetch.offer(1, env(1, "edit", "o1", "op-1", nil))
	h.fetch.unled = 1
	loop := h.looping(t)
	until(t, "the write behind the election", func() bool { return h.runner.Committed().Seq >= 1 })
	if got := lines.levels("statelog_apply_retrying"); !slices.Equal(got, []string{"INFO"}) {
		t.Errorf("a start beside an election is told at %v, want one INFO", got)
	}

	h.fetch.mu.Lock()
	h.fetch.unled = 1
	h.fetch.mu.Unlock()
	at := h.runner.Stance()
	h.runner.ObserveEnd(at, 0)
	h.runner.ObserveEnd(at, at.At.Seq)
	until(t, "the running loop to be told of the second election", func() bool {
		return len(lines.levels("statelog_apply_retrying")) >= 2
	})
	if err := loop.stop(); err != nil {
		t.Fatalf("the applier stopped with %v", err)
	}
	if got := lines.levels("statelog_apply_retrying"); !slices.Equal(got, []string{"INFO", "WARN"}) {
		t.Errorf("the start's election and a running loop's are told at %v, want INFO and WARN", got)
	}
}

// A COMMIT BESIDE THE LOOP IS NO RETRY OF A FAILED FETCH.
//
// A barrier's checkpoint commit beside the loop is held while the broker fails
// two fetches in a row, and returns in the pause after the first. A run of
// failures is written as its start and end: one `statelog_apply_retrying` for
// both fetches and one `statelog_apply_recovered` once a fetch is answered.
// Taken for the retry, the commit would write a recovery naming the fetch's
// error, reset the fault's clock and back-off, and start a second run.
func TestACommitBesideTheLoopIsNoRetryOfAFailedFetch(t *testing.T) {
	t.Parallel()
	lines := &lineLog{}
	hold := storetest.HoldCommits(t)
	h := newApplyHarnessOn(t, probeDomain{}, store.Options{WrapDriver: hold.Wrap},
		func(d *statelog.RunnerDeps) { d.Logger = slog.New(slog.NewJSONHandler(lines, nil)) })
	h.fetch.offer(1, env(1, "edit", "o1", "op-1", nil))
	loop := h.looping(t)
	until(t, "the write before the hold", func() bool { return h.runner.Committed().Seq >= 1 })

	hold.Arm()
	defer hold.Release()
	h.fetch.offer(2, barrierEnv())
	if err := hold.AwaitHeld(t.Context(), 1); err != nil {
		t.Fatalf("the barrier's checkpoint never reached its commit: %v", err)
	}
	h.fetch.fail(2)
	until(t, "the first of two failed fetches", func() bool { return h.fetch.failing() == 1 })
	// THE COMMIT RETURNS in the pause the first failure began.
	hold.Release()
	until(t, "a fetch answered after the two that failed", func() bool {
		return h.fetch.failing() == 0 && lines.count("statelog_apply_recovered") > 0
	})
	if err := loop.stop(); err != nil {
		t.Fatalf("the applier stopped with %v", err)
	}
	if got := h.runner.Committed().Seq; got != 2 {
		t.Fatalf("the checkpoint is at %d, want the barrier's 2 — the premise is a "+
			"commit beside the loop between the two failed fetches", got)
	}
	if got := lines.count("statelog_apply_retrying"); got != 1 {
		t.Errorf("%d statelog_apply_retrying lines for two failed fetches in a row, "+
			"want one — the commit beside the loop between them ended the run", got)
	}
	if got := lines.count("statelog_apply_recovered"); got != 1 {
		t.Errorf("%d statelog_apply_recovered lines, want the one an answered fetch "+
			"wrote", got)
	}
}
