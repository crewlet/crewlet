package engine

import (
	"time"

	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
)

// brokerCopies is the embedded broker's short copies, declared here by its caller
// and satisfied by the JetStream queue ([jetstream.Queue.ShortCopies]).
type brokerCopies interface {
	ShortCopies() []shortcopy.Short
}

// shortCopiesReading fills the alarm reading with the streams this node's
// embedded broker holds fewer messages of than another member
// (`stream_copy_short`).
func (e *Engine) shortCopiesReading(now time.Time, out *statelog.Reading) {
	if e.backends == nil {
		return
	}
	if b, ok := e.backends.Queue.(brokerCopies); ok {
		shortCopies(b.ShortCopies(), now, out)
	}
}

// shortCopies fills out with short at now, naming the stream that lacks the most.
func shortCopies(short []shortcopy.Short, now time.Time, out *statelog.Reading) {
	out.ShortCopies = len(short)
	for _, s := range short {
		if s.Missing <= out.ShortCopyMissing {
			continue
		}
		out.ShortCopyStream, out.ShortCopyMember, out.ShortCopyMissing = s.Stream, s.Member, s.Missing
		out.ShortCopyFor = max(now.Sub(s.Since), 0)
	}
}
