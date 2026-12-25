package shortcopy

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"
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

// OthersLack is the streams another member of the cluster holds fewer messages of than
// this one, each with the members that do, and the members of the streams held here that
// gave no answer, both by name, or by peer id where nobody knows it: for whoever wants to
// stop this member (package doc). It asks now and knows within four seconds. A nil watch has
// no others to compare with.
func (w *Watch) OthersLack(ctx context.Context) (lacking map[string][]string, silent []string, err error) {
	if w == nil {
		return nil, nil, nil
	}
	var quiet []peerID
	found := map[pair]difference{}
	w.mu.Lock()
	seen := w.record.seenLacking()
	w.mu.Unlock()
	for began := time.Now(); ; {
		asked := w.hear(ctx)
		own, unread := w.ownCopies()
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("shortcopy: compare the other members' copies with this one's: %w", ctx.Err())
		}
		if unread != nil {
			return nil, nil, unread
		}
		now := time.Now()
		w.mu.Lock()
		quiet = w.record.lookAtOthers(found, seen, own, asked, now)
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
	lacking = map[string][]string{}
	for stream, members := range lacks {
		lacking[stream] = w.record.names.list(members)
	}
	return lacking, w.record.names.list(quiet), nil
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
// after that, and keeps in found what theirs lack. It answers who said nothing.
//
// A COPY HERE THAT DOESN'T GO AS FAR AS THEIRS PROVES NOTHING: what it holds more can be
// what the stream has dropped since. Nor does a member that shows no copy of the stream, or
// has its streams off. Then WHAT WAS SEEN BEFORE STANDS, until a look finds the copy whole or
// it has made up for what it lacked ([record.madeUp]), as it does for the alarm: of a stream
// that is always written no look may be able to tell.
func (r *record) lookAtOthers(found map[pair]difference, seen map[pair]bool, own map[string]streamCopy, asked, now time.Time) (silent []peerID) {
	for stream, mine := range own {
		for _, member := range mine.members {
			said, p := r.said[member], pair{stream, member}
			switch v := judge(said.copies[stream], mine); {
			case member == r.self:
			case said.at.Before(asked):
				silent = append(silent, member)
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
	slices.Sort(silent)
	return slices.Compact(silent)
}
