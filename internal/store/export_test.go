package store

import "sync"

// TakenWaitingReaches is closed once n Keeps wait at once in the line of d's
// signed-request ids (takenCommits.joined), for a case that must know a batch
// has gathered before it lets the commit in flight return.
func TakenWaitingReaches(d *DB, n int) <-chan struct{} {
	reached := make(chan struct{})
	once := sync.OnceFunc(func() { close(reached) })
	d.taken.mu.Lock()
	defer d.taken.mu.Unlock()
	d.taken.joined = func(waiting int) {
		if waiting >= n {
			once()
		}
	}
	return reached
}

// The bounds of one commit of signed-request ids, for the case that holds a
// batch to them.
const (
	MaxTakenBatch      = maxTakenBatch
	MaxTakenBatchBytes = maxTakenBatchBytes
)
