package browserapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/crewlet/crewlet/internal/api/paced"
	"github.com/crewlet/crewlet/internal/events/types"
)

// ENDED_BY TELLS A PACE CUT FROM A CLOSED READER: a write the pace cut is
// `too_slow`, a reader that stopped reading; any other failed write is
// `closed`, a reader that left; and a head past its bound is `failed`, this
// node's defect, never the reader's doing.
//
// Mutation: answer every failed write `closed`, and the pace cut reads as a
// reader that left.
func TestEndedByTellsAPaceCutFromAClosedReader(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		err  error
		want types.WatchEnd
	}{
		{"a spent budget", fmt.Errorf("%w (30s)", paced.ErrTooSlow), types.WatchTooSlow},
		{"a write cut at its deadline", fmt.Errorf("%w (30s): %w", paced.ErrTooSlow, os.ErrDeadlineExceeded),
			types.WatchTooSlow},
		{"a cancelled request", context.Canceled, types.WatchClosed},
		{"a connection reset", errors.New("write tcp: connection reset by peer"), types.WatchClosed},
		{"a head past its bound", fmt.Errorf("%w: 300000 bytes", errHeadTooLarge), types.WatchFailed},
	} {
		if got := endedBy(c.err); got != c.want {
			t.Errorf("%s ended the watch %s, want %s", c.name, got, c.want)
		}
	}
}
