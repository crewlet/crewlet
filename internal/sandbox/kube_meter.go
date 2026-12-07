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
// box-meter duty) reads every box pod in the namespace and their resource
// metrics every [KubeMeterInterval], and raises each box's figures in the box
// meter's shards ([coord.BoxMeters]): box time from the pod's own record, and
// CPU and memory above the default size once per metrics sample. The node
// that ends a box counts it before deleting its pod. A figure is only ever
// raised, so a pass run twice counts nothing twice; nothing a box's helper
// says is counted. The meter counts every box pod in the namespace, which one
// fleet manages alone.

// KubeMeterInterval is how often the box meter reads the boxes: the resource
// metrics API's own resolution.
const KubeMeterInterval = 15 * time.Second

// kubeCountBudget bounds a meter pass and a count of a box's end, well within
// half the box meter's retention, so a slow one gives up before its reading
// could file again a box that was folded since.
const kubeCountBudget = 3 * KubeMeterInterval

// KubeEndedGrace is how long the meter leaves a box pod that ended to the node
// that made it; past it, once the pod's figures are filed, the meter deletes
// it, so a node that left holds no slot of the meter for ever.
const KubeEndedGrace = 10 * time.Minute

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
	ctx, cancel := context.WithTimeout(ctx, kubeCountBudget)
	defer cancel()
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
		var done []kubeapi.Pod
		err := coord.ChangeBoxMeterShard(ctx, k.uses, shard, func(s *coord.BoxMeterShard) (bool, error) {
			done = done[:0]
			// AN OLDER PASS MOVES NO GONE MARK, and a stale one files no box
			// either, so it cannot file again a box folded since it read the
			// pods; both still raise. The gone marks come first, so a box
			// present again is live before anything is filed.
			latest := !at.Before(s.Passed)
			moved := latest && s.Settle(present, at)
			file := !s.Stale(at)
			for i := range byShard[shard] {
				p := &byShard[shard][i]
				raised, filed, err := k.raise(s, p, at, samples[p.Metadata.Name], file)
				switch {
				case errors.Is(err, coord.ErrBoxMeterShardFull):
					full[p.Metadata.Name] = true
				case err != nil:
					return false, err
				}
				moved = moved || raised
				if filed && kubeEndedBefore(p, at.Add(-KubeEndedGrace)) {
					done = append(done, *p)
				}
			}
			if moved && latest {
				s.Passed = at
			}
			return moved, nil
		})
		if err != nil {
			failed = append(failed, err)
			continue
		}
		for i := range done {
			k.removeEnded(ctx, &done[i])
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
// now, filing it where s holds none, file allows and it has something to
// count. It reports whether s moved, and whether s holds all p has to count.
func (k *KubeBoxes) raise(
	s *coord.BoxMeterShard, p *kubeapi.Pod, now time.Time, sample *kubeapi.PodMetrics, file bool,
) (moved, filed bool, err error) {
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
		return false, true, nil
	case held == nil && next == coord.BoxMeterEntry{UID: uid}:
		return false, true, nil
	case held == nil && !file:
		return false, false, nil
	}
	e, err := s.Entry(uid)
	if err != nil {
		return false, false, err
	}
	*e = next
	return true, true, nil
}

// removeEnded deletes the ended pod p, whose node left it past
// [KubeEndedGrace], by its UID; its Secret goes with it.
func (k *KubeBoxes) removeEnded(ctx context.Context, p *kubeapi.Pod) {
	err := k.api.DeletePod(ctx, k.opts.Namespace, p.Metadata.Name, p.Metadata.UID)
	switch {
	case err == nil:
		log.InfoContext(ctx, "kubernetes_box_ended_pod_removed", "sandbox_id", p.Metadata.Name,
			"owner", p.Metadata.Labels[kubeLabelOwner], "detail", "the box ended and was counted, and the node that "+
				"made it did not remove its pod")
	case kubeapi.IsReason(err, kubeapi.ReasonConflict):
		// Another pod by its name since: not this box.
	default:
		log.WarnContext(ctx, "kubernetes_box_ended_pod_not_removed", "sandbox_id", p.Metadata.Name,
			"error", err.Error())
	}
}

// kubeEndedBefore is whether p ended (Succeeded or Failed) before cutoff, as
// its record says, at its creation where it says nothing more.
func kubeEndedBefore(p *kubeapi.Pod, cutoff time.Time) bool {
	if p.Status.Phase != kubeapi.PodSucceeded && p.Status.Phase != kubeapi.PodFailed {
		return false
	}
	end, ok := kubeEndOf(p)
	switch {
	case ok:
	case p.Metadata.CreationTimestamp != nil:
		end = *p.Metadata.CreationTimestamp
	default:
		return true
	}
	return end.Before(cutoff)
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

// kubeBoxMS is p's box time at now in milliseconds: from its start to the
// earlier of its end once it ended and its deletion once deleted, else to
// now; nothing for a pod that never started, and nothing more than counted
// for an ended one whose record says no end.
func kubeBoxMS(p *kubeapi.Pod, now time.Time) int64 {
	start := p.Status.StartTime
	if start == nil {
		return 0
	}
	end := now
	if p.Status.Phase == kubeapi.PodSucceeded || p.Status.Phase == kubeapi.PodFailed {
		ended, ok := kubeEndOf(p)
		if !ok {
			return 0
		}
		end = ended
	}
	if d := p.Metadata.DeletionTimestamp; d != nil {
		grace := time.Duration(0)
		if g := p.Metadata.DeletionGracePeriodSeconds; g != nil {
			grace = time.Duration(*g) * time.Second
		}
		if deleted := d.Add(-grace); deleted.Before(end) {
			end = deleted
		}
	}
	if end.After(now) {
		end = now
	}
	return max(end.Sub(*start).Milliseconds(), 0)
}

// kubeEndOf is when an ended pod ended as its record says: its containers'
// last finish, else its conditions' last change; false where it says neither.
func kubeEndOf(p *kubeapi.Pod) (time.Time, bool) {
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
		return slices.MaxFunc(finished, time.Time.Compare), true
	case len(changed) > 0:
		return slices.MaxFunc(changed, time.Time.Compare), true
	}
	return time.Time{}, false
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

// errKubeEndStale refuses a count whose reading is stale for its shard.
var errKubeEndStale = errors.New("sandbox: the box's pod was read too long before the box meter's last pass " +
	"to be filed now")

// countEnd counts pod p to its end, as its record states it or at the API
// server's time at where it has not ended, before the pod is deleted. A count
// whose reading is stale for the shard files nothing new ([errKubeEndStale]):
// the pod is read again.
func (k *KubeBoxes) countEnd(ctx context.Context, p *kubeapi.Pod, at time.Time) error {
	uid, ms := p.Metadata.UID, kubeBoxMS(p, at)
	if uid == "" || ms == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, kubeCountBudget)
	defer cancel()
	return coord.ChangeBoxMeterShard(ctx, k.uses, coord.BoxMeterShardOf(uid),
		func(s *coord.BoxMeterShard) (bool, error) {
			held := s.Find(uid)
			switch {
			case held != nil && held.BoxMS >= ms:
				return false, nil
			case held == nil && s.Stale(at):
				return false, errKubeEndStale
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
	ctx, cancel := context.WithTimeout(ctx, kubeCountBudget)
	defer cancel()
	pod, at, err := k.api.GetPodAt(ctx, k.opts.Namespace, name)
	switch {
	case kubeapi.IsNotFound(err):
		return nil
	case err != nil:
		return kubeRefusal(ctx, "read the box's pod to count it", err)
	}
	return k.countEnd(ctx, pod, at)
}
