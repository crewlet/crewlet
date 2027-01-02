package engine

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/statelog"
)

// evictionsSaid is what the log has said of a state log whose own records say who is evicted ([evictionsInForce]), so that each thing
// is said once as it is found and once as it is over: the alarms, the trim, the status and the removals all ask, every few seconds and
// for as long as a record that nobody can read stands there.
type evictionsSaid struct {
	logger *slog.Logger // nil for this package's

	mu sync.Mutex
	// unread is the records that couldn't be read at the last look that the log answered.
	unread []uint64
	// failed is why the first look since then found nothing out. ONE REASON FOR ALL, since who asks at once can each be told another.
	failed string
}

// says takes one look at domain's log: whom it can't tell of there, and the records that hide them, or err where it couldn't tell.
func (e *evictionsSaid) says(ctx context.Context, domain string, hides map[string]statelog.Hides, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	to := e.logger
	if to == nil {
		to = log
	}
	unread := statelog.UnreadGates(nil)
	if errors.As(err, &unread) { // one of them hides every node
		err = nil
	}
	for _, by := range hides {
		unread = append(unread, by.By...)
	}
	if err != nil {
		if e.failed == "" {
			to.WarnContext(ctx, "retention_evictions_unreadable", "domain", domain, "err", err)
		}
		e.failed = err.Error()
		return
	}
	unread = unread.InOrder()
	at := make([]uint64, len(unread))
	for i, gate := range unread {
		at[i] = gate.At.Seq
	}
	if e.failed != "" {
		to.InfoContext(ctx, "retention_evictions_read_again", "domain", domain, "was", e.failed, "still_unreadable", at)
		e.failed = ""
	}
	switch {
	case slices.Equal(at, e.unread):
	case len(at) == 0:
		to.InfoContext(ctx, "retention_evictions_read_again", "domain", domain, "records", e.unread)
	default:
		to.WarnContext(ctx, "retention_evictions_unreadable", "domain", domain, "records", at, "err", unread,
			"detail", "each can have evicted its node or taken it back, so that node is counted, and every node where one opens a "+
				"generation. The alarm `log_stopped` names the record this node stands at")
	}
	e.unread = at
}
