package store

import (
	"fmt"
	"sync"
	"time"
)

// CloseWaitReport is how often a close still waiting says so, and the engine's
// wait for a snapshot's copy just before it. Twice the default
// busy timeout, so a write waiting its turn for the file is over before it.
const CloseWaitReport = 2 * defaultBusyTimeout

// openConns counts the driver connections one handle's connector has open, so
// its close can wait for the last to end.
//
// database/sql's own Close does not: it closes the idle ones and returns, and
// one still checked out closes only when it is handed back. Counted where a
// connection is opened and closed ([beginModeDriver]), so no path to one is
// missed: the pool's, a copy's outside it ([DB.holdViewFor]), a pinned
// writer's, a raw [DB.SQL] query's. The zero value counts from none.
type openConns struct {
	mu   sync.Mutex
	open int
	// closed refuses every later open: database/sql may still ask for a
	// connection after its Close, for a call that was in flight.
	closed bool
	// none is what [openConns.wait] waits on, closed by the last to end.
	none chan struct{}
}

// enter counts one connection about to open, or refuses it once closed.
func (o *openConns) enter(path string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return fmt.Errorf("%w: %s was closed", ErrNoEstate, path)
	}
	o.open++
	return nil
}

// leave is one connection closed, or one that never opened.
func (o *openConns) leave() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.open--
	if o.open == 0 && o.none != nil {
		close(o.none)
		o.none = nil
	}
}

// refuse lets no further connection open.
func (o *openConns) refuse() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed = true
}

// wait returns once no connection is open, however long that takes: returning
// sooner would hand on a file something still reads. Called after refuse, by
// the one close a handle runs.
func (o *openConns) wait() {
	o.mu.Lock()
	if o.open == 0 {
		o.mu.Unlock()
		return
	}
	none := make(chan struct{})
	o.none = none
	o.mu.Unlock()
	<-none
}

// report tells waiting, every [CloseWaitReport] until stop, how many
// connections are open and for how long the close has waited, so one that never
// ends is no silent hang. It covers the whole close, not wait alone: handing
// back a pinned writer waits for its transaction too. stop returns once nothing
// more will be told.
func (o *openConns) report(waiting func(open int, waited time.Duration)) (stop func()) {
	began, stopped, done := time.Now(), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(CloseWaitReport)
		defer tick.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-tick.C:
				o.mu.Lock()
				open := o.open
				o.mu.Unlock()
				waiting(open, time.Since(began))
			}
		}
	}()
	return func() {
		close(stopped)
		<-done
	}
}
