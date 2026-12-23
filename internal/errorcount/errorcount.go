// Package errorcount counts the lines this node logs at error, by name, over the
// last hour: what keeps going wrong inside the engine, for the Advisor to find.
//
// # A name is the unit
//
// Every line at error has a fixed name (internal/logging), and one fault can write
// thousands of them. So a line by itself is no news, and a name that keeps coming
// back is one thing that keeps failing, however many seats or requests meet it.
// Who logged it and the newest line's own words travel with the count: the words
// can quote whoever answered, so a reader takes them as somebody else's.
//
// # What is left out
//
// A name somebody is told of another way. What a vendor, a tool server or a person's
// own setting caused is an integration's finding or an alarm already, which says what
// to do ([outside]); a turn that failed is the Advisor's by the kind it failed with
// ([failedTurn]); a panic and a message given up on are the engine's own defects, which
// internal/issuereport recognises from the first. Counted here as well, each would be
// one cause found twice.
//
// # One node's, in memory
//
// A count is this node's alone and a restart begins it again, which delays what is
// found by minutes and costs nothing else. The fleet's is the sum of what each live
// node says on its status record. An hour is measured on the process's monotonic
// clock, so a node whose clock is corrected neither forgets a count nor keeps one.
package errorcount

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Within is how far back a count reaches, and Often how many lines within it make a name
// one that keeps coming back ([Count.Recurring]). One or two are a moment that passed: a
// peer restarting, a write that lost its answer. What goes on failing is met again well
// inside the hour.
const (
	Within = time.Hour
	Often  = 5
)

// minutes is how many one-minute parts of [Within] a count keeps, so the oldest leaves
// it a minute at a time rather than all at once.
const minutes = int64(Within / time.Minute)

// maxNames bounds the names counted at once. A name is a constant of the source, and the
// engine has about 330 at error: past this one is not a name but a caller's data.
// maxTextBytes bounds the words kept of each, which quote bodies of any length: past what
// a node says of them (coord.MaxErrorSaidBytes).
const (
	maxNames     = 1024
	maxTextBytes = 2 << 10
)

// name is what a line at error may be counted under: the event name's own shape. A
// library that logs a sentence through the default logger is not counted.
var name = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`) })

// Count is how often one name came up.
type Count struct {
	Name, Component string
	// Lines is how many came within the last [Within].
	Lines int
	// Since is the first line that no hour without one lies after, and Last the newest,
	// both on this node's clock: shown, never judged.
	Since, Last time.Time
	// Recurring reports that it keeps coming back: [Often] lines came within an hour, and
	// no hour has passed without one since. It ends with the hour rather than as fewer
	// come: what fails every twelve minutes is five in one hour and four in the next.
	Recurring bool
	// Text is the newest line's own words.
	Text string
}

// Counter counts one node's lines. Its zero value is not ready: see [New].
type Counter struct {
	now   func() time.Time
	began time.Time

	mu sync.Mutex
	// minute is the newest one the clock has reached ([Counter.minuteLocked]).
	minute int64
	names  map[string]*counted
}

// counted is one name's lines, by the minute they came in.
type counted struct {
	Count
	perMinute [minutes]int
	// minute is the newest minute perMinute holds, counted from the counter's beginning.
	minute int64
}

// New is a counter that has counted nothing yet. now is the clock an hour is read on.
func New(now func() time.Time) *Counter {
	return &Counter{now: now, began: now(), names: map[string]*counted{}}
}

// Observe counts one line ([logging.WatchErrors]).
func (c *Counter) Observe(l logging.ErrorLine) {
	if told(l.Event) || !name().MatchString(l.Event) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	minute := c.minuteLocked()
	n := c.names[l.Event]
	if n == nil {
		if len(c.names) >= maxNames {
			return
		}
		n = &counted{minute: minute}
		c.names[l.Event] = n
	}
	if n.reach(minute); n.lines() == 0 {
		n.Since, n.Recurring = l.At, false
	}
	n.perMinute[minute%minutes]++
	n.Recurring = n.Recurring || n.lines() >= Often
	n.Name, n.Component, n.Last, n.Text = l.Event, l.Component, l.At, textcut.Within(l.Text, maxTextBytes)
}

// Counts is every name that came up within the last [Within]. Those that keep coming back
// are first, in the order they began, and the rest by how often they came: a reader that
// keeps only so many keeps the same ones for as long as a fault lasts, however many names
// it sets off after them.
func (c *Counter) Counts() []Count {
	c.mu.Lock()
	defer c.mu.Unlock()
	minute := c.minuteLocked()
	var out []Count
	for key, n := range c.names {
		n.reach(minute)
		n.Lines = n.lines()
		if n.Lines == 0 {
			delete(c.names, key)
			continue
		}
		out = append(out, n.Count)
	}
	slices.SortFunc(out, func(a, b Count) int {
		switch {
		case a.Recurring && b.Recurring:
			return cmp.Or(a.Since.Compare(b.Since), strings.Compare(a.Name, b.Name))
		case a.Recurring:
			return -1
		case b.Recurring:
			return 1
		}
		return cmp.Or(cmp.Compare(b.Lines, a.Lines), strings.Compare(a.Name, b.Name))
	})
	return out
}

// minuteLocked is the minute the clock has reached since the count began. An earlier
// reading takes nothing back: a line is counted on the goroutine that logs it, so one the
// count could not place would bring down whoever logs. The process's own clock only goes
// on; a test's bubble reads the year 2000 beside an engine that counts outside it.
func (c *Counter) minuteLocked() int64 {
	c.minute = max(c.minute, int64(c.now().Sub(c.began)/time.Minute))
	return c.minute
}

// reach moves n on to minute, emptying each part of the hour that has passed.
func (n *counted) reach(minute int64) {
	for m := max(n.minute+1, minute-minutes+1); m <= minute; m++ {
		n.perMinute[m%minutes] = 0
	}
	n.minute = minute
}

// lines is how many of n's came within the hour it has reached.
func (n *counted) lines() int {
	total := 0
	for _, m := range n.perMinute {
		total += m
	}
	return total
}
