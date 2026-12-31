package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

// TestAVendorOutOfReachIsKnownByWhatTheProgramGaveUpWith holds that a question which came to
// nothing for want of the vendor's answer says so, in whatever words the program wraps it,
// and that no other failure does. Mutation: take any request without an answer for the cause.
func TestAVendorOutOfReachIsKnownByWhatTheProgramGaveUpWith(t *testing.T) {
	b := newBench(t)
	b.cut = io.ErrUnexpectedEOF
	limits := func(ctx context.Context, q asktest.Question) error {
		return second(q.Get(ctx, api+"/v1/limits?page=1", "company"))
	}
	_, err := b.company(t, nil, func(ctx context.Context, q asktest.Question) (any, error) {
		return nil, fmt.Errorf("reading the limits: %w", limits(ctx, q))
	})
	away, ok := errors.AsType[*Unreached](err)
	if !ok || !away.No.Unanswered() || !errors.Is(away.No, io.ErrUnexpectedEOF) || away.Said() != failed(t, err).Why {
		t.Fatalf("a program that gave up with it says %#v", err)
	}
	for name, do := range map[string]func(context.Context, asktest.Question) (any, error){
		"one that did without it": func(ctx context.Context, q asktest.Question) (any, error) {
			_ = limits(ctx, q)
			return nil, errors.New("there is no such month")
		},
		"one that asked nothing": func(context.Context, asktest.Question) (any, error) {
			return nil, errors.New("no answer")
		},
	} {
		if _, err := b.company(t, nil, do); errors.As(err, new(*Unreached)) || failed(t, err).Reason != host.Failed {
			t.Errorf("%s says %#v", name, err)
		}
	}
}

// TestAnAnswerComesWithWhatWasHeardOfTheVendor holds that a program's answer says whether the
// vendor said anything in its run, a no too, to the request or to what it is signed with,
// and what it left unanswered: a program may be content with any. Mutation: count what the
// vendor accepted alone.
func TestAnAnswerComesWithWhatWasHeardOfTheVendor(t *testing.T) {
	for name, c := range map[string]struct {
		asks             string // as whom
		status           int
		cut              error // what ends the request without an answer
		anything, silent bool
	}{
		"nothing asked": {},
		"accepted":      {asks: "company", status: http.StatusOK, anything: true},
		"refused":       {asks: "company", status: http.StatusForbidden, anything: true},
		"not issued":    {asks: "passed", status: http.StatusForbidden, anything: true},
		"no answer":     {asks: "company", cut: io.ErrUnexpectedEOF, silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, "    session: {secret: true, by: program}\n", "    session: {secret: true, by: program}\n"+
				"    pass: {secret: true, issued: {post: \""+api+"/v1/pass\", as: company, value: pass, expires: ends_in}}\n",
				"\nauth:\n", "\nauth:\n  passed: {headers: {X-Pass: \"{company.pass}\"}}\n")
			b.cut = c.cut
			b.answer = func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				fmt.Fprint(w, `{}`)
			}
			answer, err := b.company(t, nil, func(ctx context.Context, q asktest.Question) (any, error) {
				if c.asks != "" {
					_, _ = q.Get(ctx, api+"/v1/limits", c.asks)
				}
				return CompanyAnswer{}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if heard := answer.Heard; heard.Anything != c.anything || (heard.Silent != nil) != c.silent {
				t.Errorf("it heard %+v", heard)
			}
		})
	}
}

// TestAVendorThatNeverAnswersIsNotASlowProgram holds that a run whose time ends while it waits
// for the vendor tells that, and one that takes the time itself does not. Mutation: forget
// the requests that are on their way.
func TestAVendorThatNeverAnswersIsNotASlowProgram(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, asked := newBench(t), make(chan struct{})
		b.now = time.Now
		b.answer = func(http.ResponseWriter, *http.Request) { <-asked }
		_, err := b.company(t, nil, func(ctx context.Context, q asktest.Question) (any, error) {
			return nil, second(q.Get(ctx, api+"/v1/limits", "company"))
		})
		if away, ok := errors.AsType[*Unreached](err); !ok || !errors.Is(away.No, context.DeadlineExceeded) || failed(t, err).Reason != host.TooSlow {
			t.Errorf("one that waits for the vendor says %#v", err)
		}
		close(asked)
		b = newBench(t)
		b.now = time.Now
		_, err = b.company(t, nil, func(ctx context.Context, q asktest.Question) (any, error) {
			if err := second(q.Get(ctx, api+"/v1/limits", "company")); err != nil {
				t.Error(err)
			}
			<-ctx.Done()
			return nil, ctx.Err()
		})
		if errors.As(err, new(*Unreached)) || failed(t, err).Reason != host.TooSlow {
			t.Errorf("one that takes its time says %#v", err)
		}
	})
}

// TestAVendorIsWaitedForAsLongAsWhoeverAsksHas holds the same where the asker's time ends before
// the question's own, and for a program that gives up a moment before that, as the SDK has it
// do, in words of its own. One that gives up earlier, or has its answer, failed by itself.
// Mutation: look at the question's own bound alone.
func TestAVendorIsWaitedForAsLongAsWhoeverAsksHas(t *testing.T) {
	const has, own = 10 * time.Second, "the time is over"
	for name, c := range map[string]struct {
		gives  time.Duration // when the program gives up, or never
		quick  bool          // the vendor answers at once
		leaves bool          // the program leaves its request open
		why    string
		away   bool
	}{
		"to the end":              {why: `it had no answer to "company" after 10s`, away: true},
		"a moment before the end": {gives: 9 * time.Second, why: own, away: true},
		"not that long":           {gives: 3 * time.Second, why: own},
		"with a request left":     {gives: 3 * time.Second, leaves: true, why: own},
		"with its answer":         {gives: 9 * time.Second, quick: true, why: own},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, over := newBench(t), make(chan struct{})
				defer close(over)
				b.now = time.Now
				b.answer = func(http.ResponseWriter, *http.Request) {
					if !c.quick {
						<-over
					}
				}
				ctx, cancel := context.WithTimeout(t.Context(), has)
				defer cancel()
				asked := make(chan struct{})
				b.program["company"] = func(run context.Context, q asktest.Question) (any, error) {
					waits, stop := context.WithCancel(run)
					defer stop()
					if c.gives > 0 {
						time.AfterFunc(c.gives, stop)
					}
					from := waits
					if c.leaves {
						from = run
					}
					go func() {
						defer close(asked)
						_, _ = q.Get(from, api+"/v1/limits", "company")
					}()
					if !c.leaves {
						<-asked
					}
					<-waits.Done()
					return nil, errors.New(own)
				}
				_, err := b.Company(ctx, nil)
				<-asked // a request the program left is over before the bench is cleaned up
				away, silent := errors.AsType[*Unreached](err)
				if run := failed(t, err); run.Why != c.why || silent != c.away {
					t.Errorf("it says %#v", err)
				}
				if silent && !errors.Is(away.No, context.DeadlineExceeded) {
					t.Errorf("the request came to %v", away.No)
				}
			})
		})
	}
}

// stopped is a program whose asker goes away while it waits for the vendor, and that has the
// last word all the same.
type stopped struct{ asktest.Program }

func (stopped) Run(ctx context.Context, _ host.Program, _ json.RawMessage, calls protocol.Calls) (json.RawMessage, error) {
	_, err := calls.Send(ctx, protocol.Request{Method: http.MethodGet, URL: api + "/v1/limits", As: "company"})
	return nil, &host.RunError{Reason: host.Failed, Why: fmt.Sprint("it stops: ", err != nil)}
}

// TestAnAskerThatGoesAwayIsNoSilentVendor holds that an engine which stops in the middle of a
// question says nothing of the vendor. Mutation: take the end of the run for the end of its time.
func TestAnAskerThatGoesAwayIsNoSilentVendor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, over := newBench(t), make(chan struct{})
		defer close(over)
		b.now = time.Now
		ctx, leave := context.WithCancel(t.Context())
		defer leave()
		b.answer = func(http.ResponseWriter, *http.Request) {
			leave()
			<-over
		}
		b.Runner = stopped{}
		if _, err := b.Company(ctx, nil); errors.As(err, new(*Unreached)) || failed(t, err).Why != "it stops: true" {
			t.Errorf("it says %#v", err)
		}
	})
}

// TestARequestCutShortByTheRunsEndWasStillWaitedFor holds that a run's time and its requests
// may be heard to end in either order, and that an answer in the last moment is one.
// Mutation: forget every request that has ended.
func TestARequestCutShortByTheRunsEndWasStillWaitedFor(t *testing.T) {
	for _, c := range []struct {
		end    error
		over   bool
		ending bool
		away   bool
	}{
		{end: context.DeadlineExceeded, over: true, away: true},
		{end: context.Canceled, over: true, away: true},
		{end: nil, over: true},
		{end: context.Canceled},
		{end: context.Canceled, ending: true, away: true},
		{end: io.ErrUnexpectedEOF, ending: true},
		{end: nil, ending: true},
	} {
		over := make(chan struct{})
		s := silence{ended: over, ending: func() bool { return c.ending }}
		ended := s.asking(protocol.Request{Method: http.MethodGet, URL: api + "/v1/limits"})
		if c.over {
			close(over)
		}
		ended(c.end)
		if no := s.atEnd(); (no != nil) != c.away {
			t.Errorf("a request that ended with %v, the run over %v or about to be %v: %v", c.end, c.over, c.ending, no)
		}
	}
}

// TestWhatOneAgentsFailureComesOf holds that a failure inside of an answer is known for the
// vendor's silence as a run's own is: by the request that it repeats, by the one its time ran
// out on, and by any where the vendor said nothing at all. Mutation: count what the program
// left on its way.
func TestWhatOneAgentsFailureComesOf(t *testing.T) {
	const own = "the robot could not be read"
	// way leads to the vendor, which answers until it breaks or hangs.
	type way struct {
		get          func() error
		breaks, hang func()
	}
	for name, c := range map[string]struct {
		does func(way) string // what it says failed
		away error
	}{
		"it asked nothing": {does: func(way) string { return own }},
		"it heard nothing": {does: func(l way) string {
			l.breaks()
			_ = l.get()
			return own
		}, away: io.ErrUnexpectedEOF},
		"it did without an answer": {does: func(l way) string {
			_ = l.get()
			l.breaks()
			_ = l.get()
			return own
		}},
		"it gave up with that": {does: func(l way) string {
			_ = l.get()
			l.breaks()
			return own + ": " + l.get().Error()
		}, away: io.ErrUnexpectedEOF},
		"its time ran out": {does: func(l way) string {
			_ = l.get()
			l.hang()
			_ = l.get()
			return own
		}, away: context.DeadlineExceeded},
		"it left a request": {does: func(l way) string {
			l.hang()
			go func() { _ = l.get() }()
			synctest.Wait() // it is on its way
			return own
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, over := newBench(t), make(chan struct{})
				defer close(over)
				b.now, b.answer = time.Now, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{}`) }
				b.program[string(DoAccounts)] = func(ctx context.Context, q asktest.Question) (any, error) {
					ctx, stop := context.WithCancel(ctx) // it gives up in time to say so, as the SDK has it do
					time.AfterFunc(9*time.Second, stop)
					failed := c.does(way{
						get:    func() error { return second(q.Get(ctx, api+"/v1/limits", "company")) },
						breaks: func() { b.cut = io.ErrUnexpectedEOF },
						hang:   func() { b.answer = func(http.ResponseWriter, *http.Request) { <-over } },
					})
					return AccountsAnswer{Agents: map[string]*Seen{"ada": {Failed: failed}}}, nil
				}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				seen, err := b.Account(ctx, ada())
				if err != nil {
					t.Fatal(err)
				}
				switch no := seen.Heard.Behind(seen.Failed); {
				case (no != nil) != (c.away != nil):
					t.Errorf("it comes of %v", no)
				case no != nil && !errors.Is(no, c.away):
					t.Errorf("it comes of %v, want %v", no, c.away)
				}
			})
		})
	}
}

// TestAnErrorOfTheVendorsIsKnownByWhatFailedForIt holds that what failed for an error of the
// vendor's own says which, the run as well as one agent of it, in whatever words the program
// tells it, and that nothing else does. Mutation: take any such error for the cause.
func TestAnErrorOfTheVendorsIsKnownByWhatFailedForIt(t *testing.T) {
	for name, c := range map[string]struct {
		statuses []int
		why      string
		of       int
	}{
		"by its status":           {[]int{200, 503}, "Acme answered with the status 503 (down)", 503},
		"of several":              {[]int{502, 200, 503}, "reading its details: 503", 503},
		"it answers nothing else": {[]int{500, 500}, "no details", 500},
		"it did without":          {[]int{503, 200}, "there is no such month", 0},
		"another number":          {[]int{503, 200}, "there are 5030 of them", 0},
		"it said no":              {[]int{403}, "it may not", 0},
	} {
		t.Run(name, func(t *testing.T) {
			asks := func(ctx context.Context, b *bench, q asktest.Question) {
				for _, status := range c.statuses {
					b.answer = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); fmt.Fprint(w, `{}`) }
					_ = second(q.Get(ctx, api+"/v1/limits", "company"))
				}
			}
			b := newBench(t)
			_, err := b.company(t, nil, func(ctx context.Context, q asktest.Question) (any, error) {
				asks(ctx, b, q)
				return nil, errors.New(c.why)
			})
			bad, ok := errors.AsType[*Failing](err)
			if ok != (c.of != 0) || ok && bad.No.Status != c.of || failed(t, err).Why == "" {
				t.Errorf("the run comes of %#v", err)
			}
			b.program[string(DoAccounts)] = func(ctx context.Context, q asktest.Question) (any, error) {
				asks(ctx, b, q)
				return AccountsAnswer{Agents: map[string]*Seen{"ada": {Failed: c.why}}}, nil
			}
			seen, err := b.Account(t.Context(), ada())
			if err != nil {
				t.Fatal(err)
			}
			fault := seen.Heard.Fault(&host.RunError{Why: seen.Failed}, seen.Failed)
			if bad, ok = errors.AsType[*Failing](fault); ok != (c.of != 0) || ok && bad.No.Status != c.of {
				t.Errorf("the agent's comes of %#v", fault)
			}
		})
	}
}

// TestAnAnswerInSpiteOfAVendorThatHangsSaysSo holds that a program which is content once the
// vendor let its time run out has heard nothing, and that the engine knows of what it waited.
// Mutation: count only what broke off.
func TestAnAnswerInSpiteOfAVendorThatHangsSaysSo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, over := newBench(t), make(chan struct{})
		defer close(over)
		b.now, b.answer = time.Now, func(http.ResponseWriter, *http.Request) { <-over }
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		b.program["company"] = func(ctx context.Context, q asktest.Question) (any, error) {
			ctx, stop := context.WithCancel(ctx)
			defer stop()
			time.AfterFunc(9*time.Second, stop)
			_, _ = q.Get(ctx, api+"/v1/limits", "company")
			return CompanyAnswer{}, nil
		}
		answer, err := b.Company(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if heard := answer.Heard; heard.Anything || heard.Silent == nil || !errors.Is(heard.Silent, context.DeadlineExceeded) {
			t.Errorf("it heard %+v", heard)
		}
	})
}
