package shortcopy

import (
	"maps"
	"slices"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// writing is whether a copy's server still writes it, by that server's own word.
type writing int

const (
	// writingUntold is a server that didn't say: its check ends before the streams while the
	// metadata group has no leader. Measured: 0.1 s after that leader stopped, 0.7 s after a
	// member's start, 4.5 s after that of all three. Where none may come, its raft groups say it
	// ([health.runs]).
	writingUntold writing = iota
	writingOn
	// writingStopped is a copy that stands still until its server starts again (the package
	// doc has what follows from that).
	writingStopped
)

// notWritten goes on after the name of the broker of such a copy.
const notWritten = " no longer writes its copy: "

// health is what a member's server said last of the copies it writes.
type health struct {
	// server is the id of the start of it that said so.
	server string
	// told is whether its check got as far as the streams, and nothing was counted by it yet.
	// stopped is the ones that it no longer writes, and list whether its list of them is another.
	told    bool
	stopped map[string]bool
	list    bool
	// runs is whether it still runs each raft group that it was asked about, for the counts that
	// follow ([record.unsaid]). A server ends its part in the group of a copy that it no longer
	// writes. Measured for a failed file of messages, and for a failed raft log on the stream's
	// leader and on another member.
	runs map[string]bool
}

// healthOf reads a server's check, was being what it said before. A STOP STANDS UNTIL THE
// SERVER SAYS OTHERWISE or starts again, as it does for the member itself
// ([stoppedwrites.Watch.Look]).
func healthOf(server string, check *server.HealthStatus, was health) health {
	is := health{server: server, stopped: map[string]bool{}}
	if check != nil {
		stops, err := stoppedwrites.Judge(check)
		is.stopped, is.list = stoppedOf(stops)
		is.told = err == nil
	}
	if !is.told && was.server == server {
		maps.Copy(is.stopped, was.stopped)
		is.list, is.runs = is.list || was.list, was.runs
	}
	return is
}

// mark notes on each of copies, which the server counted after it said h, whether it writes it.
// The answer to a later question needs a word of its own.
func (h *health) mark(copies map[string]streamCopy) {
	for stream, c := range copies {
		if c.writes = h.of(stream, c); c.writes == writingStopped {
			h.stopped[stream] = true
		}
		copies[stream] = c
	}
	h.told, h.runs = false, nil
}

// of is whether the server writes c, its copy of stream. A GROUP THAT DOESN'T RUN IS NO STOP BY
// ITSELF: a server that has only just started has yet to open it. One that found its own list
// stopped opens no more.
func (h *health) of(stream string, c streamCopy) writing {
	runs, asked := h.runs[c.group]
	switch {
	case h.server != c.server:
		return writingUntold
	case h.stopped[stream]:
		return writingStopped
	case h.told || runs:
		return writingOn
	case asked && h.list:
		return writingStopped
	}
	return writingUntold
}

// stoppedOf is the streams whose copies are no longer written, by stops, and whether the list
// of streams isn't either.
func stoppedOf(stops []stoppedwrites.Stop) (streams map[string]bool, list bool) {
	streams = map[string]bool{}
	for _, stop := range stops {
		switch stop.Scope {
		case stoppedwrites.Stream:
			streams[stop.Stream] = true
		case stoppedwrites.Metadata:
			list = true
		case stoppedwrites.Broker: // It shows no copies at all ([record.hearsOff]).
		case stoppedwrites.Consumer: // Its stream's copy is written.
		}
	}
	return streams, list
}

// unsaid is the raft groups to ask member's server start about before what it holds, theirs, can be
// judged: those of the streams of own, where no word on the streams themselves is to come. That is
// where the server's own list stopped, or this member's (unlisted) or another's: the list may
// have no leader then until somebody is restarted. NOT WHILE A FLEET STARTS, when a word comes by
// itself within seconds, and the members ask each other a hundred times meanwhile.
//
// Each group is a question of its own, answered in about a kilobyte: a server runs one for each
// consumer too.
func (r *record) unsaid(member peerID, start string, own, theirs map[string]streamCopy, unlisted bool) (groups []string) {
	h := r.healths[member]
	if h.server != start || h.told || !h.list && !unlisted && len(r.unlisted()) == 0 {
		return nil
	}
	for stream, c := range theirs {
		if _, held := own[stream]; held && len(c.members) > 1 {
			groups = append(groups, c.group)
		}
	}
	slices.Sort(groups)
	return groups
}

// runsHere is whether this member's own server runs each of the groups of copies ([health.runs]).
// A stream of one copy has none.
func (w *Watch) runsHere(copies map[string]streamCopy) map[string]bool {
	runs := map[string]bool{}
	for _, c := range copies {
		if len(c.members) < 2 {
			continue
		}
		said := w.ns.Raftz(&server.RaftzOptions{AccountFilter: server.DEFAULT_GLOBAL_ACCOUNT, GroupFilter: c.group})
		if said != nil {
			runs[c.group] = raftLog{State: (*said)[server.DEFAULT_GLOBAL_ACCOUNT][c.group].State}.runs()
		}
	}
	return runs
}
