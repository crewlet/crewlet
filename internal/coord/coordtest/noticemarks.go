package coordtest

import (
	"context"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// happened is an instant minute minutes into the suite's hour, as a node stamps
// one.
func happened(minute int) fleettime.Happened {
	at, _ := fleettime.New(func() time.Time {
		return time.Date(2026, 5, 4, 12, minute, 0, 0, time.UTC)
	}, nil).Happened(context.Background())
	return at
}

// noticeMark reads key's mark, failing the case on an error.
func (h *fleetHarness) noticeMark(key string) (fleettime.Happened, bool) {
	h.t.Helper()
	at, ok, err := h.f.NoticeMark(h.ctx, key)
	if err != nil {
		h.t.Fatalf("NoticeMark(%q): %v", key, err)
	}
	return at, ok
}

// markNotice writes key's mark, failing the case on an error.
func (h *fleetHarness) markNotice(key string, at fleettime.Happened) {
	h.t.Helper()
	if err := h.f.MarkNotice(h.ctx, key, at); err != nil {
		h.t.Fatalf("MarkNotice(%q): %v", key, err)
	}
}

var noticeMarkCases = []fleetCase{{
	name: "a mark is read back under its own key alone",
	fn: func(h *fleetHarness) {
		if at, ok := h.noticeMark("subject|jane"); ok {
			h.t.Fatalf("a mark nobody wrote reads %v", at)
		}
		h.markNotice("subject|jane", happened(1))
		if at, ok := h.noticeMark("subject|jane"); !ok || !at.Equal(happened(1)) {
			h.t.Fatalf("the mark reads %v, %v, want %v", at, ok, happened(1))
		}
		if at, ok := h.noticeMark("session|jane"); ok {
			h.t.Fatalf("another key reads %v", at)
		}
	},
}, {
	// A SECOND NOTICE MOVES THE MARK FORWARD, and one that arrives out of order
	// never moves it back: either way a sign-in begun between the two lives.
	name: "a mark keeps the later of two notices, whichever is written last",
	fn: func(h *fleetHarness) {
		for _, minute := range []int{2, 5, 3} {
			h.markNotice("subject|jane", happened(minute))
		}
		if at, ok := h.noticeMark("subject|jane"); !ok || !at.Equal(happened(5)) {
			h.t.Fatalf("after notices at 2, 5 and 3 minutes the mark reads %v, %v, want 5", at, ok)
		}
	},
}, {
	name: "notices marked at once leave the latest",
	fn: func(h *fleetHarness) {
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for minute := range 4 {
			wg.Go(func() { errs <- h.f.MarkNotice(h.ctx, "subject|jane", happened(minute+1)) })
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				h.t.Fatalf("MarkNotice: %v", err)
			}
		}
		if at, ok := h.noticeMark("subject|jane"); !ok || !at.Equal(happened(4)) {
			h.t.Fatalf("the mark reads %v, %v, want the latest of the four", at, ok)
		}
	},
}, {
	// THE WHOLE TIME, FROM THE LAST WRITE, whatever the bucket's clock does within
	// it: a leader that changes may move that clock by two hours, which the
	// retention holds on top of what a mark is needed for.
	name: "a mark stands its whole time from its last write",
	fn: func(h *fleetHarness) {
		h.markNotice("subject|jane", happened(5))
		h.jump(coord.NoticeMarkRetention - time.Minute)
		h.markNotice("subject|jane", happened(3))
		h.jump(coord.NoticeMarkRetention - time.Minute)
		if at, ok := h.noticeMark("subject|jane"); !ok || !at.Equal(happened(5)) {
			h.t.Fatalf("inside its time from the second notice the mark reads %v, %v, want 5 minutes", at, ok)
		}
	},
}, {
	name: "a mark that names nothing, or no instant, is refused",
	fn: func(h *fleetHarness) {
		if err := h.f.MarkNotice(h.ctx, "", happened(1)); err == nil {
			h.t.Error("a mark with no key was taken")
		}
		if err := h.f.MarkNotice(h.ctx, "subject|jane", fleettime.Happened{}); err == nil {
			h.t.Error("a mark with no instant was taken")
		}
		if _, _, err := h.f.NoticeMark(h.ctx, ""); err == nil {
			h.t.Error("a read of no key was answered")
		}
	},
}}
