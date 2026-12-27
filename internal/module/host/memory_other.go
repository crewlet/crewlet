//go:build !linux

package host

// footprint is what a process holds of memory.
type footprint struct{ resident, mapped int64 }

// footprintOf knows nothing here: a worker is then charged what one may hold
// ([programRoom]).
func footprintOf(int) (footprint, error) { return footprint{}, nil }

// hold holds nothing here: no other kernel this runs on counts what a process maps.
func hold(int, int64, bool) error { return nil }
