package move

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// BenchmarkWindow measures what one window of a pass holds in memory, in bytes a name, by which [Window] is chosen: over a
// store that keeps no order and holds three windows' worth of objects, none of them where they go, each with a size and a
// digest decoded afresh, as the broker's listing hands them on.
//
//	go test -run '^$' -bench BenchmarkWindow -benchtime 3x ./internal/objstore/move/
func BenchmarkWindow(b *testing.B) {
	p, err := newPass(Options{From: []objstore.Backend{generated{objects: 3 * Window}}, To: generated{}, Rows: &rows{}})
	if err != nil {
		b.Fatal(err)
	}
	var held float64
	for b.Loop() {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		window, _, more, err := p.next(b.Context(), objstore.Namespace)
		if err != nil || len(window) != Window || !more {
			b.Fatalf("a window = %d names (more %t), %v; want %d", len(window), more, err, Window)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		held = float64(after.HeapAlloc-before.HeapAlloc) / float64(len(window))
		runtime.KeepAlive(window)
	}
	b.ReportMetric(held, "bytes/name")
}

// generated is a store that keeps no order and lists that many objects. It answers nothing else.
type generated struct {
	objstore.Backend
	objects int
}

func (g generated) List(_ context.Context, visit func(objstore.Info) error) error {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range g.objects {
		if err := visit(objstore.Info{Name: objstore.KeyAt(at.Add(time.Duration(i) * time.Millisecond)).Name(),
			Size: int64(i), Written: at, Digest: objstore.HashOf(fmt.Appendf(nil, "%d", i))}); err != nil {
			return err
		}
	}
	return nil
}
