package engine

import (
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// brokerWrites is what the embedded broker no longer writes, declared here by its
// caller and satisfied by the JetStream queue ([jetstream.Queue.StoppedWrites]).
type brokerWrites interface {
	StoppedWrites() []stoppedwrites.Stop
}

// stoppedWritesReading fills the alarm reading with what this node's embedded broker
// no longer writes (`stream_writes_stopped`).
func (e *Engine) stoppedWritesReading(out *statelog.Reading) {
	if e.backends == nil {
		return
	}
	if b, ok := e.backends.Queue.(brokerWrites); ok {
		stoppedWrites(b.StoppedWrites(), out)
	}
}

// stoppedWrites fills out with stops, the widest first, naming the one that costs the
// most: a stream of one copy before one whose other copies go on.
func stoppedWrites(stops []stoppedwrites.Stop, out *statelog.Reading) {
	out.StoppedWrites = len(stops)
	if len(stops) == 0 {
		return
	}
	worst := stops[0]
	for _, s := range stops {
		if s.Scope == worst.Scope && s.Copies == 1 && worst.Copies != 1 {
			worst = s
		}
	}
	out.StoppedWritesAll, out.StoppedWritesStream = worst.Scope == stoppedwrites.Broker, worst.Stream
	out.StoppedWritesConsumer, out.StoppedWritesCopies = worst.Consumer, worst.Copies
}
