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

// TestAVendorThatNeverAnswersIsNotASlowProgram holds that a run whose time ends while it waits
// for the vendor tells that, and one that takes the time itself does not. Mutation: forget
// the requests that are on their way.
func TestAVendorThatNeverAnswersIsNotASlowProgram(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.now = time.Now
		b.answer = func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
		_, err := b.company(t, nil, func(ctx context.Context, q asktest.Question) (any, error) {
			return nil, second(q.Get(ctx, api+"/v1/limits", "company"))
		})
		if away, ok := errors.AsType[*Unreached](err); !ok || !errors.Is(away.No, context.DeadlineExceeded) || failed(t, err).Reason != host.TooSlow {
			t.Errorf("one that waits for the vendor says %#v", err)
		}
		b.answer = nil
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
