package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
)

// brokerCopies is the embedded broker's short copies, declared here by its caller
// and satisfied by the JetStream queue ([jetstream.Queue.ShortCopies]).
type brokerCopies interface {
	ShortCopies() []shortcopy.Short
	CopiesSetAside() []shortcopy.SetAside
	UncomparedCopies() []shortcopy.Uncompared
	RefillShortCopies(ctx context.Context)
}

// startCopyRefills lets this node's embedded broker take a short copy anew. Past the
// publish gate alone: a refill writes a stream's configuration, as a capacity
// operation does, and a node that publishes runs only while none is open
// ([Engine.admit]).
func (e *Engine) startCopyRefills(ctx context.Context) {
	if b, ok := e.backends.Queue.(brokerCopies); ok {
		b.RefillShortCopies(ctx)
	}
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

// brokerCopiesReport is what the retention report says of this node's embedded broker's copies beside its
// alarm: the old blocks it keeps, and the copies nobody could compare.
func (e *Engine) brokerCopiesReport() (kept []statelog.SetAsideReport, uncompared []statelog.UncomparedReport) {
	if e.backends == nil {
		return nil, nil
	}
	b, ok := e.backends.Queue.(brokerCopies)
	if !ok {
		return nil, nil
	}
	for _, s := range b.CopiesSetAside() {
		kept = append(kept, statelog.SetAsideReport{Stream: s.Stream, Dir: s.Dir, KeptUntil: s.Goes.UTC()})
	}
	for _, u := range b.UncomparedCopies() {
		uncompared = append(uncompared, statelog.UncomparedReport{Stream: u.Stream, Beside: u.Beside, Since: u.Since.UTC(), Why: u.Why})
	}
	return kept, uncompared
}

// shortCopies fills out with short at now, naming the stream that lacks the most, or
// before any that takes writes the one that lacks the most of those that take none.
func shortCopies(short []shortcopy.Short, now time.Time, out *statelog.Reading) {
	out.ShortCopies = len(short)
	for i, s := range short {
		halted, first := s.Halt != "", out.ShortCopyHalt != ""
		// One that only the files tell of lacks 0 by its counts.
		if i > 0 && (first && !halted || first == halted && s.Missing <= out.ShortCopyMissing) {
			continue
		}
		out.ShortCopyStream, out.ShortCopyMember, out.ShortCopyMissing = s.Stream, s.Member, s.Missing
		out.ShortCopyWhole, out.ShortCopyAlike = s.Whole, s.Alike
		out.ShortCopyRefill, out.ShortCopyHalt = s.Refill, s.Halt
		out.ShortCopyFor = max(now.Sub(s.Since), 0)
	}
}
