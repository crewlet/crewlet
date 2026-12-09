package coordtest

var watchRunCases = []fleetCase{
	{name: "a watch's run is kept per watch, replaced by the next and dropped alone", fn: func(h *fleetHarness) {
		if _, found, err := h.f.WatchRun(h.ctx, "w-1"); err != nil || found {
			h.t.Fatalf("an unwritten run read as found %v (%v)", found, err)
		}
		for _, w := range []struct{ watch, value string }{
			{"w-1", `{"backoff":1}`}, {"w-1", `{"backoff":2}`}, {"w-2", `{"backoff":1}`},
		} {
			if err := h.f.PutWatchRun(h.ctx, w.watch, []byte(w.value)); err != nil {
				h.t.Fatalf("PutWatchRun(%s): %v", w.watch, err)
			}
		}
		value, found, err := h.f.WatchRun(h.ctx, "w-1")
		if err != nil || !found || string(value) != `{"backoff":2}` {
			h.t.Fatalf("w-1's run reads %q, %v (%v), want the second write", value, found, err)
		}
		if all, err := h.f.WatchRuns(h.ctx); err != nil || len(all) != 2 || string(all["w-2"]) != `{"backoff":1}` {
			h.t.Fatalf("every run is %q (%v), want w-1's and w-2's", all, err)
		}
		for range 2 {
			if err := h.f.DeleteWatchRun(h.ctx, "w-1"); err != nil {
				h.t.Fatalf("dropping w-1's run, kept or gone: %v", err)
			}
		}
		if all, err := h.f.WatchRuns(h.ctx); err != nil || len(all) != 1 || all["w-2"] == nil {
			h.t.Fatalf("dropping w-1's run left %q (%v), want w-2's alone", all, err)
		}
	}},
}
