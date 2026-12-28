package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/brokerleave"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// brokerWrites is what the embedded broker no longer writes, declared here by its
// caller and satisfied by the JetStream queue ([jetstream.Queue.StoppedWrites]).
type brokerWrites interface {
	StoppedWrites() []stoppedwrites.Stop
}

// brokerLeaver is this node's embedded broker as a member that can leave its cluster: by itself once
// its list of streams stopped ([jetstream.Queue.SteppedAside]), and with its node
// ([jetstream.Queue.LeaveCluster]).
type brokerLeaver interface {
	SteppedAside() jetstream.StepAside
	LeaveCluster(ctx context.Context, terms brokerleave.Terms) (back func(), err error)
}

// unwritten is which copies this node's embedded broker no longer writes. They stand still
// while the others go on, and only the node's next start mends them. So none is part of a
// majority, and what one holds more than another can be what the others dropped since.
type unwritten struct {
	// all is every copy, metadata the one of the metadata group.
	all, metadata bool
	streams       map[string]bool
}

// any is whether there is such a copy.
func (u unwritten) any() bool { return u.all || u.metadata || len(u.streams) > 0 }

func (e *Engine) unwritten() unwritten {
	out := unwritten{streams: map[string]bool{}}
	b, ok := e.backends.Queue.(brokerWrites)
	if !ok {
		return out
	}
	for _, stop := range b.StoppedWrites() {
		switch stop.Scope {
		case stoppedwrites.Broker:
			out.all = true
		case stoppedwrites.Metadata:
			out.metadata = true
		case stoppedwrites.Stream:
			out.streams[stop.Stream] = true
		case stoppedwrites.Consumer: // its stream's copy is written
		}
	}
	return out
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
	if b, ok := e.backends.Queue.(brokerLeaver); ok {
		aside := b.SteppedAside()
		out.StoppedWritesAside, out.StoppedWritesKept = aside.Off, aside.Kept
	}
	if out.StoppedWrites == 0 {
		return
	}
	last := e.heardLastCopies().noted()
	out.StoppedWritesLast, out.StoppedWritesLastKnown = last.Streams, last.Known
	if back := e.goingBack.Load(); back != nil && last.Streams > 0 {
		out.StoppedWritesStays, out.StoppedWritesBackBy = back.stays, back.by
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
