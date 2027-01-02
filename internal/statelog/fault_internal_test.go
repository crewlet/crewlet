package statelog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// A FAILURE RETRIED PAST ITS BUDGET IS SAID AS THE ALARM SAYS A STOP, with the error and
// since when, once its copy leaves service and until a retry succeeds; and the reads it
// refuses are that alarm's, by the one code they refuse with.
//
// Mutations: say it from the first failure; keep it past the retry that succeeded; name
// its refusals by no alarm.
func TestAFailureRetriedPastItsBudgetIsSaidUntilItPasses(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	now := start
	runner, err := NewRunner(RunnerDeps{
		Domain: loggerProbe{}, Spec: loggerProbeSpec(), Verifier: loggerProbeVerifier(t),
		Applier: struct{ Applier }{},
		Fetch:   struct{ Fetcher }{}, Log: struct{ CheckpointLog }{},
		Node: nodeProbe{}, DB: struct{ Estate }{}, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	quiet := func(when string) {
		t.Helper()
		if halt, retrying := runner.Retrying(now); retrying {
			t.Errorf("%s the failure is said as %+v", when, halt)
		}
		if kind, named := runner.NamedBy(Health{}, RefuseStalled); named {
			t.Errorf("%s a stalled read is named by %s", when, kind)
		}
	}
	if err := runner.faulted(t.Context(), sideApply, errors.New("the disk is full")); err != nil {
		t.Fatalf("a transient failure ended the loop: %v", err)
	}
	now = start.Add(ApplyRetryBudget - time.Second)
	quiet("inside its budget")
	now = start.Add(ApplyRetryBudget)
	halt, retrying := runner.Retrying(now)
	if !retrying || halt.Cause != StopRetrying || halt.At.Stream != loggerProbeSpec().Name {
		t.Fatalf("at the end of its budget the failure reads %+v (%v), want %s on its stream", halt, retrying, StopRetrying)
	}
	if said := halt.said(); !strings.Contains(said, "the disk is full (retried since 2026-09-23T12:00:00Z)") ||
		!strings.Contains(said, "ends with the first try that succeeds") {
		t.Errorf("the alarm says %q, want the error, since when, and that it goes on trying", said)
	}
	if kind, named := runner.NamedBy(Health{}, RefuseStalled); !named || kind != KindLogStopped {
		t.Errorf("a stalled read is named by %q (%v), want %s", kind, named, KindLogStopped)
	}
	if kind, named := runner.NamedBy(Health{}, RefuseBelowFloor); named {
		t.Errorf("a read below the floor is named by %s, which says nothing of that", kind)
	}
	runner.recovered(t.Context())
	quiet("after the retry that succeeded")
}

// A RECORD WHOSE ROW IS MISSING STANDS UNTIL AN APPLY SAYS OTHERWISE: a broker that doesn't answer in between replaces the error that is
// retried, and the applier stands there all the same.
func TestAMissingRowStandsThroughAnotherFailure(t *testing.T) {
	t.Parallel()
	runner, err := NewRunner(RunnerDeps{
		Domain: loggerProbe{}, Spec: loggerProbeSpec(), Verifier: loggerProbeVerifier(t),
		Applier: struct{ Applier }{},
		Fetch:   struct{ Fetcher }{}, Log: struct{ CheckpointLog }{},
		Node: nodeProbe{}, DB: struct{ Estate }{},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	failed := func(side faultSide, err error) {
		t.Helper()
		if err := runner.faulted(t.Context(), side, err); err != nil {
			t.Fatalf("a failure that is retried ended the loop: %v", err)
		}
	}
	stands := func(when string, want bool) {
		t.Helper()
		if bad, on := runner.StandsAt(); on != want || on && (bad.Kind != BadRowMissing || bad.At.Seq != 7) {
			t.Errorf("%s the applier stands at %+v (%v), want %v", when, bad, on, want)
		}
	}
	lacks := fmt.Errorf("apply: %w", &RowMissingError{At: Position{Stream: loggerProbeSpec().Name, Seq: 7}, Err: errors.New("no such room")})
	failed(sideApply, lacks)
	stands("once its row is missing", true)
	failed(sideFetch, errors.New("the broker did not answer"))
	stands("while the broker doesn't answer", true)
	failed(sideApply, errors.New("the disk is full"))
	stands("once it fails on the disk", false)
	failed(sideApply, lacks)
	runner.recovered(t.Context())
	stands("once it applied", false)
}

// A RUN OF FAILURES IS REPORTED ONCE, NOT ONCE PER RETRY: a fault outliving
// the budget is the kind that lasts, and a line per retry reads one incident as
// hundreds. A run is written as its transitions (it starts, it crosses the
// budget, it recovers), and a second run is a second incident, written again.
//
// Internal, because the budget's clock is the runner's own and the retry pause
// is real time: driven through Run, ten minutes of a fault would take ten.
func TestAFaultPastTheBudgetIsReportedOncePerRun(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	runner, err := NewRunner(RunnerDeps{
		Domain: loggerProbe{}, Spec: loggerProbeSpec(), Verifier: loggerProbeVerifier(t),
		Applier: struct{ Applier }{},
		Fetch:   struct{ Fetcher }{}, Log: struct{ CheckpointLog }{},
		Node: nodeProbe{}, DB: struct{ Estate }{},
		Logger: slog.New(slog.NewJSONHandler(&buf, nil)),
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	full := errors.New("the disk is full")

	// faultFor retries one failure at the loop's slowest pace for d: the
	// most lines a line-per-retry log could write.
	faultFor := func(d time.Duration) {
		t.Helper()
		start := now
		for now.Sub(start) <= d {
			if stopped := runner.faulted(t.Context(), sideApply, full); stopped != nil {
				t.Fatalf("a transient failure ended the loop: %v", stopped)
			}
			now = now.Add(ApplyRetryCeiling)
		}
	}
	counts := func() map[string]int {
		t.Helper()
		out := map[string]int{}
		for _, record := range jsonRecords(t, &buf) {
			msg, _ := record["msg"].(string)
			out[msg]++
		}
		return out
	}

	// ONE RUN, TEN MINUTES LONG: a hundred and twenty retries.
	faultFor(10 * time.Minute)
	got := counts()
	if got["statelog_apply_retrying"] != 1 || got["statelog_apply_faulted"] != 1 {
		t.Fatalf("a ten-minute fault wrote %d statelog_apply_retrying and %d "+
			"statelog_apply_faulted lines, want one of each — a line per retry "+
			"reads one incident as a hundred of them",
			got["statelog_apply_retrying"], got["statelog_apply_faulted"])
	}
	// AND THE ONE IT WROTE IS THE MOMENT Fault STARTED ANSWERING, which is
	// when the reads began refusing and the seats began moving.
	for _, record := range jsonRecords(t, &buf) {
		if record["msg"] != "statelog_apply_faulted" {
			continue
		}
		if record["level"] != "ERROR" || record["error"] != full.Error() {
			t.Errorf("statelog_apply_faulted is %v naming %v, want ERROR naming %q",
				record["level"], record["error"], full)
		}
	}
	if _, faulted := runner.Fault(now); !faulted {
		t.Fatal("a ten-minute fault is not reported by Fault, so nothing else " +
			"carries the level the log no longer repeats")
	}

	// THE RECOVERY CLOSES THE RUN.
	runner.recovered(t.Context())
	if got := counts()["statelog_apply_recovered"]; got != 1 {
		t.Fatalf("%d statelog_apply_recovered lines, want one closing the run", got)
	}

	// A SECOND RUN IS A SECOND INCIDENT, and it is written again.
	faultFor(2 * ApplyRetryBudget)
	got = counts()
	if got["statelog_apply_retrying"] != 2 || got["statelog_apply_faulted"] != 2 {
		t.Fatalf("a second run wrote %d statelog_apply_retrying and %d "+
			"statelog_apply_faulted lines in total, want two of each — the latch "+
			"outlived the recovery that ended the first run",
			got["statelog_apply_retrying"], got["statelog_apply_faulted"])
	}
	runner.recovered(t.Context())

	// AND A BLIP INSIDE THE BUDGET IS NEVER AN ERROR.
	faultFor(ApplyRetryBudget - 2*ApplyRetryCeiling)
	runner.recovered(t.Context())
	if got := counts()["statelog_apply_faulted"]; got != 2 {
		t.Fatalf("a blip inside the budget wrote a statelog_apply_faulted line "+
			"(%d in total, want 2)", got)
	}

	// A RUN THE LOOP WAS RESTARTED OUT OF ends with it: an adoption restarts
	// the loop mid-fault and Run forgets the fault, so a later failure is a new
	// run, reported when it crosses the budget in its turn.
	faultFor(2 * ApplyRetryBudget)
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if err := runner.Run(stopped); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run under a cancelled context returned %v", err)
	}
	faultFor(2 * ApplyRetryBudget)
	if got := counts()["statelog_apply_faulted"]; got != 4 {
		t.Fatalf("%d statelog_apply_faulted lines in total, want 4 — a run that "+
			"began after the loop was restarted was never reported", got)
	}
}

// A RETRY'S PAUSE DOUBLES TO ITS CEILING, AND ENDS WITH ITS LOOP: a broker that answers
// nothing is asked every five seconds at most, and a node that stops does not wait it out.
func TestARetrysPauseDoublesAndEndsWithItsLoop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := &Runner{}
		var pause time.Duration
		waits := func(ctx context.Context, want time.Duration) {
			t.Helper()
			began := time.Now()
			pause = r.backOff(ctx, pause)
			if took := time.Since(began); took != want {
				t.Errorf("the loop paused %s before it asked again, want %s", took, want)
			}
		}
		for _, want := range []time.Duration{ApplyRetryBeat, 2 * ApplyRetryBeat, 4 * ApplyRetryBeat,
			8 * ApplyRetryBeat, 16 * ApplyRetryBeat, ApplyRetryCeiling, ApplyRetryCeiling} {
			waits(t.Context(), want)
		}
		ending, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		waits(ending, time.Second)
	})
}

// A RUN ENDS ONLY ONCE EVERY PART THAT FAILED IN IT HAS SUCCEEDED AGAIN. A
// commit of the checkpoint transaction beside the loop retries that
// transaction's failure and nothing else's: after a failed fetch the run stands
// (no `statelog_apply_recovered`, its clock running on, Fault reporting it past
// the budget, a second failed fetch the same run) until a fetch is answered.
func TestARunEndsOnlyOnceEveryPartThatFailedHasSucceeded(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	runner, err := NewRunner(RunnerDeps{
		Domain: loggerProbe{}, Spec: loggerProbeSpec(), Verifier: loggerProbeVerifier(t),
		Applier: struct{ Applier }{},
		Fetch:   struct{ Fetcher }{}, Log: struct{ CheckpointLog }{},
		Node: nodeProbe{}, DB: struct{ Estate }{},
		Logger: slog.New(slog.NewJSONHandler(&buf, nil)),
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	counts := func() map[string]int {
		t.Helper()
		out := map[string]int{}
		for _, record := range jsonRecords(t, &buf) {
			msg, _ := record["msg"].(string)
			out[msg]++
		}
		return out
	}
	unanswered := errors.New("the broker did not answer")
	fail := func(side faultSide, err error) {
		t.Helper()
		if stopped := runner.faulted(t.Context(), side, err); stopped != nil {
			t.Fatalf("a transient failure ended the loop: %v", stopped)
		}
	}

	fail(sideFetch, unanswered)
	now = now.Add(ApplyRetryBudget)
	if runner.recoveredOn(t.Context(), sideBeside) {
		t.Fatal("a commit beside the loop ended a run of failed fetches, so the " +
			"back-off went back to the beat")
	}
	if got := counts()["statelog_apply_recovered"]; got != 0 {
		t.Fatalf("%d statelog_apply_recovered line(s) after a commit beside the loop, "+
			"want none — no fetch had been answered", got)
	}
	if _, faulted := runner.Fault(now); !faulted {
		t.Fatal("a fetch failing for the whole budget is not reported by Fault — its " +
			"clock was restarted by a commit beside the loop")
	}
	fail(sideFetch, unanswered)
	if got := counts()["statelog_apply_retrying"]; got != 1 {
		t.Fatalf("%d statelog_apply_retrying lines, want one — the second failed fetch "+
			"belongs to the run the first began", got)
	}
	if !runner.recoveredOn(t.Context(), sideFetch) {
		t.Fatal("a fetch answered did not end a run of nothing but failed fetches")
	}
	if got := counts()["statelog_apply_recovered"]; got != 1 {
		t.Fatalf("%d statelog_apply_recovered lines once a fetch was answered, want one", got)
	}

	// THE TRANSACTION'S OWN FAILURE is ended by its commit.
	fail(sideBeside, errors.New("the commit failed"))
	if !runner.recoveredOn(t.Context(), sideBeside) {
		t.Fatal("a commit beside the loop did not end the run its own failure began")
	}

	// A RUN BOTH FAILED IN needs both to succeed again — or a transaction of
	// the loop's own, which carries whatever either failed on.
	fail(sideFetch, unanswered)
	fail(sideBeside, errors.New("the commit failed"))
	if runner.recoveredOn(t.Context(), sideFetch) {
		t.Fatal("an answered fetch ended a run in which the commit beside the loop " +
			"is still failing")
	}
	if !runner.recoveredOn(t.Context(), sideBeside) {
		t.Fatal("the commit beside the loop, the last part failing, did not end the run")
	}
	fail(sideVerify, errors.New("the log's ends could not be read"))
	fail(sideBeside, errors.New("the commit failed"))
	runner.recovered(t.Context())
	if _, faulted := runner.Fault(now.Add(time.Hour)); faulted {
		t.Fatal("a transaction of the loop's own did not end the run")
	}
	if got, want := counts()["statelog_apply_recovered"], 4; got != want {
		t.Fatalf("%d statelog_apply_recovered lines in all, want %d — one a run", got, want)
	}
}

// ONLY A VERIFICATION THAT SETTLED ENDS A VERIFICATION'S FAILURE: after a
// failed look at the checkpoint's record, a run with nothing past the
// checkpoint needs no look, so the verification is still owed and its failure
// stands, with no `statelog_apply_recovered`, until a look settles it.
func TestOnlyAVerificationThatSettledEndsItsFailure(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	runner, err := NewRunner(RunnerDeps{
		Domain: loggerProbe{}, Spec: loggerProbeSpec(), Verifier: loggerProbeVerifier(t),
		Applier: struct{ Applier }{},
		Fetch:   struct{ Fetcher }{}, Log: struct{ CheckpointLog }{},
		Node: nodeProbe{}, DB: struct{ Estate }{},
		Logger: slog.New(slog.NewJSONHandler(&buf, nil)),
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	recoveries := func() int {
		t.Helper()
		n := 0
		for _, record := range jsonRecords(t, &buf) {
			if record["msg"] == "statelog_apply_recovered" {
				n++
			}
		}
		return n
	}

	runner.mu.Lock()
	runner.verify = true
	runner.mu.Unlock()
	if stopped := runner.faulted(t.Context(), sideVerify,
		errors.New("the log's ends could not be read")); stopped != nil {
		t.Fatalf("a transient failure ended the loop: %v", stopped)
	}
	if runner.verifiedOn(t.Context()) {
		t.Fatal("a run that needed no look ended a failed look's run of failures")
	}
	if got := recoveries(); got != 0 {
		t.Fatalf("%d statelog_apply_recovered line(s) while the verification is still "+
			"owed, want none", got)
	}
	if _, faulted := runner.Fault(now.Add(ApplyRetryBudget)); !faulted {
		t.Fatal("a look failing for the whole budget is not reported by Fault")
	}

	runner.mu.Lock()
	runner.verify = false
	runner.mu.Unlock()
	if !runner.verifiedOn(t.Context()) {
		t.Fatal("a verification that settled did not end its failure")
	}
	if got := recoveries(); got != 1 {
		t.Fatalf("%d statelog_apply_recovered lines once the look settled, want one", got)
	}
}

// jsonRecords decodes every line a JSON handler wrote.
func jsonRecords(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a log line is not JSON: %q: %v", line, err)
		}
		out = append(out, record)
	}
	return out
}

// A RUN THAT BEGAN WITH NO ANSWER SAYS THE FIRST REASON IT GETS, at once and not only past the budget: a broker that was
// silent, or whose reader had no leader, may then refuse for what somebody has to change. Once, however the reasons and the
// silence take turns after that, and a run that began with a reason says none again.
//
// Mutations: write the first failure alone; write each change; take a refusal beside a last silence for silence.
func TestARunThatBeganUnansweredSaysItsFirstReason(t *testing.T) {
	t.Parallel()
	silence := fmt.Errorf("ask for it: %w", context.DeadlineExceeded)
	unled := &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
	refusal := &jetstream.APIError{Code: 503, ErrorCode: 10023, Description: "insufficient resources"}
	late := fmt.Errorf("%w (the next wasn't answered: %w)", refusal, context.DeadlineExceeded)
	full := errors.New("the disk is full")
	for name, tc := range map[string]struct{ fails, said []error }{
		"silence, then refusals":               {fails: []error{silence, silence, refusal, refusal}, said: []error{silence, refusal}},
		"no leader, then a refusal and a late": {fails: []error{unled, silence, late, refusal}, said: []error{unled, late}},
		"they take turns":                      {fails: []error{silence, refusal, silence, full, unled, refusal}, said: []error{silence, refusal}},
		"a reason from the start":              {fails: []error{refusal, silence, full}, said: []error{refusal}},
		"nothing but silence":                  {fails: []error{unled, silence, unled}, said: []error{unled}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			runner, err := NewRunner(RunnerDeps{
				Domain: loggerProbe{}, Spec: loggerProbeSpec(), Verifier: loggerProbeVerifier(t),
				Applier: struct{ Applier }{},
				Fetch:   struct{ Fetcher }{}, Log: struct{ CheckpointLog }{},
				Node: nodeProbe{}, DB: struct{ Estate }{},
				Logger: slog.New(slog.NewJSONHandler(&buf, nil)),
			})
			if err != nil {
				t.Fatalf("NewRunner: %v", err)
			}
			for range 2 { // a second run is told as the first
				buf.Reset()
				for _, err := range tc.fails {
					if stopped := runner.faulted(t.Context(), sideFetch, err); stopped != nil {
						t.Fatalf("a failure that is retried ended the loop: %v", stopped)
					}
				}
				var said, want []string
				for _, record := range jsonRecords(t, &buf) {
					if record["msg"] == "statelog_apply_retrying" {
						said = append(said, fmt.Sprint(record["error"]))
					}
				}
				for _, err := range tc.said {
					want = append(want, err.Error())
				}
				if !slices.Equal(said, want) {
					t.Errorf("the run is told as %q, want %q", said, want)
				}
				runner.recovered(t.Context())
			}
		})
	}
}
