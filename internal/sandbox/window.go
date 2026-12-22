package sandbox

// ExecutorWindow is the context window an executor run is pinned to, and the
// headroom its harness keeps below it, as the harness's runner states them for
// a harness the engine still tells where to compact
// ([harnessprofile.FirstRequestWindow]; internal/sandbox/executor's Window).
// Codex's alone: every other harness keeps its model's own window, which it
// knows and the engine does not, and says its point in the box ([BoxPoint]).
// The zero value is no window.
type ExecutorWindow struct {
	// Tokens is the pin.
	Tokens int
	// Known is false where this build does not know the model, and Tokens is
	// the runner's fallback.
	Known bool
	// Reserve is the most of a window the harness keeps back for a reply: a
	// request past the rest cannot be sent whole.
	Reserve int
	// Buffer is the room the harness keeps between its compaction point and
	// the window less Reserve ([ExecutorWindow.Point]).
	Buffer int
	// Charge is what a brief counts for in the harness's own estimate.
	Charge Charge
}

// Carries reports whether one request under w can carry a continued session whose
// last request carried context tokens, with a brief of about brief tokens: a
// request the harness can send, which leaves the budget the session whole. NOT
// that the harness sends it without compacting the session first: its
// compaction point is lower ([ExecutorWindow.SendsWhole]), and a continuation
// past it is told as one that may have been cut off, never refused for it.
func (w ExecutorWindow) Carries(context int64, brief int) bool {
	return context+int64(brief) <= int64(w.Tokens-w.Reserve)
}

// SendsWhole reports whether the harness, holding a run to w, sends a resumed
// session's first request without compacting first: whether count's bound and
// the brief stay below [ExecutorWindow.Point] of w, or of the window the run
// that left the copy reported where that is less ([ResumedCount.Window]). False
// where the count has no bound ([ResumedCount.Bound]) or the window is unknown.
//
// STRICTLY BELOW: the harness compacts where its count is at least the point,
// and the bound is at least its count. Monotone in the brief: a longer brief
// never sends whole where a shorter one does not.
func (w ExecutorWindow) SendsWhole(count *ResumedCount, brief string) bool {
	bound, ok := count.Bound()
	if !ok || !w.Known || w.Tokens <= 0 {
		return false
	}
	window := int64(w.Tokens)
	if count.Window > 0 && count.Window < window {
		window = count.Window
	}
	return bound+w.Charge.Tokens(int64(len(brief))) < w.Point(window)
}

// Point is the count at which the harness compacts a conversation under a
// window of window tokens: the window less its reply reserve and its
// compaction buffer ([ExecutorWindow.SendsWhole]).
func (w ExecutorWindow) Point(window int64) int64 {
	return window - int64(w.Reserve) - int64(w.Buffer)
}

// Least is the window a launch that may run under w or o is judged under: the
// lower window, Known only where both are, and the larger headroom and charge,
// so the judge holds a continuation to more and never less. An unknown window
// lowers nothing but Known: it is a fallback.
func (w ExecutorWindow) Least(o ExecutorWindow) ExecutorWindow {
	switch {
	case !o.Known:
		w.Known = false
	case o.Tokens < w.Tokens:
		w.Tokens = o.Tokens
	}
	w.Reserve, w.Buffer = max(w.Reserve, o.Reserve), max(w.Buffer, o.Buffer)
	if o.Charge > 0 && (w.Charge <= 0 || o.Charge < w.Charge) {
		w.Charge = o.Charge
	}
	return w
}
