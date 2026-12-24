package shortcopy

import (
	"context"
	"errors"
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
// gave no answer: for whoever wants to stop this member (package doc). It asks now and
// knows within four seconds. A nil watch has no others to compare with.
func (w *Watch) OthersLack(ctx context.Context) (lacking map[string][]string, silent []string, err error) {
	if w == nil {
		return nil, nil, nil
	}
	found := map[pair]difference{}
	for began := time.Now(); ; {
		asked := w.hear(ctx)
		own, read := w.ownCopies()
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("shortcopy: compare the other members' copies with this one's: %w", ctx.Err())
		}
		if !read {
			return nil, nil, errors.New("shortcopy: this member's server doesn't say what its own copies hold")
		}
		now := time.Now()
		w.mu.Lock()
		silent = w.record.lookAtOthers(found, own, asked, now)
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
	lacking = map[string][]string{}
	for p, d := range found {
		if d.lasts() {
			lacking[p.stream] = append(lacking[p.stream], p.member)
		}
	}
	for _, members := range lacking {
		slices.Sort(members)
	}
	return lacking, silent, nil
}

// lasts is whether looks lacksFor apart found it, which is enough to wait for a copy. To
// report one takes longer ([difference.stands]).
func (d difference) lasts() bool { return d.last.Sub(d.since) >= lacksFor }

// lookAtOthers compares what the others said since asked with this member's copies, read
// after that, and keeps in found what theirs lack. It answers who said nothing.
//
// A COPY HERE THAT DOESN'T GO AS FAR AS THEIRS PROVES NOTHING: what it holds more can be
// what the stream has dropped since. Nor is anything found of a member that shows no copy
// of the stream, or has its streams off.
func (r *record) lookAtOthers(found map[pair]difference, own map[string]streamCopy, asked, now time.Time) (silent []string) {
	for stream, mine := range own {
		for _, member := range mine.members {
			said, p := r.said[member], pair{stream, member}
			switch v := judge(said.copies[stream], mine); {
			case member == r.self:
			case said.at.Before(asked):
				silent = append(silent, member)
			case !v.compared || v.open || mine.last < said.copies[stream].last:
			case v.missing == 0:
				delete(found, p)
			default:
				d, seen := found[p]
				if !seen {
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
