package notify

import (
	"math"
	"strconv"
	"time"
)

// Sequenced is the instant the app that sent a delivery gives what it
// announces, read off its payload (Jira's timestamp, the time a module's file
// names), and Late, the longest that app documents delivering one late: its retry
// window, cited at each backend's constant.
//
// THE APP'S CLOCK, because it is ONE clock for a whole conversation: replies
// to one thread that reach two of this fleet's nodes are stamped at receipt by
// two nodes' readings of fleet time, which differ by up to both measures'
// error, while the app ordered them itself (ADR-0203, "An event's instant").
type Sequenced struct {
	At   time.Time
	Late time.Duration
}

// Received is the instant a delivery received at receipt wakes under: the
// app's, held to [receipt − Late, receipt], so a clock ahead of the fleet's or
// a body naming a far instant cannot place a wake after it arrived or before
// the app could have sent it. A zero At, or a delivery with no receipt, is the
// receipt itself. Read at receipt, so every copy of one delivery (a replay, a
// peer's handling) wakes under the one instant.
func (s Sequenced) Received(receipt time.Time) time.Time {
	if s.At.IsZero() || receipt.IsZero() {
		return receipt
	}
	at := s.At.UTC()
	if earliest := receipt.Add(-s.Late); at.Before(earliest) {
		return earliest.UTC()
	}
	if at.After(receipt) {
		return receipt.UTC()
	}
	return at
}

// Sequence stamps every copy a delivery routed with the app's instant: one
// event, one instant, whomever each copy wakes.
func Sequence(out []Routed, s Sequenced) []Routed {
	for i := range out {
		out[i].Sequenced = s
	}
	return out
}

// UnixMilli is a payload's epoch milliseconds (Jira's and Confluence's
// timestamp) as an instant: a JSON number, or the digits of one in a string.
// Zero for anything else, or for a value at or before the epoch.
func UnixMilli(v any) time.Time {
	var ms int64
	switch n := v.(type) {
	case float64:
		if n != math.Trunc(n) || n <= 0 || n > math.MaxInt64 {
			return time.Time{}
		}
		ms = int64(n)
	case string:
		parsed, err := strconv.ParseInt(n, 10, 64)
		if err != nil || parsed <= 0 {
			return time.Time{}
		}
		ms = parsed
	default:
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}
