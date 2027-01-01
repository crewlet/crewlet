package shortcopy

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/words"
)

// elsewhereAnswers is how long the servers have for one look: as long as the restore's own count gives them.
const elsewhereAnswers = 30 * time.Second

// Missing is what the other servers of a cluster lack before one may let go of its copies, by what they answered to one look.
type Missing struct {
	Servers, Answered int                 // How many others there are, and how many said something.
	Lacks             map[string][]string // By server, the streams that it hasn't whole.
	Unled             []string            // The streams that no other server leads, and so nobody can count.
	List              bool                // Whether one of them is behind in the cluster's list of streams, or nobody leads that.
}

// missingNamed is how many streams a sentence names before it counts the rest.
const missingNamed = 3

// String is what there is to wait for, empty for nothing.
func (m Missing) String() string {
	var says []string
	if m.Answered < m.Servers {
		says = append(says, fmt.Sprintf("%d of %s answered", m.Answered, words.Count(m.Servers, "other server", "other servers")))
	}
	if m.List {
		says = append(says, "not all of them have the cluster's list of streams")
	}
	if len(m.Unled) > 0 {
		says = append(says, "none of them leads "+words.AndMore(m.Unled, missingNamed))
	}
	for _, name := range slices.Sorted(maps.Keys(m.Lacks)) {
		says = append(says, name+" hasn't all of "+words.AndMore(m.Lacks[name], missingNamed))
	}
	return strings.Join(says, "; ")
}

// Stood is how a cluster's streams stood once a restore was over, for whoever has to know that nothing of it was lost since.
type Stood struct {
	At   time.Time
	Ends map[string]uint64 // The last sequence of each stream.
}

// HeldElsewhere waits until the others servers beside the one called self hold every one of streams whole, and the cluster's list of them, so
// that self may let go of all it has. say gets what is missing whenever that changes. An error where ctx ends first.
//
// A MAJORITY THAT RUNS ISN'T ENOUGH: a server that was emptied a moment ago runs as well. Beside it the last whole copy is on one disk, and
// nobody leads if a third is away: an empty server's vote counts only once every server has voted (nats-server v2.15.4, runAsCandidate).
//
// BY EACH SERVER'S OWN COUNT ([ShortOfRestored]), and all of them in one look. THE COMPANY MAY WRITE MEANWHILE, so a copy is held to what its
// leader has now or had at the look before. AND TO WHAT stood SAYS, as they may all agree on nothing ([shortOf]).
func HeldElsewhere(ctx context.Context, system *nats.Conn, self string, others int, streams []string, stood Stood, say func(Missing)) error {
	var before map[peerID]holding
	said := ""
	for {
		var now map[peerID]holding
		look, cancel := context.WithTimeout(ctx, elsewhereAnswers)
		err := eachHolding(look, system, others, func(have map[peerID]holding) bool { now = have; return len(have) >= others })
		cancel()
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		missing := missingBeside(idOf(self), others, streams, stood, now, before)
		is := missing.String()
		if is == "" {
			return nil
		}
		if is != said {
			said = is
			say(missing)
		}
		before = now
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(lookedAgain):
		}
	}
}

// missingBeside is what the servers that said now lack for self to let go of its copies. before is what they said at the look before that.
func missingBeside(self peerID, others int, streams []string, stood Stood, now, before map[peerID]holding) Missing {
	out := Missing{Servers: others, Lacks: map[string][]string{}, List: true}
	names := slices.Clone(streams)
	for member, is := range now {
		if member == self {
			continue
		}
		out.Answered++
		out.List = out.List && !is.listed(self)
		for name := range is.copies {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		leader, led := peerID(""), false
		for member, is := range now {
			if c := is.copies[name]; c.leads && member != self {
				leader, led = member, true
			}
		}
		if !led {
			out.Unled = append(out.Unled, name)
			continue
		}
		has, had := now[leader].copies[name], before[leader].copies[name]
		for _, member := range has.members {
			if member == self {
				continue
			}
			is, answered := now[member]
			if !answered {
				continue // It counts among those that didn't.
			}
			if c := is.copies[name]; stood.lackedBy(name, c) || !c.keepsUp(has, had) || !is.readsWith(name, member, self, now, before) {
				out.Lacks[is.server] = append(out.Lacks[is.server], name)
			}
		}
	}
	return out
}

// lackedBy is whether c, a copy of the stream called name, ends before the restore did. ONE MADE SINCE has nothing of that, by its server's clock:
// one that is far ahead only has the copy held to its leader's alone.
func (s Stood) lackedBy(name string, c streamCopy) bool {
	return c.last < s.Ends[name] && !c.created.After(s.At)
}

// keepsUp is whether c has what the leader's copy has, or had at the look before ([streamCopy.holdsOf]).
func (c streamCopy) keepsUp(has, had streamCopy) bool {
	if c.group != has.group || c.moving {
		return false
	}
	return c.last == has.last && c.holdsOf(has) ||
		had.group == c.group && c.last >= had.last && (c.msgs >= had.msgs || c.holdsOf(had))
}

// listed is whether h leads the cluster's list of streams and every other server but self has all of that.
func (h holding) listed(self peerID) bool {
	if h.meta == nil || h.meta.Leader != h.server {
		return false
	}
	return !slices.ContainsFunc(h.meta.Replicas, func(p *server.PeerInfo) bool {
		return p == nil || peerID(p.Peer) != self && (p.Offline || !p.Current || p.Lag > 0)
	})
}

// readsWith is whether the server member, which said h, has each reader of the stream that it is to keep, as far as any other had it at the
// look before. One that was given nothing yet stands nowhere.
func (h holding) readsWith(stream string, member, self peerID, now, before map[peerID]holding) bool {
	for _, is := range now {
		for name, reader := range is.readers[stream] {
			own := h.readers[stream][name]
			if own == nil {
				if keeps(reader, member) {
					return false
				}
				continue
			}
			for other, was := range before {
				if at := was.readers[stream][name]; other != self && at != nil && at.Delivered.Consumer > 0 && own.AckFloor.Stream < at.AckFloor.Stream {
					return false
				}
			}
		}
	}
	return true
}

// keeps is whether member is one of the servers that keep reader, as the one that says so counts them.
func keeps(reader *server.ConsumerInfo, member peerID) bool {
	return reader.Cluster != nil && (idOf(reader.Cluster.Leader) == member ||
		slices.ContainsFunc(reader.Cluster.Replicas, func(p *server.PeerInfo) bool { return p != nil && peerID(p.Peer) == member }))
}
