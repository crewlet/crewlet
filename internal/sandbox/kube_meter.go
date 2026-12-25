package sandbox

import (
	"context"
	"errors"
	"slices"
	"sort"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// THE BOXES ARE COUNTED ONCE, BY THE FLEET (ADR-0197). One node at a time (the
// box-meter duty) reads every box pod in the namespace and their resource
// metrics every [KubeMeterInterval], and raises each box's figures in the box
// meter's shards ([coord.BoxMeters]): box time from the pod's own record, CPU
// and memory above the default size once per metrics sample, and the most
// each sample said the box used, which sizes its seat's next boxes
// (ADR-0194). The node that ends a box counts it before deleting its pod. A
// figure is only ever raised, so a pass run twice counts nothing twice;
// nothing a box says of itself is counted. The meter counts every box pod in
// the namespace, which one fleet manages alone.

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

// kubeMeterMemory keeps the box meter's and the box home meter's shards in
// this backend's memory, for a node with no fleet store.
type kubeMeterMemory struct {
	mu      sync.Mutex
	shards  map[int]coord.BoxMeterShard
	homes   map[int]coord.BoxHomeMeterShard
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

// Meter is one pass of the box meter over every box pod in the namespace,
// then the sweep of the boxes whose node left the fleet, as roster says who
// is in it (none swept where roster is nil). It answers what the boxes use
// together ([KubeBoxes.usedTogether]), whatever of the pass failed, and nil
// where the pods could not be read.
func (k *KubeBoxes) Meter(ctx context.Context, roster NodeRoster) (*coord.BoxPods, error) {
	ctx, cancel := context.WithTimeout(ctx, kubeCountBudget)
	defer cancel()
	var list *corev1.PodList
	at, err := k.api.dated(ctx, func(ctx context.Context) error {
		var err error
		list, err = k.pods().List(ctx, metav1.ListOptions{
			LabelSelector: kubeLabelManagedBy + "=crewlet," + kubeLabelComponent + "=box"})
		return err
	})
	if err != nil {
		return nil, kubeRefusal(ctx, "list the boxes' pods to count them", err)
	}
	pods := list.Items
	samples := k.meterSamples(ctx)
	together := k.usedTogether(pods, samples, at)
	present := make(map[string]bool, len(pods))
	byShard := map[int][]corev1.Pod{}
	for _, p := range pods {
		if uid := string(p.UID); uid != "" && kubeBoxID().MatchString(p.Name) {
			present[uid] = true
			shard := coord.BoxMeterShardOf(uid)
			byShard[shard] = append(byShard[shard], p)
		}
	}
	var failed []error
	full := map[string]bool{}
	for shard := range coord.BoxMeterShards {
		var done []corev1.Pod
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
				raised, filed, err := k.raise(s, p, at, samples[p.Name], file)
				switch {
				case errors.Is(err, coord.ErrBoxMeterShardFull):
					full[p.Name] = true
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
	if roster != nil {
		k.sweep(ctx, roster, pods, at)
	}
	// LAST, since a slow answer would cost the count its time.
	together.Quota = k.quota(ctx, pods)
	return together, errors.Join(failed...)
}

// raise raises the entry of pod p in s by what its record and sample say at
// now, filing it where s holds none, file allows and it has something to
// count. It reports whether s moved, and whether s holds all p has to count.
func (k *KubeBoxes) raise(
	s *coord.BoxMeterShard, p *corev1.Pod, now time.Time, sample *metricsv1beta1.PodMetrics, file bool,
) (moved, filed bool, err error) {
	uid := string(p.UID)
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
// [KubeEndedGrace], by its UID; its Secret goes with it, and a home it took is
// given back or written taken first ([KubeBoxes.givingHome]).
func (k *KubeBoxes) removeEnded(ctx context.Context, p *corev1.Pod) {
	err := k.givingHome(ctx, p, func(loss executorkeep.BoxLoss) error {
		k.noteTook(ctx, p, loss)
		return k.delete(ctx, p.Name, p.UID)
	})
	switch {
	case err == nil:
		log.InfoContext(ctx, "kubernetes_box_ended_pod_removed", "sandbox_id", p.Name,
			"owner", p.Annotations[kubeLabelOwner], "detail", "the box ended and was counted, and the node that "+
				"made it did not remove its pod")
	case apierrors.IsConflict(err) || apierrors.IsNotFound(err):
		// Another pod by its name since, or gone already: not this box.
	default:
		log.WarnContext(ctx, "kubernetes_box_ended_pod_not_removed", "sandbox_id", p.Name, "error", err.Error())
	}
}

// kubeEndedBefore is whether p ended (Succeeded or Failed) before cutoff, as
// its record says, at its creation where it says nothing more.
func kubeEndedBefore(p *corev1.Pod, cutoff time.Time) bool {
	if p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
		return false
	}
	end, ok := kubeEndOf(p)
	switch {
	case ok:
	case !p.CreationTimestamp.IsZero():
		end = p.CreationTimestamp.Time
	default:
		return true
	}
	return end.Before(cutoff)
}

// charge adds what sample says p used above the default size, once per sample:
// over the sample's window, or less where the last sample charged or the
// pod's start is nearer. Each sample also raises the box's peaks.
func (k *KubeBoxes) charge(e *coord.BoxMeterEntry, p *corev1.Pod, sample *metricsv1beta1.PodMetrics) {
	if sample == nil || p.Status.StartTime == nil || !sample.Timestamp.After(e.Sampled) {
		return
	}
	window := sample.Window.Duration
	if window <= 0 {
		return
	}
	span := min(window, sample.Timestamp.Sub(p.Status.StartTime.Time))
	if !e.Sampled.IsZero() {
		span = min(span, sample.Timestamp.Sub(e.Sampled))
	}
	e.Sampled = sample.Timestamp.UTC()
	cpu, memory := k.used(sample)
	e.PeakCPUMillicores, e.PeakMemoryMiB = max(e.PeakCPUMillicores, cpu), max(e.PeakMemoryMiB, memory)
	cpu = max(cpu-int64(k.opts.DefaultSize.CPUMillicores), 0)
	memory = max(memory-int64(k.opts.DefaultSize.MemoryMiB), 0)
	if ms := span.Milliseconds(); ms > 0 {
		e.BoxMeterFigures = e.BoxMeterFigures.Plus(coord.BoxMeterFigures{CPUMilliMS: cpu * ms, MemoryMiBMS: memory * ms})
	}
}

// used is what sample's containers used, held to the ceiling the pod cannot
// pass: CPU in millicores, memory (the working set) in MiB.
func (k *KubeBoxes) used(sample *metricsv1beta1.PodMetrics) (cpu, memory int64) {
	for _, c := range sample.Containers {
		cpu += min(kubeMillicores(c.Usage[corev1.ResourceCPU]), int64(k.opts.Ceiling.CPUMillicores))
		memory += min(kubeMiB(c.Usage[corev1.ResourceMemory]), int64(k.opts.Ceiling.MemoryMiB))
	}
	return min(cpu, int64(k.opts.Ceiling.CPUMillicores)), min(memory, int64(k.opts.Ceiling.MemoryMiB))
}

// kubeMillicores is q, a CPU quantity, in whole millicores, rounded down.
func kubeMillicores(q resource.Quantity) int64 { return max(q.ScaledValue(resource.Nano)/1_000_000, 0) }

// kubeMiB is q, a memory quantity, in whole MiB, rounded down.
func kubeMiB(q resource.Quantity) int64 { return max(q.Value()>>20, 0) }

// kubeBoxMS is p's box time at now in milliseconds: from its start to the
// earlier of its end once it ended and its deletion once deleted, else to
// now; nothing for a pod that never started, and nothing more than counted
// for an ended one whose record says no end.
func kubeBoxMS(p *corev1.Pod, now time.Time) int64 {
	if p.Status.StartTime == nil {
		return 0
	}
	start := p.Status.StartTime.Time
	end := now
	if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
		ended, ok := kubeEndOf(p)
		if !ok {
			return 0
		}
		end = ended
	}
	if d := p.DeletionTimestamp; d != nil {
		grace := time.Duration(0)
		if g := p.DeletionGracePeriodSeconds; g != nil {
			grace = time.Duration(*g) * time.Second
		}
		if deleted := d.Add(-grace); deleted.Before(end) {
			end = deleted
		}
	}
	if end.After(now) {
		end = now
	}
	return max(end.Sub(start).Milliseconds(), 0)
}

// kubeEndOf is when an ended pod ended as its record says: its containers'
// last finish, else its conditions' last change; false where it says neither.
func kubeEndOf(p *corev1.Pod) (time.Time, bool) {
	var finished, changed []time.Time
	for _, c := range p.Status.ContainerStatuses {
		if t := c.State.Terminated; t != nil && !t.FinishedAt.IsZero() {
			finished = append(finished, t.FinishedAt.Time)
		}
	}
	for _, c := range p.Status.Conditions {
		if !c.LastTransitionTime.IsZero() {
			changed = append(changed, c.LastTransitionTime.Time)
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

// How a read of the cluster the meter can do without went, as its log says it.
const (
	kubeReadServed      = ""
	kubeReadNotServed   = "not_served"
	kubeReadForbidden   = "forbidden"
	kubeReadUnreachable = "unreachable"
)

// sayRead files in said how a read that ended in err went, and reports whether it
// went as the last one did not: each change is logged once.
func (k *KubeBoxes) sayRead(said *string, err error) (state string, moved bool) {
	switch {
	case err == nil:
		state = kubeReadServed
	case apierrors.IsNotFound(err):
		state = kubeReadNotServed
	case apierrors.IsForbidden(err):
		state = kubeReadForbidden
	default:
		state = kubeReadUnreachable
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	moved = *said != state
	*said = state
	return state, moved
}

// meterSamples is the resource metrics API's last sample of each pod in the
// namespace, by pod name, and nil where it answers none: CPU and memory then
// stay still, which is said once as it starts and once as it ends.
func (k *KubeBoxes) meterSamples(ctx context.Context) map[string]*metricsv1beta1.PodMetrics {
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	list, err := k.api.Metrics.MetricsV1beta1().PodMetricses(k.opts.Namespace).List(bounded, metav1.ListOptions{})
	cancel()
	switch state, moved := k.sayRead(&k.metricsSaid, err); {
	case !moved:
	case err != nil:
		log.WarnContext(ctx, "kubernetes_box_metrics_unavailable", "namespace", k.opts.Namespace, "reason", state,
			"error", err.Error(), "detail", "CPU and memory above the default box size are not counted while the "+
				"cluster's resource metrics API (metrics.k8s.io) answers no pod metrics for the boxes namespace; "+
				"box time is still counted")
	default:
		log.InfoContext(ctx, "kubernetes_box_metrics_available", "namespace", k.opts.Namespace)
	}
	if err != nil {
		return nil
	}
	out := make(map[string]*metricsv1beta1.PodMetrics, len(list.Items))
	for i := range list.Items {
		out[list.Items[i].Name] = &list.Items[i]
	}
	return out
}

// errKubeEndStale refuses a count whose reading is stale for its shard.
var errKubeEndStale = errors.New("sandbox: the box's pod was read too long before the box meter's last pass " +
	"to be filed now")

// countEnd counts pod p to its end, as its record states it or at the API
// server's time at where it has not ended, before the pod is deleted, and
// answers the most the meter saw the box use. A count whose reading is stale
// for the shard files nothing new ([errKubeEndStale]): the pod is read again.
func (k *KubeBoxes) countEnd(ctx context.Context, p *corev1.Pod, at time.Time) (coord.BoxUse, error) {
	uid, ms := string(p.UID), kubeBoxMS(p, at)
	if uid == "" {
		return coord.BoxUse{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, kubeCountBudget)
	defer cancel()
	var peak coord.BoxUse
	err := coord.ChangeBoxMeterShard(ctx, k.uses, coord.BoxMeterShardOf(uid),
		func(s *coord.BoxMeterShard) (bool, error) {
			held := s.Find(uid)
			peak = coord.BoxUse{}
			if held != nil {
				peak = held.Peak()
			}
			switch {
			case ms == 0 || (held != nil && held.BoxMS >= ms):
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
	return peak, err
}

// countEndOf reads the pod named name for its record and the API server's
// time, and counts it to its end ([KubeBoxes.countEnd]); a pod already gone
// was counted by whoever deleted it, or by the meter while it lived.
func (k *KubeBoxes) countEndOf(ctx context.Context, name string) (coord.BoxUse, error) {
	ctx, cancel := context.WithTimeout(ctx, kubeCountBudget)
	defer cancel()
	pod, at, err := k.getAt(ctx, name)
	switch {
	case apierrors.IsNotFound(err):
		return coord.BoxUse{}, nil
	case err != nil:
		return coord.BoxUse{}, kubeRefusal(ctx, "read the box's pod to count it", err)
	}
	return k.countEnd(ctx, pod, at)
}
