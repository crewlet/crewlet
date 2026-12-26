package heldtest_test

import (
	"runtime"
	"testing"

	"github.com/crewlet/crewlet/internal/objstore/heldtest"
)

// The case's load: heldBuffers live buffers of heldBufferBytes, the size of an
// object store's part, over heldCollections collections.
const (
	heldBuffers     = 20
	heldBufferBytes = 8 << 20
	heldCollections = 200
)

// A LIVE BUFFER IS COUNTED ONCE, however many goroutines hold it: the child
// lays out its buffers, two parked goroutines to each, and collects with
// nothing else running, so every collection has the same live heap to find.
//
// Mutation: give the child every processor ([heldtest.Measure], and
// [heldtest.Load]'s check of it), and on two or more this reads a buffer or
// more too many. Green with it, Go counts a buffer once, and the child may
// have its processors back.
func TestALiveBufferIsCountedOnce(t *testing.T) {
	t.Parallel()
	if heldtest.Child() {
		heldtest.Load(t, []func() error{holdAndCollect}, func() {})
		t.SkipNow()
	}
	high, _ := heldtest.Measure(t, nil, heldBuffers*heldBufferBytes)
	if got := (high + heldBufferBytes/2) / heldBufferBytes; got != heldBuffers {
		t.Errorf("the most live heap a collection found is %d bytes, %d buffers' worth, where %d were alive", high,
			got, heldBuffers)
	}
}

// holdAndCollect holds the buffers through every collection.
func holdAndCollect() error {
	done := make(chan struct{})
	defer close(done)
	for range heldBuffers {
		buf := make([]byte, heldBufferBytes)
		for range 2 {
			go func() {
				<-done
				runtime.KeepAlive(buf)
			}()
		}
	}
	for range heldCollections {
		runtime.GC()
	}
	return nil
}
