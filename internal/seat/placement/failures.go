package placement

import (
	"bytes"
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
)

const (
	// FailureMemory is how long a node's failure to start or keep a seat counts: its peers take
	// the seat first meanwhile, and give it none. A quarter of an hour, by when what passes by
	// itself (a login being renewed, a server restarting) has passed.
	FailureMemory = 15 * time.Minute

	// FailureMemoryMax is the longest one counts. TWICE AS LONG EACH TIME in a row until then,
	// since what fails again is something somebody has to put right.
	FailureMemoryMax = 24 * time.Hour

	// MaxFailed is how many seats a node's row names of those it failed, the newest. A row
	// that counts a failure of as many is read as having failed every seat: that is two whole
	// passes of starts, and so the node's own trouble.
	MaxFailed = 8
)

// Failures is what a node remembers of the seats it failed to start, or to keep once it had, for
// its row to say: which ([NodeProfile.Failed]), and whether it is the node that fails
// ([NodeProfile.Failing]). The zero value is a node that failed none, as a restarted one is. Not
// safe for concurrent use.
type Failures struct {
	seats map[uuid.UUID]failure

	// started is when the node last started a seat.
	started time.Time
}

// failure is how often in a row a node failed a seat, and when it last did.
type failure struct {
	times int
	last  time.Time
}

// counts reports whether the failure counts at now. One that no longer does is kept a day
// longer: the next is one more in a row, and a seat that failed here before is the last a peer
// tries here again.
func (f failure) counts(now time.Time) bool { return now.Sub(f.last) < lasts(f.times) }

// lasts is how long the last of that many failures counts.
func lasts(times int) time.Duration {
	d := FailureMemory
	for i := 1; i < times && d < FailureMemoryMax; i++ {
		d *= 2
	}
	return min(d, FailureMemoryMax)
}

// Note records that the node failed to start the seat, or to keep it.
func (f *Failures) Note(now time.Time, seat uuid.UUID) {
	if f.seats == nil {
		f.seats = map[uuid.UUID]failure{}
	}
	f.seats[seat] = failure{times: f.seats[seat].times + 1, last: now}
}

// Started records that the node started the seat, which ends its failures.
func (f *Failures) Started(now time.Time, seat uuid.UUID) {
	delete(f.seats, seat)
	f.started = now
}

// Keep forgets the seats the node may no longer run.
func (f *Failures) Keep(may func(uuid.UUID) bool) {
	maps.DeleteFunc(f.seats, func(seat uuid.UUID, _ failure) bool { return !may(seat) })
}

// Count is how often in a row the node lately failed the seat, and zero for one it may try as any
// other.
func (f *Failures) Count(now time.Time, seat uuid.UUID) int {
	if at, ok := f.seats[seat]; ok && at.counts(now) {
		return at.times
	}
	return 0
}

// Row is the seats the node's row names: those whose failure counts, by how often, and then those
// it failed before that, at zero. The newest first, as many as a row has room for.
func (f *Failures) Row(now time.Time) map[uuid.UUID]int {
	maps.DeleteFunc(f.seats, func(_ uuid.UUID, at failure) bool {
		return now.Sub(at.last) >= lasts(at.times)+FailureMemoryMax
	})
	if len(f.seats) == 0 {
		return nil
	}
	named := slices.SortedFunc(maps.Keys(f.seats), func(a, b uuid.UUID) int {
		return cmp.Or(cmp.Compare(min(f.Count(now, b), 1), min(f.Count(now, a), 1)),
			f.seats[b].last.Compare(f.seats[a].last), bytes.Compare(a[:], b[:]))
	})
	out := map[uuid.UUID]int{}
	for _, seat := range named[:min(len(named), MaxFailed)] {
		out[seat] = f.Count(now, seat)
	}
	return out
}

// Failing reports whether it is the node that fails, not the seats: it has started none since it
// failed one that another node may start.
//
// FOR AS LONG AS ONE FAILURE COUNTS, AND TWICE AS LONG EACH TIME IN A ROW: the failures within
// one such spell are one, however many seats it tries, and the first after it begins the next.
// Each seat is in it at its last failure.
func (f *Failures) Failing(now time.Time, p Plan) bool {
	var since []time.Time
	for seat, at := range f.seats {
		if _, starts := p.Elsewhere(seat); starts && at.last.After(f.started) {
			since = append(since, at.last)
		}
	}
	slices.SortFunc(since, time.Time.Compare)
	var spell failure
	for _, at := range since {
		if spell.times == 0 || !spell.counts(at) {
			spell = failure{times: spell.times + 1, last: at}
		}
	}
	return spell.times > 0 && spell.counts(now)
}
