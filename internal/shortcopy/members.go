package shortcopy

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

// Member is what one member of the cluster says of its own store.
type Member struct {
	Node string `json:"node"`
	// Off is whether its server has switched its streams off until its node starts again. It tells
	// nothing below then.
	Off bool `json:"off"`
	// Limit is the most bytes that its server stores, below 0 for as many as there is room for. Stored is
	// what it does, the number it refuses writes by, and Reserved its streams' own ceilings taken together,
	// which it places another stream with a ceiling by.
	Limit    int64 `json:"limit"`
	Stored   int64 `json:"stored"`
	Reserved int64 `json:"reserved"`
	// Copies is its own copy of each stream that it has one of, by the stream's name.
	Copies map[string]Copy `json:"copies"`
}

// Copy is a member's own copy of a stream, as its server counts it.
type Copy struct {
	// Last is the newest message that it holds: one that is being filled gets them in their order. Bytes is
	// what all of them take.
	Last  uint64 `json:"last"`
	Bytes uint64 `json:"bytes"`
	// MaxAge is how long its server keeps what it holds, 0 for as long as it is wanted, and MaxBytes the most that it lets it take, 0
	// for no limit: one that refused a change of the stream for itself goes on with what it had.
	MaxAge   time.Duration `json:"max_age"`
	MaxBytes int64         `json:"max_bytes"`
	// Stopped is whether its server no longer writes it, until its node starts again.
	Stopped bool `json:"stopped"`
	// Whole is whether it is known to hold all that any other copy does: false too where the member that answers
	// can't tell, as one that has no copy itself ([record.surely]).
	Whole bool `json:"whole"`
	// Short is whether it was found to lack messages: false too where the member that answers can't tell ([record.isShort]).
	Short bool `json:"short"`
}

// store is what a server says that it stores between its streams.
type store struct{ limit, stored, reserved int64 }

func storeOf(info *server.JSInfo) store {
	return store{limit: info.Config.MaxStore, stored: int64(info.Store), reserved: int64(info.ReservedStore)}
}

// Members is what each member of the cluster says of its own store now, by its name, this one among
// them. One that gives no answer within a second is left out. A nil watch has nobody to ask, and tells of none.
//
// THEIR OWN WORD, for what the leaders of their streams can't tell: which copy still lacks what
// the others hold, whoever leads, how far it has come, and what else that server could hold. ALL OF THEM ARE
// ASKED, whether or not their nodes take work now: a node that is being drained runs its server on.
func (w *Watch) Members(ctx context.Context) ([]Member, error) {
	if w == nil {
		return nil, nil
	}
	asked := w.hear(ctx, w.voters()...)
	if ctx.Err() != nil {
		return nil, fmt.Errorf("shortcopy: ask the members what they store: %w", ctx.Err())
	}
	opts := server.JSzOptions{}
	own, err := w.ns.Jsz(&opts)
	if err != nil {
		return nil, fmt.Errorf("shortcopy: read what this member stores: %w", err)
	}
	var copies map[string]streamCopy
	if !own.Disabled {
		if copies, err = w.ownCopies(); err != nil {
			return nil, err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []Member{{Node: w.ns.Name(), Off: true}}
	if !own.Disabled {
		out[0] = w.record.memberOf(w.record.self, w.ns.Name(), storeOf(own), copies)
	}
	for id, said := range w.record.said {
		switch {
		case said.at.Before(asked):
		case said.off:
			out = append(out, Member{Node: w.record.names[id], Off: true})
		default:
			out = append(out, w.record.memberOf(id, w.record.names[id], w.record.stores[id], said.copies))
		}
	}
	slices.SortFunc(out, func(a, b Member) int { return cmp.Compare(a.Node, b.Node) })
	return out, nil
}

// surely is whether member's copy of stream is known to hold all that any other does: this member's own is written, was held against
// each other in this run and is short of none, and member's counts as whole beside it. ONE THAT NO LOOK OF THIS RUN REACHED, as
// its server is away, may hold what both lack: nothing is sure before it is back, or out of the group, nor while this member's
// server names nobody else. NOR IS IT OF A MAILBOX before this member's own copy met every other one, or nobody was in doubt since
// its start, which may have cut it down: a difference takes a minute to count there.
func (r *record) surely(stream string, member peerID) bool {
	mine := r.own[stream]
	switch {
	case mine.writes != writingOn || mine.unnamed() || !r.ownWhole(stream, mine.members):
		return false
	case slices.ContainsFunc(mine.members, func(m peerID) bool { return m != r.self && !r.judged[pair{stream, m}] }):
		return false
	}
	return member == r.self || r.countsWhole(pair{stream, member})
}

// ownWhole is whether nothing says that this member's own copy of stream, which members have, may lack messages: it is short of none,
// was proven since a crash, and a mailbox's met the others, under a leader that is known to be whole.
func (r *record) ownWhole(stream string, members []peerID) bool {
	_, short := r.fullest(stream)
	return !short && (!r.runs[r.self].crashed || r.proven(stream, members)) && !r.meetsAll(stream) && !r.leadOpen(stream)
}

// isShort is whether member's copy of stream was found to lack messages, this member's own among them. Only a copy that is written and
// short of none itself tells that of another: what one holds more that stands still, the others may have dropped.
func (r *record) isShort(stream string, member peerID) bool {
	_, short := r.fullest(stream)
	switch {
	case r.own[stream].writes != writingOn:
		return false
	case member == r.self:
		return short
	}
	return !short && r.told(pair{stream, member}) == copyLacking
}

// memberOf is what member, called node, says of its store and its copies, and what this one's record says of those.
func (r *record) memberOf(member peerID, node string, has store, copies map[string]streamCopy) Member {
	m := Member{Node: node, Limit: has.limit, Stored: has.stored, Reserved: has.reserved, Copies: make(map[string]Copy, len(copies))}
	for stream, c := range copies {
		m.Copies[stream] = Copy{Last: c.last, Bytes: c.bytes, MaxAge: c.keepsFor, MaxBytes: c.ceiling,
			Stopped: c.writes == writingStopped, Whole: r.surely(stream, member), Short: r.isShort(stream, member)}
	}
	return m
}
