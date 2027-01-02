package shortcopy

import (
	"cmp"
	"context"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/brokerleave"
)

// Held is the streams this member holds a copy of, each with the other members whose copies lack
// nothing of it, and those of whose copies that couldn't be told ([Others.Uncompared], [Others.Unshown]): for a member
// that wants to leave the cluster ([brokerleave.Member.Ask]). Those in unwritten it no longer writes,
// so its leaving takes nothing from them, and they are left out.
//
// whole asks the others now, up to four seconds ([Watch.OthersLack]). Without it a copy that is
// there counts, for whoever has judged that already. A nil watch holds none.
func (w *Watch) Held(ctx context.Context, unwritten map[string]bool, whole bool) ([]brokerleave.Stream, error) {
	if w == nil {
		return nil, nil
	}
	var others Others
	if whole {
		var err error
		if others, err = w.OthersLack(ctx); err != nil {
			return nil, err
		}
	} else {
		w.hear(ctx, w.voters()...)
	}
	own, err := w.ownCopies()
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []brokerleave.Stream
	for _, stream := range slices.Sorted(maps.Keys(own)) {
		if unwritten[stream] {
			continue
		}
		s := brokerleave.Stream{Name: stream, Copies: len(own[stream].members)}
		for _, member := range own[stream].members {
			_, shows := w.record.said[member].copies[stream]
			name := cmp.Or(w.record.names[member], string(member)) // As others has it.
			switch {
			case member == w.record.self || !shows || slices.Contains(others.Lacking[stream], name):
			case slices.Contains(others.Uncompared[stream], name) || slices.Contains(others.Unshown[stream], name):
				s.Uncompared = append(s.Uncompared, string(member))
			default:
				s.Whole = append(s.Whole, string(member))
			}
		}
		out = append(out, s)
	}
	return out, nil
}
