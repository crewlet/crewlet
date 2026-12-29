package coordtest

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// runsOver reads handle's, failing the case on an error.
func (h *fleetHarness) runsOver(handle string) coord.RunsOver {
	h.t.Helper()
	over, err := h.f.RunsOver(h.ctx, handle)
	if err != nil {
		h.t.Fatalf("RunsOver(%s): %v", handle, err)
	}
	return over
}

var runsOverCases = []fleetCase{
	{name: "a run that is over is kept once, for its own seat", fn: func(h *fleetHarness) {
		run := coord.RunOver{WordsOf: "email:t-1", Began: h.now(), Ended: h.now().Add(time.Minute)}
		for _, bad := range []struct {
			handle string
			run    coord.RunOver
		}{{"", run}, {"cto", coord.RunOver{Began: run.Began, Ended: run.Ended}}, {"cto", coord.RunOver{WordsOf: run.WordsOf, Ended: run.Ended}},
			{"cto", coord.RunOver{WordsOf: run.WordsOf, Began: run.Began}}} {
			if err := h.f.AddRunOver(h.ctx, bad.handle, bad.run); err == nil {
				h.t.Errorf("AddRunOver(%q, %+v) is taken, want a refusal", bad.handle, bad.run)
			}
		}
		wide := run
		wide.WordsOf = strings.Repeat("a", coord.MaxRunOverWordsBytes+1)
		if err := h.f.AddRunOver(h.ctx, "cto", wide); !errors.Is(err, coord.ErrValueTooLarge) {
			h.t.Errorf("a run whose words are spelled past the bound answers %v, want ErrValueTooLarge", err)
		}
		if over := h.runsOver("cto"); len(over.Runs) != 0 || !over.Dropped.IsZero() {
			h.t.Fatalf("a seat with none has %+v", over)
		}
		for range 2 {
			if err := h.f.AddRunOver(h.ctx, "cto", run); err != nil {
				h.t.Fatal(err)
			}
		}
		if over := h.runsOver("cto"); len(over.Runs) != 1 || over.Runs[0].WordsOf != run.WordsOf ||
			!over.Runs[0].Began.Equal(run.Began) || !over.Runs[0].Ended.Equal(run.Ended) {
			h.t.Errorf("a run added twice reads %+v, want it once", over)
		}
		if over := h.runsOver("swe"); len(over.Runs) != 0 {
			h.t.Errorf("another seat's read %+v, want none", over)
		}
		// APART FROM THE COMPLETIONS BESIDE THEM, whatever a seat is called.
		if worked, err := h.f.Worked(h.ctx, "over", []string{"cto"}); err != nil || worked["cto"] {
			h.t.Errorf("a seat called over has done work that it hasn't: %v (%v)", worked, err)
		}
	}},
	{name: "every run that ends at once is kept, up to the bound, and past it when the last one left out ended", fn: func(h *fleetHarness) {
		const more = 3
		nodes := h.nodes(4)
		var ends sync.WaitGroup
		for i := range coord.MaxRunsOver + more {
			ends.Go(func() {
				run := coord.RunOver{WordsOf: "email:t-1", Began: h.now(), Ended: h.now().Add(time.Duration(i) * time.Minute)}
				if err := nodes[i%len(nodes)].AddRunOver(h.ctx, "cto", run); err != nil {
					h.t.Errorf("run %d: %v", i, err)
				}
			})
		}
		ends.Wait()
		over := h.runsOver("cto")
		if len(over.Runs) != coord.MaxRunsOver || !over.Dropped.Equal(h.now().Add((more-1)*time.Minute)) {
			h.t.Fatalf("it keeps %d, the last left out ended at %s, want %d and %s", len(over.Runs), over.Dropped,
				coord.MaxRunsOver, h.now().Add((more-1)*time.Minute))
		}
		for i, run := range over.Runs {
			if want := h.now().Add(time.Duration(i+more) * time.Minute); !run.Ended.Equal(want) {
				h.t.Fatalf("run %d ended at %s, want %s: the first to end goes first", i, run.Ended, want)
			}
		}
	}},
}
