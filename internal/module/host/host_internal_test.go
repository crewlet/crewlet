package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/walled"
)

// node is a host whose limits a case may change. WHATEVER HAPPENED TO ITS RUNS, all
// that was counted for them is given back by the end.
func node(t *testing.T, change ...func(*limits)) *Host {
	t.Helper()
	h := New(Config{Dir: programs})
	for _, c := range change {
		c(&h.limits)
	}
	t.Cleanup(func() {
		h.Close()
		if h.runs != 0 || len(h.of) != 0 || h.charged != 0 || h.leaving != 0 || len(h.waiting) != 0 {
			t.Errorf("a closed host still counts %d runs, %v by module, %d bytes, %d of them leaving, and %d waiting",
				h.runs, h.of, h.charged, h.leaving, len(h.waiting))
		}
	})
	return h
}

// worker is the process that runs p, nil where none does.
func (h *Host) worker(p Program) *process {
	i := h.installed(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	return i.worker
}

func (p *process) pid() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cmd.Process.Pid
}

// eventually waits for something no signal tells of.
func eventually(t *testing.T, what string, is func() bool) {
	t.Helper()
	for range 60_000 {
		if is() {
			return
		}
		time.Sleep(time.Millisecond) //fixedwait:liveness
	}
	t.Fatal("still waiting for " + what)
}

// shipped is a program as whoever installs a module hands it over.
func shipped(module string, wasm []byte) Program {
	sum := sha256.Sum256(wasm)
	return Program{Module: module, SHA256: hex.EncodeToString(sum[:]), Protocol: protocol.Version,
		Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(wasm)), nil }}
}

// vendor answers a program's requests. Each says that it came and then waits to be let
// through.
type vendor struct {
	came chan protocol.Request
	pass chan struct{}

	mu   sync.Mutex
	logs []string
}

func newVendor() *vendor {
	return &vendor{came: make(chan protocol.Request, 64), pass: make(chan struct{})}
}

func (v *vendor) logged() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.logs)
}

func (v *vendor) Send(ctx context.Context, r protocol.Request) (protocol.Response, error) {
	v.came <- r
	select {
	case <-v.pass:
		return protocol.Response{Status: 204}, nil
	case <-ctx.Done():
		return protocol.Response{}, ctx.Err()
	}
}

func (v *vendor) Read(context.Context, string) (json.RawMessage, error) { return nil, nil }

func (v *vendor) Write(context.Context, string, json.RawMessage) error { return nil }

func (v *vendor) Log(_ context.Context, _ slog.Level, line string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.logs = append(v.logs, line)
}

// request is a line that sends one.
func request(n int) string {
	return fmt.Sprintf(`{"call":%d,"send":{"method":"GET","url":"https://api.example.com/%d"}}`, n, n)
}

// asking sends one request, and answers once that is answered.
var asking = []step{say(request(1)), hear(1), say(`{"answer":"asked"}`)}

// asks is the program that does that.
var asks = built(append([]step{hear(1)}, asking...)...)

// outcome is what a run came to.
type outcome struct {
	answer json.RawMessage
	err    error
}

// begun asks a program a question without waiting for the answer.
func begun(t *testing.T, h *Host, p Program, question string, v *vendor) <-chan outcome {
	out := make(chan outcome, 1)
	go func() {
		answer, err := h.Run(t.Context(), p, json.RawMessage(question), v)
		out <- outcome{answer, err}
	}()
	return out
}

func wantAnswer(t *testing.T, o outcome, want string) {
	t.Helper()
	if o.err != nil || string(o.answer) != want {
		t.Fatalf("the answer is %s, error %v; want %s", o.answer, o.err, want)
	}
}

func wantReason(t *testing.T, err error, reason Reason, words string) *RunError {
	t.Helper()
	var failed *RunError
	if !errors.As(err, &failed) || !failed.Reason.Valid() || failed.Reason != reason || !strings.Contains(failed.Error(), words) {
		t.Fatalf("the run ended with %v\nwant the reason %s and %q", err, reason, words)
	}
	return failed
}

// serves has the host answer a run of module's, by the program that does nothing else.
func serves(t *testing.T, h *Host, module string) {
	t.Helper()
	answer, err := h.Run(t.Context(), shipped(module, answers), json.RawMessage(`{"n":1}`), newVendor())
	wantAnswer(t, outcome{answer, err}, `{"protocol":1,"question":{"n":1}}`)
}

func TestAProgramAnswersItsQuestion(t *testing.T) {
	h := node(t)
	if held := h.Holds(); held != 0 {
		t.Errorf("a host that has started nothing holds %d bytes", held)
	}
	serves(t, h, "tracker")
	serves(t, h, "tracker")
	if h.Holds() == 0 {
		t.Error("a host whose worker waits for the next run holds nothing")
	}
}

// TWENTY REQUESTS ARE UNDER WAY AT ONCE. None is let through before the last has come,
// so a program that waited for each would never answer.
func TestTheRequestsOfOneRunGoSideBySide(t *testing.T) {
	steps := []step{hear(1)}
	for n := range 20 {
		steps = append(steps, say(request(n)))
	}
	v := newVendor()
	run := begun(t, node(t), shipped("tracker", built(append(steps, hear(20), say(`{"answer":20}`))...)), `{}`, v)
	for range 20 {
		<-v.came
	}
	close(v.pass)
	wantAnswer(t, <-run, "20")
}

// WHAT A PROGRAM DOES ENDS ITS OWN RUN. Beside each of these a run of the same program
// waits for its vendor, in the same process, and still answers.
func TestAProgramEndsOnlyItsOwnRun(t *testing.T) {
	for _, c := range []struct {
		name   string
		does   []step
		reason Reason
		words  string
	}{
		{"it traps", []step{complain("the index is wrong"), crash}, Crashed, "unreachable"},
		{"it exits", []step{complain("no key"), exit(3)}, Crashed, "exit code 3"},
		{"it ends without an answer", nil, Crashed, "it ended without an answer"},
		{"it says it has none", []step{say(`{"failed":"the key lacks a scope"}`)}, Failed, "the key lacks a scope"},
		{"it writes forever", []step{round(say(`{"log":"again"}`))}, TooSlow, "more than 200ms"},
		{"it writes forever with a call open", []step{say(request(1)), round(say(`{"log":"again"}`))}, TooSlow, "more than 200ms"},
		{"it reads forever", []step{unblock, round(code(reading(), drop))}, TooSlow, "more than 200ms"},
		{"it looks at the clock forever", []step{round(looksAt(monotonic))}, TooSlow, "more than 200ms"},
		{"it looks at the time of day forever", []step{round(looksAt(wall))}, TooSlow, "more than 200ms"},
		{"it naps forever", []step{round(nap(1))}, TooSlow, "more than 200ms"},
		{"it lets others go first forever", []step{round(code(call(yields), drop))}, TooSlow, "more than 200ms"},
		{"it sleeps", []step{nap(3_600_000)}, TooSlow, "more than 200ms"},
		{"it takes all the memory there is", []step{swallow, crash}, Crashed, "unreachable"},
		{"it calls itself forever", []step{descend}, Crashed, "stack overflow"},
		{"it prints", []step{say("hello")}, Broke, `it wrote "hello" to standard output`},
		{"it reads where nothing is owed", []step{hear(1)}, Broke, "it has no call open"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := node(t)
			p := shipped("tracker", built(either('b', c.does, asking)))
			v := newVendor()
			beside := begun(t, h, p, `"a"`, v)
			<-v.came
			worker := h.worker(p)
			// The others end by what they do, however long a busy machine takes for it.
			h.limits.own = time.Minute
			if c.reason == TooSlow {
				h.limits.own = 200 * time.Millisecond
			}

			_, err := h.Run(t.Context(), p, json.RawMessage(`"b"`), newVendor())
			failed := wantReason(t, err, c.reason, c.words)
			if said := map[string]string{"it traps": "the index is wrong", "it exits": "no key"}[c.name]; failed.Said != said {
				t.Errorf("it left the words %q, want %q", failed.Said, said)
			}

			close(v.pass)
			wantAnswer(t, <-beside, `"asked"`)
			if h.worker(p) != worker {
				t.Error("its neighbour's worker was replaced")
			}
		})
	}
}

// WHO WAITS LONGER LETS IT COMPUTE LONGER, as for a long read.
func TestALongQuestionHasMoreTimeOfItsOwn(t *testing.T) {
	h := node(t, func(l *limits) { l.own = time.Millisecond })
	p := shipped("tracker", built(nap(50), say(`{"answer":1}`)))
	_, err := h.Run(t.Context(), p, json.RawMessage(`{}`), newVendor())
	wantReason(t, err, TooSlow, "more than 1ms")
	for within, own := range map[time.Duration]time.Duration{time.Minute: 10 * time.Second, 10 * time.Minute: time.Minute} {
		ctx, done := context.WithTimeout(t.Context(), within)
		defer done()
		answer, err := h.Run(ctx, p, json.RawMessage(`{}`), newVendor())
		wantAnswer(t, outcome{answer, err}, `1`)
		if got := standard.ownTime(ctx); got != own {
			t.Errorf("a question that is waited for %s has %s of its own, want %s", within, got, own)
		}
	}
}

// A PROGRAM HAS THE MACHINE'S TIME, and beside it a clock that goes on as that does.
func TestAProgramsClocks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		i := &input{over: make(chan struct{})}
		before := i.nanotime()
		time.Sleep(90 * time.Second)
		seconds, nanoseconds := i.walltime()
		if is := time.Unix(seconds, int64(nanoseconds)); !is.Equal(time.Now()) {
			t.Errorf("its time is %s, and here it is %s", is, time.Now())
		}
		if went := time.Duration(i.nanotime() - before); went != 90*time.Second {
			t.Errorf("its clock went on by %s in 90 seconds", went)
		}
	})
}

// ONE THAT COMPUTES ON AND NEVER CALLS is the exception: only the end of its process
// stops it. The runs beside it are told whose doing that was, and the next has another.
func TestAProgramThatNeverCallsIsEndedWithItsProcess(t *testing.T) {
	h := node(t, func(l *limits) { l.grace = 50 * time.Millisecond })
	p := shipped("tracker", built(either('b', []step{forever}, asking)))
	v := newVendor()
	beside := begun(t, h, p, `"a"`, v)
	<-v.came
	h.limits.own = 50 * time.Millisecond
	_, err := h.Run(t.Context(), p, json.RawMessage(`"b"`), newVendor())
	wantReason(t, err, TooSlow, "more than 50ms")
	o := <-beside
	wantReason(t, o.err, Lost, "a run of it computed on for 50ms after it was over")

	h.mu.Lock()
	h.limits.own = time.Minute
	h.mu.Unlock()
	close(v.pass)
	answer, err := h.Run(t.Context(), p, json.RawMessage(`"a"`), v)
	wantAnswer(t, outcome{answer, err}, `"asked"`)
}

// A CALLER WHO GOES AWAY MAKES NO PROGRAM GUILTY. One that computes then has the rest of
// its own time to come to its next call, and its neighbours go on meanwhile.
func TestAProgramThatComputesHasItsTimeToEnd(t *testing.T) {
	h := node(t, func(l *limits) { l.own, l.grace = time.Minute, 0 })
	// A worker that came to collect its garbage would wait for the one that computes.
	h.command = func(args []string) *exec.Cmd {
		cmd := workerProcess(args)
		cmd.Env = append(slices.Clone(cmd.Env), "GOGC=off")
		return cmd
	}
	p := shipped("tracker", built(either('b', []step{say(`{"log":"on"}`), forever}, asking)))
	ctx, leave := context.WithCancel(t.Context())
	left, v := make(chan error, 1), newVendor()
	go func() {
		_, err := h.Run(ctx, p, json.RawMessage(`"b"`), v)
		left <- err
	}()
	eventually(t, "it to compute", func() bool { return len(v.logged()) == 1 })
	worker := h.worker(p)
	leave()
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Fatalf("it ended with %v, want %v", err, context.Canceled)
	}
	close(v.pass)
	for range 20 {
		answer, err := h.Run(t.Context(), p, json.RawMessage(`"a"`), v)
		wantAnswer(t, outcome{answer, err}, `"asked"`)
	}
	if h.worker(p) != worker {
		t.Error("its worker was ended before its own time was up")
	}
}

// A program that is told there is no more memory can go on: its cap is an answer.
func TestAProgramIsToldWhenItsMemoryIsUp(t *testing.T) {
	h := node(t)
	answer, err := h.Run(t.Context(), shipped("tracker", built(swallow, say(`{"answer":"told"}`))), json.RawMessage(`{}`), newVendor())
	wantAnswer(t, outcome{answer, err}, `"told"`)
}

// A WORKER KILLED FROM OUTSIDE takes its runs with it, and no more.
func TestAWorkerIsKilledFromOutside(t *testing.T) {
	h := node(t)
	p := shipped("tracker", asks)
	v := newVendor()
	run := begun(t, h, p, `{}`, v)
	<-v.came
	if err := syscall.Kill(h.worker(p).pid(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	o := <-run
	wantReason(t, o.err, Lost, "signal: killed")
	next := newVendor()
	close(next.pass)
	answer, err := h.Run(t.Context(), p, json.RawMessage(`{}`), next)
	wantAnswer(t, outcome{answer, err}, `"asked"`)
}

// WHATEVER A WORKER SAYS, the engine goes on: a frame that lies ends the process it came
// from, and the next run has another.
func TestAWorkerThatLiesIsEnded(t *testing.T) {
	for what := range lies {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			h := node(t)
			h.first(false, "lies", bothWalls, what)
			_, err := h.Run(t.Context(), shipped("tracker", answers), json.RawMessage(`{}`), newVendor())
			wantReason(t, err, Lost, "its process ended")
			serves(t, h, "tracker")
		})
	}
}

// A RUN THAT DOES NOT END WHEN IT IS TOLD TO takes its worker with it, or it would keep
// its turn for good.
func TestARunThatDoesNotEnd(t *testing.T) {
	h := node(t, func(l *limits) { l.own, l.grace = 50*time.Millisecond, 50*time.Millisecond })
	h.first(false, "lies", bothWalls, silent)
	p := shipped("tracker", answers)
	h.prepared(t, p)
	_, err := h.Run(t.Context(), p, json.RawMessage(`{}`), newVendor())
	wantReason(t, err, TooSlow, "more than 50ms")
	h.mu.Lock()
	h.limits.own = time.Minute
	h.mu.Unlock()
	serves(t, h, "tracker")
}

// A WORKER CAN END JUST BEFORE A RUN REACHES IT. The run tries for another, three times
// and not forever.
func TestARunThatFindsItsWorkerGone(t *testing.T) {
	h := node(t)
	p := shipped("tracker", answers)
	serves(t, h, "tracker")
	worker := h.worker(p)
	worker.end(errIdle)
	eventually(t, "the worker to be gone", func() bool {
		worker.mu.Lock()
		defer worker.mu.Unlock()
		return worker.gone
	})
	// As if its end had yet to be taken in.
	i := h.installed(p)
	h.mu.Lock()
	i.worker = worker
	h.mu.Unlock()
	_, err := h.Run(t.Context(), p, json.RawMessage(`{}`), newVendor())
	wantReason(t, err, Lost, "ended before the run began, three times")
}

// AN ANSWER IS THE LAST A RUN SAYS. What its program asks for after it is not done.
func TestNothingIsDoneAfterTheAnswer(t *testing.T) {
	h, v := node(t), newVendor()
	p := shipped("tracker", built(hear(1), say(`{"answer":1}`), say(request(1)), nap(3_600_000)))
	for range 50 {
		answer, err := h.Run(t.Context(), p, json.RawMessage(`{}`), v)
		wantAnswer(t, outcome{answer, err}, `1`)
	}
	h.Close()
	if n := len(v.came); n != 0 {
		t.Errorf("%d requests were sent after the answer", n)
	}
}

// A question that is no JSON is its caller's fault, and leaves the next run its turn.
func TestAQuestionThatIsNoJSON(t *testing.T) {
	h := node(t, func(l *limits) { l.each = 1 })
	_, err := h.Run(t.Context(), shipped("tracker", answers), json.RawMessage(`{`), newVendor())
	if err == nil || !strings.Contains(err.Error(), "the question is no JSON") {
		t.Errorf("it was asked, and came to %v", err)
	}
	serves(t, h, "tracker")
}

// INPUT ON ITS WAY ENDS A WAIT. A program's own time can be up while what it waited for
// is in the pipe, and it then reads on: the engine, which owes it nothing by now, does
// not take that for a program that waits forever.
func TestARunIsNotOverWhileItsInputIsOnItsWay(t *testing.T) {
	h := node(t)
	p := &process{h: h, i: &installed{Program: Program{Module: "tracker"}}, runs: map[uint64]*run{}, more: make(chan struct{}, 1)}
	r, err := p.begin(t.Context(), json.RawMessage(`{}`), newVendor(), func() {})
	if err != nil {
		t.Fatal(err)
	}
	says := func(on waiting, had uint64) {
		if err := p.hear(frame{frameWaiting, r.id, waits{on, had}.bytes()}, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	says(waitingBriefly, 0)
	if len(p.out) != 2 {
		t.Fatalf("the engine sent %d frames, want the start and the question", len(p.out))
	}
	says(waitingNot, 0)
	says(waitingForever, 0)
	if r.isOver() {
		t.Fatalf("the run ended before it had its question: %v", r.err)
	}
	says(waitingForever, 1)
	wantReason(t, r.err, Broke, "it has no call open")
	r.end(ending{}, nil)
}

// A PROGRAM IS NOT TOLD THAT ITS CALLER LEFT, which is all that its open calls then come to:
// it would answer nobody, or be called at fault. Mutation: take [run.gone] out of [run.feed].
func TestAProgramIsNotToldThatItsCallerLeft(t *testing.T) {
	h := node(t)
	synctest.Test(t, func(t *testing.T) {
		p := &process{h: h, i: &installed{Program: Program{Module: "tracker"}}, runs: map[uint64]*run{}, more: make(chan struct{}, 1)}
		ctx, leave := context.WithCancel(t.Context())
		defer leave()
		r, err := p.begin(ctx, json.RawMessage(`{}`), newVendor(), func() {})
		if err != nil {
			t.Fatal(err)
		}
		says := func(kind frameKind, body []byte) {
			if err := p.hear(frame{kind, r.id, body}, time.Time{}); err != nil {
				t.Fatal(err)
			}
		}
		says(frameWaiting, waits{waitingForever, 0}.bytes())
		says(frameOutput, []byte(request(1)+"\n"))
		says(frameWaiting, waits{waitingForever, 1}.bytes())
		if synctest.Wait(); r.isOver() {
			t.Fatalf("it waited for its vendor, and ended with %v", r.err)
		}
		leave()
		if synctest.Wait(); !r.isOver() || r.given != 1 {
			t.Fatalf("its caller left, and it was given %d frames (over: %t), want its question alone", r.given, r.isOver())
		}
		if !errors.Is(r.err, context.Canceled) || errors.As(r.err, new(*RunError)) {
			t.Errorf("its caller left, and it ended with %v, want %v", r.err, context.Canceled)
		}
		r.end(ending{}, nil)
	})
}

// A RUN'S OWN TIME STANDS STILL WHILE IT WAITS FOR A CALL, however long that takes, and
// runs on from where it stood.
func TestARunSpendsNoneOfItsTimeWaitingForACall(t *testing.T) {
	h := node(t)
	synctest.Test(t, func(t *testing.T) {
		p := &process{h: h, i: &installed{Program: Program{Module: "tracker"}}, runs: map[uint64]*run{}, more: make(chan struct{}, 1)}
		v := newVendor()
		r, err := p.begin(t.Context(), json.RawMessage(`{}`), v, func() {})
		if err != nil {
			t.Fatal(err)
		}
		says := func(kind frameKind, body []byte) {
			if err := p.hear(frame{kind, r.id, body}, time.Time{}); err != nil {
				t.Fatal(err)
			}
		}
		// after waits, and is whether the run is over by then.
		after := func(d time.Duration) bool { time.Sleep(d); synctest.Wait(); return r.isOver() }

		says(frameWaiting, waits{waitingForever, 0}.bytes())
		says(frameOutput, []byte(request(1)+"\n"))
		if after(h.limits.own - time.Second) {
			t.Fatalf("it had a second left, and ended with %v", r.err)
		}
		says(frameWaiting, waits{waitingForever, 1}.bytes())
		if after(time.Hour) {
			t.Fatalf("it waited for its vendor, and ended with %v", r.err)
		}
		close(v.pass)
		if after(time.Second / 2) {
			t.Fatalf("it had half a second left, and ended with %v", r.err)
		}
		if !after(time.Second) {
			t.Fatal("it went on past its time")
		}
		wantReason(t, r.err, TooSlow, "more than 10s")
		r.end(ending{}, nil)
	})
}

// A program can wait for an answer and for a time of its own together, as an
// interpreter's event loop does.
func TestAProgramWaitsForInputUntilATimeOfItsOwn(t *testing.T) {
	h, v := node(t), newVendor()
	p := shipped("tracker", built(hear(1), say(request(1)), watch(1), watch(3_600_000), hear(1), say(`{"answer":"both"}`)))
	run := begun(t, h, p, `{}`, v)
	eventually(t, "the program's own time to be up", func() bool { return len(v.logged()) == 1 })
	close(v.pass)
	wantAnswer(t, <-run, `"both"`)
	if got := v.logged(); !slices.Equal(got, []string{"1", "2"}) {
		t.Errorf("of the two it waited for it had %v, want its time alone and then both", got)
	}
}

// AN INPUT NEED NOT BLOCK. Go asks for that as a program starts, and tries to read
// before it waits: refused, or made to wait there, it stops every goroutine and timer
// beside the one that reads an answer.
func TestAnInputThatDoesNotBlock(t *testing.T) {
	h, v := node(t), newVendor()
	const append, sync = 1, 1 << 4
	flags := func(fd, are int64) []byte { return join(number(fd), number(are), call(setFlags)) }
	stat := func(fd, at int64) []byte { return join(number(fd), number(at), call(statOf)) }
	has := func(at int64) []byte { return join(number(statAt+at), load8) }
	steps := []struct {
		does step
		want string
	}{
		{tell(stat(0, statAt)), "00"},
		{tell(has(0)), "02"},  // a character device
		{tell(has(2)), "00"},  // and it blocks
		{tell(has(8)), "74"},  // it can be read, written to and told to change that
		{tell(has(11)), "08"}, // and waited for
		{tell(flags(0, nonBlocking)), "00"},
		{tell(stat(0, statAt)), "00"},
		{tell(has(2)), "04"},
		{tell(reading()), "06"}, // nothing has come: try again
		{watch(1), "1"},
		{tell(stat(1, statAt)), "00"},
		{tell(has(2)), "00"},
		{tell(flags(1, nonBlocking)), "52"}, // no such thing for its output
		{tell(flags(1, append)), "00"},
		{tell(flags(0, sync)), "28"},
		{tell(flags(3, 0)), "08"}, // there is no such descriptor
		{tell(stat(3, statAt)), "08"},
		{tell(stat(0, 1<<30)), "21"}, // nor such a place in its memory
	}
	does, want := []step{hear(1), say(request(1))}, []string{}
	for _, s := range steps {
		does, want = slices.Concat(does, []step{s.does}), slices.Concat(want, []string{s.want})
	}
	p := shipped("tracker", built(slices.Concat(does, []step{
		watch(3_600_000), hear(1), tell(reading()), tell(flags(0, 0)), tell(stat(0, statAt)), tell(has(2)), answerHeard,
	})...))
	run := begun(t, h, p, `{}`, v)
	eventually(t, "all it does before its request is answered", func() bool { return len(v.logged()) == len(want) })
	close(v.pass)
	wantAnswer(t, <-run, `{"result":1,"status":204}`)
	if got, want := v.logged(), slices.Concat(want, []string{"2", "06", "00", "00", "00"}); !slices.Equal(got, want) {
		t.Errorf("it was told %q\nwant           %q", got, want)
	}

	// One that never waits, and reads until something comes, has its answer too.
	spins := code(loop, reading(), number(0), differ, again(0), end, number(countAt), load32, set(got))
	p = shipped("tracker", built(hear(1), unblock, say(request(1)), spins, answerHeard))
	answer, err := h.Run(t.Context(), p, json.RawMessage(`{}`), v)
	wantAnswer(t, outcome{answer, err}, `{"result":1,"status":204}`)
}

// A run's memory is the machine's again once it ends: a worker that has had a hundred
// of the largest holds what it did before them.
func TestAWorkerKeepsNothingOfARun(t *testing.T) {
	h := node(t)
	p := shipped("tracker", built(swallow, say(`{"answer":1}`)))
	for range 100 {
		answer, err := h.Run(t.Context(), p, json.RawMessage(`{}`), newVendor())
		wantAnswer(t, outcome{answer, err}, `1`)
	}
	worker := h.worker(p)
	is, err := walled.FootprintOf(worker.pid())
	if err != nil {
		t.Fatal(err)
	}
	if is.Resident > worker.charge+h.limits.memory {
		t.Errorf("it holds %d MiB after its runs and held %d MiB before them", is.Resident>>20, worker.charge>>20)
	}
}

// Closing a host ends every run, one that waits for its turn among them, and it starts
// none after.
func TestAClosedHostRunsNothing(t *testing.T) {
	h, v := node(t, func(l *limits) { l.each = 1 }), newVendor()
	p := shipped("tracker", asks)
	run := begun(t, h, p, `{}`, v)
	<-v.came
	waits := begun(t, h, p, `{}`, v)
	h.queued(t, 1)
	h.Close()
	if o := <-run; !errors.Is(o.err, ErrClosed) {
		t.Errorf("the run under way ended with %v, want %v", o.err, ErrClosed)
	}
	if o := <-waits; !errors.Is(o.err, ErrClosed) {
		t.Errorf("the run that waited for its turn ended with %v, want %v", o.err, ErrClosed)
	}
	if _, err := h.Run(t.Context(), p, json.RawMessage(`{}`), v); !errors.Is(err, ErrClosed) {
		t.Errorf("a run after it ended with %v, want %v", err, ErrClosed)
	}
}

// A caller that goes away leaves nothing behind, whether its run waited for its turn, for
// its worker or for its vendor. A run that had not begun by then is told apart from one that
// had: it is NOT READY, which is no fault of the program's.
func TestACallerGoesAway(t *testing.T) {
	h, v := node(t, func(l *limits) { l.each = 1 }), newVendor()
	p := shipped("tracker", asks)
	comes := func(h *Host) (leave func(), left <-chan error) {
		ctx, leave := context.WithCancel(t.Context())
		ended := make(chan error, 1)
		go func() {
			_, err := h.Run(ctx, p, json.RawMessage(`{}`), v)
			ended <- err
		}()
		return leave, ended
	}
	leaves, first := comes(h)
	<-v.came
	goes, second := comes(h)
	h.queued(t, 1)
	goes()
	if err := <-second; !errors.Is(wantReason(t, err, NotReady, whyBusy), context.Canceled) {
		t.Errorf("the run that waited for its turn ended with %v, want %v", err, context.Canceled)
	}
	leaves()
	if err := <-first; !errors.Is(err, context.Canceled) || errors.As(err, new(*RunError)) {
		t.Errorf("the run that waited for its vendor ended with %v, want %v", err, context.Canceled)
	}
	// Another node's, since this worker never loads.
	other := node(t)
	started := other.first(false, "hangs")
	leaves, third := comes(other)
	eventually(t, "its worker to start", func() bool { return started.Load() == 1 })
	leaves()
	if err := <-third; !errors.Is(wantReason(t, err, NotReady, whyCompiling), context.Canceled) {
		t.Errorf("the run that waited for its worker ended with %v, want %v", err, context.Canceled)
	}
	close(v.pass)
	answer, err := h.Run(t.Context(), p, json.RawMessage(`{}`), v)
	wantAnswer(t, outcome{answer, err}, `"asked"`)
}

// A WALL THAT IS MISSING IS SAID, once and not with every worker. NOT PARALLEL: it reads
// the process's log, which [logging.Configure] owns.
func TestAMissingWallIsSaid(t *testing.T) {
	var logs ends
	logging.Configure(slog.LevelWarn, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	for walls, want := range map[string]int{bothWalls: 0, `{"walls":["seccomp"]}`: 1, `{}`: 1} {
		h := node(t, func(l *limits) { l.own, l.grace = 50*time.Millisecond, 50*time.Millisecond })
		p := shipped("tracker", answers)
		h.prepared(t, p)
		h.command = func([]string) *exec.Cmd { return exec.Command(os.Args[0], "lies", walls, silent) }
		before := strings.Count(logs.String(), "module_worker_unlocked")
		for range 2 {
			_, err := h.Run(t.Context(), p, json.RawMessage(`{}`), newVendor())
			wantReason(t, err, TooSlow, "more than 50ms")
		}
		if said := strings.Count(logs.String(), "module_worker_unlocked") - before; said != want {
			t.Errorf("of two workers with the walls %s it was said %d times that one is missing, want %d", walls, said, want)
		}
	}
}
