package ask

import (
	"context"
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
// vendor said anything in its run, a no too, and what it left unanswered: a program may be
// content with either. Mutation: count what the vendor accepted alone.
func TestAnAnswerComesWithWhatWasHeardOfTheVendor(t *testing.T) {
	for name, c := range map[string]struct {
		asks             bool
		status           int
		cut              error // what ends the request without an answer
		anything, silent bool
	}{
		"nothing asked": {},
		"accepted":      {asks: true, status: http.StatusOK, anything: true},
		"refused":       {asks: true, status: http.StatusForbidden, anything: true},
		"no answer":     {asks: true, cut: io.ErrUnexpectedEOF, silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.cut = c.cut
			b.answer = func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				fmt.Fprint(w, `{}`)
			}
			answer, err := b.company(t, nil, func(ctx context.Context, q asktest.Question) (any, error) {
				if c.asks {
					_, _ = q.Get(ctx, api+"/v1/limits", "company")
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

// TestARequestCutShortByTheRunsEndWasStillWaitedFor holds that a run's time and its requests
// may be heard to end in either order, and that an answer in the last moment is one.
// Mutation: forget every request that has ended.
func TestARequestCutShortByTheRunsEndWasStillWaitedFor(t *testing.T) {
	for _, c := range []struct {
		end  error
		over bool
		away bool
	}{
		{end: context.DeadlineExceeded, over: true, away: true},
		{end: context.Canceled, over: true, away: true},
		{end: nil, over: true},
		{end: context.Canceled},
	} {
		over := make(chan struct{})
		s := silence{over: over}
		ended := s.asking(protocol.Request{Method: http.MethodGet, URL: api + "/v1/limits"})
		if c.over {
			close(over)
		}
		ended(c.end)
		if no := s.atEnd(); (no != nil) != c.away {
			t.Errorf("a request that ended with %v, the run over %v: %v", c.end, c.over, no)
		}
	}
}
