package alloctest_test

import (
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/alloctest"
)

// Where the cases' allocations go, so each is on the heap.
var (
	own    atomic.Pointer[[4 << 10]byte]
	around atomic.Pointer[[8 << 10]byte]
	refill atomic.Pointer[[1 << 10]byte]
	noise  atomic.Pointer[[2 << 10]byte]
)

// A CALL'S COUNT IS ITS OWN, whatever another goroutine allocates while it runs, and however long it
// does: here it waits for a hundred allocations of another's. A call that makes none counts none.
//
// Mutations: take the process's counts; count every stack of the profile.
func TestACallsCountIsItsOwn(t *testing.T) {
	t.Parallel()
	var made atomic.Int64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				noise.Store(new([2 << 10]byte))
				made.Add(1)
			}
		}
	}()
	defer func() {
		close(stop)
		<-done
	}()
	meanwhile := func() {
		for until := made.Load() + 100; made.Load() < until; {
			runtime.Gosched()
		}
	}
	objects, bytes := alloctest.Of(func() {
		own.Store(new([4 << 10]byte))
		meanwhile()
	})
	if objects != 1 || bytes != 4<<10 {
		t.Errorf("a call that makes one object of 4,096 bytes counts %d of %d", objects, bytes)
	}
	if objects, bytes := alloctest.Of(meanwhile); objects != 0 || bytes != 0 {
		t.Errorf("a call that allocates nothing counts %d objects of %d bytes", objects, bytes)
	}
}

// allocatingPart allocates 4 KiB of its own and takes a buffer from pool, whose New makes one.
//
//go:noinline
func allocatingPart(pool *sync.Pool) {
	own.Store(new([4 << 10]byte))
	refill.Store(pool.Get().(*[1 << 10]byte))
}

// A PART'S COUNT IS ITS FUNCTIONS' ALONE, A POOL'S REFILL ASIDE: neither what the rest of the call
// allocates around them, nor what a pool's New makes within them.
//
// Mutations: count every function of the call; count a pool's refill.
func TestAPartsCountIsItsFunctionsAlone(t *testing.T) {
	t.Parallel()
	pool := &sync.Pool{New: func() any { return new([1 << 10]byte) }}
	call := func() {
		around.Store(new([8 << 10]byte))
		allocatingPart(pool)
	}
	pkg := strings.TrimSuffix(alloctest.Package[packaged](), ".")
	for _, tc := range []struct {
		name   string
		within []string
		want   uint64
	}{
		{"one function", []string{pkg + ".allocatingPart"}, 4 << 10},
		{"the package", []string{"another.", alloctest.Package[packaged]()}, 12 << 10},
		{"a function it doesn't call", []string{pkg + ".allocatingElse"}, 0},
	} {
		if _, bytes := alloctest.In(call, tc.within...); bytes != tc.want {
			t.Errorf("%s: %d bytes are counted, want %d", tc.name, bytes, tc.want)
		}
	}
}

// packaged is a type of this package.
type packaged struct{}
