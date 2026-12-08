package store

import "sync"

// observeTaken adds see to what d's line of signed-request ids tells
// (takenCommits.joined): every Keep, as it joins, its id and how many waited.
func observeTaken(d *DB, see func(id string, waiting int)) {
	d.taken.mu.Lock()
	defer d.taken.mu.Unlock()
	before := d.taken.joined
	d.taken.joined = func(id string, waiting int) {
		if before != nil {
			before(id, waiting)
		}
		see(id, waiting)
	}
}

// TakenWaitingReaches is closed once n Keeps wait at once in d's line, for a
// case that must know a batch has gathered before it lets the commit in
// flight return.
func TakenWaitingReaches(d *DB, n int) <-chan struct{} {
	reached := make(chan struct{})
	once := sync.OnceFunc(func() { close(reached) })
	observeTaken(d, func(_ string, waiting int) {
		if waiting >= n {
			once()
		}
	})
	return reached
}

// HoldTakenKeep holds the Keep of id, once it has joined d's line, before it
// waits there, until the returned func is called: the case decides what the
// line does meanwhile (hands it the lead, ends its asker) before the Keep sees
// any of it. joined is closed once it has joined.
func HoldTakenKeep(d *DB, id string) (joined <-chan struct{}, letGo func()) {
	in, release := make(chan struct{}), make(chan struct{})
	observeTaken(d, func(joining string, _ int) {
		if joining == id {
			close(in)
			<-release
		}
	})
	return in, sync.OnceFunc(func() { close(release) })
}

// The bounds of one commit of signed-request ids, for the case that holds a
// batch to them.
const (
	MaxTakenBatch      = maxTakenBatch
	MaxTakenBatchBytes = maxTakenBatchBytes
)
