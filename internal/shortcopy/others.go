package shortcopy

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

const (
	// lacksFor is how long another member's copy is found to hold fewer messages, look
	// after look, before that counts. Five times as long as two whole copies ever
	// differed in a row (relookEvery): a moment's difference would refuse a stop for nothing.
	lacksFor = time.Second

	// lacksEvery is the time between two looks at the others.
	lacksEvery = 50 * time.Millisecond

	// lacksWithin ends the looks at a copy that is found short, then neither short nor
	// whole, as where messages are written and dropped at once: none begins after it.
	lacksWithin = 3 * lacksFor
)

// Others is what the other members say of their copies.
type Others struct {
	// Lacking is the members whose copies hold fewer messages than this one's, by stream: each by
	// name, or by peer id where nobody knows it.
	Lacking map[string][]string
	// Heard is the process that runs each member that answered, by its peer id ([RunBy]), and
	// Aside those of them whose server has switched its streams off, until it is started again.
	// Who isn't heard in time has said nothing.
	Heard map[string]string
	Aside []string
}

// OthersLack is what the other members' copies lack of this one's, for whoever wants to stop
// it (package doc). It asks now and knows within four seconds. A nil watch has no others to
// compare with.
func (w *Watch) OthersLack(ctx context.Context) (Others, error) {
	if w == nil {
		return Others{}, nil
	}
	found := map[pair]difference{}
	var asked time.Time
	w.mu.Lock()
	seen := w.record.seenLacking()
	w.mu.Unlock()
	for began := time.Now(); ; {
		asked = w.hear(ctx, w.voters()...)
		own, unread := w.ownCopies()
		if ctx.Err() != nil {
			return Others{}, fmt.Errorf("shortcopy: compare the other members' copies with this one's: %w", ctx.Err())
		}
		if unread != nil {
			return Others{}, unread
		}
		now := time.Now()
		w.mu.Lock()
		w.record.lookAtOthers(found, seen, own, asked, now)
		w.mu.Unlock()
		undecided := slices.ContainsFunc(slices.Collect(maps.Values(found)), func(d difference) bool { return !d.lasts() })
		if !undecided || now.Add(lacksEvery).Sub(began) > lacksWithin {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(lacksEvery):
		}
	}
	lacks := map[string][]peerID{}
	for p, d := range found {
		if d.lasts() || seen[p] {
			lacks[p.stream] = append(lacks[p.stream], p.member)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	out := Others{Lacking: map[string][]string{}, Heard: map[string]string{}}
	for stream, members := range lacks {
		out.Lacking[stream] = w.record.names.list(members)
	}
	for member, said := range w.record.said {
		if !said.at.Before(asked) {
			out.Heard[string(member)] = w.record.processes[member]
			if said.off {
				out.Aside = append(out.Aside, string(member))
			}
		}
	}
	return out, nil
}

// voters is the members the cluster's metadata group counts and has lately heard from. One
// may hold no copy of any stream held here, and has its process to say all the same.
func (w *Watch) voters() []peerID {
	info, err := w.ns.Jsz(&server.JSzOptions{})
	if err != nil || info.Meta == nil {
		return nil
	}
	var out []peerID
	for _, p := range info.Meta.Replicas {
		if p != nil && !p.Offline {
			out = append(out, peerID(p.Peer))
		}
	}
	return out
}

// lasts is whether looks lacksFor apart found it, which is enough to wait for a copy. To
// report one takes longer ([difference.stands]).
func (d difference) lasts() bool { return d.last.Sub(d.since) >= lacksFor }

// seenLacking is the copies that lacked messages of this member's at the last look that could
// tell ([fullness]). Not where this one is short itself: they were held against a fuller one.
func (r *record) seenLacking() map[pair]bool {
	out := map[pair]bool{}
	for stream, copies := range r.full {
		if _, short := r.fullest(stream); short {
			continue
		}
		for member, c := range copies {
			if c == copyLacking {
				out[pair{stream, member}] = true
			}
		}
	}
	return out
}

// lookAtOthers compares what the others said since asked with this member's copies, read
// after that, and keeps in found what theirs lack. One that said nothing changes nothing.
//
// A COPY HERE THAT DOESN'T GO AS FAR AS THEIRS PROVES NOTHING: what it holds more can be
// what the stream has dropped since. Nor does a member that shows no copy of the stream, or
// has its streams off. Then WHAT WAS SEEN BEFORE STANDS, until a look finds the copy whole or
// it has made up for what it lacked ([record.madeUp]), as it does for the alarm: of a stream
// that is always written no look may be able to tell.
func (r *record) lookAtOthers(found map[pair]difference, seen map[pair]bool, own map[string]streamCopy, asked, now time.Time) {
	for stream, mine := range own {
		for _, member := range mine.members {
			said, p := r.said[member], pair{stream, member}
			switch v := judge(said.copies[stream], mine); {
			case member == r.self || said.at.Before(asked):
			case !v.compared || v.open || mine.last < said.copies[stream].last:
				d, looked := found[p]
				if seen[p] && r.full[stream][member] != copyLacking {
					// The very answer that decides nothing here showed that it has them now ([record.madeUp]).
					delete(seen, p)
					if d.since.IsZero() {
						delete(found, p)
					}
				} else if seen[p] && !looked {
					found[p] = difference{}
				}
			case v.missing == 0:
				if seen[p] {
					r.weighed(p, copyWhole, lack{})
				}
				delete(found, p)
				delete(seen, p)
			default:
				if seen[p] {
					r.weighed(p, fullnessOf(v, copyLacking), lackOf(v, mine))
				}
				d := found[p]
				if d.since.IsZero() {
					d.since = now
				}
				d.last, d.missing = now, v.missing
				found[p] = d
			}
		}
	}
}
