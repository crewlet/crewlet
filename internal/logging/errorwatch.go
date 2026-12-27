package logging

import (
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// ErrorLine is one line logged at error, as [WatchErrors] tells of it.
type ErrorLine struct {
	At time.Time
	// Component is the subsystem that logged it and Event its fixed name: the two parts
	// of a line that hold no data of a caller's.
	Component, Event string
	// Text is its `error` attribute ([isErrorKey]) as the destinations write it, redacted,
	// or its [detailKey] where it has none, as nats-server's lines do. It can quote whoever
	// answered: a vendor, a harness, a person's own server.
	Text string
}

// errorWatch is one [WatchErrors] caller. A pointer, so a stop removes its own and not
// another that watches with the same function.
type errorWatch struct{ fn func(ErrorLine) }

// errorWatches are the callers told of every line at error. Replaced whole on a change,
// so a line costs one load where nobody watches.
var errorWatches struct {
	sync.Mutex
	held atomic.Pointer[[]*errorWatch]
}

// WatchErrors calls fn with every line logged at error from now on, until the returned
// stop is called. fn runs on the goroutine that logged the line, before the line is
// written, so it must not block, and must not log at error itself.
func WatchErrors(fn func(ErrorLine)) (stop func()) {
	w := &errorWatch{fn: fn}
	change := func(to func([]*errorWatch) []*errorWatch) {
		errorWatches.Lock()
		defer errorWatches.Unlock()
		var held []*errorWatch
		if p := errorWatches.held.Load(); p != nil {
			held = slices.Clone(*p)
		}
		held = to(held)
		errorWatches.held.Store(&held)
	}
	change(func(held []*errorWatch) []*errorWatch { return append(held, w) })
	return sync.OnceFunc(func() {
		change(func(held []*errorWatch) []*errorWatch {
			return slices.DeleteFunc(held, func(o *errorWatch) bool { return o == w })
		})
	})
}

// tellErrorWatches hands r, already redacted, to every caller that watches.
func tellErrorWatches(component string, r slog.Record) {
	held := errorWatches.held.Load()
	if held == nil || len(*held) == 0 {
		return
	}
	line := ErrorLine{At: r.Time, Component: component, Event: r.Message}
	r.Attrs(func(a slog.Attr) bool {
		if isError := isErrorKey(a.Key); isError || a.Key == detailKey {
			line.Text = a.Value.String()
			return !isError
		}
		return true
	})
	for _, w := range *held {
		w.fn(line)
	}
}
