package shortcopy

import (
	"errors"
	"slices"
	"strings"
	"time"
)

// Last is a copy of this member's that it no longer writes and that MAY BE THE LAST WHOLE ONE. Only a
// start writes it again, and one can cut it down to what the others hold: so nothing that starts the
// member by itself goes while there is one ([Others.Last]).
type Last struct {
	Stream string
	// Lacking is the members whose copies were seen to lack messages, by the last look that could tell,
	// which was before this one stood still. Untold is those of whose it can't be told whether they hold
	// as much: where there is none of them, this copy is known to be the last whole one.
	Lacking, Untold []string
	// Down is those of Untold that don't answer and whose start can tell, without cutting their copy down
	// first ([record.startTells]), and New those that were seen whole, haven't been up for settledFor again
	// and may show it until then. NO OTHER WAIT TELLS MORE: a copy that stands still is compared with none,
	// and a server that switched its streams off shows none.
	Down, New []string
}

// Last is what [Others.Last] holds, by what was heard of the others so far. A nil watch has none.
func (w *Watch) Last() []Last {
	if w == nil {
		return nil
	}
	own, err := w.ownCopies()
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		own = w.record.own // As it was last seen.
	}
	return w.record.lastOnes(own, errors.Is(err, errSwitchedOff), time.Now())
}

// lastOnes is every [Last] among own, by stream. Where off, the server has switched its streams off, so it
// writes none of them any longer.
func (r *record) lastOnes(own map[string]streamCopy, off bool, now time.Time) (out []Last) {
	for stream, mine := range own {
		if !off && mine.writes != writingStopped {
			continue
		}
		if last, is := r.lastWhole(stream, mine, now); is {
			out = append(out, last)
		}
	}
	slices.SortFunc(out, func(a, b Last) int { return strings.Compare(a.Stream, b.Stream) })
	return out
}

// lastWhole is mine, this member's copy of stream, as a [Last], and false where it is none: a whole
// one is up elsewhere that holds as much, or nobody else has any, so that no start cuts it. ONE WHOSE
// MEMBER WAS AWAY SINCE IT WAS SEEN WHOLE is none of those until it shows it again ([record.doubts]).
func (r *record) lastWhole(stream string, mine streamCopy, now time.Time) (Last, bool) {
	var lacking, untold, down, fresh []peerID
	for _, member := range mine.members {
		if member == r.self {
			continue
		}
		p := pair{stream, member}
		if r.told(p) == copyLacking {
			lacking = append(lacking, member)
			continue
		}
		doubt, cut := r.cut[p]
		switch whole := r.countsWhole(p); {
		case r.away(member, now):
			if r.startTells(p, len(mine.members)) {
				down = append(down, member)
			}
		case whole && r.goesAsFar(stream, member, mine.last, now):
			return Last{}, false
		case r.said[member].off: // It shows none until it is started again, however long that takes.
		case (whole || cut && !doubt.told) && now.Sub(r.said[member].since) < r.settled:
			fresh = append(fresh, member)
		}
		untold = append(untold, member)
	}
	return Last{Stream: stream, Lacking: r.names.list(lacking), Untold: r.names.list(untold),
		Down: r.names.list(down), New: r.names.list(fresh)}, len(lacking)+len(untold) > 0
}
