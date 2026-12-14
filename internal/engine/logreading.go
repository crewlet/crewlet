package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// logClock is a state log's clock, as [jetstream.DomainLog.Clock] reads it:
// the stream leader's, which stamped every record of the log.
type logClock interface {
	Clock(ctx context.Context) (time.Time, error)
}

// readLog is log's clock read now, and the read's error, on which the reading
// is the zero, unread [coord.LogReading] that passes no window (ADR-0210).
func readLog(ctx context.Context, log logClock) (coord.LogReading, error) {
	at, err := log.Clock(ctx)
	if err != nil {
		return coord.LogReading{}, err
	}
	return coord.LogAt(at), nil
}

// logReader reads the named domain's log clock now, unread where it cannot:
// [Engine.domainLogReading], or a case's own clock.
type logReader func(ctx context.Context, domain string) coord.LogReading

// domainLogReading is the named domain's log clock as this node reads it now:
// unread where this node runs no log of the domain or the read fails, so a
// tombstone it ages uncounts nobody here.
func (e *Engine) domainLogReading(ctx context.Context, domain string) coord.LogReading {
	s, err := e.stateLogOf()
	if err != nil {
		return coord.LogReading{}
	}
	running := s.Domain(domain)
	if running == nil || running.log == nil {
		return coord.LogReading{}
	}
	clock, _ := readLog(ctx, running.log)
	return clock
}
