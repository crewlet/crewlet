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

// Others is what whoever wants to stop this member has to know of the other members' copies
// of the streams it writes, each member by its name, or by its peer id where nobody knows that.
type Others struct {
	// Lacking is the members whose copies hold fewer messages than this one's, by stream,
	// and Stopped those that no longer write theirs: only their servers' start ends that.
	Lacking, Stopped map[string][]string
	// CopyFirst is those in Stopped that may be the only ones to hold a stream whole, so their
	// stores are to be copied before they start.
	CopyFirst []string
	// Unlisted is the members that no longer write their list of streams, whatever streams
	// they hold.
	Unlisted []string
	// Fuller is the members whose copies hold messages that this one's lack, while a list of
	// streams that stopped keeps this one's from being refilled ([record.spare]). NONE OF THEM CAN
	// BE SPARED BEFORE THIS ONE STARTS AGAIN, which alone fills its copies then.
	Fuller []string
	// Silent is the members that didn't say what their copies hold, or whether they
	// still write them.
	Silent []string
}

// OthersLack is what the other members' copies lack of this one's, for whoever wants to stop
// it (package doc). It asks now and knows within four seconds. A nil watch has no others to
// compare with.
func (w *Watch) OthersLack(ctx context.Context) (Others, error) {
	if w == nil {
		return Others{}, nil
	}
	var own map[string]streamCopy
	var quiet, still []pair
	found := map[pair]difference{}
	w.mu.Lock()
	seen := w.record.seenLacking()
	w.mu.Unlock()
	for began := time.Now(); ; {
		asked := w.hear(ctx)
		var unread error
		own, unread = w.ownCopies()
		if ctx.Err() != nil {
			return Others{}, fmt.Errorf("shortcopy: compare the other members' copies with this one's: %w", ctx.Err())
		}
		if unread != nil {
			return Others{}, unread
		}
		now := time.Now()
		w.mu.Lock()
		quiet, still = w.record.lookAtOthers(found, seen, own, asked, now)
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
	var lacks []pair
	for p, d := range found {
		if d.lasts() || seen[p] {
			lacks = append(lacks, p)
		}
	}
	var silent []peerID
	for _, p := range quiet {
		if !slices.Contains(silent, p.member) {
			silent = append(silent, p.member)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	r, now := w.record, time.Now()
	out := Others{Lacking: r.names.byStream(lacks), Stopped: r.names.byStream(still),
		Unlisted: r.names.list(r.unlisted()), Silent: r.names.list(silent)}
	if len(r.refusing(now)) > 0 {
		out.Fuller = r.names.list(r.fuller())
	}
	var first []peerID
	for _, p := range still {
		if !slices.Contains(first, p.member) && r.alone(p.stream, p.member, now) {
			first = append(first, p.member)
		}
	}
	out.CopyFirst = r.names.list(first)
	return out, nil
}

// byStream is the members of pairs, by stream.
func (n names) byStream(pairs []pair) map[string][]string {
	members := map[string][]peerID{}
	for _, p := range pairs {
		members[p.stream] = append(members[p.stream], p.member)
	}
	out := map[string][]string{}
	for stream, of := range members {
		out[stream] = n.list(of)
	}
	return out
}

// lasts is whether looks lacksFor apart found it, which is enough to wait for a copy. To
// report one takes longer ([difference.stands]).
func (d difference) lasts() bool { return d.last.Sub(d.since) >= lacksFor }

// fuller is the members whose copy of any stream was found to hold messages that this one's lacks,
// for as long as a member that wants to stop looks for that ([difference.lasts]), and is written.
func (r *record) fuller() (members []peerID) {
	for p, d := range r.differs {
		if (d.lasts() || !d.known.IsZero()) && r.said[p.member].copies[p.stream].writes != writingStopped && !slices.Contains(members, p.member) {
			members = append(members, p.member)
		}
	}
	return members
}

// seenLacking is the copies that lacked messages of this member's at the last look that could
// tell ([fullness]). Not where this one is short itself: they were held against a fuller one.
func (r *record) seenLacking() map[pair]bool {
	out := map[pair]bool{}
	for stream, copies := range r.full {
		if _, short := r.fullest(stream); short {
			continue
		}
		for member := range copies {
			if p := (pair{stream, member}); r.told(p) == copyLacking {
				out[p] = true
			}
		}
	}
	return out
}

// lookAtOthers compares what the others said since asked with this member's copies, read
// after that, and keeps in found what theirs lack. It answers whose copies nobody told of
// (silent), and whose stand still (stopped). Of a stream that this member no longer writes it
// answers the last alone: what its own copy holds more, the others may have dropped, and only a
// stop mends it.
//
// A COPY HERE THAT DOESN'T GO AS FAR AS THEIRS PROVES NOTHING: what it holds more can be
// what the stream has dropped since. Nor does a member that shows no copy of the stream, or
// has its streams off. Then WHAT WAS SEEN BEFORE STANDS, until a look finds the copy whole or
// it has made up for what it lacked ([record.madeUp]), as it does for the alarm: of a stream
// that is always written no look may be able to tell.
func (r *record) lookAtOthers(found map[pair]difference, seen map[pair]bool, own map[string]streamCopy, asked, now time.Time) (silent, stopped []pair) {
	for stream, mine := range own {
		if mine.writes == writingStopped {
			maps.DeleteFunc(found, func(p pair, _ difference) bool { return p.stream == stream })
			for _, member := range mine.members {
				if said := r.said[member]; member != r.self && !said.at.Before(asked) && said.copies[stream].writes == writingStopped {
					stopped = append(stopped, pair{stream, member})
				}
			}
			continue
		}
		for _, member := range mine.members {
			said, p := r.said[member], pair{stream, member}
			d := found[p]
			switch v := judge(said.copies[stream], mine); {
			case member == r.self:
			case said.at.Before(asked):
				silent = append(silent, p)
			case said.copies[stream].writes == writingStopped:
				stopped = append(stopped, p)
				delete(found, p)
			case v.unsure && v.missing == 0:
				silent = append(silent, p)
				found[p] = d // Not decided yet, so it is asked again.
			case !v.compared || v.open || mine.last < said.copies[stream].last:
				if seen[p] && r.full[stream][member] != copyLacking {
					delete(seen, p) // The very answer that decides nothing here showed that it has them now.
				}
				switch {
				case seen[p]:
					found[p] = d
				case d.since.IsZero():
					delete(found, p)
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
				if d.since.IsZero() {
					d.since = now
				}
				d.last, d.missing = now, v.missing
				found[p] = d
			}
		}
	}
	return silent, stopped
}
