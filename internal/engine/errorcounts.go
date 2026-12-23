package engine

import (
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/errorcount"
	"github.com/crewlet/crewlet/internal/logging"
)

// EVERY NODE COUNTS WHAT IT LOGS AT ERROR, by name (internal/errorcount), in every mode
// and from the moment its boot can be taken back until its teardown ends: what fails as a
// node starts or stops counts as what fails at work does. Its status record says the
// counts to the fleet ([Engine.statusRecordRows]), where the Advisor finds what keeps
// coming back.

// errorCounts is this node's count, and what ends its watch of the log.
type errorCounts struct {
	counter *errorcount.Counter
	stop    func()
}

// startErrorCount counts every line logged at error from here on.
func (e *Engine) startErrorCount() {
	e.errorCounts.counter = errorcount.New(e.now)
	e.errorCounts.stop = logging.WatchErrors(e.errorCounts.counter.Observe)
}

// stopErrorCount ends the count, and what it counted stands. Nil-safe.
func (e *Engine) stopErrorCount() {
	if e.errorCounts.stop != nil {
		e.errorCounts.stop()
	}
}

// errorRows is what this node logged at error within the last hour, as its status record
// carries it: those that keep coming back first, which is what a row of too many keeps.
func (e *Engine) errorRows() []coord.NodeError {
	if e.errorCounts.counter == nil {
		return nil
	}
	var out []coord.NodeError
	for _, c := range e.errorCounts.counter.Counts() {
		out = append(out, coord.NodeError{Name: c.Name, Component: c.Component, Lines: c.Lines, Since: c.Since,
			Last: c.Last, Recurring: c.Recurring, Said: c.Text})
	}
	return out
}
