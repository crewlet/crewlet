package control

import (
	"slices"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/events/types"
)

// MaxHoldSamples is how many samples of each measure a hold's trace is figured
// from, the newest, and how many of its newest batches a sample may be of: at
// 1,024 a sample is a tenth of a percentile, so the nearest rank's p95 lies a
// sample from the hold's own, at 8 KiB a measure; twenty batches a second fill
// it in under a minute, and a batch's samples come within a few batches of it.
const MaxHoldSamples = 1024

// holdLatency is how fast one tenure's input showed (the package doc's "How
// fast a person's input showed"): each of its newest MaxHoldSamples batches
// queued, by seq, with the measures it gave a sample of, and the newest
// samples of each measure. Its job's mu guards it.
type holdLatency struct {
	gave       map[int64]measures
	queued     ring
	keyToPaint ring
	box        ring
}

// measures is the measures one batch gave a sample of.
type measures uint8

// The measures: the panel's, from the first thing the person did of the batch
// but move the pointer, or their word where it waited on one, to the first
// paint showing it, on the panel's clock, and the box's, from the relay's
// handover of the newest batch a tag lists to the frame it tags, on the box's
// clock.
const (
	measureKeyToPaint measures = 1 << iota
	measureBox
)

// ring is the newest MaxHoldSamples values of one kind, the oldest replaced
// first.
type ring struct {
	values []int64
	next   int
}

// put keeps v, answering the value it replaced, where it replaced one.
func (r *ring) put(v int64) (int64, bool) {
	if len(r.values) < MaxHoldSamples {
		r.values = append(r.values, v)
		return 0, false
	}
	old := r.values[r.next]
	r.values[r.next] = v
	r.next = (r.next + 1) % MaxHoldSamples
	return old, true
}

// measure is the ring's sample count, p50 and p95 by nearest rank: the least
// sample at or below which that share of them lies, never a figure between
// two, nor an average a clock's jump would drag. nil for none.
func (r *ring) measure() *types.LatencyMeasure {
	n := len(r.values)
	if n == 0 {
		return nil
	}
	sorted := slices.Sorted(slices.Values(r.values))
	rank := func(percent int) int64 { return sorted[(percent*n+99)/100-1] }
	return &types.LatencyMeasure{Samples: n, P50MS: rank(50), P95MS: rank(95)}
}

// latencyOf is epoch's latency, made as its first batch is queued. Under mu.
func (j *Job) latencyOf(epoch int64) *holdLatency {
	l := j.latency[epoch]
	if l == nil {
		l = &holdLatency{gave: map[int64]measures{}}
		j.latency[epoch] = l
	}
	return l
}

// queue marks seq queued in the tenure as its batch is first queued,
// forgetting the oldest past MaxHoldSamples. One queued again, its record let
// go and its batch sent again, keeps what it gave.
func (l *holdLatency) queue(seq int64) {
	if _, known := l.gave[seq]; known {
		return
	}
	l.gave[seq] = 0
	if old, replaced := l.queued.put(seq); replaced {
		delete(l.gave, old)
	}
}

// take keeps ms as seq's sample of m: once a batch, and only for one among
// the tenure's newest queued, so a repeat or a figure of no batch of the
// tenure's is dropped. A nil l is a tenure that queued nothing.
func (l *holdLatency) take(seq int64, m measures, ms int64) {
	if l == nil {
		return
	}
	gave, queued := l.gave[seq]
	if !queued || gave&m != 0 {
		return
	}
	l.gave[seq] = gave | m
	if m == measureBox {
		l.box.put(ms)
	} else {
		l.keyToPaint.put(ms)
	}
}

// latency is the tenure's figures as its trace carries them: nil where
// neither measure has a sample. A nil l is a tenure that queued nothing.
func (l *holdLatency) latency() *types.HoldLatency {
	if l == nil {
		return nil
	}
	k, b := l.keyToPaint.measure(), l.box.measure()
	if k == nil && b == nil {
		return nil
	}
	return &types.HoldLatency{KeyToPaint: k, Box: b}
}

// Frame takes the tag of a frame its hub took as the newest (internal/browser's
// BatchTag): the box's figure for the newest batch it lists, kept for that
// tenure's trace. It never wakes the hub, whose call it is.
func (j *Job) Frame(tag *browser.BatchTag) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || tag == nil {
		return
	}
	j.latency[tag.Epoch].take(tag.Newest(), measureBox, tag.BoxMS)
}
