package shortcopy

import (
	"maps"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// writing is whether a copy's server still writes it, by that server's own word.
type writing int

const (
	// writingUntold is a server that didn't say: its check ends before the streams while the
	// metadata group has no leader. Measured: 0.1 s after that leader stopped, 0.7 s after a
	// member's start, 4.5 s after that of all three.
	writingUntold writing = iota
	writingOn
	// writingStopped is a copy that stands still until its server starts again (the package
	// doc has what follows from that).
	writingStopped
)

// health is what a member's server said last of the copies it writes.
type health struct {
	// server is the id of the start of it that said so.
	server string
	// told is whether its check got as far as the streams, and nothing was counted by it yet.
	// stopped is the ones that it no longer writes.
	told    bool
	stopped map[string]bool
}

// healthOf reads a server's check, was being what it said before. A STOP STANDS UNTIL THE
// SERVER SAYS OTHERWISE or starts again, as it does for the member itself
// ([stoppedwrites.Watch.Look]).
func healthOf(server string, check *server.HealthStatus, was health) health {
	is := health{server: server, stopped: map[string]bool{}}
	if check != nil {
		stops, err := stoppedwrites.Judge(check)
		is.stopped, is.told = stoppedStreams(stops), err == nil
	}
	if !is.told && was.server == server {
		maps.Copy(is.stopped, was.stopped)
	}
	return is
}

// mark notes on each of copies, which the server counted after it said h, whether it writes it.
// The answer to a later question needs a word of its own.
func (h *health) mark(copies map[string]streamCopy) {
	for stream, c := range copies {
		switch {
		case h.server != c.server:
			c.writes = writingUntold
		case h.stopped[stream]:
			c.writes = writingStopped
		case h.told:
			c.writes = writingOn
		default:
			c.writes = writingUntold
		}
		copies[stream] = c
	}
	h.told = false
}

// stoppedStreams is the streams whose copies are no longer written, by stops.
func stoppedStreams(stops []stoppedwrites.Stop) map[string]bool {
	out := map[string]bool{}
	for _, stop := range stops {
		switch stop.Scope {
		case stoppedwrites.Stream:
			out[stop.Stream] = true
		case stoppedwrites.Broker: // It shows no copies at all ([record.hearsOff]).
		case stoppedwrites.Metadata, stoppedwrites.Consumer: // The streams' copies are written.
		}
	}
	return out
}
