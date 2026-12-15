package sandbox

import (
	"context"
	"errors"
	"math"
	"math/bits"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/crewlet/crewlet/internal/coord"
)

// THE STORAGE A HOME HOLDS IS COUNTED BY THE BOX METER TOO (ADR-0197). A kept
// home is a claim that outlives its pod, waiting for its conversation's next
// turn, so pod time does not count it. Each pass lists the fleet's home
// claims at the API server's time and raises each one's figure in the box
// home meter's shards ([coord.BoxHomeMeters]): its size times its life so far,
// read off the claim's own record, owned by a box or waiting alike. As for a
// pod, a figure is only ever raised, so a pass run twice counts nothing twice,
// and a claim deleted between two passes loses at most the time since the
// last.

func (m *kubeMeterMemory) BoxHomeMeterShard(_ context.Context, shard int) (coord.BoxHomeMeterShard, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.homes[shard]
	if !ok {
		return coord.BoxHomeMeterShard{Shard: shard}, nil
	}
	return s.Clone(), nil
}

func (m *kubeMeterMemory) PutBoxHomeMeterShard(_ context.Context, s coord.BoxHomeMeterShard) (coord.BoxHomeMeterShard, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.BoxHomeMeterShard{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.homes[s.Shard].Version != s.Version {
		return coord.BoxHomeMeterShard{}, false, nil
	}
	if m.homes == nil {
		m.homes = map[int]coord.BoxHomeMeterShard{}
	}
	m.version++
	s = s.Clone()
	s.Version = m.version
	m.homes[s.Shard] = s
	return s.Clone(), true, nil
}

// meterHomes raises the figure of every home claim in claims, read at the API
// server's time at, in the box home meter's shards, and marks gone each filed
// home claims no longer hold. A full shard leaves the homes it has no room for
// uncounted until a gone home there is folded, and logs them.
func (k *KubeBoxes) meterHomes(ctx context.Context, claims []corev1.PersistentVolumeClaim, at time.Time) error {
	present := make(map[string]bool, len(claims))
	byShard := map[int][]*corev1.PersistentVolumeClaim{}
	for i := range claims {
		if uid := string(claims[i].UID); uid != "" {
			present[uid] = true
			shard := coord.BoxHomeMeterShardOf(uid)
			byShard[shard] = append(byShard[shard], &claims[i])
		}
	}
	var failed []error
	full := map[string]bool{}
	for shard := range coord.BoxHomeMeterShards {
		err := coord.ChangeBoxHomeMeterShard(ctx, k.uses, shard, func(s *coord.BoxHomeMeterShard) (bool, error) {
			// As a pod list: an older pass moves no gone mark, and a stale
			// one files no home, so it cannot file again one folded since.
			latest := !at.Before(s.Passed)
			moved := latest && s.Settle(present, at)
			file := !s.Stale(at)
			for _, pvc := range byShard[shard] {
				raised, err := raiseHome(s, pvc, at, file)
				switch {
				case errors.Is(err, coord.ErrBoxHomeMeterShardFull):
					full[pvc.Name] = true
				case err != nil:
					return false, err
				}
				moved = moved || raised
			}
			if moved && latest {
				s.Passed = at
			}
			return moved, nil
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
		log.WarnContext(ctx, "kubernetes_box_home_meter_full", "claims", names, "detail", "the box home meter has "+
			"no room to file these homes, so the storage they hold is not counted until homes it files end")
	}
	return errors.Join(failed...)
}

// raiseHome raises the entry of claim pvc in s to what its record says at
// now, filing it where s holds none, file allows and it has something to
// count. It reports whether s moved.
func raiseHome(s *coord.BoxHomeMeterShard, pvc *corev1.PersistentVolumeClaim, now time.Time, file bool) (bool, error) {
	uid := string(pvc.UID)
	figure := kubeHomeGiBSeconds(pvc, now)
	switch held := s.Find(uid); {
	case held != nil && held.HomeGiBSeconds >= figure:
		return false, nil
	case held != nil:
		held.HomeGiBSeconds = figure
		return true, nil
	case figure == 0 || !file:
		return false, nil
	}
	e, err := s.Entry(uid)
	if err != nil {
		return false, err
	}
	e.HomeGiBSeconds = figure
	return true, nil
}

// gibMillis is a GiB-second in byte-milliseconds.
const gibMillis = 1000 << 30

// kubeHomeGiBSeconds is the storage pvc held at now in whole GiB-seconds,
// rounded down once: its size in bytes from its creation to its deletion once
// deleted, else to now, held at the largest int64.
func kubeHomeGiBSeconds(pvc *corev1.PersistentVolumeClaim, now time.Time) int64 {
	if pvc.CreationTimestamp.IsZero() {
		return 0
	}
	end := now
	if d := pvc.DeletionTimestamp; d != nil && d.Time.Before(end) {
		end = d.Time
	}
	ms, size := end.Sub(pvc.CreationTimestamp.Time).Milliseconds(), kubeHomeBytes(pvc)
	if ms <= 0 || size <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(size), uint64(ms))
	if hi >= gibMillis {
		return math.MaxInt64
	}
	q, _ := bits.Div64(hi, lo, gibMillis)
	return int64(min(q, math.MaxInt64))
}

// kubeHomeBytes is the size pvc holds in bytes: its volume's capacity once
// bound, its request until then. A provisioner may bind more than was asked,
// rounding up to its allocation unit, and the volume held is what it bound.
func kubeHomeBytes(pvc *corev1.PersistentVolumeClaim) int64 {
	q := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	if c, ok := pvc.Status.Capacity[corev1.ResourceStorage]; ok && pvc.Status.Phase == corev1.ClaimBound {
		q = c
	}
	return max(q.Value(), 0)
}
