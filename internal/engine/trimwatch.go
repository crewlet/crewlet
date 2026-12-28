package engine

import (
	"reflect"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHETHER THE TRIM STILL RUNS, for `trim_blocked`. A tick rewrites its log's
// published row, so a row that stays as it was is a trim that does not run. Its
// age is this process's own observation, on the alarm heartbeat's read of the
// floors: the row's instant is another node's clock, and after a night with the
// whole fleet off it is hours old before the first tick can replace it.
//
// The trim stands still only while NO data node runs it, so each node says why
// it does not itself ([trimWatch.turned]), and names the node that holds the
// duty where that is the reason.

// trimWatch is what this node has seen of each log's published row, and why its
// own latest tick trimmed nothing. The zero value is ready.
type trimWatch struct {
	// now is the watch's clock. Nil is [time.Now], never in UTC, which would
	// drop the monotonic reading the ages are counted on.
	now func() time.Time

	mu   sync.Mutex
	seen map[string]trimSighting

	// turn is why the latest tick here ran no trim at all, and logs why it ran
	// none on one log. Empty is no reason known.
	turn string
	logs map[string]string
}

// trimSighting is one log's row as the watch first saw it: the zero row where
// none is published at this node's generation of the log.
type trimSighting struct {
	row       coord.TrimFloor
	first, at time.Time

	// unread is since when the row could not be judged, zero while it can.
	unread time.Time
}

// observe takes one look at every subject's row out of read.
//
// A ROW NOBODY COULD READ IS NOT AN OLD ONE: it is `floor_unknown`'s, no age is
// told meanwhile, and once that alarm was due the count starts again, since the
// trim could not read it either. A row past this node's generation answers the
// same: it is judged on the nodes that followed it.
func (w *trimWatch) observe(read publishedFloors, subjects []floorSubject) {
	w.mu.Lock()
	defer w.mu.Unlock()
	at := time.Now()
	if w.now != nil {
		at = w.now()
	}
	seen := make(map[string]trimSighting, len(subjects))
	for _, s := range subjects {
		name := s.domain.Name()
		was, known := w.seen[name]
		if _, err := read.floor(s.domain, s.generation, s.created); err != nil {
			if known {
				if was.unread.IsZero() {
					was.unread = at
				}
				seen[name] = was
			}
			continue
		}
		row, found, _ := read.row(name)
		if !found || row.Generation < s.generation || ofAnotherStream(row, s.created) {
			row = coord.TrimFloor{}
		}
		if !known || !reflect.DeepEqual(was.row, row) ||
			!was.unread.IsZero() && at.Sub(was.unread) > statelog.FloorCacheStale {
			was = trimSighting{row: row, first: at}
		}
		was.at, was.unread = at, time.Time{}
		seen[name] = was
	}
	w.seen = seen
}

// turned records why the tick that is running has trimmed nothing, on any log.
func (w *trimWatch) turned(why string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.turn, w.logs = why, nil
}

// failed records why the tick that is running did not trim domain's log.
func (w *trimWatch) failed(domain, why string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.logs == nil {
		w.logs = map[string]string{}
	}
	w.logs[domain] = why
}

// ended records that the tick went over every log, so what it did not say of one
// by [trimWatch.failed] it trimmed.
func (w *trimWatch) ended() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.turn = ""
}

// stuck is domain's trim as this node has watched it. Measured to the latest
// look, never to now, for [floorWatch.unread]'s reason.
func (w *trimWatch) stuck(domain string) statelog.TrimStuck {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := statelog.TrimStuck{Why: w.turn}
	if why := w.logs[domain]; why != "" {
		out.Why = why
	}
	if was, known := w.seen[domain]; known && was.unread.IsZero() {
		out.Idle, out.Last, out.By = was.at.Sub(was.first), was.row.At, was.row.By
	}
	return out
}
