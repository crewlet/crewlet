package sandbox

import (
	"context"
	"errors"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/kubeapi"
)

// THE BOXES ARE COUNTED ONCE, BY THE FLEET (ADR-0197). One node at a time (the
// engine's box-meter duty) reads every box pod in the namespace, whichever
// node made it, and the cluster's resource metrics for them every
// [KubeMeterInterval], and raises each box's figures in the box meter's
// shards ([coord.BoxMeters]):
//
//   - box time from the pod's own record: from its start to its end once it
//     ended, to its deletion once deleted, else to the API server's time;
//   - CPU and memory above the default size from each resource metrics
//     sample, charged once per sample over at most the sample's window, so a
//     stretch with no sample is not charged.
//
// The node that ends a box counts its pod to its end before deleting it. A
// figure is only ever raised, so a pass run twice, on a restarted node or on
// two nodes while the duty moves, counts nothing twice. Nothing a box's helper
// says is counted.

// KubeMeterInterval is how often the box meter reads the boxes: the resource
// metrics API's own resolution.
const KubeMeterInterval = 15 * time.Second

// kubeMeterMemory keeps the box meter's shards in this backend's memory, for
// a node with no fleet store.
type kubeMeterMemory struct {
	mu      sync.Mutex
	shards  map[int]coord.BoxMeterShard
	version uint64
}

func (m *kubeMeterMemory) BoxMeterShard(_ context.Context, shard int) (coord.BoxMeterShard, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.shards[shard]
	if !ok {
		return coord.BoxMeterShard{Shard: shard}, nil
	}
	return s.Clone(), nil
}

func (m *kubeMeterMemory) PutBoxMeterShard(_ context.Context, s coord.BoxMeterShard) (coord.BoxMeterShard, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.BoxMeterShard{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shards[s.Shard].Version != s.Version {
		return coord.BoxMeterShard{}, false, nil
	}
	m.version++
	s = s.Clone()
	s.Version = m.version
	m.shards[s.Shard] = s
	return s.Clone(), true, nil
}

// Meter is one pass of the box meter over every box pod in the namespace.
func (k *KubeBoxes) Meter(ctx context.Context) error {
	pods, at, err := k.api.ListPodsAt(ctx, k.opts.Namespace, kubeLabelManagedBy+"=crewlet,"+kubeLabelComponent+"=box")
	if err != nil {
		return kubeRefusal(ctx, "list the boxes' pods to count them", err)
	}
	samples := k.meterSamples(ctx)
	present := make(map[string]bool, len(pods))
	byShard := map[int][]kubeapi.Pod{}
	for _, p := range pods {
		if uid := p.Metadata.UID; uid != "" && kubeBoxID.MatchString(p.Metadata.Name) {
			present[uid] = true
			shard := coord.BoxMeterShardOf(uid)
			byShard[shard] = append(byShard[shard], p)
		}
	}
	var failed []error
	full := map[string]bool{}
	for shard := range coord.BoxMeterShards {
		err := coord.ChangeBoxMeterShard(ctx, k.uses, shard, func(s *coord.BoxMeterShard) (bool, error) {
			moved := false
			for _, p := range byShard[shard] {
				raised, err := k.raise(s, &p, at, samples[p.Metadata.Name])
				switch {
				case errors.Is(err, coord.ErrBoxMeterShardFull):
					full[p.Metadata.Name] = true
				case err != nil:
					return false, err
				}
				moved = moved || raised
			}
			return s.Settle(present, at) || moved, nil
		})
		if err != nil {
			failed = append(failed, err)
		}
	}
	if len(full) > 0 {
		names := make([]string, 0, len(full))
		for name := range full {
			names = append(names, name)
		}
		sort.Strings(names)
		log.WarnContext(ctx, "kubernetes_box_meter_full", "pods", names, "detail", "the box meter has no room "+
			"to file these boxes, so what they use is not counted until boxes it files end")
	}
	return errors.Join(failed...)
}

// raise raises the entry of pod p in s by what its record and sample say at
// now, filing it where s holds none and it has something to count.
func (k *KubeBoxes) raise(s *coord.BoxMeterShard, p *kubeapi.Pod, now time.Time, sample *kubeapi.PodMetrics) (bool, error) {
	uid := p.Metadata.UID
	held := s.Find(uid)
	next := coord.BoxMeterEntry{UID: uid}
	if held != nil {
		next = *held
	}
	next.BoxMS = max(next.BoxMS, kubeBoxMS(p, now))
	k.charge(&next, p, sample)
	switch {
	case held != nil && next == *held:
		return false, nil
	case held == nil && next == coord.BoxMeterEntry{UID: uid}:
		return false, nil
	}
	e, err := s.Entry(uid)
	if err != nil {
		return false, err
	}
	*e = next
	return true, nil
}

// charge adds what sample says p used above the default size, once per sample:
// over the sample's window, or less where the last sample charged or the
// pod's start is nearer.
func (k *KubeBoxes) charge(e *coord.BoxMeterEntry, p *kubeapi.Pod, sample *kubeapi.PodMetrics) {
	if sample == nil || p.Status.StartTime == nil || !sample.Timestamp.After(e.Sampled) {
		return
	}
	window, err := time.ParseDuration(sample.Window)
	if err != nil || window <= 0 {
		return
	}
	span := min(window, sample.Timestamp.Sub(*p.Status.StartTime))
	if !e.Sampled.IsZero() {
		span = min(span, sample.Timestamp.Sub(e.Sampled))
	}
	e.Sampled = sample.Timestamp.UTC()
	cpu, memory, ok := k.above(sample)
	if ms := span.Milliseconds(); ok && ms > 0 {
		e.BoxMeterFigures = e.BoxMeterFigures.Plus(coord.BoxMeterFigures{CPUMilliMS: cpu * ms, MemoryMiBMS: memory * ms})
	}
}

// above is what sample's containers used above the default size, each held
// to the ceiling the pod cannot pass: CPU in millicores, memory in MiB. A
// quantity this client cannot read charges nothing.
func (k *KubeBoxes) above(sample *kubeapi.PodMetrics) (cpu, memory int64, ok bool) {
	for _, c := range sample.Containers {
		used, err := kubeapi.ParseQuantity(c.Usage["cpu"], 1000)
		if err != nil {
			return 0, 0, false
		}
		held, err := kubeapi.ParseQuantity(c.Usage["memory"], 1)
		if err != nil {
			return 0, 0, false
		}
		cpu += min(used, int64(k.opts.Ceiling.CPUMillicores))
		memory += min(held>>20, int64(k.opts.Ceiling.MemoryMiB))
	}
	cpu = min(cpu, int64(k.opts.Ceiling.CPUMillicores)) - int64(k.opts.DefaultSize.CPUMillicores)
	memory = min(memory, int64(k.opts.Ceiling.MemoryMiB)) - int64(k.opts.DefaultSize.MemoryMiB)
	return max(cpu, 0), max(memory, 0), true
}

// kubeBoxMS is p's box time at now in milliseconds: from its start to its end
// once it ended, to its deletion once deleted, else to now; nothing for a pod
// that never started.
func kubeBoxMS(p *kubeapi.Pod, now time.Time) int64 {
	if p.Status.StartTime == nil {
		return 0
	}
	end := now
	switch {
	case p.Status.Phase == kubeapi.PodSucceeded || p.Status.Phase == kubeapi.PodFailed:
		end = kubeEndOf(p, now)
	case p.Metadata.DeletionTimestamp != nil:
		grace := time.Duration(0)
		if g := p.Metadata.DeletionGracePeriodSeconds; g != nil {
			grace = time.Duration(*g) * time.Second
		}
		end = p.Metadata.DeletionTimestamp.Add(-grace)
	}
	if end.After(now) {
		end = now
	}
	return max(end.Sub(*p.Status.StartTime).Milliseconds(), 0)
}

// kubeEndOf is when an ended pod ended as its record says: its containers'
// last finish, else its conditions' last change, else now.
func kubeEndOf(p *kubeapi.Pod, now time.Time) time.Time {
	var finished, changed []time.Time
	for _, c := range p.Status.Containers {
		if t := c.State.Terminated; t != nil && t.FinishedAt != nil {
			finished = append(finished, *t.FinishedAt)
		}
	}
	for _, c := range p.Status.Conditions {
		if c.LastTransitionTime != nil {
			changed = append(changed, *c.LastTransitionTime)
		}
	}
	switch {
	case len(finished) > 0:
		return slices.MaxFunc(finished, time.Time.Compare)
	case len(changed) > 0:
		return slices.MaxFunc(changed, time.Time.Compare)
	}
	return now
}

// The resource metrics API's states as the meter says them.
const (
	kubeMetricsServed      = ""
	kubeMetricsNotServed   = "not_served"
	kubeMetricsForbidden   = "forbidden"
	kubeMetricsUnreachable = "unreachable"
)

// meterSamples is the resource metrics API's last sample of each pod in the
// namespace, by pod name, and nil where it answers none: CPU and memory then
// stay still, which is said once as it starts and once as it ends.
func (k *KubeBoxes) meterSamples(ctx context.Context) map[string]*kubeapi.PodMetrics {
	list, err := k.api.ListPodMetrics(ctx, k.opts.Namespace)
	state := kubeMetricsServed
	switch {
	case err == nil:
	case kubeapi.IsNotFound(err):
		state = kubeMetricsNotServed
	case kubeapi.IsReason(err, kubeapi.ReasonForbidden):
		state = kubeMetricsForbidden
	default:
		state = kubeMetricsUnreachable
	}
	k.mu.Lock()
	said := k.metricsSaid
	k.metricsSaid = state
	k.mu.Unlock()
	switch {
	case state != said && state != kubeMetricsServed:
		log.WarnContext(ctx, "kubernetes_box_metrics_unavailable", "namespace", k.opts.Namespace, "reason", state,
			"error", err.Error(), "detail", "CPU and memory above the default box size are not counted while the "+
				"cluster's resource metrics API (metrics.k8s.io) answers no pod metrics for the boxes namespace; "+
				"box time is still counted")
	case state != said:
		log.InfoContext(ctx, "kubernetes_box_metrics_available", "namespace", k.opts.Namespace)
	}
	if err != nil {
		return nil
	}
	out := make(map[string]*kubeapi.PodMetrics, len(list))
	for i := range list {
		out[list[i].Metadata.Name] = &list[i]
	}
	return out
}

// countEnd counts pod p to its end, as its record states it or at the API
// server's time at where it has not ended, before the pod is deleted.
func (k *KubeBoxes) countEnd(ctx context.Context, p *kubeapi.Pod, at time.Time) error {
	uid, ms := p.Metadata.UID, kubeBoxMS(p, at)
	if uid == "" || ms == 0 {
		return nil
	}
	return coord.ChangeBoxMeterShard(ctx, k.uses, coord.BoxMeterShardOf(uid),
		func(s *coord.BoxMeterShard) (bool, error) {
			if e := s.Find(uid); e != nil && e.BoxMS >= ms {
				return false, nil
			}
			e, err := s.Entry(uid)
			if err != nil {
				return false, err
			}
			e.BoxMS = ms
			return true, nil
		})
}

// countEndOf reads the pod named name for its record and the API server's
// time, and counts it to its end ([KubeBoxes.countEnd]); a pod already gone
// was counted by whoever deleted it, or by the meter while it lived.
func (k *KubeBoxes) countEndOf(ctx context.Context, name string) error {
	pod, at, err := k.api.GetPodAt(ctx, k.opts.Namespace, name)
	switch {
	case kubeapi.IsNotFound(err):
		return nil
	case err != nil:
		return kubeRefusal(ctx, "read the box's pod to count it", err)
	}
	return k.countEnd(ctx, pod, at)
}
