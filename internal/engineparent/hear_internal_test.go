package engineparent

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A PARENT READS WHAT IT KNOWS OF AN ENGINE OF ANOTHER RELEASE and passes over the
// rest: a restart runs whatever is installed by then, below the parent that was there
// before it.
//
// Mutation: stop at the first line it doesn't know or at one too long, or read the rest
// of a long one as a line of its own.
func TestAParentPassesOverWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	long := `{"said":"` + strings.Repeat("x", 3*reportMost) + `"}`
	again, failed := report{Again: true}, report{Failed: &Failure{Error: "e", Ran: true}, Args: []string{"-a"}}
	for name, c := range map[string]struct {
		said string
		want report
	}{
		"nothing":                     {"", report{}},
		"a line of a later engine's":  {`{"later":{"of":"it"}}` + "\n", report{}},
		"no report at all":            {"panic: this\n", report{}},
		"a restart after them":        {`{"later":1}` + "\npanic\n" + `{"again":true}` + "\n", again},
		"a restart with more to it":   {`{"again":true,"later":"x"}` + "\n", again},
		"a restart after a long line": {long + "\n" + `{"again":true}` + "\n", again},
		"a restart before a long one": {`{"again":true}` + "\n" + long, again},
		"a long line ending as one":   {strings.Repeat("x", reportMost) + `{"again":true}` + "\n", report{}},
		"a restart started otherwise": {`{"again":true,"args":["-a","b"]}` + "\n", report{Again: true, Args: []string{"-a", "b"}}},
		"a start that failed":         {`{"failed":{"error":"e","ran":true,"later":1},"args":["-a"]}` + "\n", failed},
		"a stop, and then a restart":  {`{"stopped":{"by":"ada"}}` + "\n" + `{"again":true}` + "\n", again},
		"a restart, taken back":       {`{"again":true,"args":["-a"]}` + "\n" + `{"unsaid":true}` + "\n", report{}},
		"a restart after that":        {`{"stopped":{"by":"ada"}}` + "\n" + `{"unsaid":true}` + "\n" + `{"again":true}` + "\n", again},
		"a restart, and then a stop": {`{"again":true}` + "\n" + `{"stopped":{"by":"ada","by_kind":"human","later":1}}` + "\n",
			report{Stopped: &Stopped{By: "ada", ByKind: iam.ActorHuman}}},
	} {
		if got := hear(strings.NewReader(c.said)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: the engine asked for %+v, want %+v", name, got, c.want)
		}
	}
}

// A STOP THAT CAME WHILE NO ENGINE RAN IS HEARD before the next would be started, and
// being asked for goroutines then is no stop.
//
// Mutation: look only at what came while an engine ran, or take any signal for a stop.
func TestAStopBetweenTwoEnginesIsHeard(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		asked []os.Signal
		want  bool
	}{
		"nothing":                  {nil, false},
		"a stop":                   {[]os.Signal{syscall.SIGTERM}, true},
		"goroutines":               {[]os.Signal{syscall.SIGQUIT}, false},
		"goroutines, and then one": {[]os.Signal{syscall.SIGQUIT, syscall.SIGINT}, true},
	} {
		n := &node{asked: make(chan os.Signal, 4)}
		for _, s := range c.asked {
			n.asked <- s
		}
		if got := n.toStop(); got != c.want {
			t.Errorf("%s: to stop = %t, want %t", name, got, c.want)
		}
	}
}

// AN ENGINE THAT DUMPED CORE ENDS THE NODE BY A STATUS: the same signal raised here
// would dump this process beside it, and the one somebody opens may be the wrong one.
//
// Mutation: end by whatever signal the engine did.
func TestAnEngineThatDumpedCoreEndsTheNodeByAStatus(t *testing.T) {
	t.Parallel()
	ended, ok := errors.AsType[*Ended](endAs(syscall.WaitStatus(syscall.SIGABRT)))
	if !ok || ended.Status != 128+int(syscall.SIGABRT) {
		t.Errorf("ended %+v, want status %d", ended, 128+int(syscall.SIGABRT))
	}
}

// AN ENGINE THAT CAN'T BE STARTED IS AN ERROR THAT NAMES THE PROGRAM, and no node
// that waits for one.
//
// Mutation: go on waiting for an engine that never was.
func TestAProgramThatIsNotThereIsNamed(t *testing.T) {
	t.Parallel()
	n := &node{program: "/no/such/crewlet", asked: make(chan os.Signal, 4)}
	if err := n.run(); err == nil || !strings.Contains(err.Error(), n.program) {
		t.Errorf("starting it answered %v, want an error naming %s", err, n.program)
	}
}

// THE WAIT IS THE PARENT'S, whether a caretaker stands in or not: one that can't be
// started, or is gone too soon, would otherwise have engines started without a pause for
// as long as none runs. A stop ends it, and a request for a dump, with nobody there to
// give one, doesn't.
//
// Mutation: go on once there is no caretaker, or stop for any signal.
func TestTheWaitIsAsLongWithoutACaretaker(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		asked os.Signal
		want  time.Duration
	}{
		"nothing asked":    {nil, time.Hour},
		"asked to stop":    {syscall.SIGTERM, time.Minute},
		"asked for a dump": {syscall.SIGQUIT, time.Hour},
	} {
		synctest.Test(t, func(t *testing.T) {
			n := &node{own: "/no/such/crewlet", until: context.WithDeadline, asked: make(chan os.Signal, 4)}
			if c.asked != nil {
				time.AfterFunc(time.Minute, func() { n.asked <- c.asked })
			}
			start := time.Now()
			n.wait(Waiting{Next: start.Add(time.Hour)})
			if got := time.Since(start); got != c.want || n.stopping != (c.want < time.Hour) {
				t.Errorf("%s: waited %v (stopping: %t), want %v", name, got, n.stopping, c.want)
			}
		})
	}
}

// A STOPPED NODE NOTHING CAN STAND IN FOR IS TRIED AGAIN FOR AS LONG AS IT IS DOWN, a while later
// each time and never later than five minutes: each try is a process that starts and ends, and
// whoever would have the engine started waits for the next. Nothing but a stop ends it.
//
// Mutation: try without a pause, double it without an end, give up, or start the engine.
func TestAStoppedNodeGoesOnLookingForACaretaker(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		began, waits := time.Now(), []time.Duration(nil)
		n := &node{own: "/no/such/crewlet", asked: make(chan os.Signal, 4)}
		n.until = func(ctx context.Context, due time.Time) (context.Context, context.CancelFunc) {
			if waits = append(waits, time.Until(due)); len(waits) == 8 {
				n.asked <- syscall.SIGTERM
			}
			return context.WithDeadline(ctx, due)
		}
		if n.rest(Stopped{By: "ada"}) {
			t.Error("the engine is started, though nobody asked for it")
		}
		took, waited := time.Since(began), time.Duration(0)
		want := []time.Duration{10, 20, 40, 80, 160, 300, 300, 300}
		for i := range want {
			want[i] *= time.Second
			waited += want[i]
		}
		if !slices.Equal(waits, want) {
			t.Errorf("looked for one again after %v, want %v", waits, want)
		}
		if waited -= want[len(want)-1]; took != waited { // The stop cut the last one short.
			t.Errorf("the tries took %v, want %v: each wait is waited out", took, waited)
		}
	})
}

// EACH ENGINE THAT FAILS IS WAITED FOR LONGER, up to five minutes, for as long as none
// runs: a node is back soon after a short outage and costs little in a long one. One that
// had started begins a new row.
//
// Mutation: wait as long each time, double without an end, or count on.
func TestEachFailureInARowIsWaitedForLonger(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var w Waiting
	now := first
	fails := func(f Failure, tries int, since time.Time, wait time.Duration) {
		t.Helper()
		w = w.after(f, now)
		if w.Tries != tries || !w.Since.Equal(since) || !w.Next.Equal(now.Add(wait)) || w.Failure != f {
			t.Errorf("failure %q leaves %+v, want %d in a row since %v and the next after %v", f.Error, w, tries, since, wait)
		}
		now = w.Next.Add(time.Second)
	}
	for i, wait := range []time.Duration{10, 20, 40, 80, 160, 300, 300} {
		fails(Failure{Error: "e" + strconv.Itoa(i), Ran: true}, i+1, first, wait*time.Second)
	}
	fails(Failure{Error: "lost", Ran: true, Started: true}, 1, now, 10*time.Second)
}

// AN ERROR OF ANY LENGTH REACHES THE PARENT: a line it can't read whole says nothing, and
// the node would end where it should be tried again.
//
// Mutation: pass the error on as it is.
func TestALongErrorReachesTheParent(t *testing.T) {
	t.Parallel()
	reports, say, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	p := Parent{reports: say}
	go func() {
		// Every byte of it takes six in JSON.
		if err := p.Failed(Failure{Error: strings.Repeat("\x01", 1<<20), Ran: true}, "-config=a.yaml"); err != nil {
			t.Error(err)
		}
		_ = say.Close()
	}()
	said := hear(reports)
	if said.Failed == nil || !said.Failed.Ran || !strings.HasPrefix(said.Failed.Error, "\x01") || len(said.Args) != 1 {
		t.Errorf("the parent heard %+v, want the failure", said)
	}
}

// AN ENGINE THAT CAN'T START IS SAID TO ANYBODY ELSE ONCE IT IS TRIED AS SELDOM AS IT WILL BE: the
// alarm about it counts its failures ([statelog.NodeStartTries]), and what passes by itself has
// passed by the time the waits between them no longer grow.
//
// Mutation: count one failure more or fewer, or change the schedule and leave the count.
func TestTheAlarmOverAFailingEngineCountsToTheLongestWait(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	next := func(tries int) time.Time {
		var w Waiting
		for range tries {
			w = w.after(Failure{Error: "no such key", Ran: true}, now)
		}
		return w.Next
	}
	longest := now.Add(longestWait)
	if tries := statelog.NodeStartTries; !next(tries).Equal(longest) || next(tries-1).Equal(longest) {
		t.Errorf("after %d failures the next start is at %v and after one fewer at %v, want the longest wait after the first alone",
			tries, next(tries), next(tries-1))
	}
}
